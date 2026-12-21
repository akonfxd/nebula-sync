package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApply_keepsARecordSomebodyAddedOnThePiHole(t *testing.T) {
	result := Apply(KindHosts,
		[]string{"192.168.0.5 nas.hq.lan", "192.168.0.99 byhand.hq.lan"},
		[]string{"192.168.0.5 nas.hq.lan"},
		[]string{"192.168.0.5 nas.hq.lan", "10.0.1.5 nas.branch.lan"},
	)

	assert.Equal(t, []string{
		"192.168.0.99 byhand.hq.lan",
		"192.168.0.5 nas.hq.lan",
		"10.0.1.5 nas.branch.lan",
	}, result.Final)
	assert.True(t, result.Changed)
	assert.Empty(t, result.Drift)
}

func TestApply_removesWhatThisMemberNoLongerPublishes(t *testing.T) {
	result := Apply(KindHosts,
		[]string{"192.168.0.5 nas.hq.lan", "192.168.0.10 printer.hq.lan"},
		[]string{"192.168.0.5 nas.hq.lan", "192.168.0.10 printer.hq.lan"},
		[]string{"192.168.0.5 nas.hq.lan"},
	)

	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan"}, result.Final)
	assert.True(t, result.Changed)
}

func TestApply_neverResurrectsARecordItDoesNotOwn(t *testing.T) {
	result := Apply(KindHosts,
		[]string{"192.168.0.5 nas.hq.lan"},
		[]string{"192.168.0.5 nas.hq.lan"},
		[]string{"192.168.0.5 nas.hq.lan"},
	)

	assert.NotContains(t, result.Final, "192.168.0.99 deleted.hq.lan")
	assert.False(t, result.Changed)
}

func TestApply_revertsALocalEditOfAnOwnedRecordAndReportsIt(t *testing.T) {
	result := Apply(KindHosts,
		[]string{"192.168.0.77 nas.hq.lan"},
		[]string{"192.168.0.5 nas.hq.lan"},
		[]string{"192.168.0.5 nas.hq.lan"},
	)

	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan"}, result.Final)
	assert.True(t, result.Changed)
	require.Len(t, result.Drift, 1)
	assert.Equal(t, Drift{
		Kind:    KindHosts,
		Name:    "nas.hq.lan",
		Local:   "192.168.0.77 nas.hq.lan",
		Cluster: "192.168.0.5 nas.hq.lan",
	}, result.Drift[0])
}

// A record that is on the Pi-hole and in the merged set, with no footprint
// behind it, is the same record reached from both sides. That happens on the
// first run after a site joins a cluster that already publishes one of its
// names, and after a database is restored without its footprint.
//
// Read as drift it would be dropped from the foreign half and skipped by the
// merged half as already taken, leaving an empty array: the record would be
// deleted on one run and written back on the next, for ever. The second
// assertion is the one that catches that - a no-op cannot flap.
func TestApply_adoptsARecordThatIsAlreadyOnThePiHole(t *testing.T) {
	record := "192.168.0.5 nas.hq.lan"

	result := Apply(KindHosts, []string{record}, nil, []string{record})

	assert.Equal(t, []string{record}, result.Final)
	assert.False(t, result.Changed, "the array is already right, writing it would reload FTL for nothing")
	assert.Empty(t, result.Drift, "a record arrived at from both sides was not edited by anybody")
	assert.Equal(t, []string{record}, result.Footprint, "and it is owned from now on")
}

// The same thing where the local record genuinely differs is still drift. The
// adoption above must not become a blanket exemption for any record claiming a
// name the cluster claims.
func TestApply_stillRevertsALocalEditThatSharesOnlyAName(t *testing.T) {
	result := Apply(KindHosts,
		[]string{"192.168.0.77 nas.hq.lan"},
		nil,
		[]string{"192.168.0.5 nas.hq.lan"},
	)

	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan"}, result.Final)
	require.Len(t, result.Drift, 1)
	assert.Equal(t, "192.168.0.77 nas.hq.lan", result.Drift[0].Local)
}

func TestApply_isANoOpWhenNothingDiffers(t *testing.T) {
	current := []string{"192.168.0.5 nas.hq.lan", "10.0.1.5 nas.branch.lan"}

	result := Apply(KindHosts, current, current, current)

	assert.False(t, result.Changed)
}

func TestApply_doesNotRewriteMerelyToReorder(t *testing.T) {
	result := Apply(KindHosts,
		[]string{"10.0.1.5 nas.branch.lan", "192.168.0.5 nas.hq.lan"},
		[]string{"10.0.1.5 nas.branch.lan", "192.168.0.5 nas.hq.lan"},
		[]string{"192.168.0.5 nas.hq.lan", "10.0.1.5 nas.branch.lan"},
	)

	assert.False(t, result.Changed)
}

func TestApply_footprintIsWhatTheClusterOwnsNotWhatWasWritten(t *testing.T) {
	result := Apply(KindHosts,
		[]string{"192.168.0.99 byhand.hq.lan"},
		nil,
		[]string{"192.168.0.5 nas.hq.lan"},
	)

	assert.Contains(t, result.Final, "192.168.0.99 byhand.hq.lan")
	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan"}, result.Footprint)
	assert.NotContains(t, result.Footprint, "192.168.0.99 byhand.hq.lan")
}

func TestApply_adoptingTheFinalSetAsFootprintWouldMakeRecordsImmortal(t *testing.T) {
	byHand := "192.168.0.99 byhand.hq.lan"

	first := Apply(KindHosts, []string{byHand}, nil, []string{"192.168.0.5 nas.hq.lan"})

	correct := Apply(KindHosts, first.Final, first.Footprint, nil)
	assert.Equal(t, []string{byHand}, correct.Final)

	wrong := Apply(KindHosts, first.Final, first.Final, nil)
	assert.Empty(t, wrong.Final)
}

func TestApply_twoRoundsPropagateADeletionAndLeaveForeignRecordsAlone(t *testing.T) {
	onPiHole := []string{"192.168.0.99 byhand.hq.lan"}
	var footprint []string

	merged, _ := Merge(KindHosts, []Contribution{
		{Member: "hq", Values: []string{"192.168.0.5 nas.hq.lan"}},
		{Member: "branch", Values: []string{"10.0.1.5 nas.branch.lan"}},
	})

	first := Apply(KindHosts, onPiHole, footprint, merged)
	require.True(t, first.Changed)
	onPiHole, footprint = first.Final, first.Footprint
	assert.Len(t, onPiHole, 3)

	merged, _ = Merge(KindHosts, []Contribution{
		{Member: "hq", Values: []string{"192.168.0.5 nas.hq.lan"}},
	})

	second := Apply(KindHosts, onPiHole, footprint, merged)
	require.True(t, second.Changed)

	assert.Equal(t, []string{"192.168.0.99 byhand.hq.lan", "192.168.0.5 nas.hq.lan"}, second.Final)
	assert.NotContains(t, second.Final, "10.0.1.5 nas.branch.lan")
}

func TestApply_handlesTheCnameKindToo(t *testing.T) {
	result := Apply(KindCNAMERecords,
		[]string{"old.hq.lan,target.hq.lan"},
		[]string{"old.hq.lan,target.hq.lan"},
		[]string{"new.hq.lan,target.hq.lan"},
	)

	assert.Equal(t, []string{"new.hq.lan,target.hq.lan"}, result.Final)
	assert.True(t, result.Changed)
}
