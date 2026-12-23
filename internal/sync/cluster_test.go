package sync

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	piholemock "github.com/lovelaze/nebula-sync/internal/mocks/pihole"
	"github.com/lovelaze/nebula-sync/internal/pihole"
	"github.com/lovelaze/nebula-sync/internal/pihole/model"
)

// fakeCluster stands in for internal/fleet. What matters here is not what it
// merges but when it is asked to: the sync is the only thing that knows the
// primary is authenticated and that the replicas have not been written yet.
type fakeCluster struct {
	applied  int
	given    pihole.Client
	err      error
	observed func()
}

func (c *fakeCluster) Apply(_ context.Context, primary pihole.Client) error {
	c.applied++
	c.given = primary

	if c.observed != nil {
		c.observed()
	}

	return c.err
}

// The merged records have to be on the primary before anything is copied off
// it, or the replicas get the previous run's records and the fleet is a cycle
// behind on every site.
func TestTarget_Sync_appliesClusterRecordsBeforeReadingThePrimary(t *testing.T) {
	primary := piholemock.NewClient(t)
	replica := piholemock.NewClient(t)

	var order []string

	clusterApplier := &fakeCluster{observed: func() { order = append(order, "cluster") }}

	primary.EXPECT().PostAuth(mock.Anything).Once().Return(nil)
	replica.EXPECT().PostAuth(mock.Anything).Once().Return(nil)

	primary.EXPECT().GetTeleporter(mock.Anything).
		Run(func(_ context.Context) { order = append(order, "teleporter") }).
		Once().Return([]byte{}, nil)
	replica.EXPECT().PostTeleporter(mock.Anything, mock.Anything, mock.Anything).Once().Return(nil)

	primary.EXPECT().GetConfig(mock.Anything).
		Run(func(_ context.Context) { order = append(order, "config") }).
		Once().Return(emptyConfigResponse(), nil)
	replica.EXPECT().GetConfigDetails(mock.Anything).Once().Return(&model.ConfigDetails{}, nil)
	replica.EXPECT().PatchConfig(mock.Anything, mock.Anything).Once().Return(nil)

	primary.EXPECT().PostRunGravity(mock.Anything).Once().Return(nil)
	replica.EXPECT().PostRunGravity(mock.Anything).Once().Return(nil)

	primary.EXPECT().DeleteSession(mock.Anything).Once().Return(nil)
	replica.EXPECT().DeleteSession(mock.Anything).Once().Return(nil)
	replica.EXPECT().String().Return("http://replica").Maybe()

	_, err := NewTarget(primary, clusterApplier).
		Sync(t.Context(), planOf(fullProfile("default"), replica))
	require.NoError(t, err)

	assert.Equal(t, []string{"cluster", "teleporter", "config"}, order)
	assert.Equal(t, 1, clusterApplier.applied)
	assert.Same(t, primary, clusterApplier.given,
		"the cluster writes to the primary, on the session the sync already opened")
}

// A cluster that cannot be applied stops the run rather than letting the
// replicas be written from a primary the merge did not reach: a replica holding
// half the fleet's records is worse than a run an operator has to look at.
func TestTarget_Sync_failsTheRunWhenTheClusterCannotBeApplied(t *testing.T) {
	primary := piholemock.NewClient(t)
	replica := piholemock.NewClient(t)

	primary.EXPECT().PostAuth(mock.Anything).Once().Return(nil)
	replica.EXPECT().PostAuth(mock.Anything).Once().Return(nil)
	primary.EXPECT().DeleteSession(mock.Anything).Once().Return(nil)
	replica.EXPECT().DeleteSession(mock.Anything).Once().Return(nil)
	primary.EXPECT().String().Return("http://primary").Maybe()
	replica.EXPECT().String().Return("http://replica").Maybe()

	refused := errors.New("403 forbidden")

	_, err := NewTarget(primary, &fakeCluster{err: refused}).
		Sync(t.Context(), planOf(fullProfile("default"), replica))

	require.ErrorIs(t, err, refused)
	assert.Contains(t, err.Error(), "apply cluster records")
	primary.AssertNotCalled(t, "GetTeleporter", mock.Anything)
}

// Most installs are one site, and a sync has to be exactly what it was before
// this phase when there is no cluster at all.
func TestTarget_Sync_runsWithoutAClusterApplier(t *testing.T) {
	primary := piholemock.NewClient(t)

	primary.EXPECT().PostAuth(mock.Anything).Once().Return(nil)
	primary.EXPECT().GetTeleporter(mock.Anything).Once().Return([]byte{}, nil)
	primary.EXPECT().GetConfig(mock.Anything).Once().Return(emptyConfigResponse(), nil)
	primary.EXPECT().DeleteSession(mock.Anything).Once().Return(nil)

	_, err := NewTarget(primary, nil).Sync(t.Context(), Plan{})

	require.NoError(t, err)
}
