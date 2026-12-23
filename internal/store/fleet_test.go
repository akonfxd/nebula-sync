package store

import (
	"encoding/json"
	"testing"
	"time"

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

// A failed poll is recorded without touching what was last seen, so the
// member's records stay in the merge while it is reported down.
func TestStore_MarkClusterMemberUnreachable_recordsWhyAndKeepsLastSeen(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	require.Empty(t, branch.PollError, "a member nobody has polled has not failed")
	require.Nil(t, branch.PollFailedAt)

	require.NoError(t, store.MarkClusterMemberSeen(t.Context(), branch.ID, 3))
	require.NoError(t, store.MarkClusterMemberUnreachable(t.Context(), branch.ID, "connection refused"))

	down := mustMember(t, store, "branch")
	assert.Equal(t, "connection refused", down.PollError)
	require.NotNil(t, down.PollFailedAt)
	require.NotNil(t, down.LastSeenAt, "a failed poll does not forget the last answer")
	assert.Equal(t, int64(3), down.Generation)
}

// The next answer clears the failure, or a peer that came back would read as down forever.
func TestStore_MarkClusterMemberSeen_clearsAnEarlierFailedPoll(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	require.NoError(t, store.MarkClusterMemberUnreachable(t.Context(), branch.ID, "connection refused"))
	require.NoError(t, store.MarkClusterMemberSeen(t.Context(), branch.ID, 4))

	back := mustMember(t, store, "branch")
	assert.Empty(t, back.PollError)
	assert.Nil(t, back.PollFailedAt)
}

func TestStore_MarkClusterMemberUnreachable_refusesAMemberThatIsNotThere(t *testing.T) {
	store := namedStore(t, "hq")

	err := store.MarkClusterMemberUnreachable(t.Context(), 404, "gone")

	assert.ErrorIs(t, err, ErrMemberNotFound)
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

// The accept half of a cluster profile. Scope says what a peer may read here;
// accept says what this instance takes back, and the peer has no say in it.
func TestStore_CreateClusterMember_acceptsEveryKindUntilSomebodyNarrowsIt(t *testing.T) {
	store := namedStore(t, "hq")

	member, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	assert.Equal(t, cluster.FullScope(), member.Accept)
}

func TestStore_ClusterMergeInput_leavesOutAMemberTheKindIsNotAcceptedFrom(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	require.NoError(t, store.SaveClusterContribution(t.Context(), branch.ID,
		cluster.KindHosts, 1, []string{"10.0.0.9 nas.branch.lan"}))
	require.NoError(t, store.SaveClusterContribution(t.Context(), branch.ID,
		cluster.KindCNAMERecords, 1, []string{"www.branch.lan,nas.branch.lan"}))

	_, err = store.UpdateClusterMember(t.Context(), branch.ID, MemberInput{
		Name: "branch", URL: branch.URL, Accept: ptr(cluster.Scope{cluster.KindCNAMERecords}),
		Enabled: true,
	})
	require.NoError(t, err)

	hosts, err := store.ClusterMergeInput(t.Context(), cluster.KindHosts)
	require.NoError(t, err)

	for _, contribution := range hosts {
		assert.NotEqual(t, "branch", contribution.Member)
	}

	// The same member, the same poll, the kind it is still accepted for.
	cnames, err := store.ClusterMergeInput(t.Context(), cluster.KindCNAMERecords)
	require.NoError(t, err)

	require.Len(t, cnames, 2, "this instance and the member it still accepts that kind from")
	assert.Equal(t, "branch", cnames[1].Member)
	assert.Equal(t, []string{"www.branch.lan,nas.branch.lan"}, cnames[1].Values)
}

// Accept applies to peers, never to this instance. A site that stopped
// accepting its own records would publish them to the cluster and then delete
// them from its own Pi-hole on the next apply.
func TestStore_ClusterMergeInput_acceptNeverFiltersThisInstance(t *testing.T) {
	store := namedStore(t, "hq")

	require.NoError(t, store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	self := mustMember(t, store, "hq")
	_, err := store.UpdateClusterMember(t.Context(), self.ID, MemberInput{
		Name: "hq", URL: self.URL, Accept: ptr(cluster.Scope{}), IsSelf: true, Enabled: true,
	})
	require.NoError(t, err)

	contributions, err := store.ClusterMergeInput(t.Context(), cluster.KindHosts)
	require.NoError(t, err)

	require.Len(t, contributions, 1)
	assert.Equal(t, []string{"10.0.0.1 nas.hq.lan"}, contributions[0].Values)
}

func TestStore_UpdateClusterMember_keepsTheStoredAcceptWhenNoneIsAskedFor(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	narrowed, err := store.UpdateClusterMember(t.Context(), branch.ID, MemberInput{
		Name: "branch", URL: branch.URL, Accept: ptr(cluster.Scope{cluster.KindHosts}), Enabled: true,
	})
	require.NoError(t, err)
	assert.Equal(t, cluster.Scope{cluster.KindHosts}, narrowed.Accept)

	renamed, err := store.UpdateClusterMember(t.Context(), branch.ID, MemberInput{
		Name: "branch-office", URL: branch.URL, Enabled: true,
	})
	require.NoError(t, err)
	assert.Equal(t, cluster.Scope{cluster.KindHosts}, renamed.Accept,
		"renaming a member is not a change of what it is accepted for")
}

func TestStore_UpdateClusterMember_refusesAnAcceptItDoesNotKnow(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	_, err = store.UpdateClusterMember(t.Context(), branch.ID, MemberInput{
		Name: "branch", URL: branch.URL, Accept: ptr(cluster.Scope{cluster.Kind("blocklists")}),
		Enabled: true,
	})

	assert.ErrorIs(t, err, ErrInvalidKind)
}

// The migration gives the column a literal default, because a row written
// before the column existed has to keep accepting everything. That literal and
// FullScope have to stay the same list.
func TestClusterProfileMigration_defaultsToTheWholeOfFullScope(t *testing.T) {
	payload, err := json.Marshal(cluster.FullScope())
	require.NoError(t, err)

	migration, err := migrationsFS.ReadFile("migrations/sqlite/0005_cluster_profile.sql")
	require.NoError(t, err)

	assert.Contains(t, string(migration), "DEFAULT '"+string(payload)+"'")
}

func TestStore_ClusterStaleAfter_defaultsToSixHours(t *testing.T) {
	store := namedStore(t, "hq")

	after, err := store.ClusterStaleAfter(t.Context())
	require.NoError(t, err)
	assert.Equal(t, DefaultStaleAfter, after)
}

func TestStore_SetClusterStaleAfter(t *testing.T) {
	store := namedStore(t, "hq")

	require.NoError(t, store.SetClusterStaleAfter(t.Context(), 30*time.Minute))

	after, err := store.ClusterStaleAfter(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 30*time.Minute, after)
}

// Zero would mean every member is always stale, which is a label nobody can
// read. Rounding to zero does the same, so the check is on the minutes stored.
func TestStore_SetClusterStaleAfter_refusesLessThanAMinute(t *testing.T) {
	store := namedStore(t, "hq")

	require.ErrorIs(t, store.SetClusterStaleAfter(t.Context(), 0), ErrStaleAfter)
	require.ErrorIs(t, store.SetClusterStaleAfter(t.Context(), 59*time.Second), ErrStaleAfter)

	after, err := store.ClusterStaleAfter(t.Context())
	require.NoError(t, err)
	assert.Equal(t, DefaultStaleAfter, after, "a refused write changed nothing")
}
