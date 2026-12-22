package fleet

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/config"
	piholemock "github.com/lovelaze/nebula-sync/internal/mocks/pihole"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/pihole/model"
	"github.com/lovelaze/nebula-sync/internal/store"
)

const testKeyHex = "6f3b2d1c8a4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8"

// fakePeers answers as the other sites would. A cluster cannot be exercised in
// one process any other way: the whole point of the protocol is that the
// records come from somewhere this instance does not control.
type fakePeers struct {
	answers   map[string]*peer.Records
	failures  map[string]error
	presented map[string]string
	calls     []string
}

func newFakePeers() *fakePeers {
	return &fakePeers{
		answers:   map[string]*peer.Records{},
		failures:  map[string]error{},
		presented: map[string]string{},
	}
}

func (p *fakePeers) Records(_ context.Context, baseURL, token string) (*peer.Records, error) {
	p.calls = append(p.calls, baseURL)
	p.presented[baseURL] = token

	if err, failed := p.failures[baseURL]; failed {
		return nil, err
	}

	answer, known := p.answers[baseURL]
	if !known {
		return nil, errors.New("no peer at " + baseURL)
	}

	return answer, nil
}

// publishes records what a peer will answer with, for the kinds it names. A
// kind left out of this call is left out of the answer, which is how the
// protocol says "you were not granted that".
//
// The kinds arrive as arguments rather than as a map literal on purpose:
// written as a literal, a deliberately withheld kind is indistinguishable from
// a forgotten map key, to a reader and to the linter alike.
func (p *fakePeers) publishes(name string, generation int64, owned ...kindValues) {
	records := map[cluster.Kind][]string{}
	for _, published := range owned {
		records[published.kind] = published.values
	}

	p.answers[peerURL(name)] = &peer.Records{
		Name:       name,
		Generation: generation,
		Records:    records,
	}
}

type kindValues struct {
	kind   cluster.Kind
	values []string
}

func owns(kind cluster.Kind, values ...string) kindValues {
	return kindValues{kind: kind, values: values}
}

func (p *fakePeers) fails(name string, err error) {
	p.failures[peerURL(name)] = err
}

func peerURL(name string) string {
	return "http://" + name + ".test:8080"
}

// hqStore opens a store with a cluster identity, which is what makes this
// instance a member rather than a single site. It is always called "hq": this
// is the instance under test, and the peers are what the tests vary.
func hqStore(t *testing.T) *store.Store {
	t.Helper()

	const name = "hq"

	configStore, err := store.Open(t.Context(), &config.Store{
		Path:          filepath.Join(t.TempDir(), "nebula-sync.db"),
		EncryptionKey: testKeyHex,
		PasswordCost:  store.MinPasswordCost,
	})
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, configStore.Close())
	})

	_, err = configStore.SaveClusterSelf(t.Context(), name, peerURL(name))
	require.NoError(t, err)

	return configStore
}

func addPeer(t *testing.T, configStore *store.Store, name string, priority int) store.Member {
	t.Helper()

	outbound := "token-for-" + name
	inbound := "token-from-" + name

	member, err := configStore.CreateClusterMember(t.Context(), store.MemberInput{
		Name:          name,
		URL:           peerURL(name),
		OutboundToken: &outbound,
		InboundToken:  &inbound,
		Scope:         ptr(cluster.FullScope()),
		Enabled:       true,
		Priority:      priority,
	})
	require.NoError(t, err)

	return *member
}

// primaryWith builds a configuration response shaped the way Pi-hole sends one:
// the record arrays arrive as []any of strings, not as []string.
func primaryWith(hosts, cnames []string) *model.ConfigResponse {
	return &model.ConfigResponse{Config: map[string]any{
		config.SectionDNS: map[string]any{
			string(cluster.KindHosts):        anySlice(hosts),
			string(cluster.KindCNAMERecords): anySlice(cnames),
		},
	}}
}

func anySlice(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}

	return out
}

func ptr[T any](value T) *T {
	return &value
}

func contribution(t *testing.T, configStore *store.Store, kind cluster.Kind, member string) ([]string, bool) {
	t.Helper()

	contributions, err := configStore.ClusterMergeInput(t.Context(), kind)
	require.NoError(t, err)

	for _, stored := range contributions {
		if stored.Member == member {
			return stored.Values, true
		}
	}

	return nil, false
}

