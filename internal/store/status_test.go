package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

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

func conflictEvent(name, loser string) Event {
	return Event{
		Type:    EventConflict,
		Kind:    cluster.KindHosts,
		Name:    name,
		Winner:  "hq",
		Loser:   loser,
		Kept:    "10.0.0.1 " + name,
		Dropped: "10.9.9.9 " + name,
	}
}

// A status is a fact about another site, so unlike a conflict it cannot be
// recomputed here: it is stored as it arrived and read back the same.
func TestStore_ClusterMemberStatus_roundTripsWhatThePeerReported(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	ran := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)

	require.NoError(t, store.SaveClusterMemberStatus(t.Context(), MemberStatus{
		MemberID:   branch.ID,
		Version:    "0.12.1",
		Generation: 7,
		Peers:      2,
		Published:  counts(holding(cluster.KindHosts, 4)),
		Run: &MemberRun{
			At:       ran,
			Duration: 1500 * time.Millisecond,
			Source:   SourceSchedule,
			Success:  false,
			Error:    "sync configs: replica refused",
			Replicas: 3,
			Failed:   1,
		},
	}))

	statuses, err := store.ClusterMemberStatuses(t.Context())
	require.NoError(t, err)

	stored, found := statuses[branch.ID]
	require.True(t, found)
	assert.Equal(t, "0.12.1", stored.Version)
	assert.Equal(t, int64(7), stored.Generation)
	assert.Equal(t, 2, stored.Peers)
	assert.Equal(t, counts(holding(cluster.KindHosts, 4)), stored.Published)
	assert.False(t, stored.ReceivedAt.IsZero(), "received_at is this instance's clock, not the peer's")

	require.NotNil(t, stored.Run)
	assert.Equal(t, ran, stored.Run.At.UTC())
	assert.Equal(t, 1500*time.Millisecond, stored.Run.Duration)
	assert.Equal(t, SourceSchedule, stored.Run.Source)
	assert.False(t, stored.Run.Success)
	assert.Equal(t, "sync configs: replica refused", stored.Run.Error)
	assert.Equal(t, 3, stored.Run.Replicas)
	assert.Equal(t, 1, stored.Run.Failed)
}

// A site with no primary of its own never finishes a sync, and reporting that
// as a run at the epoch would show a failure that never happened.
func TestStore_ClusterMemberStatus_tellsNoRunFromAFailedOne(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")

	require.NoError(t, store.SaveClusterMemberStatus(t.Context(), MemberStatus{
		MemberID: branch.ID,
		Version:  "0.12.1",
	}))

	statuses, err := store.ClusterMemberStatuses(t.Context())
	require.NoError(t, err)

	stored := statuses[branch.ID]
	assert.Nil(t, stored.Run, "a site that has never run reports no run at all")
	assert.Equal(t, counts(), stored.Published, "an empty map, never null")
}

// The row is replaced whole, the way a contribution is: a status is the peer's
// current answer and there is nothing to merge it with.
func TestStore_SaveClusterMemberStatus_replacesTheRowWhole(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")

	require.NoError(t, store.SaveClusterMemberStatus(t.Context(), MemberStatus{
		MemberID: branch.ID,
		Version:  "0.12.0",
		Run:      &MemberRun{At: time.Now().UTC(), Success: false, Error: "it broke"},
	}))
	require.NoError(t, store.SaveClusterMemberStatus(t.Context(), MemberStatus{
		MemberID: branch.ID,
		Version:  "0.12.1",
	}))

	statuses, err := store.ClusterMemberStatuses(t.Context())
	require.NoError(t, err)

	stored := statuses[branch.ID]
	assert.Equal(t, "0.12.1", stored.Version)
	assert.Nil(t, stored.Run, "the earlier failure is gone, not remembered alongside the new answer")
}

func TestStore_SaveClusterMemberStatus_refusesAMemberThatIsNotThere(t *testing.T) {
	store := namedStore(t, "hq")

	err := store.SaveClusterMemberStatus(t.Context(), MemberStatus{MemberID: 4321, Version: "0.12.1"})

	require.ErrorIs(t, err, ErrMemberNotFound)
}

// Revoking a member takes its status with it, so a revoked site cannot go on
// appearing on the dashboard with whatever it last said.
func TestStore_DeleteClusterMember_takesTheStatusWithIt(t *testing.T) {
	store := namedStore(t, "hq")

	_, err := store.CreateClusterMember(t.Context(), peerInput("branch"))
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	require.NoError(t, store.SaveClusterMemberStatus(t.Context(),
		MemberStatus{MemberID: branch.ID, Version: "0.12.1"}))

	require.NoError(t, store.DeleteClusterMember(t.Context(), branch.ID))

	statuses, err := store.ClusterMemberStatuses(t.Context())
	require.NoError(t, err)
	assert.Empty(t, statuses)
}

