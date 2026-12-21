package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

const (
	// clusterTokenBytes is the long lived per-peer credential. It is compared,
	// never guessed, so it is sized to make guessing pointless rather than to
	// be read out loud.
	clusterTokenBytes = 32
	// joinCodeBytes is the one-time code that authorises a single pairing. It
	// is shorter because it is pasted by hand and lives for minutes.
	joinCodeBytes = 24

	minJoinCodeTTL = time.Minute
	maxJoinCodeTTL = 24 * time.Hour
)

var (
	// ErrSelfRequired is what every pairing path returns before this instance
	// has a name of its own: there is nothing to introduce to a peer yet.
	ErrSelfRequired = errors.New("this instance needs a cluster name before it can pair")
	// ErrJoinCode is deliberately one error for unknown, used and expired. A
	// caller that could tell them apart could probe which codes once existed.
	ErrJoinCode = errors.New("join code is unknown, already used or expired")
	// ErrJoinCodeNotFound is the console cancelling an invite that is not there.
	ErrJoinCodeNotFound = errors.New("join code not found")
	// ErrNoMemberToken is a member this instance cannot poll, because pairing
	// never completed or the credential was cleared.
	ErrNoMemberToken = errors.New("no token is stored for this cluster member")
)

// JoinCode is a pending or spent invitation. The code itself is not in here:
// only its digest was stored, so it can be shown exactly once, at minting.
type JoinCode struct {
	ID        int64
	Scope     cluster.Scope
	Priority  int
	CreatedAt time.Time
	ExpiresAt time.Time
	UsedAt    *time.Time
}

// Expired reports whether the window has closed. A spent code is not expired,
// it is used, and the console says so differently.
func (j JoinCode) Expired() bool {
	return j.UsedAt == nil && !nowUTC().Before(j.ExpiresAt)
}

// MintClusterToken returns a new peer credential. Minting is separate from
// storing because the two halves of a pair end up in different places: one is
// hashed here, the other is handed to the peer and kept nowhere in the clear.
func MintClusterToken() (string, error) {
	return randomToken(clusterTokenBytes)
}

func randomToken(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// ClusterSelf is this instance's own row: the name and url it gives to peers.
// It returns ErrSelfRequired when the cluster has not been named yet, which is
// a different thing from a member being missing.
func (s *Store) ClusterSelf(ctx context.Context) (*Member, error) {
	query := `SELECT ` + memberColumns + ` FROM cluster_member WHERE is_self = ?`

	member, err := scanMember(s.db.QueryRowContext(ctx, query, true))
	if errors.Is(err, ErrMemberNotFound) {
		return nil, ErrSelfRequired
	}

	return member, err
}

// SaveClusterSelf names this instance in the cluster, or renames it. The url is
// where peers reach this instance, so it is the one address this program does
// not discover for itself.
func (s *Store) SaveClusterSelf(ctx context.Context, name, url string) (*Member, error) {
	current, err := s.ClusterSelf(ctx)

	switch {
	case errors.Is(err, ErrSelfRequired):
		return s.CreateClusterMember(ctx, MemberInput{
			Name:    name,
			URL:     url,
			IsSelf:  true,
			Enabled: true,
		})
	case err != nil:
		return nil, err
	}

	return s.UpdateClusterMember(ctx, current.ID, MemberInput{
		Name:     name,
		URL:      url,
		Scope:    &current.Scope,
		IsSelf:   true,
		Enabled:  current.Enabled,
		Priority: current.Priority,
	})
}

// CreateJoinCode mints an invitation and returns it in the clear once. The
// scope and priority ride on the code rather than on the pair request, because
// the side being joined is the side that decides what it is giving away.
func (s *Store) CreateJoinCode(
	ctx context.Context,
	scope cluster.Scope,
	priority int,
	ttl time.Duration,
) (string, *JoinCode, error) {
	if _, err := s.ClusterSelf(ctx); err != nil {
		return "", nil, err
	}

	normalized, ok := scope.Normalize()
	if !ok {
		return "", nil, ErrInvalidKind
	}

	payload, err := json.Marshal(normalized)
	if err != nil {
		return "", nil, fmt.Errorf("encode cluster scope: %w", err)
	}

	code, err := randomToken(joinCodeBytes)
	if err != nil {
		return "", nil, err
	}

	now := nowUTC()
	expires := now.Add(clampJoinCodeTTL(ttl))
	query := `INSERT INTO cluster_join_code (code_hash, scope, priority, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`

	id, err := insertID(ctx, s.db, query, hashToken(code), string(payload), priority,
		formatTime(now), formatTime(expires))
	if err != nil {
		return "", nil, fmt.Errorf("create join code: %w", err)
	}

	return code, &JoinCode{
		ID:        id,
		Scope:     normalized,
		Priority:  priority,
		CreatedAt: now,
		ExpiresAt: expires,
	}, nil
}

// JoinCodes lists invitations newest first, so the console can show what is
// outstanding and cancel it.
func (s *Store) JoinCodes(ctx context.Context) ([]JoinCode, error) {
	query := `SELECT id, scope, priority, created_at, expires_at, used_at
		FROM cluster_join_code ORDER BY id DESC`

	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read join codes: %w", err)
	}

	defer rows.Close()

	codes := []JoinCode{}

	for rows.Next() {
		code, err := scanJoinCode(rows)
		if err != nil {
			return nil, err
		}

		codes = append(codes, *code)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read join codes: %w", err)
	}

	return codes, nil
}

