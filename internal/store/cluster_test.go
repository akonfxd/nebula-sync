package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

func memberInput(name string, priority int) MemberInput {
	outbound := "outbound-" + name
	inbound := "inbound-" + name

	return MemberInput{
		Name:          name,
		URL:           "http://" + name + ".test",
		OutboundToken: &outbound,
		InboundToken:  &inbound,
		Scope:         ptr(cluster.FullScope()),
		Enabled:       true,
		Priority:      priority,
	}
}

func ptr[T any](value T) *T {
	return &value
}

func TestStore_ClusterMembers_areOrderedByDescendingPriority(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	_, err := store.CreateClusterMember(t.Context(), memberInput("home", 1))
	require.NoError(t, err)
	_, err = store.CreateClusterMember(t.Context(), memberInput("hq", 10))
	require.NoError(t, err)
	_, err = store.CreateClusterMember(t.Context(), memberInput("branch", 5))
	require.NoError(t, err)

	members, err := store.ClusterMembers(t.Context())
	require.NoError(t, err)

	require.Len(t, members, 3)
	assert.Equal(t, []string{"hq", "branch", "home"},
		[]string{members[0].Name, members[1].Name, members[2].Name})
}

func TestStore_CreateClusterMember_neverReturnsEitherToken(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	member, err := store.CreateClusterMember(t.Context(), memberInput("hq", 0))
	require.NoError(t, err)

	assert.True(t, member.HasOutboundToken)
	assert.True(t, member.HasInboundToken)
	assert.True(t, member.Paired())
	assert.Equal(t, "http://hq.test", member.URL)
}

func TestStore_CreateClusterMember_refusesASecondSelf(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	first := memberInput("hq", 0)
	first.IsSelf = true
	_, err := store.CreateClusterMember(t.Context(), first)
	require.NoError(t, err)

	second := memberInput("branch", 0)
	second.IsSelf = true
	_, err = store.CreateClusterMember(t.Context(), second)

	require.ErrorIs(t, err, ErrSelfExists)
}

func TestStore_CreateClusterMember_refusesADuplicateName(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	_, err := store.CreateClusterMember(t.Context(), memberInput("hq", 0))
	require.NoError(t, err)
	_, err = store.CreateClusterMember(t.Context(), memberInput("hq", 0))

	require.ErrorIs(t, err, ErrMemberExists)
}

func TestStore_DeleteClusterMember_takesItsContributionWithIt(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	member, err := store.CreateClusterMember(t.Context(), memberInput("branch", 0))
	require.NoError(t, err)
	require.NoError(t, store.SaveClusterContribution(t.Context(), member.ID, cluster.KindHosts, 1,
		[]string{"10.0.1.5 nas.branch.lan"}))

	require.NoError(t, store.DeleteClusterMember(t.Context(), member.ID))

	contributions, err := store.ClusterContributions(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Empty(t, contributions)
}

func TestStore_DeleteClusterMember_reportsAMissingMember(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	require.ErrorIs(t, store.DeleteClusterMember(t.Context(), 404), ErrMemberNotFound)
}

func TestStore_ClusterRecords_roundTripsWhatThisMemberOwns(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "192.168.0.5 nas.hq.lan"))
	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "192.168.0.10 printer.hq.lan"))
	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindCNAMERecords, "alias.hq.lan,nas.hq.lan"))

	hosts, err := store.ClusterRecords(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan", "192.168.0.10 printer.hq.lan"}, hosts)

	cnames, err := store.ClusterRecords(t.Context(), cluster.KindCNAMERecords)
	require.NoError(t, err)
	assert.Equal(t, []string{"alias.hq.lan,nas.hq.lan"}, cnames)
}

func TestStore_AddClusterRecord_isIdempotent(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "192.168.0.5 nas.hq.lan"))
	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "192.168.0.5 nas.hq.lan"))

	hosts, err := store.ClusterRecords(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Len(t, hosts, 1)
}

func TestStore_AddClusterRecord_refusesWhatPiHoleCouldNotRead(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	require.ErrorIs(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "192.168.0.5"),
		ErrUnreadableValue)
	require.ErrorIs(t, store.AddClusterRecord(t.Context(), cluster.Kind("nonsense"), "192.168.0.5 nas"),
		ErrInvalidKind)
}

func TestStore_DeleteClusterRecord_removesOnlyThatValue(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "192.168.0.5 nas.hq.lan"))
	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "192.168.0.10 printer.hq.lan"))

	require.NoError(t, store.DeleteClusterRecord(t.Context(), cluster.KindHosts, "192.168.0.5 nas.hq.lan"))

	hosts, err := store.ClusterRecords(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Equal(t, []string{"192.168.0.10 printer.hq.lan"}, hosts)
}

