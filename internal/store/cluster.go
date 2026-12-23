package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

const maxMemberNameLength = 128

var (
	ErrMemberNotFound  = errors.New("cluster member not found")
	ErrMemberName      = errors.New("name must be 1-128 characters")
	ErrMemberExists    = errors.New("a cluster member with that name already exists")
	ErrSelfExists      = errors.New("this instance already has a name in the cluster")
	ErrInvalidKind     = errors.New("kind must be hosts or cnameRecords")
	ErrUnreadableValue = errors.New("record does not name anything")
	ErrMemberURL       = errors.New("url must be http or https and carry a host")
	ErrStaleAfter      = errors.New("the stale threshold must be at least a minute")
	// ErrSelfProtected guards the row that names this instance against deletion.
	ErrSelfProtected = errors.New("the cluster identity of this instance cannot be deleted")
)

// Member is one nebula-sync in the cluster, this one included. Neither token leaves the store.
type Member struct {
	ID   int64
	Name string
	URL  string
	// HasOutboundToken reports a credential to present when polling the peer.
	HasOutboundToken bool
	// HasInboundToken reports a credential of the peer's that this instance accepts.
	HasInboundToken bool
	// Scope is what the peer may read here, not what this instance accepts from it.
	Scope cluster.Scope
	// Accept is the other half of the profile: the kinds taken from this member.
	Accept     cluster.Scope
	IsSelf     bool
	Enabled    bool
	Priority   int
	Generation int64
	LastSeenAt *time.Time
	// PollError is why the last poll failed, empty once a poll answers again.
	PollError    string
	PollFailedAt *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Paired reports whether trust runs both ways, which takes both credentials.
func (m Member) Paired() bool {
	return m.HasOutboundToken && m.HasInboundToken
}

// MemberInput is a write to the cluster_member table; a nil token, Scope or Accept keeps what is stored.
type MemberInput struct {
	Name          string
	URL           string
	OutboundToken *string
	InboundToken  *string
	Scope         *cluster.Scope
	Accept        *cluster.Scope
	IsSelf        bool
	Enabled       bool
	Priority      int
}

const memberColumns = `id, name, url, length(token_enc) > 0, length(token_hash) > 0, scope, accept,
	is_self, enabled, priority, generation, last_seen_at, poll_error, poll_failed_at, created_at, updated_at`

// ClusterMembers lists the cluster in the descending priority Merge expects.
func (s *Store) ClusterMembers(ctx context.Context) ([]Member, error) {
	query := `SELECT ` + memberColumns + ` FROM cluster_member ORDER BY priority DESC, id`

	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read cluster members: %w", err)
	}

	defer rows.Close()

	members := []Member{}

	for rows.Next() {
		member, err := scanMember(rows)
		if err != nil {
			return nil, err
		}

		members = append(members, *member)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cluster members: %w", err)
	}

	return members, nil
}

func (s *Store) ClusterMember(ctx context.Context, id int64) (*Member, error) {
	return readMember(ctx, s.db, id)
}

func (s *Store) CreateClusterMember(ctx context.Context, input MemberInput) (*Member, error) {
	return s.createMember(ctx, s.db, input)
}

// UpdateClusterMember rewrites a member in place, without pairing again.
func (s *Store) UpdateClusterMember(ctx context.Context, id int64, input MemberInput) (*Member, error) {
	input, err := normalizeMember(input)
	if err != nil {
		return nil, err
	}

	current, err := readMember(ctx, s.db, id)
	if err != nil {
		return nil, err
	}

	scope, err := scopePayload(input.Scope, current.Scope)
	if err != nil {
		return nil, err
	}

	accept, err := scopePayload(input.Accept, current.Accept)
	if err != nil {
		return nil, err
	}

	query := `UPDATE cluster_member SET name = ?, url = ?, scope = ?, accept = ?, enabled = ?,
		priority = ?, updated_at = ? WHERE id = ?`

	if _, err := s.db.ExecContext(ctx, query, input.Name, input.URL, scope, accept,
		input.Enabled, input.Priority, formatTime(nowUTC()), id); err != nil {
		return nil, memberWriteError(err, current.IsSelf)
	}

	if err := s.setMemberTokens(ctx, s.db, id, input); err != nil {
		return nil, err
	}

	return readMember(ctx, s.db, id)
}