func TestPoll_storesWhatEachPeerPublishedAndMarksItSeen(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 0)

	peers := newFakePeers()
	peers.publishes("branch", 9,
		owns(cluster.KindHosts, "10.0.0.5 nas.branch.lan"),
		owns(cluster.KindCNAMERecords, "files.branch.lan,nas.branch.lan"))

	reports, err := New(configStore, peers).Poll(t.Context())
	require.NoError(t, err)

	require.Len(t, reports, 1)
	assert.True(t, reports[0].Reached)
	assert.Equal(t, int64(9), reports[0].Generation)
	assert.Equal(t, map[cluster.Kind]int{cluster.KindHosts: 1, cluster.KindCNAMERecords: 1},
		reports[0].Published)

	assert.Equal(t, "token-for-branch", peers.presented[peerURL("branch")],
		"the credential this instance holds for that peer, decrypted")

	values, found := contribution(t, configStore, cluster.KindHosts, "branch")
	assert.True(t, found)
	assert.Equal(t, []string{"10.0.0.5 nas.branch.lan"}, values)

	cnames, found := contribution(t, configStore, cluster.KindCNAMERecords, "branch")
	assert.True(t, found)
	assert.Equal(t, []string{"files.branch.lan,nas.branch.lan"}, cnames)

	seen, err := configStore.ClusterMember(t.Context(), branch.ID)
	require.NoError(t, err)
	assert.NotNil(t, seen.LastSeenAt)
	assert.Equal(t, int64(9), seen.Generation)
}

// Unreachable is not deleted. Dropping a silent peer's records would break
// resolution fleet-wide for every name that site owns, which is far worse than
// a stale entry nobody has noticed.
func TestPoll_keepsTheLastKnownRecordsOfAPeerThatWillNotAnswer(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 0)

	peers := newFakePeers()
	peers.publishes("branch", 1, owns(cluster.KindHosts, "10.0.0.5 nas.branch.lan"))

	runner := New(configStore, peers)

	_, err := runner.Poll(t.Context())
	require.NoError(t, err)

	before, err := configStore.ClusterMember(t.Context(), branch.ID)
	require.NoError(t, err)
	require.NotNil(t, before.LastSeenAt)

	peers.fails("branch", errors.New("dial tcp: i/o timeout"))

	reports, err := runner.Poll(t.Context())
	require.NoError(t, err)

	require.Len(t, reports, 1)
	assert.False(t, reports[0].Reached)
	require.Error(t, reports[0].Err)

	values, found := contribution(t, configStore, cluster.KindHosts, "branch")
	assert.True(t, found, "the peer is still in the merge")
	assert.Equal(t, []string{"10.0.0.5 nas.branch.lan"}, values)

	after, err := configStore.ClusterMember(t.Context(), branch.ID)
	require.NoError(t, err)
	assert.Equal(t, before.LastSeenAt.UTC(), after.LastSeenAt.UTC(),
		"a failed poll must not look like a successful one")
}

// A peer that publishes nothing has deleted everything it owned, and that
// deletion has to travel. There are no tombstones in this protocol: a slice
// that shrinks is the whole message.
func TestPoll_anEmptyAnswerDeletesWhatThePeerPublishedBefore(t *testing.T) {
	configStore := hqStore(t)
	addPeer(t, configStore, "branch", 0)

	peers := newFakePeers()
	peers.publishes("branch", 1, owns(cluster.KindHosts, "10.0.0.5 nas.branch.lan"))

	runner := New(configStore, peers)
	_, err := runner.Poll(t.Context())
	require.NoError(t, err)

	peers.publishes("branch", 2, owns(cluster.KindHosts))

	_, err = runner.Poll(t.Context())
	require.NoError(t, err)

	values, found := contribution(t, configStore, cluster.KindHosts, "branch")
	require.True(t, found, "the peer still contributes, it just contributes nothing")
	assert.Empty(t, values)
}