// A conflict nobody resolves comes back every run. A row per run would push the
// rest of the history out within a day, so the same one counts up instead.
func TestStore_RecordClusterEvents_collapsesTheSameEventAndCountsIt(t *testing.T) {
	store := namedStore(t, "hq")

	event := conflictEvent("nas.lan", "branch")

	require.NoError(t, store.RecordClusterEvents(t.Context(), []Event{event}))
	require.NoError(t, store.RecordClusterEvents(t.Context(), []Event{event}))
	require.NoError(t, store.RecordClusterEvents(t.Context(), []Event{event}))

	events, err := store.ClusterEvents(t.Context(), 0)
	require.NoError(t, err)

	require.Len(t, events, 1)
	assert.Equal(t, int64(3), events[0].Occurrences)
	assert.Equal(t, EventConflict, events[0].Type)
	assert.Equal(t, "nas.lan", events[0].Name)
	assert.False(t, events[0].LastAt.Before(events[0].FirstAt),
		"first_at is when it started, last_at when it was seen again")
}

// A conflict whose shape changed is a different thing happening, not the same
// thing again: a new loser means a third site has joined the argument.
func TestStore_RecordClusterEvents_separatesAConflictThatChangedShape(t *testing.T) {
	store := namedStore(t, "hq")

	require.NoError(t, store.RecordClusterEvents(t.Context(), []Event{
		conflictEvent("nas.lan", "branch"),
		conflictEvent("nas.lan", "annex"),
	}))

	events, err := store.ClusterEvents(t.Context(), 0)
	require.NoError(t, err)

	require.Len(t, events, 2)
	for _, event := range events {
		assert.Equal(t, int64(1), event.Occurrences)
	}
}

func TestStore_ClusterEvents_clampsTheLimitAndClears(t *testing.T) {
	store := namedStore(t, "hq")

	stored := []Event{}
	for i := range 5 {
		stored = append(stored, conflictEvent("host"+string(rune('a'+i))+".lan", "branch"))
	}

	require.NoError(t, store.RecordClusterEvents(t.Context(), stored))

	all, err := store.ClusterEvents(t.Context(), MaxEventLimit+500)
	require.NoError(t, err)
	assert.Len(t, all, 5, "an absurd limit is clamped, not refused")

	require.NoError(t, store.ClearClusterEvents(t.Context()))

	empty, err := store.ClusterEvents(t.Context(), 0)
	require.NoError(t, err)
	assert.Empty(t, empty, "a conflict somebody has since decided otherwise can be cleared")
}

// The table has a check constraint for both columns. Catching it in Go names
// what is wrong instead of surfacing whichever error the database chose.
func TestStore_RecordClusterEvents_refusesAnEventTheTableCannotHold(t *testing.T) {
	store := namedStore(t, "hq")

	badType := conflictEvent("nas.lan", "branch")
	badType.Type = "whatever"
	require.ErrorIs(t, store.RecordClusterEvents(t.Context(), []Event{badType}), ErrInvalidEventType)

	badKind := conflictEvent("nas.lan", "branch")
	badKind.Kind = "blocklists"
	require.ErrorIs(t, store.RecordClusterEvents(t.Context(), []Event{badKind}), ErrInvalidKind)

	events, err := store.ClusterEvents(t.Context(), 0)
	require.NoError(t, err)
	assert.Empty(t, events, "the batch is one transaction, so a refused event writes nothing")
}

// A drift has no winner and no loser: what it lost to is the cluster, and the
// console reads the empty member names as exactly that.
func TestStore_RecordClusterEvents_storesADriftWithNoMemberNames(t *testing.T) {
	store := namedStore(t, "hq")

	require.NoError(t, store.RecordClusterEvents(t.Context(), []Event{{
		Type:    EventDrift,
		Kind:    cluster.KindCNAMERecords,
		Name:    "files.hq.lan",
		Kept:    "files.hq.lan,nas.hq.lan",
		Dropped: "files.hq.lan,old.hq.lan",
	}}))

	events, err := store.ClusterEvents(t.Context(), 0)
	require.NoError(t, err)

	require.Len(t, events, 1)
	assert.Equal(t, EventDrift, events[0].Type)
	assert.Empty(t, events[0].Winner)
	assert.Empty(t, events[0].Loser)
	assert.Equal(t, "files.hq.lan,nas.hq.lan", events[0].Kept)
	assert.Equal(t, "files.hq.lan,old.hq.lan", events[0].Dropped)
}
