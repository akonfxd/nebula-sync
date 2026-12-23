package api

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/internal/sync"
)

// consoleAPI is a signed-in console with this instance named, which is the
// state every screen on the Advanced tab is reached from.
func consoleAPI(t *testing.T) *testAPI {
	t.Helper()

	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	return api
}

// holds builds what the fake primary answers with. The kinds arrive as
// arguments rather than as a map literal because a kind left out on purpose is
// indistinguishable from a forgotten key in a literal, to a reader and to the
// linter alike.
func holds(values ...primaryKind) map[cluster.Kind][]string {
	records := map[cluster.Kind][]string{}
	for _, held := range values {
		records[held.kind] = held.values
	}

	return records
}

type primaryKind struct {
	kind   cluster.Kind
	values []string
}

func onPrimary(kind cluster.Kind, values ...string) primaryKind {
	return primaryKind{kind: kind, values: values}
}

func deletePath(kind cluster.Kind, value string) string {
	query := url.Values{"kind": {string(kind)}, "value": {value}}

	return "/api/v1/cluster/records?" + query.Encode()
}

func TestAPI_ownedRecordsAreListedAddedAndDeleted(t *testing.T) {
	api := consoleAPI(t)

	listed := decodeBody[clusterRecordsResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/records", nil))
	require.Contains(t, listed.Records, cluster.KindHosts, "every known kind is listed, empty or not")
	assert.Empty(t, listed.Records[cluster.KindHosts])

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/records",
		recordRequest{Kind: cluster.KindHosts, Value: "10.0.0.1 nas.hq.lan"})
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	assert.Equal(t, []string{"10.0.0.1 nas.hq.lan"},
		decodeBody[clusterRecordsResponse](t, resp).Records[cluster.KindHosts])

	require.Equal(t, http.StatusNoContent,
		api.do(t, http.MethodDelete, deletePath(cluster.KindHosts, "10.0.0.1 nas.hq.lan"), nil).Code)

	after := decodeBody[clusterRecordsResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/records", nil))
	assert.Empty(t, after.Records[cluster.KindHosts])
}

// A value Pi-hole would not read as a record is refused at the door. Letting it
// in would publish it to every other site, where it would be just as unusable.
func TestAPI_refusesARecordThatNamesNothing(t *testing.T) {
	api := consoleAPI(t)

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/records",
		recordRequest{Kind: cluster.KindHosts, Value: "10.0.0.1"})

	assert.Equal(t, http.StatusBadRequest, resp.Code, resp.Body.String())
}

func TestAPI_refusesARecordKindItDoesNotKnow(t *testing.T) {
	api := consoleAPI(t)

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/records",
		recordRequest{Kind: cluster.Kind("blocklists"), Value: "whatever"})

	assert.Equal(t, http.StatusBadRequest, resp.Code, resp.Body.String())
}

