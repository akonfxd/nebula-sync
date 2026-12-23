package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/version"
)

// siteNamed finds one site on the dashboard, which is keyed by name because
// that is what an operator reads it by.
func siteNamed(t *testing.T, response fleetResponse, name string) fleetSiteResponse {
	t.Helper()

	for _, site := range response.Sites {
		if site.Name == name {
			return site
		}
	}

	t.Fatalf("no site named %q on the dashboard", name)

	return fleetSiteResponse{}
}

// kindCount and counts build a published map by assignment. A kind a peer was
// not granted is absent from one of these, and in a map literal that is
// indistinguishable from a forgotten key - to a reader and to the linter alike.
type kindCount struct {
	kind  cluster.Kind
	count int
}

func holding(kind cluster.Kind, count int) kindCount {
	return kindCount{kind: kind, count: count}
}

func counts(held ...kindCount) map[cluster.Kind]int {
	published := map[cluster.Kind]int{}
	for _, one := range held {
		published[one.kind] = one.count
	}

	return published
}

// peerMember reads the member row a pairing created, for the tests that have to
// write a status against its id.
func peerMember(t *testing.T, api *testAPI, name string) store.Member { //nolint:unparam // names the member meant
	t.Helper()

	members, err := api.store.ClusterMembers(t.Context())
	require.NoError(t, err)

	for _, member := range members {
		if member.Name == name {
			return member
		}
	}

	t.Fatalf("no cluster member named %q", name)

	return store.Member{}
}

func recordRun(t *testing.T, api *testAPI, success bool, replicaErr string) {
	t.Helper()

	_, err := api.store.RecordRun(t.Context(), store.Run{
		StartedAt:  time.Now().UTC().Add(-time.Second),
		FinishedAt: time.Now().UTC(),
		Duration:   time.Second,
		Source:     store.SourceSchedule,
		Success:    success,
		Replicas: []store.RunReplica{
			{Target: "replica-one"},
			{Target: "replica-two", Error: replicaErr},
		},
	})
	require.NoError(t, err)
}

// A peer learns counts and one run, never the records. Asking what a site holds
// is the records route, under the scope that site was granted.
func TestAPI_aPeerReadsHowThisSiteIsDoing(t *testing.T) {
	api := consoleAPI(t)

	token := api.admitPeer(t, cluster.FullScope())
	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	recordRun(t, api, false, "replica refused the config")

	resp := api.peerDo(t, http.MethodGet, peer.StatusPath, token, nil)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	status := decodeBody[peer.Status](t, resp)
	assert.Equal(t, "hq", status.Name)
	assert.Equal(t, version.Version, status.Version)
	assert.Equal(t, int64(1), status.Generation)
	assert.Equal(t, 1, status.Peers, "the peer counts itself, being the one site hq polls")
	assert.Equal(t, 1, status.Published[cluster.KindHosts])

	require.NotNil(t, status.Run)
	assert.False(t, status.Run.Success)
	assert.Equal(t, store.SourceSchedule, status.Run.Source)
	assert.Equal(t, 2, status.Run.Replicas)
	assert.Equal(t, 1, status.Run.Failed, "one of the two replicas carried an error")

	assert.NotContains(t, resp.Body.String(), "nas.hq.lan",
		"a status carries how many records there are, never which")
}

// The scope is per kind on every route that reports per kind, counts included:
// a count is still a fact about a kind the peer was not granted.
func TestAPI_aNarrowedPeerIsNotToldTheCountOfTheKindItWasRefused(t *testing.T) {
	api := consoleAPI(t)

	token := api.admitPeer(t, cluster.Scope{cluster.KindHosts})
	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, api.store.AddClusterRecord(t.Context(),
		cluster.KindCNAMERecords, "files.hq.lan,nas.hq.lan"))

	status := decodeBody[peer.Status](t,
		api.peerDo(t, http.MethodGet, peer.StatusPath, token, nil))

	assert.Equal(t, 1, status.Published[cluster.KindHosts])

	_, told := status.Published[cluster.KindCNAMERecords]
	assert.False(t, told, "an ungranted kind is absent, not zero")
}

func TestAPI_theStatusRouteNeedsACredential(t *testing.T) {
	api := consoleAPI(t)

	assert.Equal(t, http.StatusUnauthorized,
		api.peerDo(t, http.MethodGet, peer.StatusPath, "", nil).Code)
	assert.Equal(t, http.StatusUnauthorized,
		api.peerDo(t, http.MethodGet, peer.StatusPath, "not-a-token", nil).Code)
}