// Withholding a kind is not publishing an empty one. A peer that narrows this
// instance's grant must not thereby delete the records it had already shared.
func TestPoll_aWithheldKindLeavesTheStoredContributionAlone(t *testing.T) {
	configStore := hqStore(t)
	addPeer(t, configStore, "branch", 0)

	peers := newFakePeers()
	peers.publishes("branch", 1,
		owns(cluster.KindHosts, "10.0.0.5 nas.branch.lan"),
		owns(cluster.KindCNAMERecords, "files.branch.lan,nas.branch.lan"))

	runner := New(configStore, peers)
	_, err := runner.Poll(t.Context())
	require.NoError(t, err)

	// The peer has narrowed the grant: hosts is no longer in the answer at all.
	peers.publishes("branch", 2, owns(cluster.KindCNAMERecords, "files.branch.lan,nas.branch.lan"))

	reports, err := runner.Poll(t.Context())
	require.NoError(t, err)

	require.Len(t, reports, 1)
	assert.NotContains(t, reports[0].Published, cluster.KindHosts)

	values, found := contribution(t, configStore, cluster.KindHosts, "branch")
	assert.True(t, found)
	assert.Equal(t, []string{"10.0.0.5 nas.branch.lan"}, values,
		"being told nothing is not being told to delete")
}

func TestPoll_callsNeitherItselfNorADisabledMember(t *testing.T) {
	configStore := hqStore(t)
	addPeer(t, configStore, "branch", 0)

	off := addPeer(t, configStore, "off", 0)
	_, err := configStore.UpdateClusterMember(t.Context(), off.ID, store.MemberInput{
		Name: "off", URL: off.URL, Enabled: false,
	})
	require.NoError(t, err)

	peers := newFakePeers()
	peers.publishes("branch", 1, owns(cluster.KindHosts))

	reports, err := New(configStore, peers).Poll(t.Context())
	require.NoError(t, err)

	assert.Equal(t, []string{peerURL("branch")}, peers.calls)
	require.Len(t, reports, 1)
	assert.Equal(t, "branch", reports[0].Member)
}

// A member that was never paired has no credential to present. It is reported
// rather than skipped silently, because from the console it looks identical to
// a member that is simply not answering.
func TestPoll_reportsAMemberItCannotPresentACredentialFor(t *testing.T) {
	configStore := hqStore(t)

	inbound := "token-from-half"
	_, err := configStore.CreateClusterMember(t.Context(), store.MemberInput{
		Name: "half", URL: peerURL("half"), InboundToken: &inbound, Enabled: true,
	})
	require.NoError(t, err)

	peers := newFakePeers()

	reports, err := New(configStore, peers).Poll(t.Context())
	require.NoError(t, err)

	require.Len(t, reports, 1)
	assert.False(t, reports[0].Reached)
	require.ErrorIs(t, reports[0].Err, store.ErrNoMemberToken)
	assert.Empty(t, peers.calls)
}

// A service built without a configuration store holds a nil *Runner, and
// handing that to sync.NewTarget stores a non-nil interface wrapping a nil
// pointer - so the sync's own nil check is false and these are called anyway.
// They have to survive it, and a comment saying so is not a test.
func TestRunner_doesNothingWithoutAStore(t *testing.T) {
	var runner *Runner

	reports, err := runner.Poll(t.Context())
	require.NoError(t, err)
	assert.Empty(t, reports)

	require.NoError(t, runner.Apply(t.Context(), nil))
}

// A single site is the normal case. An apply that read the configuration and
// decided nothing would claim a decision it never made, and would cost a
// request to the Pi-hole on every run for the rest of the install's life.
func TestApply_doesNotTouchThePrimaryWithoutAClusterIdentity(t *testing.T) {
	configStore, err := store.Open(t.Context(), &config.Store{
		Path:          filepath.Join(t.TempDir(), "nebula-sync.db"),
		EncryptionKey: testKeyHex,
		PasswordCost:  store.MinPasswordCost,
	})
	require.NoError(t, err)

	t.Cleanup(func() { require.NoError(t, configStore.Close()) })

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.lan"))

	// No EXPECT at all: the mock fails the test if anything is called on it.
	primary := piholemock.NewClient(t)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))
}