func TestStore_ClusterContributions_areOrderedForMerge(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	home, err := store.CreateClusterMember(t.Context(), memberInput("home", 1))
	require.NoError(t, err)
	hq, err := store.CreateClusterMember(t.Context(), memberInput("hq", 10))
	require.NoError(t, err)

	require.NoError(t, store.SaveClusterContribution(t.Context(), home.ID, cluster.KindHosts, 3,
		[]string{"192.168.1.5 nas.home.lan"}))
	require.NoError(t, store.SaveClusterContribution(t.Context(), hq.ID, cluster.KindHosts, 7,
		[]string{"192.168.0.5 nas.hq.lan"}))

	contributions, err := store.ClusterContributions(t.Context(), cluster.KindHosts)
	require.NoError(t, err)

	require.Len(t, contributions, 2)
	assert.Equal(t, "hq", contributions[0].Member)
	assert.Equal(t, int64(7), contributions[0].Generation)
	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan"}, contributions[0].Values)
	assert.Equal(t, "home", contributions[1].Member)
}

func TestStore_SaveClusterContribution_replacesTheSliceWhole(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	hq, err := store.CreateClusterMember(t.Context(), memberInput("hq", 0))
	require.NoError(t, err)

	require.NoError(t, store.SaveClusterContribution(t.Context(), hq.ID, cluster.KindHosts, 1,
		[]string{"192.168.0.5 nas.hq.lan", "192.168.0.10 printer.hq.lan"}))
	require.NoError(t, store.SaveClusterContribution(t.Context(), hq.ID, cluster.KindHosts, 2,
		[]string{"192.168.0.5 nas.hq.lan"}))

	contributions, err := store.ClusterContributions(t.Context(), cluster.KindHosts)
	require.NoError(t, err)

	require.Len(t, contributions, 1)
	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan"}, contributions[0].Values)
}

func TestStore_ClusterContributions_skipADisabledMember(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	input := memberInput("branch", 0)
	input.Enabled = false
	branch, err := store.CreateClusterMember(t.Context(), input)
	require.NoError(t, err)

	require.NoError(t, store.SaveClusterContribution(t.Context(), branch.ID, cluster.KindHosts, 1,
		[]string{"10.0.1.5 nas.branch.lan"}))

	contributions, err := store.ClusterContributions(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Empty(t, contributions)
}

func TestStore_SaveClusterContribution_reportsAnUnknownMember(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	err := store.SaveClusterContribution(t.Context(), 404, cluster.KindHosts, 1, []string{"192.168.0.5 nas"})

	require.ErrorIs(t, err, ErrMemberNotFound)
}

func TestStore_ClusterFootprint_isEmptyBeforeAnythingIsWritten(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	footprint, err := store.ClusterFootprint(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Empty(t, footprint)
}

func TestStore_ClusterFootprint_roundTrips(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	require.NoError(t, store.SaveClusterFootprint(t.Context(), cluster.KindHosts,
		[]string{"192.168.0.5 nas.hq.lan"}))

	footprint, err := store.ClusterFootprint(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan"}, footprint)

	require.NoError(t, store.SaveClusterFootprint(t.Context(), cluster.KindHosts, nil))

	footprint, err = store.ClusterFootprint(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Empty(t, footprint)
}

func TestStore_ClusterFootprint_isKeptPerKind(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	require.NoError(t, store.SaveClusterFootprint(t.Context(), cluster.KindHosts, []string{"192.168.0.5 nas.hq.lan"}))
	require.NoError(t, store.SaveClusterFootprint(t.Context(), cluster.KindCNAMERecords, []string{"a.hq.lan,nas.hq.lan"}))

	hosts, err := store.ClusterFootprint(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	cnames, err := store.ClusterFootprint(t.Context(), cluster.KindCNAMERecords)
	require.NoError(t, err)

	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan"}, hosts)
	assert.Equal(t, []string{"a.hq.lan,nas.hq.lan"}, cnames)
}

func TestStore_clusterRejectsAnUnknownKindEverywhere(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)
	bogus := cluster.Kind("nonsense")

	_, err := store.ClusterRecords(t.Context(), bogus)
	require.ErrorIs(t, err, ErrInvalidKind)

	_, err = store.ClusterContributions(t.Context(), bogus)
	require.ErrorIs(t, err, ErrInvalidKind)

	_, err = store.ClusterFootprint(t.Context(), bogus)
	require.ErrorIs(t, err, ErrInvalidKind)

	require.ErrorIs(t, store.SaveClusterFootprint(t.Context(), bogus, nil), ErrInvalidKind)
	require.ErrorIs(t, store.DeleteClusterRecord(t.Context(), bogus, "x"), ErrInvalidKind)
	require.ErrorIs(t, store.SaveClusterContribution(t.Context(), 1, bogus, 1, nil), ErrInvalidKind)
}
