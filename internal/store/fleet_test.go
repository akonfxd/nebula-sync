package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

// A site's own records have to be in the merge, or a cluster would publish
// every other site's names onto its primary and none of its own.
func TestStore_ClusterMergeInput_includesThisInstancesOwnRecords(t *testing.T) {
	store := namedStore(t, "hq")

	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	contributions, err := store.ClusterMergeInput(t.Context(), cluster.KindHosts)
	require.NoError(t, err)

	require.Len(t, contributions, 1)
	assert.Equal(t, "hq", contributions[0].Member)
	assert.Equal(t, []string{"10.0.0.1 nas.hq.lan"}, contributions[0].Values)
}

// Merge resolves a contested name by taking the first claim, so the order this
// returns is the whole of the priority rule.
func TestStore_ClusterMergeInput_ordersEveryMemberByDescendingPriority(t *testing.T) {
	store := namedStore(t, "home")

	self := mustMember(t, store, "home")
	_, err := store.UpdateClusterMember(t.Context(), self.ID, MemberInput{
		Name: "home", URL: self.URL, IsSelf: true, Enabled: true, Priority: 5,
	})
	require.NoError(t, err)

	for name, priority := range map[string]int{"hq": 10, "branch": 1} {
		input := peerInput(name)
		input.Priority = priority
		_, err := store.CreateClusterMember(t.Context(), input)
		require.NoError(t, err)

		member := mustMember(t, store, name)
		require.NoError(t, store.SaveClusterContribution(t.Context(), member.ID,
			cluster.KindHosts, 1, []string{"10.0.0.1 nas." + name + ".lan"}))
	}

	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.home.lan"))

	contributions, err := store.ClusterMergeInput(t.Context(), cluster.KindHosts)
	require.NoError(t, err)

	names := make([]string, 0, len(contributions))
	for _, contribution := range contributions {
		names = append(names, contribution.Member)
	}

	assert.Equal(t, []string{"hq", "home", "branch"}, names,
		"this instance takes the priority it was given, it is not privileged over its peers")
}

// A peer that has never answered is not a peer that answered with nothing. The
// first contributes no opinion; the second has deleted everything it owned, and
// that deletion has to propagate.
func TestStore_ClusterMergeInput_tellsASilentPeerFromAnEmptyOne(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("silent"))
	require.NoError(t, err)
	_, err = store.CreateClusterMember(t.Context(), peerInput("empty"))
	require.NoError(t, err)

	empty := mustMember(t, store, "empty")
	require.NoError(t, store.SaveClusterContribution(t.Context(), empty.ID,
		cluster.KindHosts, 3, []string{}))

	contributions, err := store.ClusterMergeInput(t.Context(), cluster.KindHosts)
	require.NoError(t, err)

	require.Len(t, contributions, 2, "the silent peer contributes nothing at all")

	byMember := map[string][]string{}
	for _, contribution := range contributions {
		byMember[contribution.Member] = contribution.Values
	}

	require.Contains(t, byMember, "empty")
	assert.Empty(t, byMember["empty"])
	assert.NotContains(t, byMember, "silent")
}

// Disabling a member is a revocation, and it has to stop the member's records
// as well as its credential.
func TestStore_ClusterMergeInput_leavesOutADisabledMember(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	require.NoError(t, store.SaveClusterContribution(t.Context(), branch.ID,
		cluster.KindHosts, 1, []string{"10.0.0.9 nas.branch.lan"}))

	_, err = store.UpdateClusterMember(t.Context(), branch.ID, MemberInput{
		Name: "branch", URL: branch.URL, Enabled: false,
	})
	require.NoError(t, err)

	contributions, err := store.ClusterMergeInput(t.Context(), cluster.KindHosts)
	require.NoError(t, err)

	for _, contribution := range contributions {
		assert.NotEqual(t, "branch", contribution.Member)
	}
}

func TestStore_ClusterMergeInput_refusesAKindItDoesNotKnow(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.ClusterMergeInput(t.Context(), cluster.Kind("blocklists"))

	assert.ErrorIs(t, err, ErrInvalidKind)
}

func TestStore_AddClusterRecord_movesTheGeneration(t *testing.T) {
	store := namedStore(t, "hq")

	require.Equal(t, int64(0), mustMember(t, store, "hq").Generation)

	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	assert.Equal(t, int64(1), mustMember(t, store, "hq").Generation)

	require.NoError(t, store.DeleteClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	assert.Equal(t, int64(2), mustMember(t, store, "hq").Generation)
}

// Writing the same record twice, or deleting one that is not there, changes
// nothing about what this instance publishes, so it must not look as though it
// did.
func TestStore_AddClusterRecord_leavesTheGenerationAloneWhenNothingChanged(t *testing.T) {
	store := namedStore(t, "hq")

	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, store.DeleteClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.2 other.hq.lan"))

	assert.Equal(t, int64(1), mustMember(t, store, "hq").Generation)
}

// Records belong to an instance whether or not it has peers, so an unnamed one
// still keeps them. There is simply nobody to announce the change to.
func TestStore_AddClusterRecord_worksOnAnInstanceWithNoClusterIdentity(t *testing.T) {
	store := openTestStore(t, testDBPath(t), testKeyHex)

	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.lan"))

	values, err := store.ClusterRecords(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.1 nas.lan"}, values)

	contributions, err := store.ClusterMergeInput(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Empty(t, contributions, "there is no member to publish them as")
}

func TestStore_MarkClusterMemberSeen_recordsTheAnswerAndItsGeneration(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	require.Nil(t, branch.LastSeenAt, "a paired member has not been reached yet")

	require.NoError(t, store.MarkClusterMemberSeen(t.Context(), branch.ID, 12))

	seen := mustMember(t, store, "branch")
	require.NotNil(t, seen.LastSeenAt)
	assert.Equal(t, int64(12), seen.Generation)
}

func TestStore_MarkClusterMemberSeen_refusesAMemberThatIsNotThere(t *testing.T) {
	store := namedStore(t, "hq")

	err := store.MarkClusterMemberSeen(t.Context(), 404, 1)

	assert.ErrorIs(t, err, ErrMemberNotFound)
}

// The count answers "is this instance in a cluster" for a run that has no
// primary of its own, so it has to count the peers a poll would actually call.
func TestStore_ClusterPeerCount_countsOnlyPeersAPollWouldCall(t *testing.T) {
	store := namedStore(t, "hq")

	count, err := store.ClusterPeerCount(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 0, count, "this instance's own row is not a peer")

	_, err = store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	halfPaired := peerInput("half")
	halfPaired.OutboundToken = nil
	_, err = store.CreateClusterMember(t.Context(), halfPaired)
	require.NoError(t, err)

	disabled := peerInput("off")
	disabled.Enabled = false
	_, err = store.CreateClusterMember(t.Context(), disabled)
	require.NoError(t, err)

	count, err = store.ClusterPeerCount(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, count,
		"a member with no credential to present and a disabled one are both uncallable")
}
