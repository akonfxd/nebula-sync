package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

// ClusterMergeInput is everything Merge should see for one kind, in descending member priority.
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
				Values:     own,
			})

			continue
		}

		contribution, answered := stored[member.ID]
		if !answered {
			continue
		}

		contribution.Member = member.Name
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
	query := `UPDATE cluster_member SET generation = ?, last_seen_at = ? WHERE id = ?`

	result, err := s.db.ExecContext(ctx, query, generation, formatTime(nowUTC()), id)
	if err != nil {
		return fmt.Errorf("mark cluster member seen: %w", err)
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