// The three-set apply, end to end through the store: what this instance owns
// and what its peers own are merged, written once, and remembered.
func TestApply_writesTheMergedSetAndRemembersIt(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 0)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, configStore.SaveClusterContribution(t.Context(), branch.ID,
		cluster.KindHosts, 1, []string{"10.0.0.5 nas.branch.lan"}))

	var written *model.PatchConfigRequest

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).
		Run(func(_ context.Context, request *model.PatchConfigRequest) { written = request }).
		Once().Return(nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	require.NotNil(t, written)
	assert.ElementsMatch(t, []string{"10.0.0.1 nas.hq.lan", "10.0.0.5 nas.branch.lan"},
		written.Config.DNS[string(cluster.KindHosts)])
	assert.NotContains(t, written.Config.DNS, string(cluster.KindCNAMERecords),
		"a kind with nothing to say is not in the patch")

	footprint, err := configStore.ClusterFootprint(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"10.0.0.1 nas.hq.lan", "10.0.0.5 nas.branch.lan"}, footprint)
}

// Pi-hole watches pihole.toml and reloads FTL when it changes. A cluster that
// polls every few minutes and patched every few minutes would restart
// resolution every few minutes.
func TestApply_writesNothingWhenThePiHoleAlreadyAgrees(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, configStore.SaveClusterFootprint(t.Context(), cluster.KindHosts,
		[]string{"10.0.0.1 nas.hq.lan"}))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().
		Return(primaryWith([]string{"10.0.0.1 nas.hq.lan"}, nil), nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	primary.AssertNotCalled(t, "PatchConfig", mock.Anything, mock.Anything)
}

// The reordering case belongs with the one above: an array in a different order
// resolves identically, so rewriting it to fix the order would reload FTL for
// nothing at all.
func TestApply_doesNotRewriteAnArrayThatOnlyDiffersInOrder(t *testing.T) {
	configStore := hqStore(t)

	for _, value := range []string{"10.0.0.1 a.hq.lan", "10.0.0.2 b.hq.lan"} {
		require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, value))
	}

	require.NoError(t, configStore.SaveClusterFootprint(t.Context(), cluster.KindHosts,
		[]string{"10.0.0.1 a.hq.lan", "10.0.0.2 b.hq.lan"}))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().
		Return(primaryWith([]string{"10.0.0.2 b.hq.lan", "10.0.0.1 a.hq.lan"}, nil), nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	primary.AssertNotCalled(t, "PatchConfig", mock.Anything, mock.Anything)
}