// createMember takes a querier so pairing can create the member and burn the code in one transaction.
func (s *Store) createMember(ctx context.Context, q querier, input MemberInput) (*Member, error) {
	input, err := normalizeMember(input)
	if err != nil {
		return nil, err
	}

	scope, err := scopePayload(input.Scope, cluster.Scope{})
	if err != nil {
		return nil, err
	}

	// A member nobody narrowed accepts everything, which is what an instance
	// that has only just paired expects of the site it paired with.
	accept, err := scopePayload(input.Accept, cluster.FullScope())
	if err != nil {
		return nil, err
	}

	outbound, err := s.sealToken(input.OutboundToken)
	if err != nil {
		return nil, err
	}

	now := formatTime(nowUTC())
	query := `INSERT INTO cluster_member (name, url, token_enc, token_hash, scope, accept, is_self,
		enabled, priority, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	id, err := insertID(ctx, q, query, input.Name, input.URL, outbound,
		digestToken(input.InboundToken), scope, accept, input.IsSelf, input.Enabled, input.Priority,
		now, now)
	if err != nil {
		return nil, memberWriteError(err, input.IsSelf)
	}

	return readMember(ctx, q, id)
}

// setMemberTokens writes whichever credentials the input carries.
func (s *Store) setMemberTokens(ctx context.Context, q querier, id int64, input MemberInput) error {
	if input.OutboundToken != nil && *input.OutboundToken != "" {
		sealed, err := s.cipher.seal(*input.OutboundToken)
		if err != nil {
			return err
		}

		if _, err := q.ExecContext(ctx,
			`UPDATE cluster_member SET token_enc = ? WHERE id = ?`, sealed, id); err != nil {
			return fmt.Errorf("write cluster member token: %w", err)
		}
	}

	if input.InboundToken != nil && *input.InboundToken != "" {
		if _, err := q.ExecContext(ctx, `UPDATE cluster_member SET token_hash = ? WHERE id = ?`,
			hashToken(*input.InboundToken), id); err != nil {
			return fmt.Errorf("write cluster member token: %w", err)
		}
	}

	return nil
}

func (s *Store) sealToken(token *string) (string, error) {
	if token == nil || *token == "" {
		return "", nil
	}

	return s.cipher.seal(*token)
}

// digestToken is deliberately not sealToken's twin: an inbound credential is only ever compared.
func digestToken(token *string) string {
	if token == nil || *token == "" {
		return ""
	}

	return hashToken(*token)
}

// scopePayload encodes the scope to store, falling back to the current one.
func scopePayload(requested *cluster.Scope, current cluster.Scope) (string, error) {
	scope := current
	if requested != nil {
		scope = *requested
	}

	normalized, ok := scope.Normalize()
	if !ok {
		return "", ErrInvalidKind
	}

	payload, err := json.Marshal(normalized)
	if err != nil {
		return "", fmt.Errorf("encode cluster scope: %w", err)
	}

	return string(payload), nil
}

func readMember(ctx context.Context, q querier, id int64) (*Member, error) {
	query := `SELECT ` + memberColumns + ` FROM cluster_member WHERE id = ?`

	return scanMember(q.QueryRowContext(ctx, query, id))
}

func (s *Store) DeleteClusterMember(ctx context.Context, id int64) error {
	member, err := readMember(ctx, s.db, id)
	if err != nil {
		return err
	}

	if member.IsSelf {
		return ErrSelfProtected
	}

	result, err := s.db.ExecContext(ctx, `DELETE FROM cluster_member WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete cluster member: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete cluster member: %w", err)
	}

	if affected == 0 {
		return ErrMemberNotFound
	}

	return nil
}

// ClusterRecords is what this member owns and publishes for one kind, never read from a Pi-hole.
func (s *Store) ClusterRecords(ctx context.Context, kind cluster.Kind) ([]string, error) {
	if !kind.Valid() {
		return nil, ErrInvalidKind
	}

	query := `SELECT value FROM cluster_record WHERE kind = ? AND enabled = ? ORDER BY id`

	rows, err := s.db.QueryContext(ctx, query, string(kind), true)
	if err != nil {
		return nil, fmt.Errorf("read cluster records: %w", err)
	}

	defer rows.Close()

	values := []string{}

	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, fmt.Errorf("read cluster records: %w", err)
		}

		values = append(values, value)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cluster records: %w", err)
	}

	return values, nil
}

