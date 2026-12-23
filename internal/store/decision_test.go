package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

func TestStore_ClusterDecisions_areKeptPerKindAndReplaced(t *testing.T) {
	store := namedStore(t, "hq")

	require.NoError(t, store.SetClusterDecision(t.Context(), cluster.KindHosts, "App.LAN", "branch"))
	require.NoError(t, store.SetClusterDecision(t.Context(), cluster.KindHosts, "app.lan", "hq"))

	decisions, err := store.ClusterDecisions(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Equal(t, cluster.Decisions{"app.lan": "hq"}, decisions, "one answer per name, the latest, in Names' case")

	cnames, err := store.ClusterDecisions(t.Context(), cluster.KindCNAMERecords)
	require.NoError(t, err)
	assert.Empty(t, cnames)
}

func TestStore_DeleteClusterDecision_asksTheTieAgain(t *testing.T) {
	store := namedStore(t, "hq")

	require.NoError(t, store.SetClusterDecision(t.Context(), cluster.KindHosts, "app.lan", "branch"))
	require.NoError(t, store.DeleteClusterDecision(t.Context(), cluster.KindHosts, "app.lan"))

	decisions, err := store.ClusterDecisions(t.Context(), cluster.KindHosts)
	require.NoError(t, err)
	assert.Empty(t, decisions)

	assert.ErrorIs(t, store.DeleteClusterDecision(t.Context(), cluster.KindHosts, "app.lan"), ErrDecisionNotFound)
}

func TestStore_SetClusterDecision_refusesAnEmptyAnswer(t *testing.T) {
	store := namedStore(t, "hq")

	require.ErrorIs(t, store.SetClusterDecision(t.Context(), cluster.KindHosts, " ", "branch"), ErrDecisionName)
	require.ErrorIs(t, store.SetClusterDecision(t.Context(), cluster.KindHosts, "app.lan", ""), ErrDecisionName)
	assert.ErrorIs(t, store.SetClusterDecision(t.Context(), "nonsense", "app.lan", "hq"), ErrInvalidKind)
}

// Each apply says what is waiting now: new records join, gone ones leave, the rest keep their history.
func TestStore_SaveClusterLocalRecords_tracksWhatThePrimaryHoldsNow(t *testing.T) {
	store := namedStore(t, "hq")
	ctx := t.Context()

	require.NoError(t, store.SaveClusterLocalRecords(ctx, cluster.KindHosts,
		[]string{"10.0.0.5 printer.lan", "10.0.0.6 tv.lan"}))
	require.NoError(t, store.DismissClusterLocalRecord(ctx, cluster.KindHosts, "10.0.0.6 tv.lan"))

	first, err := store.ClusterLocalRecords(ctx)
	require.NoError(t, err)
	require.Len(t, first, 2)

	require.NoError(t, store.SaveClusterLocalRecords(ctx, cluster.KindHosts,
		[]string{"10.0.0.6 tv.lan", "10.0.0.7 nas.lan"}))

	records, err := store.ClusterLocalRecords(ctx)
	require.NoError(t, err)

	byValue := map[string]LocalRecord{}
	for _, record := range records {
		byValue[record.Value] = record
	}

	assert.NotContains(t, byValue, "10.0.0.5 printer.lan", "removed from the primary, so it stops asking")
	assert.Contains(t, byValue, "10.0.0.7 nas.lan")
	assert.True(t, byValue["10.0.0.6 tv.lan"].Dismissed, "a dismissal outlives the next apply")
	assert.Equal(t, first[1].FirstSeenAt, byValue["10.0.0.6 tv.lan"].FirstSeenAt)
}

// One kind's apply must not clear another kind's waiting records.
func TestStore_SaveClusterLocalRecords_leavesOtherKindsAlone(t *testing.T) {
	store := namedStore(t, "hq")
	ctx := t.Context()

	require.NoError(t, store.SaveClusterLocalRecords(ctx, cluster.KindCNAMERecords, []string{"tv.lan,tv.box.lan"}))
	require.NoError(t, store.SaveClusterLocalRecords(ctx, cluster.KindHosts, nil))

	records, err := store.ClusterLocalRecords(ctx)
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, cluster.KindCNAMERecords, records[0].Kind)
}

func TestStore_DismissClusterLocalRecord_refusesARecordNotWaiting(t *testing.T) {
	store := namedStore(t, "hq")

	assert.ErrorIs(t, store.DismissClusterLocalRecord(t.Context(), cluster.KindHosts, "10.0.0.5 x.lan"), ErrLocalRecordNotFound)
}

// The merge input carries each member's priority, or Resolve could not tell a tie from a loss.
func TestStore_ClusterMergeInput_carriesEachMembersPriority(t *testing.T) {
	store := namedStore(t, "hq")
	ctx := t.Context()

	input := peerInput("branch")
	input.Priority = 7
	_, err := store.CreateClusterMember(ctx, input)
	require.NoError(t, err)

	branch := mustMember(t, store, "branch")
	require.NoError(t, store.SaveClusterContribution(ctx, branch.ID, cluster.KindHosts, 1, []string{"10.0.0.5 nas.branch.lan"}))

	contributions, err := store.ClusterMergeInput(ctx, cluster.KindHosts)
	require.NoError(t, err)

	priorities := map[string]int{}
	for _, contribution := range contributions {
		priorities[contribution.Member] = contribution.Priority
	}

	assert.Equal(t, 7, priorities["branch"])
	assert.Equal(t, 0, priorities["hq"])
}
