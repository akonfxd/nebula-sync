package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/fleet"
	syncmock "github.com/lovelaze/nebula-sync/internal/mocks/sync"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/pihole/model"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/internal/sync"
)

const branchURL = "http://branch.test:8080"

type countingPeers struct {
	calls int
}

func (p *countingPeers) Records(_ context.Context, _, _ string) (*peer.Records, error) {
	p.calls++

	// Only the kind this peer granted, built by assignment so that the absent
	// one reads as withheld rather than as a forgotten map key.
	granted := map[cluster.Kind][]string{}
	granted[cluster.KindHosts] = []string{"10.0.0.5 nas.branch.lan"}

	return &peer.Records{Name: "branch", Records: granted}, nil
}

func (*countingPeers) Status(_ context.Context, _, _ string) (*peer.Status, error) {
	return &peer.Status{Name: "branch", Version: "1.2.3"}, nil
}

// clusterOnlyService is an instance that has been paired with a peer but has no
// Pi-hole of its own yet - a site somebody set up from the cluster end first.
func clusterOnlyService(t *testing.T, target sync.Target) (*Service, *countingPeers) {
	t.Helper()

	configStore := testStore(t)

	conf := testConfig()
	conf.Primary = model.PiHole{}

	service := NewService(target, sync.Plan{}, conf)
	service.store = configStore

	peers := &countingPeers{}
	service.fleet = fleet.New(configStore, peers)

	t.Cleanup(func() { service.scheduler.Stop(0) })

	return service, peers
}

func pairWithBranch(t *testing.T, configStore *store.Store) {
	t.Helper()

	_, err := configStore.SaveClusterSelf(t.Context(), "hq", "http://hq.test:8080")
	require.NoError(t, err)

	outbound := "token-for-branch"
	_, err = configStore.CreateClusterMember(t.Context(), store.MemberInput{
		Name:          "branch",
		URL:           branchURL,
		OutboundToken: &outbound,
		Scope:         &cluster.Scope{cluster.KindHosts},
		Enabled:       true,
	})
	require.NoError(t, err)
}

// configured used to mean "there is a primary". A cluster is why it cannot: an
// instance can have peers worth polling before it has a Pi-hole of its own, and
// refusing to run would leave this site's view of the fleet frozen.
func TestConfigured_countsPeersAsSomethingToDo(t *testing.T) {
	service, _ := clusterOnlyService(t, syncmock.NewTarget(t))

	assert.False(t, service.hasPrimary())
	assert.False(t, service.configured(t.Context()),
		"no primary and no peers is still nothing to do")

	pairWithBranch(t, service.store)

	assert.True(t, service.configured(t.Context()))
}

func TestSync_stillRefusesWhenThereIsNeitherAPrimaryNorAPeer(t *testing.T) {
	service, peers := clusterOnlyService(t, syncmock.NewTarget(t))

	require.ErrorIs(t, service.Sync(t.Context()), sync.ErrNoPrimary)
	assert.Zero(t, peers.calls)
}

// The poll is the whole run on a site with no primary: the peer's records are
// read and stored, and there is nothing to apply them to yet.
func TestSyncOnce_pollsTheClusterWithNoPrimaryToSync(t *testing.T) {
	target := syncmock.NewTarget(t)
	service, peers := clusterOnlyService(t, target)

	pairWithBranch(t, service.store)

	require.NoError(t, service.syncOnce(t.Context(), store.SourceManual))

	assert.Equal(t, 1, peers.calls)
	target.AssertNotCalled(t, "Sync", mock.Anything, mock.Anything)

	contributions, err := service.store.ClusterMergeInput(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Len(t, contributions, 2, "this instance and the peer it just read")
}

// With a primary the poll happens first, so the merge the sync applies is the
// one the cluster published on this run rather than the previous one.
func TestSyncOnce_pollsBeforeSyncingThePlan(t *testing.T) {
	target := syncmock.NewTarget(t)
	service, peers := clusterOnlyService(t, target)

	service.current.Store(&runtime{
		target: target,
		plan:   sync.Plan{},
		conf:   testConfig(),
	})

	pairWithBranch(t, service.store)

	var polledBefore int

	target.On("Sync", mock.Anything, mock.Anything).
		Run(func(mock.Arguments) { polledBefore = peers.calls }).
		Return(nil, nil)

	require.NoError(t, service.syncOnce(t.Context(), store.SourceManual))

	assert.Equal(t, 1, polledBefore, "the cluster is read before the plan is synced")
}

// A peer that will not answer is not a failed run. Its last known records stay
// in the merge, and the local sync carries on without it.
func TestPollCluster_doesNotFailARunForAnUnreachablePeer(t *testing.T) {
	service, _ := clusterOnlyService(t, syncmock.NewTarget(t))
	service.fleet = fleet.New(service.store, &failingPeers{})

	pairWithBranch(t, service.store)

	assert.NotPanics(t, func() { service.pollCluster(t.Context()) })
}

type failingPeers struct{}

func (failingPeers) Records(_ context.Context, _, _ string) (*peer.Records, error) {
	return nil, errors.New("dial tcp: i/o timeout")
}

func (failingPeers) Status(_ context.Context, _, _ string) (*peer.Status, error) {
	return nil, errors.New("dial tcp: i/o timeout")
}