// AddClusterRecord stores a record this member owns; one already there is no error and no change.
func (s *Store) AddClusterRecord(ctx context.Context, kind cluster.Kind, value string) error {
	if !kind.Valid() {
		return ErrInvalidKind
	}

	if len(kind.Names(value)) == 0 {
		return ErrUnreadableValue
	}

	now := formatTime(nowUTC())
	query := `INSERT INTO cluster_record (kind, value, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)`

	return s.changeClusterRecord(ctx, "add cluster record", func(q querier) (bool, error) {
		if _, err := q.ExecContext(ctx, query, string(kind), value, true, now, now); err != nil {
			if isUniqueViolation(err) {
				return false, nil
			}

			return false, fmt.Errorf("add cluster record: %w", err)
		}

		return true, nil
	})
}

func (s *Store) DeleteClusterRecord(ctx context.Context, kind cluster.Kind, value string) error {
	if !kind.Valid() {
		return ErrInvalidKind
	}

	query := `DELETE FROM cluster_record WHERE kind = ? AND value = ?`

	return s.changeClusterRecord(ctx, "delete cluster record", func(q querier) (bool, error) {
		result, err := q.ExecContext(ctx, query, string(kind), value)
		if err != nil {
			return false, fmt.Errorf("delete cluster record: %w", err)
		}

		affected, err := result.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("delete cluster record: %w", err)
		}

		return affected > 0, nil
	})
}

// changeClusterRecord writes a record and moves the generation with it, in one transaction.
func (s *Store) changeClusterRecord(ctx context.Context, what string, write func(querier) (bool, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	changed, err := write(tx)
	if err != nil || !changed {
		return err
	}

	if err := bumpClusterGeneration(ctx, tx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}

	return nil
}

// bumpClusterGeneration marks this instance's published set as changed, if it has an identity.
func bumpClusterGeneration(ctx context.Context, q querier) error {
	query := `UPDATE cluster_member SET generation = generation + 1, updated_at = ? WHERE is_self = ?`

	if _, err := q.ExecContext(ctx, query, formatTime(nowUTC()), true); err != nil {
		return fmt.Errorf("bump cluster generation: %w", err)
	}

	return nil
}

// ClusterContributions returns what every enabled member last published, in descending priority.
func (s *Store) ClusterContributions(ctx context.Context, kind cluster.Kind) ([]cluster.Contribution, error) {
	if !kind.Valid() {
		return nil, ErrInvalidKind
	}

	query := `SELECT m.name, c.generation, c.payload
		FROM cluster_contribution c
		JOIN cluster_member m ON m.id = c.member_id
		WHERE c.kind = ? AND m.enabled = ?
		ORDER BY m.priority DESC, m.id`

	rows, err := s.db.QueryContext(ctx, query, string(kind), true)
	if err != nil {
		return nil, fmt.Errorf("read cluster contributions: %w", err)
	}

	defer rows.Close()

	contributions := []cluster.Contribution{}

	for rows.Next() {
		var (
			contribution cluster.Contribution
			payload      string
		)

		if err := rows.Scan(&contribution.Member, &contribution.Generation, &payload); err != nil {
			return nil, fmt.Errorf("read cluster contributions: %w", err)
		}

		if err := json.Unmarshal([]byte(payload), &contribution.Values); err != nil {
			return nil, fmt.Errorf("read cluster contribution for %s: %w", contribution.Member, err)
		}

		contributions = append(contributions, contribution)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cluster contributions: %w", err)
	}

	return contributions, nil
}

// SaveClusterContribution replaces a member's slice whole.
func (s *Store) SaveClusterContribution(
	ctx context.Context,
	memberID int64,
	kind cluster.Kind,
	generation int64,
	values []string,
) error {
	if !kind.Valid() {
		return ErrInvalidKind
	}

	payload, err := marshalValues(values)
	if err != nil {
		return err
	}

	query := `INSERT INTO cluster_contribution (member_id, kind, generation, payload, received_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (member_id, kind) DO UPDATE SET
			generation = excluded.generation,
			payload = excluded.payload,
			received_at = excluded.received_at`

	if _, err := s.db.ExecContext(ctx, query, memberID, string(kind), generation,
		payload, formatTime(nowUTC())); err != nil {
		if isForeignKeyViolation(err) {
			return ErrMemberNotFound
		}

		return fmt.Errorf("save cluster contribution: %w", err)
	}

	return nil
}

// ClusterFootprint is what this instance last wrote to its own primary for a kind.
func (s *Store) ClusterFootprint(ctx context.Context, kind cluster.Kind) ([]string, error) {
	if !kind.Valid() {
		return nil, ErrInvalidKind
	}

	var payload string

	err := s.db.QueryRowContext(ctx,
		`SELECT payload FROM cluster_footprint WHERE kind = ?`, string(kind)).Scan(&payload)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read cluster footprint: %w", err)
	}

	var values []string
	if err := json.Unmarshal([]byte(payload), &values); err != nil {
		return nil, fmt.Errorf("read cluster footprint: %w", err)
	}

	return values, nil
}