// The dashboard is this site worked out now and every other as it last
// reported. Both halves come from one builder, so they cannot disagree.
func TestAPI_theDashboardReadsThisSiteNowAndEveryOtherAsItLastReported(t *testing.T) {
	api := consoleAPI(t)

	api.admitPeer(t, cluster.FullScope())
	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	recordRun(t, api, true, "")

	branch := peerMember(t, api, "branch")
	reported := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	require.NoError(t, api.store.SaveClusterMemberStatus(t.Context(), store.MemberStatus{
		MemberID:   branch.ID,
		Version:    "0.12.0",
		Generation: 12,
		Peers:      3,
		Published:  counts(holding(cluster.KindHosts, 6)),
		Run:        &store.MemberRun{At: reported, Duration: 2 * time.Second, Success: true, Replicas: 1},
	}))

	response := decodeBody[fleetResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/status", nil))
	require.True(t, response.Configured)
	require.Len(t, response.Sites, 2)

	self := siteNamed(t, response, "hq")
	assert.True(t, self.IsSelf)
	assert.Equal(t, version.Version, self.Version)
	assert.Equal(t, 1, self.Published[cluster.KindHosts])
	assert.Nil(t, self.ReportedAt, "this site is read now, so nothing reported it")
	require.NotNil(t, self.Run)
	assert.True(t, self.Run.Success)

	peerSite := siteNamed(t, response, "branch")
	assert.False(t, peerSite.IsSelf)
	assert.Equal(t, "0.12.0", peerSite.Version)
	assert.Equal(t, 3, peerSite.Peers)
	assert.Equal(t, 6, peerSite.Published[cluster.KindHosts])
	require.NotNil(t, peerSite.ReportedAt)
	require.NotNil(t, peerSite.Run)
	assert.Equal(t, int64(2000), peerSite.Run.DurationMs)
}

// Pairing a site is not hearing from it. Until the first poll there is nothing
// to show, and showing version "" at the epoch would read as a broken site.
func TestAPI_theDashboardShowsAPairedSiteThatHasNeverAnswered(t *testing.T) {
	api := consoleAPI(t)
	api.admitPeer(t, cluster.FullScope())

	response := decodeBody[fleetResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/status", nil))

	peerSite := siteNamed(t, response, "branch")
	assert.Empty(t, peerSite.Version)
	assert.Nil(t, peerSite.Run)
	assert.Nil(t, peerSite.ReportedAt)
	assert.Equal(t, counts(), peerSite.Published, "an empty map, never null")
	assert.False(t, peerSite.Stale, "it was only just paired")
}

// A failed poll shows on the dashboard and the member list at once, the stale label only much later.
func TestAPI_aSiteWhoseLastPollFailedIsReportedUnreachableBeforeItIsStale(t *testing.T) {
	api := consoleAPI(t)
	api.admitPeer(t, cluster.FullScope())

	branch := peerMember(t, api, "branch")
	require.NoError(t, api.store.MarkClusterMemberSeen(t.Context(), branch.ID, 1))
	require.NoError(t, api.store.MarkClusterMemberUnreachable(t.Context(), branch.ID, "connection refused"))

	response := decodeBody[fleetResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/status", nil))

	peerSite := siteNamed(t, response, "branch")
	assert.True(t, peerSite.Unreachable)
	assert.Equal(t, "connection refused", peerSite.PollError)
	assert.NotNil(t, peerSite.PollFailedAt)
	assert.False(t, peerSite.Stale, "it answered a moment ago")

	assert.False(t, siteNamed(t, response, "hq").Unreachable, "this site is read, not polled")

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	for _, member := range members {
		assert.Equal(t, member.Name == "branch", member.Unreachable, member.Name)
	}
}

// An install that was never named is a single site, and the dashboard says so
// the same way every other cluster screen does.
func TestAPI_theDashboardIsOffOnAnInstanceThatWasNeverNamed(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)

	response := decodeBody[fleetResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/status", nil))

	assert.False(t, response.Configured)
	assert.Empty(t, response.Sites)
}

func TestAPI_eventsAreListedCountedAndCleared(t *testing.T) {
	api := consoleAPI(t)

	event := store.Event{
		Type: store.EventConflict, Kind: cluster.KindHosts, Name: "shared.lan",
		Winner: "hq", Loser: "branch",
		Kept: "10.0.0.1 shared.lan", Dropped: "10.0.0.2 shared.lan",
	}
	require.NoError(t, api.store.RecordClusterEvents(t.Context(), []store.Event{event}))
	require.NoError(t, api.store.RecordClusterEvents(t.Context(), []store.Event{event}))

	listed := decodeBody[[]eventResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/events", nil))
	require.Len(t, listed, 1, "the same conflict twice is one row")
	assert.Equal(t, int64(2), listed[0].Occurrences)
	assert.Equal(t, "branch", listed[0].Loser)

	require.Equal(t, http.StatusNoContent,
		api.do(t, http.MethodDelete, "/api/v1/cluster/events", nil).Code)

	assert.Empty(t, decodeBody[[]eventResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/events", nil)))
}

func TestAPI_eventsRefuseALimitThatIsNotANumber(t *testing.T) {
	api := consoleAPI(t)

	resp := api.do(t, http.MethodGet, "/api/v1/cluster/events?limit=lots", nil)

	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

// Reading how the cluster is doing is open to anybody signed in; clearing the
// history is a write, and writes are the administrator's.
func TestAPI_aViewerReadsTheFleetButCannotClearTheHistory(t *testing.T) {
	api := consoleAPI(t)
	api.addViewer(t)

	resp := api.do(t, http.MethodPost, "/api/v1/auth/login",
		credentials{Username: "viewer", Password: viewerPassword})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	assert.Equal(t, http.StatusOK, api.do(t, http.MethodGet, "/api/v1/cluster/status", nil).Code)
	assert.Equal(t, http.StatusOK, api.do(t, http.MethodGet, "/api/v1/cluster/events", nil).Code)
	assert.Equal(t, http.StatusForbidden,
		api.do(t, http.MethodDelete, "/api/v1/cluster/events", nil).Code)
}
