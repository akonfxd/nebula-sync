package api

import (
	"net/http"
	"slices"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/store"
)

// clusterPendingHandler is the queue of what wants deciding, worked out on read like the conflicts:
// an undecided tie, and a record on the primary that no member put there and nobody dismissed.
func (s *Server) clusterPendingHandler(w http.ResponseWriter, r *http.Request) {
	ties, err := s.undecidedTies(r)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	local, err := s.waitingLocalRecords(r)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, pendingResponse{Ties: ties, Local: local})
}

func (s *Server) undecidedTies(r *http.Request) ([]conflictResponse, error) {
	ties := []conflictResponse{}

	for _, kind := range cluster.Kinds() {
		contributions, err := s.store.ClusterMergeInput(r.Context(), kind)
		if err != nil {
			return nil, err
		}

		decisions, err := s.store.ClusterDecisions(r.Context(), kind)
		if err != nil {
			return nil, err
		}

		_, conflicts := cluster.Resolve(kind, contributions, decisions)
		for _, conflict := range conflicts {
			if conflict.Tie && !conflict.Decided {
				ties = append(ties, newConflictResponse(conflict))
			}
		}
	}

	return ties, nil
}

func (s *Server) waitingLocalRecords(r *http.Request) ([]localRecordResponse, error) {
	owned, err := s.ownedRecords(r)
	if err != nil {
		return nil, err
	}

	stored, err := s.store.ClusterLocalRecords(r.Context())
	if err != nil {
		return nil, err
	}

	waiting := []localRecordResponse{}

	// Adopted since the last apply: owned now, so it no longer asks, before the next run catches up.
	for _, record := range stored {
		if record.Dismissed || slices.Contains(owned[record.Kind], record.Value) {
			continue
		}

		waiting = append(waiting, localRecordResponse{
			Kind: record.Kind, Value: record.Value, FirstSeenAt: record.FirstSeenAt,
		})
	}

	return waiting, nil
}

// decideClusterTieHandler records which member keeps a tied name; it applies on the next run.
func (s *Server) decideClusterTieHandler(w http.ResponseWriter, r *http.Request) {
	var body decisionRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	members, err := s.store.ClusterMembers(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	if !slices.ContainsFunc(members, func(member store.Member) bool { return member.Name == body.Member }) {
		writeError(w, http.StatusBadRequest, "no cluster member by that name")

		return
	}

	if err := s.store.SetClusterDecision(r.Context(), body.Kind, body.Name, body.Member); err != nil {
		writeStoreError(w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// undoClusterDecisionHandler takes an answer back, so the tie asks again.
func (s *Server) undoClusterDecisionHandler(w http.ResponseWriter, r *http.Request) {
	kind := cluster.Kind(r.URL.Query().Get("kind"))

	if err := s.store.DeleteClusterDecision(r.Context(), kind, r.URL.Query().Get("name")); err != nil {
		writeStoreError(w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// dismissLocalRecordHandler stops a local record asking, without touching the Pi-hole.
func (s *Server) dismissLocalRecordHandler(w http.ResponseWriter, r *http.Request) {
	var body recordRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	if err := s.store.DismissClusterLocalRecord(r.Context(), body.Kind, body.Value); err != nil {
		writeStoreError(w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}
