package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tied is hq and branch at the same priority, both claiming app.lan; hq comes first, as self does.
func tied() []Contribution {
	return []Contribution{
		{Member: "hq", Priority: 5, Values: []string{"10.0.0.10 app.lan", "10.0.0.30 wiki.hq.lan"}},
		{Member: "branch", Priority: 5, Values: []string{"10.0.0.20 app.lan", "10.0.1.5 nas.branch.lan"}},
	}
}

// Undecided, a tie keeps the order Merge always used, and says it is a tie.
func TestResolve_anUndecidedTieKeepsMergeOrderAndIsMarked(t *testing.T) {
	merged, conflicts := Resolve(KindHosts, tied(), nil)

	assert.Contains(t, merged, "10.0.0.10 app.lan")
	require.Len(t, conflicts, 1)
	assert.Equal(t, "hq", conflicts[0].Winner)
	assert.True(t, conflicts[0].Tie)
	assert.False(t, conflicts[0].Decided)
}

// The administrator's choice wins the name, and only that name: everything else stays where it was.
func TestResolve_aDecisionSettlesTheTieForThatNameOnly(t *testing.T) {
	merged, conflicts := Resolve(KindHosts, tied(), Decisions{"app.lan": "branch"})

	assert.ElementsMatch(t, []string{"10.0.0.20 app.lan", "10.0.0.30 wiki.hq.lan", "10.0.1.5 nas.branch.lan"}, merged)
	require.Len(t, conflicts, 1)
	assert.Equal(t, "branch", conflicts[0].Winner)
	assert.Equal(t, "10.0.0.20 app.lan", conflicts[0].Kept)
	assert.Equal(t, "10.0.0.10 app.lan", conflicts[0].Dropped)
	assert.True(t, conflicts[0].Tie)
	assert.True(t, conflicts[0].Decided)
}

// A decision breaks ties; it is not a priority, and a higher priority still wins.
func TestResolve_aDecisionNeverBeatsAHigherPriority(t *testing.T) {
	contributions := tied()
	contributions[0].Priority = 10

	merged, conflicts := Resolve(KindHosts, contributions, Decisions{"app.lan": "branch"})

	assert.Contains(t, merged, "10.0.0.10 app.lan")
	require.Len(t, conflicts, 1)
	assert.Equal(t, "hq", conflicts[0].Winner)
	assert.False(t, conflicts[0].Tie)
	assert.False(t, conflicts[0].Decided)
}

// A choice for a member that no longer claims the name answers nothing, so the tie asks again.
func TestResolve_aDecisionForAMemberThatDroppedTheNameLeavesTheTieOpen(t *testing.T) {
	contributions := []Contribution{
		{Member: "hq", Priority: 0, Values: []string{"10.0.0.10 app.lan"}},
		{Member: "branch", Priority: 0, Values: []string{"10.0.0.20 app.lan"}},
		{Member: "lab", Priority: 0, Values: []string{"10.0.0.40 other.lan"}},
	}

	_, conflicts := Resolve(KindHosts, contributions, Decisions{"app.lan": "lab"})

	require.Len(t, conflicts, 1)
	assert.Equal(t, "hq", conflicts[0].Winner)
	assert.True(t, conflicts[0].Tie)
	assert.False(t, conflicts[0].Decided)
}

// The order across priority groups is Merge's precondition, so reordering must stay inside a group.
func TestResolve_keepsEveryGroupInPriorityOrder(t *testing.T) {
	contributions := []Contribution{
		{Member: "top", Priority: 9, Values: []string{"10.0.0.1 app.lan"}},
		{Member: "hq", Priority: 5, Values: []string{"10.0.0.10 app.lan"}},
		{Member: "branch", Priority: 5, Values: []string{"10.0.0.20 app.lan"}},
	}

	merged, conflicts := Resolve(KindHosts, contributions, Decisions{"app.lan": "branch"})

	assert.Equal(t, []string{"10.0.0.1 app.lan"}, merged)
	require.Len(t, conflicts, 2)

	for _, conflict := range conflicts {
		assert.Equal(t, "top", conflict.Winner)
		assert.False(t, conflict.Tie, "losing to a higher priority is not a tie")
	}
}

// A multi-name record decided on one of its names moves whole: a record cannot be split.
func TestResolve_movesAWholeRecordWhenOneOfItsNamesIsDecided(t *testing.T) {
	contributions := []Contribution{
		{Member: "hq", Values: []string{"10.0.0.10 app.lan"}},
		{Member: "branch", Values: []string{"10.0.0.20 app.lan app"}},
	}

	merged, _ := Resolve(KindHosts, contributions, Decisions{"app.lan": "branch"})

	assert.Equal(t, []string{"10.0.0.20 app.lan app"}, merged)
}

func TestResolve_withoutDecisionsIsMerge(t *testing.T) {
	merged, _ := Resolve(KindHosts, tied(), Decisions{})
	plain, _ := Merge(KindHosts, tied())

	assert.Equal(t, plain, merged)
}
