package api

import (
	"context"
	"net/http"
	"strconv"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/version"
)

// peerStatusHandler is how a site answers "how are you". It carries counts and
// one run, never the records: a peer that wants those asks for those.
func (s *Server) peerStatusHandler(w http.ResponseWriter, r *http.Request) {
	member, ok := memberFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "peer authentication required")

		return
	}

	self, err := s.store.ClusterSelf(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	status, err := s.localStatus(r.Context(), *self, member.Scope)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, status)
}

// clusterStatusHandler is the dashboard: this site read now, every other as it
// last reported itself. A peer's row survives the peer going quiet, which is
// the whole point of storing it.
func (s *Server) clusterStatusHandler(w http.ResponseWriter, r *http.Request) {
	members, err := s.store.ClusterMembers(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	statuses, err := s.store.ClusterMemberStatuses(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	staleAfter := s.staleAfter(r)
	response := fleetResponse{Sites: []fleetSiteResponse{}}

	for _, member := range members {
		if !member.IsSelf {
			status, reported := statuses[member.ID]
			response.Sites = append(response.Sites, newPeerSite(member, status, reported, staleAfter))

			continue
		}

		status, err := s.localStatus(r.Context(), member, cluster.FullScope())
		if err != nil {
			writeStoreError(w, err)

			return
		}

		response.Configured = true
		response.Sites = append(response.Sites, newSelfSite(member, status))
	}

	writeJSON(w, http.StatusOK, response)
}

// localStatus is how this site is doing, built once for both the peer route
// and the dashboard, so neither can report something the other does not.
func (s *Server) localStatus(
	ctx context.Context,
	self store.Member,
	scope cluster.Scope,
) (peer.Status, error) {
	status := peer.Status{
		Name:       self.Name,
		Version:    version.Version,
		Generation: self.Generation,
		Published:  map[cluster.Kind]int{},
	}

	peers, err := s.store.ClusterPeerCount(ctx)
	if err != nil {
		return status, err
	}

	status.Peers = peers

	for _, kind := range cluster.Kinds() {
		if !scope.Allows(kind) {
			continue
		}

		values, err := s.store.ClusterRecords(ctx, kind)
		if err != nil {
			return status, err
		}

		status.Published[kind] = len(values)
	}

	run, ran, err := s.lastRun(ctx)
	if err != nil {
		return status, err
	}

	if ran {
		status.Run = &run
	}

	return status, nil
}

// lastRun is the most recent recorded sync. The second return says whether
// there was one at all: a cluster member with no primary of its own never
// finishes a run, and that is not the same as a run that failed.
func (s *Server) lastRun(ctx context.Context) (peer.StatusRun, bool, error) {
	runs, err := s.store.Runs(ctx, 1)
	if err != nil {
		return peer.StatusRun{}, false, err
	}

	if len(runs) == 0 {
		return peer.StatusRun{}, false, nil
	}

	run := runs[0]
	failed := 0

	for _, replica := range run.Replicas {
		if replica.Error != "" {
			failed++
		}
	}

	return peer.StatusRun{
		At:         run.FinishedAt,
		DurationMs: run.Duration.Milliseconds(),
		Source:     run.Source,
		Success:    run.Success,
		Error:      peer.TruncateError(run.Error),
		Replicas:   len(run.Replicas),
		Failed:     failed,
	}, true, nil
}

// clusterEventsHandler is what the applies have been seeing, each conflict or
// drift counted rather than repeated.
func (s *Server) clusterEventsHandler(w http.ResponseWriter, r *http.Request) {
	limit := store.DefaultEventLimit

	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid limit")

			return
		}

		limit = parsed
	}

	events, err := s.store.ClusterEvents(r.Context(), limit)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	responses := make([]eventResponse, 0, len(events))
	for _, event := range events {
		responses = append(responses, newEventResponse(event))
	}

	writeJSON(w, http.StatusOK, responses)
}

// clearClusterEventsHandler empties the history, because a conflict somebody
// has since decided otherwise sits in it forever.
func (s *Server) clearClusterEventsHandler(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ClearClusterEvents(r.Context()); err != nil {
		writeStoreError(w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}