// The two halves of non-destructive deletion, in one pass: a record somebody
// typed into the Pi-hole survives, and a record this instance used to publish
// and no longer does leaves.
func TestApply_keepsAHandAddedRecordAndRemovesOneItNoLongerPublishes(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, configStore.SaveClusterFootprint(t.Context(), cluster.KindHosts,
		[]string{"10.0.0.9 retired.hq.lan"}))

	var written *model.PatchConfigRequest

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().Return(
		primaryWith([]string{"10.0.0.9 retired.hq.lan", "192.168.1.5 printer.local"}, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).
		Run(func(_ context.Context, request *model.PatchConfigRequest) { written = request }).
		Once().Return(nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	require.NotNil(t, written)
	assert.Equal(t, []string{"192.168.1.5 printer.local", "10.0.0.1 nas.hq.lan"},
		written.Config.DNS[string(cluster.KindHosts)])
}

// A record that was already on the Pi-hole and is now published by the cluster
// has to be adopted even though nothing was written, or it reads as a local
// edit of an owned record on every run from here on.
func TestApply_adoptsARecordItDidNotHaveToWrite(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().
		Return(primaryWith([]string{"10.0.0.1 nas.hq.lan"}, nil), nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	primary.AssertNotCalled(t, "PatchConfig", mock.Anything, mock.Anything)

	footprint, err := configStore.ClusterFootprint(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.1 nas.hq.lan"}, footprint,
		"the footprint is saved whether or not the array needed rewriting")
}

// Both kinds go in one request. Two patches would reload FTL twice for one
// decision.
func TestApply_patchesBothKindsInOneRequest(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindCNAMERecords,
		"files.hq.lan,nas.hq.lan"))

	var written *model.PatchConfigRequest

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().
		Return(primaryWith(nil, []string{"vpn.hq.lan,gw.hq.lan"}), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).
		Run(func(_ context.Context, request *model.PatchConfigRequest) { written = request }).
		Once().Return(nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	require.NotNil(t, written)
	assert.Len(t, written.Config.DNS, 2)
	assert.Equal(t, []string{"vpn.hq.lan,gw.hq.lan", "files.hq.lan,nas.hq.lan"},
		written.Config.DNS[string(cluster.KindCNAMERecords)],
		"the cname somebody added by hand is kept, ahead of the cluster's own")
	assert.Nil(t, written.Config.Misc, "nothing outside dns is touched")
}

// Guessing an unreadable configuration empty would subtract nothing from
// nothing and write the merged set over whatever is actually there, deleting
// every record this instance does not own. Stopping is the only safe answer.
func TestApply_refusesToWriteWhenThePrimaryDoesNotReportItsDNS(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().
		Return(&model.ConfigResponse{Config: map[string]any{}}, nil)

	err := New(configStore, newFakePeers()).Apply(t.Context(), primary)

	require.ErrorIs(t, err, ErrPrimaryConfig)
	primary.AssertNotCalled(t, "PatchConfig", mock.Anything, mock.Anything)
}

func TestApply_refusesARecordArrayThatIsNotAnArrayOfStrings(t *testing.T) {
	configStore := hqStore(t)

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().Return(&model.ConfigResponse{
		Config: map[string]any{config.SectionDNS: map[string]any{
			string(cluster.KindHosts): "10.0.0.1 nas.hq.lan",
		}},
	}, nil)

	err := New(configStore, newFakePeers()).Apply(t.Context(), primary)

	require.ErrorIs(t, err, ErrPrimaryConfig)
}

// Two sites claiming one name is usually somebody's mistake. Priority decides
// it so the result does not alternate between runs and flap DNS, and the loser
// is reported rather than dropped in silence.
func TestApply_reportsAContestedNameAndKeepsTheHigherPriorityClaim(t *testing.T) {
	configStore := hqStore(t)

	addPeer(t, configStore, "branch", 10)
	addPeer(t, configStore, "home", 1)

	peers := newFakePeers()
	peers.publishes("branch", 1, owns(cluster.KindHosts, "10.0.0.5 shared.lan"))
	peers.publishes("home", 1, owns(cluster.KindHosts, "10.0.0.6 shared.lan"))

	var written *model.PatchConfigRequest

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).
		Run(func(_ context.Context, request *model.PatchConfigRequest) { written = request }).
		Once().Return(nil)

	runner := New(configStore, peers)

	reports, err := runner.Poll(t.Context())
	require.NoError(t, err)
	require.Len(t, reports, 2)

	require.NoError(t, runner.Apply(t.Context(), primary))

	require.NotNil(t, written)
	assert.Equal(t, []string{"10.0.0.5 shared.lan"}, written.Config.DNS[string(cluster.KindHosts)],
		"the higher priority member keeps the name, and the result does not alternate between runs")

	// The losing claim is still stored. A conflict is resolved when the set is
	// merged, not when it is polled, so changing the priorities decides it the
	// other way on the next run without anybody re-publishing anything.
	losing, found := contribution(t, configStore, cluster.KindHosts, "home")
	require.True(t, found)
	assert.Equal(t, []string{"10.0.0.6 shared.lan"}, losing)
}

// A footprint written before a patch that then failed would claim records the
// Pi-hole never received, and the next run would treat them as deleted.
func TestApply_doesNotRememberAFootprintItFailedToWrite(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfig(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).Once().
		Return(errors.New("403 forbidden"))

	err := New(configStore, newFakePeers()).Apply(t.Context(), primary)
	require.Error(t, err)

	footprint, err := configStore.ClusterFootprint(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Empty(t, footprint)
}

// The merge is bounded by the key policy, not only by the kind list. A kind
// that stopped being mergeable must stop being merged, whichever list changed.
func TestApply_onlyMergesKindsThePolicySaysAreMergeable(t *testing.T) {
	for _, kind := range cluster.Kinds() {
		assert.Equal(t, config.PolicyMerge, config.ClusterKeyPolicy(kind.ConfigPath()),
			"%s is published to peers, so it has to be a merged key", kind.ConfigPath())
	}
}
