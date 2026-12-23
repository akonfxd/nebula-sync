package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

// ClusterMergeInput is everything Merge should see for one kind, in descending member priority.
// A member this instance does not accept the kind from is left out of it.
func (s *Store) ClusterMergeInput(ctx context.Context, kind cluster.Kind) ([]cluster.Contribution, error) {
	if !kind.Valid() {
		return nil, ErrInvalidKind
	}

	members, err := s.ClusterMembers(ctx)
	if err != nil {
		return nil, err
	}

	stored, err := s.contributionsByMember(ctx, kind)
	if err != nil {
		return nil, err
	}

	own, err := s.ClusterRecords(ctx, kind)
	if err != nil {
		return nil, err
	}

	contributions := []cluster.Contribution{}

	for _, member := range members {
		if !member.Enabled {
			continue
		}

		if member.IsSelf {
			contributions = append(contributions, cluster.Contribution{
				Member:     member.Name,
				Generation: member.Generation,
				Priority:   member.Priority,
				Values:     own,
			})

			continue
		}

		if !member.Accept.Allows(kind) {
			continue
		}

		contribution, answered := stored[member.ID]
		if !answered {
			continue
		}

		contribution.Member = member.Name
		contribution.Priority = member.Priority
		contributions = append(contributions, contribution)
	}

	return contributions, nil
}

// contributionsByMember reads what each peer last published, keyed by member.
func (s *Store) contributionsByMember(
	ctx context.Context,
	kind cluster.Kind,
) (map[int64]cluster.Contribution, error) {
	query := `SELECT member_id, generation, payload FROM cluster_contribution WHERE kind = ?`

	rows, err := s.db.QueryContext(ctx, query, string(kind))
	if err != nil {
		return nil, fmt.Errorf("read cluster contributions: %w", err)
	}

	defer rows.Close()

	contributions := map[int64]cluster.Contribution{}

	for rows.Next() {
		var (
			memberID     int64
			contribution cluster.Contribution
			payload      string
		)

		if err := rows.Scan(&memberID, &contribution.Generation, &payload); err != nil {
			return nil, fmt.Errorf("read cluster contributions: %w", err)
		}

		if err := json.Unmarshal([]byte(payload), &contribution.Values); err != nil {
			return nil, fmt.Errorf("read cluster contribution %d: %w", memberID, err)
		}

		contributions[memberID] = contribution
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read cluster contributions: %w", err)
	}

	return contributions, nil
}

// MarkClusterMemberSeen records that a peer answered, and with which generation.
func (s *Store) MarkClusterMemberSeen(ctx context.Context, id, generation int64) error {
	query := `UPDATE cluster_member SET generation = ?, last_seen_at = ?, poll_error = '', poll_failed_at = NULL WHERE id = ?`

	result, err := s.db.ExecContext(ctx, query, generation, formatTime(nowUTC()), id)
	if err != nil {
		return fmt.Errorf("mark cluster member seen: %w", err)
	}

	return expectOneRow(result, ErrMemberNotFound)
}

// MarkClusterMemberUnreachable records a failed poll, keeping last_seen_at and every stored contribution.
func (s *Store) MarkClusterMemberUnreachable(ctx context.Context, id int64, reason string) error {
	query := `UPDATE cluster_member SET poll_error = ?, poll_failed_at = ? WHERE id = ?`

	result, err := s.db.ExecContext(ctx, query, reason, formatTime(nowUTC()), id)
	if err != nil {
		return fmt.Errorf("mark cluster member unreachable: %w", err)
	}

	return expectOneRow(result, ErrMemberNotFound)
}

// ClusterPeerCount counts the peers a pull would call: enabled, not self, holding a credential.
func (s *Store) ClusterPeerCount(ctx context.Context) (int, error) {
	query := `SELECT count(*) FROM cluster_member
		WHERE is_self = ? AND enabled = ? AND length(token_enc) > 0`

	var count int
	if err := s.db.QueryRowContext(ctx, query, false, true).Scan(&count); err != nil {
		return 0, fmt.Errorf("count cluster peers: %w", err)
	}

	return count, nil
}

// DefaultStaleAfter is how long a member may go unanswered before it is stale.
const DefaultStaleAfter = 6 * time.Hour

// ClusterStaleAfter reads the threshold a member is called stale past.
func (s *Store) ClusterStaleAfter(ctx context.Context) (time.Duration, error) {
	var minutes int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT stale_after_minutes FROM cluster_setting WHERE id = 1`).Scan(&minutes); err != nil {
		return 0, fmt.Errorf("read cluster settings: %w", err)
	}

	return time.Duration(minutes) * time.Minute, nil
}

// SetClusterStaleAfter replaces the threshold. It is a label, not a timer:
// shortening it has to take effect at once rather than at the next poll, which
// is why nothing is recomputed or stored against the members here.
func (s *Store) SetClusterStaleAfter(ctx context.Context, after time.Duration) error {
	minutes := int64(after / time.Minute)
	if minutes < 1 {
		return ErrStaleAfter
	}

	query := `INSERT INTO cluster_setting (id, stale_after_minutes) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET stale_after_minutes = excluded.stale_after_minutes`

	if _, err := s.db.ExecContext(ctx, query, minutes); err != nil {
		return fmt.Errorf("write cluster settings: %w", err)
	}

	return nil
}