func (s *Store) SaveClusterFootprint(ctx context.Context, kind cluster.Kind, values []string) error {
	if !kind.Valid() {
		return ErrInvalidKind
	}

	payload, err := marshalValues(values)
	if err != nil {
		return err
	}

	query := `INSERT INTO cluster_footprint (kind, payload, written_at)
		VALUES (?, ?, ?)
		ON CONFLICT (kind) DO UPDATE SET
			payload = excluded.payload,
			written_at = excluded.written_at`

	if _, err := s.db.ExecContext(ctx, query, string(kind), payload, formatTime(nowUTC())); err != nil {
		return fmt.Errorf("save cluster footprint: %w", err)
	}

	return nil
}

// marshalValues keeps an empty footprint as [] rather than null.
func marshalValues(values []string) (string, error) {
	if values == nil {
		values = []string{}
	}

	payload, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("encode cluster values: %w", err)
	}

	return string(payload), nil
}

// normalizeMember trims the name and settles on one spelling of the url.
func normalizeMember(input MemberInput) (MemberInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > maxMemberNameLength {
		return input, ErrMemberName
	}

	parsed, err := url.Parse(strings.TrimSpace(input.URL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return input, ErrMemberURL
	}

	input.URL = strings.TrimSuffix(parsed.String(), "/")

	return input, nil
}

func memberWriteError(err error, isSelf bool) error {
	if isUniqueViolation(err) {
		if isSelf {
			return ErrSelfExists
		}

		return ErrMemberExists
	}

	return fmt.Errorf("write cluster member: %w", err)
}

func scanMember(row interface{ Scan(...any) error }) (*Member, error) {
	var (
		member           Member
		scope, accept    string
		lastSeenAt       sql.NullString
		pollFailedAt     sql.NullString
		created, updated string
	)

	err := row.Scan(&member.ID, &member.Name, &member.URL, &member.HasOutboundToken,
		&member.HasInboundToken, &scope, &accept, &member.IsSelf, &member.Enabled, &member.Priority,
		&member.Generation, &lastSeenAt, &member.PollError, &pollFailedAt, &created, &updated)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrMemberNotFound
	case err != nil:
		return nil, fmt.Errorf("read cluster member: %w", err)
	}

	if err := json.Unmarshal([]byte(scope), &member.Scope); err != nil {
		return nil, fmt.Errorf("read cluster member scope: %w", err)
	}

	if err := json.Unmarshal([]byte(accept), &member.Accept); err != nil {
		return nil, fmt.Errorf("read cluster member accept: %w", err)
	}

	if member.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}

	if member.UpdatedAt, err = parseTime(updated); err != nil {
		return nil, err
	}

	if member.LastSeenAt, err = parseNullTime(lastSeenAt); err != nil {
		return nil, err
	}

	if member.PollFailedAt, err = parseNullTime(pollFailedAt); err != nil {
		return nil, err
	}

	return &member, nil
}
