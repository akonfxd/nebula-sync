package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

var (
	// ErrDecisionName is a decision that names no record or no member.
	ErrDecisionName = errors.New("a decision needs the contested name and the member to keep")
	// ErrDecisionNotFound is undoing a decision nobody made.
	ErrDecisionNotFound = errors.New("no decision for that name")
	// ErrLocalRecordNotFound is dismissing a record the primary is not waiting on.
	ErrLocalRecordNotFound = errors.New("no record waiting for that value")
)

// LocalRecord is a record on the primary that no cluster member put there.
type LocalRecord struct {
	Kind        cluster.Kind
	Value       string
	FirstSeenAt time.Time
	Dismissed   bool
}

// ClusterDecisions are the tie answers for one kind, name to the member kept.
func (s *Store) ClusterDecisions(ctx context.Context, kind cluster.Kind) (cluster.Decisions, error) {
	if !kind.Valid() {
		return nil, ErrInvalidKind
	}

	rows, err := s.db.QueryContext(ctx, `SELECT name, member FROM cluster_decision WHERE kind = ?`, string(kind))
	if err != nil {
		return nil, fmt.Errorf("read cluster decisions: %w", err)
	}

	defer rows.Close()

	decisions := cluster.Decisions{}

	for rows.Next() {
		var name, member string
		if err := rows.Scan(&name, &member); err != nil {
			return nil, fmt.Errorf("read cluster decisions: %w", err)
		}

		decisions[name] = member
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cluster decisions: %w", err)
	}

	return decisions, nil
}

// SetClusterDecision records which member keeps a tied name, replacing any earlier answer.
func (s *Store) SetClusterDecision(ctx context.Context, kind cluster.Kind, name, member string) error {
	if !kind.Valid() {
		return ErrInvalidKind
	}

	// Lowered like Kind.Names, or a decision typed in another case would never match a claim.
	name = strings.ToLower(strings.TrimSpace(name))
	member = strings.TrimSpace(member)

	if name == "" || member == "" {
		return ErrDecisionName
	}

	query := `INSERT INTO cluster_decision (kind, name, member, decided_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (kind, name) DO UPDATE SET member = excluded.member, decided_at = excluded.decided_at`

	if _, err := s.db.ExecContext(ctx, query, string(kind), name, member, formatTime(nowUTC())); err != nil {
		return fmt.Errorf("save cluster decision: %w", err)
	}

	return nil
}

// DeleteClusterDecision takes an answer back, so the tie asks again.
func (s *Store) DeleteClusterDecision(ctx context.Context, kind cluster.Kind, name string) error {
	if !kind.Valid() {
		return ErrInvalidKind
	}

	result, err := s.db.ExecContext(ctx, `DELETE FROM cluster_decision WHERE kind = ? AND name = ?`,
		string(kind), strings.ToLower(strings.TrimSpace(name)))
	if err != nil {
		return fmt.Errorf("delete cluster decision: %w", err)
	}

	return expectOneRow(result, ErrDecisionNotFound)
}

// SaveClusterLocalRecords replaces what is waiting for one kind with what the primary holds now,
// keeping when each was first seen and whether it was dismissed.
func (s *Store) SaveClusterLocalRecords(ctx context.Context, kind cluster.Kind, values []string) error {
	if !kind.Valid() {
		return ErrInvalidKind
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save local records: %w", err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	current := make(map[string]bool, len(values))
	now := formatTime(nowUTC())

	for _, value := range values {
		current[value] = true

		query := `INSERT INTO cluster_local_record (kind, value, first_seen_at, dismissed) VALUES (?, ?, ?, ?)
			ON CONFLICT (kind, value) DO NOTHING`
		if _, err := tx.ExecContext(ctx, query, string(kind), value, now, false); err != nil {
			return fmt.Errorf("save local records: %w", err)
		}
	}

	stored, err := localValues(ctx, tx, kind)
	if err != nil {
		return err
	}

	for _, value := range stored {
		if current[value] {
			continue
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM cluster_local_record WHERE kind = ? AND value = ?`,
			string(kind), value); err != nil {
			return fmt.Errorf("save local records: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("save local records: %w", err)
	}

	return nil
}

func localValues(ctx context.Context, q querier, kind cluster.Kind) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT value FROM cluster_local_record WHERE kind = ?`, string(kind))
	if err != nil {
		return nil, fmt.Errorf("read local records: %w", err)
	}

	defer rows.Close()

	values := []string{}

	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, fmt.Errorf("read local records: %w", err)
		}

		values = append(values, value)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read local records: %w", err)
	}

	return values, nil
}

// ClusterLocalRecords lists every waiting record, dismissed ones included, oldest first.
func (s *Store) ClusterLocalRecords(ctx context.Context) ([]LocalRecord, error) {
	query := `SELECT kind, value, first_seen_at, dismissed FROM cluster_local_record ORDER BY first_seen_at, kind, value`

	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read local records: %w", err)
	}

	defer rows.Close()

	records := []LocalRecord{}

	for rows.Next() {
		var (
			record    LocalRecord
			kind      string
			firstSeen string
		)

		if err := rows.Scan(&kind, &record.Value, &firstSeen, &record.Dismissed); err != nil {
			return nil, fmt.Errorf("read local records: %w", err)
		}

		record.Kind = cluster.Kind(kind)
		if record.FirstSeenAt, err = parseTime(firstSeen); err != nil {
			return nil, err
		}

		records = append(records, record)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read local records: %w", err)
	}

	return records, nil
}

// DismissClusterLocalRecord stops a record asking, for as long as it stays on the primary.
func (s *Store) DismissClusterLocalRecord(ctx context.Context, kind cluster.Kind, value string) error {
	if !kind.Valid() {
		return ErrInvalidKind
	}

	result, err := s.db.ExecContext(ctx,
		`UPDATE cluster_local_record SET dismissed = ? WHERE kind = ? AND value = ?`, true, string(kind), value)
	if err != nil {
		return fmt.Errorf("dismiss local record: %w", err)
	}

	return expectOneRow(result, ErrLocalRecordNotFound)
}
