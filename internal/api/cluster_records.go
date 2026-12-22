package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/internal/sync"
)

// staleAfter reads the threshold, falling back to the default rather than
// failing a response over a label.
func (s *Server) staleAfter(r *http.Request) time.Duration {
	after, err := s.store.ClusterStaleAfter(r.Context())
	if err != nil {
		return store.DefaultStaleAfter
	}

	return after
}

func (s *Server) clusterSettingsHandler(w http.ResponseWriter, r *http.Request) {
	after, err := s.store.ClusterStaleAfter(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, clusterSettingsResponse{StaleAfterMinutes: int(after / time.Minute)})
}

func (s *Server) updateClusterSettingsHandler(w http.ResponseWriter, r *http.Request) {
	var body clusterSettingsRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	if body.StaleAfterMinutes == nil {
		writeError(w, http.StatusBadRequest, store.ErrStaleAfter.Error())

		return
	}

	after := time.Duration(*body.StaleAfterMinutes) * time.Minute
	if err := s.store.SetClusterStaleAfter(r.Context(), after); err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, clusterSettingsResponse{StaleAfterMinutes: *body.StaleAfterMinutes})
}

// clusterRecordsHandler is what this instance publishes to the cluster, which
// is a table of its own and never what is on the Pi-hole.
func (s *Server) clusterRecordsHandler(w http.ResponseWriter, r *http.Request) {
	records, err := s.ownedRecords(r)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, clusterRecordsResponse{Records: records})
}

func (s *Server) createClusterRecordHandler(w http.ResponseWriter, r *http.Request) {
	var body recordRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	if err := s.store.AddClusterRecord(r.Context(), body.Kind, body.Value); err != nil {
		writeStoreError(w, err)

		return
	}

	records, err := s.ownedRecords(r)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusCreated, clusterRecordsResponse{Records: records})
}

// deleteClusterRecordHandler takes the record in the query rather than the
// path: a host record carries spaces and a cname record carries commas, and
// neither survives a path segment worth reading in a log.
func (s *Server) deleteClusterRecordHandler(w http.ResponseWriter, r *http.Request) {
	kind := cluster.Kind(r.URL.Query().Get("kind"))

	value := r.URL.Query().Get("value")
	if value == "" {
		writeError(w, http.StatusBadRequest, store.ErrUnreadableValue.Error())

		return
	}

	if err := s.store.DeleteClusterRecord(r.Context(), kind, value); err != nil {
		writeStoreError(w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// clusterPrimaryRecordsHandler is the reconcile view: what is on the primary
// now, each record saying whether the cluster already publishes it. It is the
// only cluster route that opens a Pi-hole session, so it is asked for by a
// screen rather than by a poll.
func (s *Server) clusterPrimaryRecordsHandler(w http.ResponseWriter, r *http.Request) {
	onPrimary, err := s.controller.PrimaryRecords(r.Context())
	if err != nil {
		writePrimaryError(w, err)

		return
	}

	owned, err := s.ownedRecords(r)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	records := make(map[cluster.Kind][]primaryRecord, len(cluster.Kinds()))

	for _, kind := range cluster.Kinds() {
		published := toSet(owned[kind])
		listed := make([]primaryRecord, 0, len(onPrimary[kind]))

		for _, value := range onPrimary[kind] {
			listed = append(listed, primaryRecord{Value: value, Owned: published[value]})
		}

		records[kind] = listed
	}

	writeJSON(w, http.StatusOK, primaryRecordsResponse{Records: records})
}

// importClusterRecordsHandler adopts every record on the primary the cluster
// does not already publish. It is how a site joins with the records it already
// had, and it is deliberately a button rather than a step of a sync: adopting
// a record means publishing it to every other site, which is not a decision to
// make on somebody's behalf.
func (s *Server) importClusterRecordsHandler(w http.ResponseWriter, r *http.Request) {
	onPrimary, err := s.controller.PrimaryRecords(r.Context())
	if err != nil {
		writePrimaryError(w, err)

		return
	}

	owned, err := s.ownedRecords(r)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	report := importedRecordsResponse{}

	for _, kind := range cluster.Kinds() {
		published := toSet(owned[kind])

		for _, value := range onPrimary[kind] {
			if published[value] {
				report.Skipped++

				continue
			}

			if err := s.store.AddClusterRecord(r.Context(), kind, value); err != nil {
				// A value Pi-hole holds that this program cannot parse is
				// skipped rather than failing the import: the operator asked to
				// adopt what is there, not to be told the whole thing is off.
				if errors.Is(err, store.ErrUnreadableValue) {
					report.Skipped++

					continue
				}

				writeStoreError(w, err)

				return
			}

			report.Imported++
		}
	}

	writeJSON(w, http.StatusOK, report)
}

// clusterConflictsHandler recomputes the merge and reports what lost. Nothing
// is stored: Merge is a pure function of the contributions, so recomputing is
// both cheaper than a table and incapable of disagreeing with the next apply.
func (s *Server) clusterConflictsHandler(w http.ResponseWriter, r *http.Request) {
	conflicts := []conflictResponse{}

	for _, kind := range cluster.Kinds() {
		contributions, err := s.store.ClusterMergeInput(r.Context(), kind)
		if err != nil {
			writeStoreError(w, err)

			return
		}

		_, found := cluster.Merge(kind, contributions)
		for _, conflict := range found {
			conflicts = append(conflicts, conflictResponse{
				Kind:    conflict.Kind,
				Name:    conflict.Name,
				Winner:  conflict.Winner,
				Loser:   conflict.Loser,
				Kept:    conflict.Kept,
				Dropped: conflict.Dropped,
			})
		}
	}

	writeJSON(w, http.StatusOK, conflicts)
}

func (s *Server) ownedRecords(r *http.Request) (map[cluster.Kind][]string, error) {
	records := make(map[cluster.Kind][]string, len(cluster.Kinds()))

	for _, kind := range cluster.Kinds() {
		values, err := s.store.ClusterRecords(r.Context(), kind)
		if err != nil {
			return nil, err
		}

		records[kind] = values
	}

	return records, nil
}

// writePrimaryError keeps "there is no primary" apart from "the primary would
// not answer". The first is an ordinary state for a cluster member and the
// console shows it as one.
func writePrimaryError(w http.ResponseWriter, err error) {
	if errors.Is(err, sync.ErrNoPrimary) {
		writeError(w, http.StatusConflict, err.Error())

		return
	}

	writeError(w, http.StatusBadGateway, err.Error())
}

func toSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}

	return set
}
