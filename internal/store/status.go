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

const (
	// maxStoredEvents bounds the history, the same way maxStoredRuns does.
	maxStoredEvents = 200
	// DefaultEventLimit is what a console asks for when it asks for nothing.
	DefaultEventLimit = 50
	// MaxEventLimit is as far back as the history goes.
	MaxEventLimit = 200

	// EventConflict is two members claiming one name, decided by priority.
	EventConflict = "conflict"
	// EventDrift is a cluster record changed on the Pi-hole and reverted.
	EventDrift = "drift"
)

// ErrInvalidEventType is a type the event table has no check constraint for.
var ErrInvalidEventType = errors.New("event type must be conflict or drift")

// MemberStatus is what a peer last said about itself, exactly as it said it.
type MemberStatus struct {
	MemberID   int64
	Version    string
	Generation int64
	Peers      int
	Published  map[cluster.Kind]int
	Run        *MemberRun
	ReceivedAt time.Time
}

// MemberRun is a peer's last sync as it reported it; nil on a site that has never finished one.
type MemberRun struct {
	At       time.Time
	Duration time.Duration
	Source   string
	Success  bool
	Error    string
	Replicas int
	Failed   int
}

// Event is a conflict or a drift an apply saw, with how often the same one came back.
type Event struct {
	ID          int64
	Type        string
	Kind        cluster.Kind
	Name        string
	Winner      string
	Loser       string
	Kept        string
	Dropped     string
	Occurrences int64
	FirstAt     time.Time
	LastAt      time.Time
}

// SaveClusterMemberStatus replaces a member's status whole, the way a contribution is replaced.
func (s *Store) SaveClusterMemberStatus(ctx context.Context, status MemberStatus) error {
	published, err := marshalCounts(status.Published)
	if err != nil {
		return err
	}

	run := status.Run
	if run == nil {
		run = &MemberRun{}
	}

	query := `INSERT INTO cluster_member_status (member_id, version, generation, peers, published,
			has_run, run_at, run_ms, run_source, run_success, run_error, replicas, replicas_bad, received_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (member_id) DO UPDATE SET
			version = excluded.version,
			generation = excluded.generation,
			peers = excluded.peers,
			published = excluded.published,
			has_run = excluded.has_run,
			run_at = excluded.run_at,
			run_ms = excluded.run_ms,
			run_source = excluded.run_source,
			run_success = excluded.run_success,
			run_error = excluded.run_error,
			replicas = excluded.replicas,
			replicas_bad = excluded.replicas_bad,
			received_at = excluded.received_at`

	_, err = s.db.ExecContext(ctx, query, status.MemberID, status.Version, status.Generation,
		status.Peers, published, status.Run != nil, nullableTime(run.At), run.Duration.Milliseconds(),
		run.Source, run.Success, run.Error, run.Replicas, run.Failed, formatTime(nowUTC()))
	if err != nil {
		if isForeignKeyViolation(err) {
			return ErrMemberNotFound
		}

		return fmt.Errorf("save cluster member status: %w", err)
	}

	return nil
}

// ClusterMemberStatuses reads the last status of every member that has answered, keyed by member.
func (s *Store) ClusterMemberStatuses(ctx context.Context) (map[int64]MemberStatus, error) {
	query := `SELECT member_id, version, generation, peers, published, has_run, run_at, run_ms,
			run_source, run_success, run_error, replicas, replicas_bad, received_at
		FROM cluster_member_status`

	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read cluster member statuses: %w", err)
	}

	defer rows.Close()

	statuses := map[int64]MemberStatus{}

	for rows.Next() {
		status, err := scanMemberStatus(rows)
		if err != nil {
			return nil, err
		}

		statuses[status.MemberID] = *status
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cluster member statuses: %w", err)
	}

	return statuses, nil
}

