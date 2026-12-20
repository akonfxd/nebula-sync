package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
)

// Member is one nebula-sync in the cluster, this one included. The token
// never leaves the store.
type Member struct {
	ID         int64
	Name       string
	URL        string
	HasToken   bool
	IsSelf     bool
	Enabled    bool
	Priority   int
	Generation int64
	LastSeenAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// MemberInput is a write to the cluster_member table. A nil Token keeps the
// stored one.
type MemberInput struct {
	Name     string
	URL      string
	Token    *string
	IsSelf   bool
	Enabled  bool
	Priority int
}

const memberColumns = `id, name, url, length(token_enc) > 0, is_self, enabled, priority,
	generation, last_seen_at, created_at, updated_at`

// ClusterMembers lists the cluster in the order Merge expects: descending
// priority, so the first member to claim a name is the one that keeps it.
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
	query := `SELECT ` + memberColumns + ` FROM cluster_member WHERE id = ?`

	return scanMember(s.db.QueryRowContext(ctx, query, id))
}

func (s *Store) CreateClusterMember(ctx context.Context, input MemberInput) (*Member, error) {
	if err := validateMemberName(input.Name); err != nil {
		return nil, err
	}

	token := ""

	if input.Token != nil && *input.Token != "" {
		sealed, err := s.cipher.seal(*input.Token)
		if err != nil {
			return nil, err
		}

		token = sealed
	}

	now := formatTime(nowUTC())
	query := `INSERT INTO cluster_member (name, url, token_enc, is_self, enabled, priority, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`

	id, err := insertID(ctx, s.db, query, input.Name, input.URL, token,
		input.IsSelf, input.Enabled, input.Priority, now, now)
	if err != nil {
		return nil, memberWriteError(err, input.IsSelf)
	}

	return s.ClusterMember(ctx, id)
}

func (s *Store) DeleteClusterMember(ctx context.Context, id int64) error {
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

// ClusterRecords is what this member owns and publishes for one kind. It is
// deliberately not read back from a Pi-hole: after a merge the Pi-hole holds
// every other member's records too, and a member that re-derived its own set
// from there would republish its peers' records as its own.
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

// AddClusterRecord stores a record this member owns. A value Pi-hole would not
// read as a record is refused here rather than silently skipped at merge time.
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

	if _, err := s.db.ExecContext(ctx, query, string(kind), value, true, now, now); err != nil {
		if isUniqueViolation(err) {
			return nil
		}

		return fmt.Errorf("add cluster record: %w", err)
	}

	return nil
}

func (s *Store) DeleteClusterRecord(ctx context.Context, kind cluster.Kind, value string) error {
	if !kind.Valid() {
		return ErrInvalidKind
	}

	query := `DELETE FROM cluster_record WHERE kind = ? AND value = ?`
	if _, err := s.db.ExecContext(ctx, query, string(kind), value); err != nil {
		return fmt.Errorf("delete cluster record: %w", err)
	}

	return nil
}

// ClusterContributions returns what every enabled member last published for a
// kind, in descending priority so Merge resolves a contested name the same way
// on every run.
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

// SaveClusterContribution replaces a member's slice whole. A member publishes
// its complete owned set every generation, so there is nothing to merge into
// what was stored before.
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

// ClusterFootprint is what this instance last wrote to its own primary for a
// kind. Ownership cannot be recorded in the Pi-hole - a record array is bare
// strings with no room for a marker - so it is remembered here instead.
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

// marshalValues keeps an empty footprint as [] rather than null, so a reader
// never has to tell the two apart.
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

func validateMemberName(name string) error {
	if name == "" || len(name) > maxMemberNameLength {
		return ErrMemberName
	}

	return nil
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
		lastSeenAt       sql.NullString
		created, updated string
	)

	err := row.Scan(&member.ID, &member.Name, &member.URL, &member.HasToken, &member.IsSelf,
		&member.Enabled, &member.Priority, &member.Generation, &lastSeenAt,
		&created, &updated)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrMemberNotFound
	case err != nil:
		return nil, fmt.Errorf("read cluster member: %w", err)
	}

	if member.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}

	if member.UpdatedAt, err = parseTime(updated); err != nil {
		return nil, err
	}

	if lastSeenAt.Valid {
		parsed, err := parseTime(lastSeenAt.String)
		if err != nil {
			return nil, err
		}

		member.LastSeenAt = &parsed
	}

	return &member, nil
}