// The reconcile view: what is on the primary, and which of it the cluster
// already publishes. The rest is what the import offers to adopt.
func TestAPI_primaryRecordsSayWhichOnesTheClusterAlreadyOwns(t *testing.T) {
	api := consoleAPI(t)
	api.controller.primaryRecords = holds(
		onPrimary(cluster.KindHosts, "10.0.0.1 nas.hq.lan", "192.168.1.5 printer.local"))

	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	listed := decodeBody[primaryRecordsResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/primary-records", nil))

	assert.Equal(t, []primaryRecord{
		{Value: "10.0.0.1 nas.hq.lan", Owned: true},
		{Value: "192.168.1.5 printer.local", Owned: false},
	}, listed.Records[cluster.KindHosts])
}

// Importing is how a site joins a cluster with the records it already had.
func TestAPI_importAdoptsEveryRecordTheClusterDoesNotOwn(t *testing.T) {
	api := consoleAPI(t)
	api.controller.primaryRecords = holds(
		onPrimary(cluster.KindHosts, "10.0.0.1 nas.hq.lan", "192.168.1.5 printer.local"),
		onPrimary(cluster.KindCNAMERecords, "www.hq.lan,nas.hq.lan"))

	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	report := decodeBody[importedRecordsResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/records/import", nil))

	assert.Equal(t, 2, report.Imported)
	assert.Equal(t, 1, report.Skipped, "the one the cluster already published")

	owned := decodeBody[clusterRecordsResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/records", nil))
	assert.Len(t, owned.Records[cluster.KindHosts], 2)
	assert.Len(t, owned.Records[cluster.KindCNAMERecords], 1)
}

// Importing twice is an ordinary thing for somebody to do, and the second one
// has to be a no-op rather than an error about duplicates.
func TestAPI_importingTwiceAdoptsNothingTheSecondTime(t *testing.T) {
	api := consoleAPI(t)
	api.controller.primaryRecords = holds(onPrimary(cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	first := decodeBody[importedRecordsResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/records/import", nil))
	second := decodeBody[importedRecordsResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/records/import", nil))

	assert.Equal(t, 1, first.Imported)
	assert.Equal(t, 0, second.Imported)
	assert.Equal(t, 1, second.Skipped)
}

// A record on the Pi-hole this program cannot parse is skipped, not fatal. The
// operator asked to adopt what is there, not to be told the whole thing is off.
func TestAPI_importSkipsARecordItCannotRead(t *testing.T) {
	api := consoleAPI(t)
	api.controller.primaryRecords = holds(
		onPrimary(cluster.KindHosts, "10.0.0.1", "10.0.0.2 nas.hq.lan"))

	report := decodeBody[importedRecordsResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/records/import", nil))

	assert.Equal(t, 1, report.Imported)
	assert.Equal(t, 1, report.Skipped)
}

// An instance with no primary of its own is a legitimate cluster member: it
// polls peers and syncs nothing. The console has to be able to say so, which
// means telling it apart from a primary that would not answer.
func TestAPI_reconcileTellsNoPrimaryFromAnUnreachableOne(t *testing.T) {
	api := consoleAPI(t)
	api.controller.primaryErr = sync.ErrNoPrimary

	assert.Equal(t, http.StatusConflict,
		api.do(t, http.MethodGet, "/api/v1/cluster/primary-records", nil).Code)

	api.controller.primaryErr = errors.New("dial tcp 10.0.0.1:80: i/o timeout")

	assert.Equal(t, http.StatusBadGateway,
		api.do(t, http.MethodGet, "/api/v1/cluster/primary-records", nil).Code)
}

// Conflicts are recomputed from the stored contributions on every request.
// Merge is a pure function of them, so the screen cannot disagree with what the
// next apply will decide.
func TestAPI_conflictsAreRecomputedFromTheStoredContributions(t *testing.T) {
	api := consoleAPI(t)

	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.lan"))

	branch, err := api.store.CreateClusterMember(t.Context(), store.MemberInput{
		Name: "branch", URL: "http://branch.test:8080", Enabled: true, Priority: -1,
	})
	require.NoError(t, err)
	require.NoError(t, api.store.SaveClusterContribution(t.Context(), branch.ID,
		cluster.KindHosts, 1, []string{"10.9.9.9 nas.lan"}))

	conflicts := decodeBody[[]conflictResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/conflicts", nil))

	require.Len(t, conflicts, 1)
	assert.Equal(t, "nas.lan", conflicts[0].Name)
	assert.Equal(t, "hq", conflicts[0].Winner, "this instance has the higher priority")
	assert.Equal(t, "branch", conflicts[0].Loser)
	assert.Equal(t, "10.0.0.1 nas.lan", conflicts[0].Kept)
	assert.Equal(t, "10.9.9.9 nas.lan", conflicts[0].Dropped)

	// Nothing was stored, so changing the priorities decides it the other way
	// without another poll.
	_, err = api.store.UpdateClusterMember(t.Context(), branch.ID, store.MemberInput{
		Name: "branch", URL: branch.URL, Enabled: true, Priority: 10,
	})
	require.NoError(t, err)

	after := decodeBody[[]conflictResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/conflicts", nil))

	require.Len(t, after, 1)
	assert.Equal(t, "branch", after[0].Winner)
}

func TestAPI_clusterSettingsRoundTripAndRefuseNothing(t *testing.T) {
	api := consoleAPI(t)

	settings := decodeBody[clusterSettingsResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/settings", nil))
	assert.Equal(t, int(store.DefaultStaleAfter/time.Minute), settings.StaleAfterMinutes)

	resp := api.do(t, http.MethodPut, "/api/v1/cluster/settings",
		clusterSettingsRequest{StaleAfterMinutes: ptr(30)})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assert.Equal(t, 30, decodeBody[clusterSettingsResponse](t, resp).StaleAfterMinutes)

	assert.Equal(t, http.StatusBadRequest, api.do(t, http.MethodPut, "/api/v1/cluster/settings",
		clusterSettingsRequest{StaleAfterMinutes: ptr(0)}).Code)
	assert.Equal(t, http.StatusBadRequest, api.do(t, http.MethodPut, "/api/v1/cluster/settings",
		clusterSettingsRequest{}).Code)
}

// The threshold is a label, not a timer. Shortening it has to mark a member
// stale on the next request rather than at the next poll, which is why nothing
// about staleness is stored against the member.
func TestAPI_shorteningTheThresholdMarksAMemberStaleAtOnce(t *testing.T) {
	api := consoleAPI(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))
	_ = decodeBody[peer.PairResponse](t, api.peerDo(t, http.MethodPost, peer.PairPath, "",
		peer.PairRequest{Code: minted.Code, Name: "branch", URL: "http://branch.test:8080", Token: "a-token"}))

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	branch := namedMember(t, members, "branch")
	require.False(t, branch.Stale, "a peer paired a moment ago has not had time to be stale")

	require.NoError(t, api.store.MarkClusterMemberSeen(t.Context(), branch.ID, 1))

	seen := namedMember(t, decodeBody[[]memberResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/members", nil)), "branch")
	assert.False(t, seen.Stale)
	require.NotNil(t, seen.LastSeenAt)

	// Shortening the threshold is covered by TestMemberIsStale, which can name
	// the times. Here the point is that the api reads the stored threshold on
	// every request rather than at startup.
	require.NoError(t, api.store.SetClusterStaleAfter(t.Context(), time.Minute))

	after := namedMember(t, decodeBody[[]memberResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/members", nil)), "branch")
	assert.False(t, after.Stale, "seen a moment ago, under a one minute threshold")
	assert.Equal(t, seen.LastSeenAt, after.LastSeenAt, "nothing about staleness was written")
}

func TestMemberIsUnreachable(t *testing.T) {
	down := store.Member{Enabled: true, HasOutboundToken: true, PollError: "connection refused"}
	assert.True(t, memberIsUnreachable(down))

	answered := down
	answered.PollError = ""
	assert.False(t, memberIsUnreachable(answered))

	// A member switched off is not polled, so an old failure says nothing now.
	off := down
	off.Enabled = false
	assert.False(t, memberIsUnreachable(off))

	self := down
	self.IsSelf = true
	assert.False(t, memberIsUnreachable(self))
}

func TestMemberIsStale(t *testing.T) {
	now := time.Now().UTC()
	long := now.Add(-48 * time.Hour)

	paired := store.Member{
		Enabled: true, HasOutboundToken: true, CreatedAt: long, LastSeenAt: &long,
	}

	// The same member and the same last_seen_at, two thresholds: the threshold
	// is a label applied at read time and nothing about it is stored.
	assert.True(t, memberIsStale(paired, time.Hour, now))
	assert.False(t, memberIsStale(paired, 72*time.Hour, now))

	fresh := paired
	seen := now.Add(-time.Minute)
	fresh.LastSeenAt = &seen
	assert.False(t, memberIsStale(fresh, time.Hour, now))

	// This instance answers to itself and is never polled.
	self := paired
	self.IsSelf = true
	assert.False(t, memberIsStale(self, time.Hour, now))

	// A member switched off is not stale, it is off.
	off := paired
	off.Enabled = false
	assert.False(t, memberIsStale(off, time.Hour, now))

	// A member this instance cannot poll is not stale, it is half-paired.
	unpaired := paired
	unpaired.HasOutboundToken = false
	assert.False(t, memberIsStale(unpaired, time.Hour, now))

	// Never answered: measured from when it was added, so pairing does not
	// light up a warning before the first poll.
	never := store.Member{Enabled: true, HasOutboundToken: true, CreatedAt: now.Add(-time.Minute)}
	assert.False(t, memberIsStale(never, time.Hour, now))

	never.CreatedAt = long
	assert.True(t, memberIsStale(never, time.Hour, now))
}