func (s *Store) DeleteJoinCode(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM cluster_join_code WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete join code: %w", err)
	}

	return expectOneRow(result, ErrJoinCodeNotFound)
}

// PurgeExpiredJoinCodes drops invitations nobody can use any more, so the table
// cannot grow without bound.
func (s *Store) PurgeExpiredJoinCodes(ctx context.Context) (int64, error) {
	result, err := s.db.ExecContext(ctx,
		`DELETE FROM cluster_join_code WHERE expires_at <= ? OR used_at IS NOT NULL`,
		formatTime(nowUTC()))
	if err != nil {
		return 0, fmt.Errorf("purge join codes: %w", err)
	}

	purged, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("purge join codes: %w", err)
	}

	return purged, nil
}

// RedeemJoinCode spends an invitation and admits the member it invited, in one
// transaction. Burning the code and writing the member have to succeed or fail
// together: a pairing that stops on a name collision must leave an invitation
// the operator can retry with, and a member must never exist without the code
// that authorised it being spent.
//
// The invitation overrides the caller's scope and priority. Those are this
// side's decision, and the peer asking to join does not get a say in them.
func (s *Store) RedeemJoinCode(ctx context.Context, code string, input MemberInput) (*Member, error) {
	if code == "" {
		return nil, ErrJoinCode
	}

	// Validated before the code is spent, so a peer that sent nonsense can try
	// again with the same invitation.
	if _, err := normalizeMember(input); err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("redeem join code: %w", err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	invite, err := spendJoinCode(ctx, tx, hashToken(code))
	if err != nil {
		return nil, err
	}

	input.Scope = &invite.Scope
	input.Priority = invite.Priority
	input.IsSelf = false

	member, err := s.createMember(ctx, tx, input)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("redeem join code: %w", err)
	}

	return member, nil
}

// spendJoinCode marks a code used and returns what it granted. The check and
// the write are one statement, so two peers racing the same code cannot both
// be admitted.
func spendJoinCode(ctx context.Context, q querier, digest string) (*JoinCode, error) {
	now := formatTime(nowUTC())
	query := `UPDATE cluster_join_code SET used_at = ?
		WHERE code_hash = ? AND used_at IS NULL AND expires_at > ?
		RETURNING id, scope, priority, created_at, expires_at, used_at`

	code, err := scanJoinCode(q.QueryRowContext(ctx, query, now, digest, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrJoinCode
	}

	return code, err
}

// ClusterPeerByToken resolves a credential a peer presented. A disabled member
// resolves to nothing, which is what makes disabling it a revocation and not a
// label.
func (s *Store) ClusterPeerByToken(ctx context.Context, token string) (*Member, error) {
	if token == "" {
		return nil, ErrMemberNotFound
	}

	query := `SELECT ` + memberColumns + ` FROM cluster_member
		WHERE token_hash = ? AND is_self = ? AND enabled = ?`

	return scanMember(s.db.QueryRowContext(ctx, query, hashToken(token), false, true))
}

// ClusterMemberToken returns the credential to present when polling a member.
// This is the one secret in the cluster that has to be recoverable, which is
// why it is encrypted rather than hashed.
func (s *Store) ClusterMemberToken(ctx context.Context, id int64) (string, error) {
	var stored string

	err := s.db.QueryRowContext(ctx,
		`SELECT token_enc FROM cluster_member WHERE id = ?`, id).Scan(&stored)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", ErrMemberNotFound
	case err != nil:
		return "", fmt.Errorf("read cluster member token: %w", err)
	case stored == "":
		return "", ErrNoMemberToken
	}

	return s.cipher.open(stored)
}

func scanJoinCode(row interface{ Scan(...any) error }) (*JoinCode, error) {
	var (
		code             JoinCode
		scope            string
		created, expires string
		used             sql.NullString
	)

	err := row.Scan(&code.ID, &scope, &code.Priority, &created, &expires, &used)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("read join code: %w", err)
	}

	if err := json.Unmarshal([]byte(scope), &code.Scope); err != nil {
		return nil, fmt.Errorf("read join code scope: %w", err)
	}

	if code.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}

	if code.ExpiresAt, err = parseTime(expires); err != nil {
		return nil, err
	}

	if code.UsedAt, err = parseNullTime(used); err != nil {
		return nil, err
	}

	return &code, nil
}

func clampJoinCodeTTL(ttl time.Duration) time.Duration {
	switch {
	case ttl < minJoinCodeTTL:
		return minJoinCodeTTL
	case ttl > maxJoinCodeTTL:
		return maxJoinCodeTTL
	default:
		return ttl
	}
}
