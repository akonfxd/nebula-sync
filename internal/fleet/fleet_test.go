package fleet

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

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
	statuses  map[string]*peer.Status
	statusErr map[string]error
	// duringCall runs inside Records, for a test that needs something to happen mid-poll.
	duringCall func()
}

func newFakePeers() *fakePeers {
	return &fakePeers{
		answers:   map[string]*peer.Records{},
		failures:  map[string]error{},
		presented: map[string]string{},
		statuses:  map[string]*peer.Status{},
		statusErr: map[string]error{},
	}
}

// Status answers nothing unless a test says otherwise, which stands in for the
// older peer that has no such route: the records still arrived.
func (p *fakePeers) Status(_ context.Context, baseURL, _ string) (*peer.Status, error) {
	if err, failed := p.statusErr[baseURL]; failed {
		return nil, err
	}

	status, known := p.statuses[baseURL]
	if !known {
		return nil, &peer.Error{Status: http.StatusNotFound, Message: "no such endpoint"}
	}

	return status, nil
}

func (p *fakePeers) Records(_ context.Context, baseURL, token string) (*peer.Records, error) {
	p.calls = append(p.calls, baseURL)
	p.presented[baseURL] = token

	if p.duringCall != nil {
		p.duringCall()
	}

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
// primaryWith is what a Pi-hole answers GET /config?detailed=true with: every
// key wrapped in its value and its flags.
func primaryWith(hosts, cnames []string) *model.ConfigDetails {
	return &model.ConfigDetails{Config: map[string]any{
		config.SectionDNS: map[string]any{
			string(cluster.KindHosts):        detailed(anySlice(hosts), false),
			string(cluster.KindCNAMERecords): detailed(anySlice(cnames), false),
		},
	}}
}

// primaryPinning is the same, with one kind marked as set by an FTLCONF_
// variable, which is how Pi-hole says it will refuse to change it.
func primaryPinning(pinned cluster.Kind, hosts, cnames []string) *model.ConfigDetails {
	values := map[cluster.Kind][]any{
		cluster.KindHosts:        anySlice(hosts),
		cluster.KindCNAMERecords: anySlice(cnames),
	}

	section := map[string]any{}
	for kind, value := range values {
		section[string(kind)] = detailed(value, kind == pinned)
	}

	return &model.ConfigDetails{Config: map[string]any{config.SectionDNS: section}}
}

// primaryPlain is a Pi-hole that ignored the detailed parameter and answered
// with bare values instead of objects.
func primaryPlain(hosts, cnames []string) *model.ConfigDetails {
	return &model.ConfigDetails{Config: map[string]any{
		config.SectionDNS: map[string]any{
			string(cluster.KindHosts):        anySlice(hosts),
			string(cluster.KindCNAMERecords): anySlice(cnames),
		},
	}}
}

func detailed(value any, envVar bool) map[string]any {
	return map[string]any{
		"value": value,
		"flags": map[string]any{"env_var": envVar, "restart_dnsmasq": false},
	}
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

// A peer that will not answer is reported down on this poll, not after the stale window.
func TestPoll_recordsWhyAPeerDidNotAnswerAndClearsItWhenItDoes(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 0)

	peers := newFakePeers()
	peers.fails("branch", errors.New("dial tcp: connection refused"))

	runner := New(configStore, peers)

	_, err := runner.Poll(t.Context())
	require.NoError(t, err)

	down, err := configStore.ClusterMember(t.Context(), branch.ID)
	require.NoError(t, err)
	assert.Contains(t, down.PollError, "connection refused")
	require.NotNil(t, down.PollFailedAt)

	delete(peers.failures, peerURL("branch"))
	peers.publishes("branch", 2, owns(cluster.KindHosts, "10.0.0.5 nas.branch.lan"))

	_, err = runner.Poll(t.Context())
	require.NoError(t, err)

	back, err := configStore.ClusterMember(t.Context(), branch.ID)
	require.NoError(t, err)
	assert.Empty(t, back.PollError)
	assert.Nil(t, back.PollFailedAt)
}

// A run cancelled mid-poll says nothing about the peer, so it must not mark it down.
func TestPoll_doesNotMarkAPeerDownWhenTheRunIsCancelled(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 0)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	peers := newFakePeers()
	peers.fails("branch", context.Canceled)
	peers.duringCall = cancel

	_, err := New(configStore, peers).Poll(ctx)
	require.NoError(t, err)

	member, err := configStore.ClusterMember(t.Context(), branch.ID)
	require.NoError(t, err)
	assert.Empty(t, member.PollError)
	assert.Nil(t, member.PollFailedAt)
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
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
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
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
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
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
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
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(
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
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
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
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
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
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(&model.ConfigDetails{Config: map[string]any{}}, nil)

	err := New(configStore, newFakePeers()).Apply(t.Context(), primary)

	require.ErrorIs(t, err, ErrPrimaryConfig)
	primary.AssertNotCalled(t, "PatchConfig", mock.Anything, mock.Anything)
}

func TestApply_refusesARecordArrayThatIsNotAnArrayOfStrings(t *testing.T) {
	configStore := hqStore(t)

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(&model.ConfigDetails{
		Config: map[string]any{config.SectionDNS: map[string]any{
			string(cluster.KindHosts): detailed("10.0.0.1 nas.hq.lan", false),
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
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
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

// An administrator's answer to a tie is what reaches the primary, and the conflict says it was decided.
func TestApply_writesTheMemberAnAdministratorChoseForATie(t *testing.T) {
	configStore := hqStore(t)
	addPeer(t, configStore, "branch", 0)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.10 app.lan"))

	peers := newFakePeers()
	peers.publishes("branch", 1, owns(cluster.KindHosts, "10.0.0.20 app.lan"))

	var written *model.PatchConfigRequest

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).
		Run(func(_ context.Context, request *model.PatchConfigRequest) { written = request }).
		Once().Return(nil)

	runner := New(configStore, peers)
	_, err := runner.Poll(t.Context())
	require.NoError(t, err)

	require.NoError(t, configStore.SetClusterDecision(t.Context(), cluster.KindHosts, "app.lan", "branch"))
	require.NoError(t, runner.Apply(t.Context(), primary))

	require.NotNil(t, written)
	assert.Equal(t, []string{"10.0.0.20 app.lan"}, written.Config.DNS[string(cluster.KindHosts)],
		"without the decision this site would keep its own record, as an undecided tie does")

	events, err := configStore.ClusterEvents(t.Context(), 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "branch", events[0].Winner)
}

// A record nobody in the cluster wrote is filed for the console to ask about; owned ones are not.
func TestApply_filesWhatIsOnThePrimaryThatNoMemberPutThere(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(
		primaryWith([]string{"192.168.1.5 printer.local"}, []string{"tv.local,tv.box.local"}), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).Once().Return(nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	waiting, err := configStore.ClusterLocalRecords(t.Context())
	require.NoError(t, err)

	values := []string{}
	for _, record := range waiting {
		values = append(values, record.Value)
	}

	assert.ElementsMatch(t, []string{"192.168.1.5 printer.local", "tv.local,tv.box.local"}, values,
		"the cluster's own nas.hq.lan is on the primary too, and is not asked about")
}

// A footprint written before a patch that then failed would claim records the
// Pi-hole never received, and the next run would treat them as deleted.
func TestApply_doesNotRememberAFootprintItFailedToWrite(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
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

// A key Pi-hole pins to an FTLCONF_ variable cannot be written, and writing it
// anyway is worse than not trying: the request reports success, the Pi-hole
// keeps its own value, and the footprint then claims records that are not
// there. Across a cluster that is a green dashboard over divergent boxes.
func TestApply_doesNotWriteAKindThePrimaryPinsToItsEnvironment(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(primaryPinning(cluster.KindHosts, nil, nil), nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	primary.AssertNotCalled(t, "PatchConfig", mock.Anything, mock.Anything)
}

// And no footprint either. The last footprint describes what the Pi-hole still
// holds, so overwriting it with what could not be written would make the next
// unpinned run delete records it never wrote.
func TestApply_leavesTheFootprintOfAPinnedKindAlone(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, configStore.SaveClusterFootprint(t.Context(), cluster.KindHosts,
		[]string{"10.0.0.9 written.before.the.pin"}))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(primaryPinning(cluster.KindHosts, []string{"10.0.0.9 written.before.the.pin"}, nil), nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	footprint, err := configStore.ClusterFootprint(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.9 written.before.the.pin"}, footprint)
}

// One pinned kind does not stop the other. They are separate keys and Pi-hole
// pins them separately.
func TestApply_stillWritesTheKindThatIsNotPinned(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindCNAMERecords, "nas.hq.lan,real.hq.lan"))

	var written *model.PatchConfigRequest

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(primaryPinning(cluster.KindHosts, nil, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).
		Run(func(_ context.Context, request *model.PatchConfigRequest) { written = request }).
		Once().Return(nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	require.NotNil(t, written)
	assert.NotContains(t, written.Config.DNS, string(cluster.KindHosts))
	assert.Equal(t, []string{"nas.hq.lan,real.hq.lan"},
		written.Config.DNS[string(cluster.KindCNAMERecords)])
}

// A Pi-hole old enough to ignore the detailed parameter answers with bare
// values and no flags. That has to read as "nothing is pinned" rather than as
// an unreadable configuration, or an upgrade of this program would stop a
// cluster that was working.
func TestApply_writesWhenThePrimaryAnswersWithoutAnyFlags(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	var written *model.PatchConfigRequest

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(primaryPlain(nil, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).
		Run(func(_ context.Context, request *model.PatchConfigRequest) { written = request }).
		Once().Return(nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	require.NotNil(t, written)
	assert.Equal(t, []string{"10.0.0.1 nas.hq.lan"}, written.Config.DNS[string(cluster.KindHosts)])
}

// The accept side of a cluster profile, end to end: a peer that is polled, and
// whose records are stored, still contributes nothing to a kind this instance
// does not accept from it.
func TestApply_ignoresAKindItDoesNotAcceptFromAPeer(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 10)

	_, err := configStore.UpdateClusterMember(t.Context(), branch.ID, store.MemberInput{
		Name:    branch.Name,
		URL:     branch.URL,
		Accept:  ptr(cluster.Scope{cluster.KindCNAMERecords}),
		Enabled: true,
	})
	require.NoError(t, err)

	peers := newFakePeers()
	peers.publishes("branch", 4,
		owns(cluster.KindHosts, "10.1.0.1 nas.branch.lan"),
		owns(cluster.KindCNAMERecords, "www.branch.lan,nas.branch.lan"))

	runner := New(configStore, peers)
	_, err = runner.Poll(t.Context())
	require.NoError(t, err)

	var written *model.PatchConfigRequest

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).
		Run(func(_ context.Context, request *model.PatchConfigRequest) { written = request }).
		Once().Return(nil)

	require.NoError(t, runner.Apply(t.Context(), primary))

	require.NotNil(t, written)
	assert.NotContains(t, written.Config.DNS, string(cluster.KindHosts),
		"the host record was stored but not accepted, so there is nothing to write")
	assert.Equal(t, []string{"www.branch.lan,nas.branch.lan"},
		written.Config.DNS[string(cluster.KindCNAMERecords)])
}

// Narrowing accept has to retract what was already applied. The records stay in
// the contribution table - nothing was unpolled - but they leave the Pi-hole,
// which is the same path a deletion travels.
func TestApply_retractsRecordsAfterTheKindStopsBeingAccepted(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 10)

	peers := newFakePeers()
	peers.publishes("branch", 1, owns(cluster.KindHosts, "10.1.0.1 nas.branch.lan"))

	runner := New(configStore, peers)
	_, err := runner.Poll(t.Context())
	require.NoError(t, err)

	first := piholemock.NewClient(t)
	first.EXPECT().GetConfigDetails(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
	first.EXPECT().PatchConfig(mock.Anything, mock.Anything).Once().Return(nil)
	require.NoError(t, runner.Apply(t.Context(), first))

	_, err = configStore.UpdateClusterMember(t.Context(), branch.ID, store.MemberInput{
		Name:    branch.Name,
		URL:     branch.URL,
		Accept:  ptr(cluster.Scope{}),
		Enabled: true,
	})
	require.NoError(t, err)

	var written *model.PatchConfigRequest

	second := piholemock.NewClient(t)
	second.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(primaryWith([]string{"10.1.0.1 nas.branch.lan"}, nil), nil)
	second.EXPECT().PatchConfig(mock.Anything, mock.Anything).
		Run(func(_ context.Context, request *model.PatchConfigRequest) { written = request }).
		Once().Return(nil)

	require.NoError(t, runner.Apply(t.Context(), second))

	require.NotNil(t, written)
	assert.Empty(t, written.Config.DNS[string(cluster.KindHosts)])

	stored, found := contribution(t, configStore, cluster.KindHosts, "branch")
	assert.False(t, found, "the member is out of the merge input entirely")
	assert.Nil(t, stored)
}

// Records is what the console's reconcile view reads. It is the same read the
// apply does, which is the point: the screen cannot show one thing while the
// next run decides another.
func TestRecords_readsWhatIsOnThePrimary(t *testing.T) {
	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(primaryWith([]string{"10.0.0.1 nas.hq.lan"}, []string{"www.hq.lan,nas.hq.lan"}), nil)

	records, err := Records(t.Context(), primary)
	require.NoError(t, err)

	assert.Equal(t, []string{"10.0.0.1 nas.hq.lan"}, records[cluster.KindHosts])
	assert.Equal(t, []string{"www.hq.lan,nas.hq.lan"}, records[cluster.KindCNAMERecords])
}

func TestRecords_refusesAPrimaryThatDoesNotReportItsDNS(t *testing.T) {
	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(&model.ConfigDetails{Config: map[string]any{}}, nil)

	_, err := Records(t.Context(), primary)

	require.ErrorIs(t, err, ErrPrimaryConfig)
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

// reports records what a peer answers the status route with.
func (p *fakePeers) reports(name string, status peer.Status) {
	p.statuses[peerURL(name)] = &status
}

func statusOf(t *testing.T, configStore *store.Store, member store.Member) (store.MemberStatus, bool) {
	t.Helper()

	statuses, err := configStore.ClusterMemberStatuses(t.Context())
	require.NoError(t, err)

	status, found := statuses[member.ID]

	return status, found
}

func TestPoll_storesWhatEachPeerSaidAboutItself(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 0)

	peers := newFakePeers()
	peers.publishes("branch", 4, owns(cluster.KindHosts, "10.0.0.5 nas.branch.lan"))
	peers.reports("branch", peer.Status{
		Name:       "branch",
		Version:    "0.12.1",
		Generation: 4,
		Peers:      2,
		Published:  counts(holding(cluster.KindHosts, 1)),
		Run: &peer.StatusRun{
			At: time.Now().UTC(), DurationMs: 900, Source: store.SourceSchedule,
			Success: true, Replicas: 2,
		},
	})

	reports, err := New(configStore, peers).Poll(t.Context())
	require.NoError(t, err)

	require.Len(t, reports, 1)
	require.NoError(t, reports[0].StatusErr)

	status, found := statusOf(t, configStore, branch)
	require.True(t, found)
	assert.Equal(t, "0.12.1", status.Version)
	assert.Equal(t, 2, status.Peers, "how many sites that one polls is how a mesh shows up as a mesh")
	assert.Equal(t, counts(holding(cluster.KindHosts, 1)), status.Published)

	require.NotNil(t, status.Run)
	assert.Equal(t, 900*time.Millisecond, status.Run.Duration)
	assert.True(t, status.Run.Success)
	assert.Equal(t, 2, status.Run.Replicas)
}

// The status route is newer than the records route. A peer that does not have
// it still publishes records, so the poll that read them has succeeded.
func TestPoll_treatsAMissingStatusRouteAsAReachedPeer(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 0)

	peers := newFakePeers()
	peers.publishes("branch", 4, owns(cluster.KindHosts, "10.0.0.5 nas.branch.lan"))

	reports, err := New(configStore, peers).Poll(t.Context())
	require.NoError(t, err)

	require.Len(t, reports, 1)
	assert.True(t, reports[0].Reached, "the records arrived, which is what a poll is for")
	require.NoError(t, reports[0].Err)
	require.Error(t, reports[0].StatusErr, "the status is reported separately and fails separately")

	values, found := contribution(t, configStore, cluster.KindHosts, "branch")
	assert.True(t, found)
	assert.Equal(t, []string{"10.0.0.5 nas.branch.lan"}, values)

	_, stored := statusOf(t, configStore, branch)
	assert.False(t, stored, "nothing is invented for a peer that did not answer")
}

// A status that stops arriving is not a status that was retracted. The site is
// shown as it last was, which is the same rule its records follow.
func TestPoll_keepsTheLastStatusOfAPeerThatStopsReporting(t *testing.T) {
	configStore := hqStore(t)
	branch := addPeer(t, configStore, "branch", 0)

	peers := newFakePeers()
	peers.publishes("branch", 1, owns(cluster.KindHosts, "10.0.0.5 nas.branch.lan"))
	peers.reports("branch", peer.Status{Name: "branch", Version: "0.12.1"})

	runner := New(configStore, peers)
	_, err := runner.Poll(t.Context())
	require.NoError(t, err)

	peers.statusErr[peerURL("branch")] = errors.New("dial tcp: i/o timeout")

	reports, err := runner.Poll(t.Context())
	require.NoError(t, err)
	require.Len(t, reports, 1)
	require.Error(t, reports[0].StatusErr)

	status, found := statusOf(t, configStore, branch)
	require.True(t, found)
	assert.Equal(t, "0.12.1", status.Version)
}

// A conflict is recomputed for the screen that shows it now, but whether one
// has been happening cannot be recomputed from anything, so the apply files it.
func TestApply_filesTheConflictItDecided(t *testing.T) {
	configStore := hqStore(t)

	addPeer(t, configStore, "branch", 10)
	addPeer(t, configStore, "home", 1)

	peers := newFakePeers()
	peers.publishes("branch", 1, owns(cluster.KindHosts, "10.0.0.5 shared.lan"))
	peers.publishes("home", 1, owns(cluster.KindHosts, "10.0.0.6 shared.lan"))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().Return(primaryWith(nil, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).Once().Return(nil)

	runner := New(configStore, peers)
	_, err := runner.Poll(t.Context())
	require.NoError(t, err)
	require.NoError(t, runner.Apply(t.Context(), primary))

	events, err := configStore.ClusterEvents(t.Context(), 0)
	require.NoError(t, err)

	require.Len(t, events, 1)
	assert.Equal(t, store.EventConflict, events[0].Type)
	assert.Equal(t, "shared.lan", events[0].Name)
	assert.Equal(t, "branch", events[0].Winner)
	assert.Equal(t, "home", events[0].Loser)
	assert.Equal(t, "10.0.0.5 shared.lan", events[0].Kept)
	assert.Equal(t, "10.0.0.6 shared.lan", events[0].Dropped)
}

// Drift is the one thing on this screen that could not be worked out from the
// database: it is a fact about what was on the Pi-hole at the moment of a run,
// and the run has since overwritten it.
func TestApply_filesTheDriftItReverted(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, configStore.SaveClusterFootprint(t.Context(), cluster.KindHosts, nil))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(primaryWith([]string{"10.0.0.99 nas.hq.lan"}, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).Once().Return(nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	events, err := configStore.ClusterEvents(t.Context(), 0)
	require.NoError(t, err)

	require.Len(t, events, 1)
	assert.Equal(t, store.EventDrift, events[0].Type)
	assert.Equal(t, "nas.hq.lan", events[0].Name)
	assert.Equal(t, "10.0.0.1 nas.hq.lan", events[0].Kept)
	assert.Equal(t, "10.0.0.99 nas.hq.lan", events[0].Dropped)
	assert.Empty(t, events[0].Winner, "a drift lost to the cluster, not to another member")
}

// Nothing to report writes nothing. A run where everything agreed is the normal
// run, and it must not leave a row behind saying so.
func TestApply_filesNothingWhenThereWasNothingToReport(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(primaryWith([]string{"10.0.0.1 nas.hq.lan"}, nil), nil)

	require.NoError(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	events, err := configStore.ClusterEvents(t.Context(), 0)
	require.NoError(t, err)
	assert.Empty(t, events)
}

// An event filed before the patch would claim a record was reverted on a
// Pi-hole that never received the correction - the same mistake the footprint
// ordering exists to avoid, told to every operator who reads the history.
func TestApply_filesNothingItFailedToWrite(t *testing.T) {
	configStore := hqStore(t)

	require.NoError(t, configStore.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, configStore.SaveClusterFootprint(t.Context(), cluster.KindHosts, nil))

	primary := piholemock.NewClient(t)
	primary.EXPECT().GetConfigDetails(mock.Anything).Once().
		Return(primaryWith([]string{"10.0.0.99 nas.hq.lan"}, nil), nil)
	primary.EXPECT().PatchConfig(mock.Anything, mock.Anything).Once().
		Return(errors.New("pi-hole refused the patch"))

	require.Error(t, New(configStore, newFakePeers()).Apply(t.Context(), primary))

	events, err := configStore.ClusterEvents(t.Context(), 0)
	require.NoError(t, err)
	assert.Empty(t, events, "nothing was reverted, because nothing was written")
}