func scanMemberStatus(row interface{ Scan(...any) error }) (*MemberStatus, error) {
	var (
		status     MemberStatus
		run        MemberRun
		hasRun     bool
		published  string
		runAt      sql.NullString
		runMillis  int64
		receivedAt string
	)

	if err := row.Scan(&status.MemberID, &status.Version, &status.Generation, &status.Peers,
		&published, &hasRun, &runAt, &runMillis, &run.Source, &run.Success, &run.Error,
		&run.Replicas, &run.Failed, &receivedAt); err != nil {
		return nil, fmt.Errorf("read cluster member status: %w", err)
	}

	if err := json.Unmarshal([]byte(published), &status.Published); err != nil {
		return nil, fmt.Errorf("read cluster member status counts: %w", err)
	}

	var err error
	if status.ReceivedAt, err = parseTime(receivedAt); err != nil {
		return nil, err
	}

	if !hasRun {
		return &status, nil
	}

	if runAt.Valid {
		if run.At, err = parseTime(runAt.String); err != nil {
			return nil, err
		}
	}

	run.Duration = time.Duration(runMillis) * time.Millisecond
	status.Run = &run

	return &status, nil
}

// RecordClusterEvents collapses each event onto the row for the same thing, counting it up.
func (s *Store) RecordClusterEvents(ctx context.Context, events []Event) error {
	if len(events) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin cluster event write: %w", err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	for _, event := range events {
		if err := recordEvent(ctx, tx, event); err != nil {
			return err
		}
	}

	prune := `DELETE FROM cluster_event WHERE id NOT IN
		(SELECT id FROM cluster_event ORDER BY last_at DESC, id DESC LIMIT ?)`
	if _, err := tx.ExecContext(ctx, prune, maxStoredEvents); err != nil {
		return fmt.Errorf("prune cluster events: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit cluster event write: %w", err)
	}

	return nil
}

func recordEvent(ctx context.Context, q querier, event Event) error {
	if event.Type != EventConflict && event.Type != EventDrift {
		return ErrInvalidEventType
	}

	if !event.Kind.Valid() {
		return ErrInvalidKind
	}

	now := formatTime(nowUTC())
	query := `INSERT INTO cluster_event (type, kind, name, winner, loser, kept, dropped,
			occurrences, first_at, last_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT (type, kind, name, winner, loser, kept, dropped) DO UPDATE SET
			occurrences = cluster_event.occurrences + 1,
			last_at = excluded.last_at`

	if _, err := q.ExecContext(ctx, query, event.Type, string(event.Kind), event.Name,
		event.Winner, event.Loser, event.Kept, event.Dropped, now, now); err != nil {
		return fmt.Errorf("record cluster event: %w", err)
	}

	return nil
}

// ClusterEvents reads the history, most recently seen first.
func (s *Store) ClusterEvents(ctx context.Context, limit int) ([]Event, error) {
	switch {
	case limit <= 0:
		limit = DefaultEventLimit
	case limit > MaxEventLimit:
		limit = MaxEventLimit
	}

	query := `SELECT id, type, kind, name, winner, loser, kept, dropped, occurrences, first_at, last_at
		FROM cluster_event ORDER BY last_at DESC, id DESC LIMIT ?`

	rows, err := s.db.QueryContext(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("read cluster events: %w", err)
	}

	defer rows.Close()

	events := []Event{}

	for rows.Next() {
		var (
			event           Event
			kind            string
			firstAt, lastAt string
		)

		if err := rows.Scan(&event.ID, &event.Type, &kind, &event.Name, &event.Winner,
			&event.Loser, &event.Kept, &event.Dropped, &event.Occurrences,
			&firstAt, &lastAt); err != nil {
			return nil, fmt.Errorf("read cluster event: %w", err)
		}

		event.Kind = cluster.Kind(kind)

		if event.FirstAt, err = parseTime(firstAt); err != nil {
			return nil, err
		}

		if event.LastAt, err = parseTime(lastAt); err != nil {
			return nil, err
		}

		events = append(events, event)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cluster events: %w", err)
	}

	return events, nil
}

// ClearClusterEvents empties the history, which a resolved conflict otherwise sits in forever.
func (s *Store) ClearClusterEvents(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM cluster_event`); err != nil {
		return fmt.Errorf("clear cluster events: %w", err)
	}

	return nil
}

// marshalCounts keeps an empty published map as {} rather than null.
func marshalCounts(counts map[cluster.Kind]int) (string, error) {
	if counts == nil {
		counts = map[cluster.Kind]int{}
	}

	payload, err := json.Marshal(counts)
	if err != nil {
		return "", fmt.Errorf("encode cluster status counts: %w", err)
	}

	return string(payload), nil
}

// nullableTime writes a zero time as NULL, so "never ran" is not the epoch.
func nullableTime(at time.Time) any {
	if at.IsZero() {
		return nil
	}

	return formatTime(at)
}
