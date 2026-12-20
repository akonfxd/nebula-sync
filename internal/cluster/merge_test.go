package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKind_Names_readsEveryNameOnAHostRecord(t *testing.T) {
	assert.Equal(t, []string{"nas", "nas.hq.lan"}, KindHosts.Names("192.168.0.5 nas nas.hq.lan"))
}

func TestKind_Names_foldsCase(t *testing.T) {
	assert.Equal(t, []string{"nas.hq.lan"}, KindHosts.Names("192.168.0.5 NAS.HQ.Lan"))
	assert.Equal(t, []string{"alias.hq.lan"}, KindCNAMERecords.Names("Alias.HQ.lan,target.hq.lan"))
}

func TestKind_Names_rejectsRecordsNobodyCanOwn(t *testing.T) {
	assert.Empty(t, KindHosts.Names("192.168.0.5"))
	assert.Empty(t, KindHosts.Names(""))
	assert.Empty(t, KindCNAMERecords.Names("alias"))
	assert.Empty(t, KindCNAMERecords.Names("alias,"))
	assert.Empty(t, Kind("nonsense").Names("192.168.0.5 nas"))
}

func TestMerge_unionsEveryMember(t *testing.T) {
	merged, conflicts := Merge(KindHosts, []Contribution{
		{Member: "hq", Values: []string{"192.168.0.5 nas.hq.lan", "192.168.0.10 printer.hq.lan"}},
		{Member: "branch", Values: []string{"10.0.1.5 nas.branch.lan"}},
		{Member: "home", Values: []string{"192.168.1.5 nas.home.lan"}},
	})

	assert.Empty(t, conflicts)
	assert.Equal(t, []string{
		"192.168.0.5 nas.hq.lan",
		"192.168.0.10 printer.hq.lan",
		"10.0.1.5 nas.branch.lan",
		"192.168.1.5 nas.home.lan",
	}, merged)
}

func TestMerge_collapsesTheIdenticalRecordWithoutAConflict(t *testing.T) {
	merged, conflicts := Merge(KindHosts, []Contribution{
		{Member: "hq", Values: []string{"192.168.0.5 nas.lan"}},
		{Member: "branch", Values: []string{"192.168.0.5 nas.lan"}},
	})

	assert.Empty(t, conflicts)
	assert.Equal(t, []string{"192.168.0.5 nas.lan"}, merged)
}

func TestMerge_firstMemberKeepsAContestedName(t *testing.T) {
	merged, conflicts := Merge(KindHosts, []Contribution{
		{Member: "hq", Values: []string{"192.168.0.5 nas.lan"}},
		{Member: "home", Values: []string{"192.168.1.5 nas.lan"}},
	})

	assert.Equal(t, []string{"192.168.0.5 nas.lan"}, merged)
	require.Len(t, conflicts, 1)
	assert.Equal(t, Conflict{
		Kind:    KindHosts,
		Name:    "nas.lan",
		Winner:  "hq",
		Loser:   "home",
		Kept:    "192.168.0.5 nas.lan",
		Dropped: "192.168.1.5 nas.lan",
	}, conflicts[0])
}

func TestMerge_aPartialOverlapIsStillAConflict(t *testing.T) {
	merged, conflicts := Merge(KindHosts, []Contribution{
		{Member: "hq", Values: []string{"192.168.0.5 nas nas.hq.lan"}},
		{Member: "home", Values: []string{"192.168.1.5 nas backup.home.lan"}},
	})

	assert.Equal(t, []string{"192.168.0.5 nas nas.hq.lan"}, merged)
	require.Len(t, conflicts, 1)
	assert.Equal(t, "nas", conflicts[0].Name)
}

func TestMerge_priorityOrderDecidesNotMapIteration(t *testing.T) {
	contributions := []Contribution{
		{Member: "home", Values: []string{"192.168.1.5 nas.lan"}},
		{Member: "hq", Values: []string{"192.168.0.5 nas.lan"}},
	}

	for range 20 {
		merged, conflicts := Merge(KindHosts, contributions)

		assert.Equal(t, []string{"192.168.1.5 nas.lan"}, merged)
		require.Len(t, conflicts, 1)
		assert.Equal(t, "home", conflicts[0].Winner)
	}
}

func TestMerge_skipsRecordsItCannotRead(t *testing.T) {
	merged, conflicts := Merge(KindHosts, []Contribution{
		{Member: "hq", Values: []string{"192.168.0.5", "", "192.168.0.5 nas.lan"}},
	})

	assert.Empty(t, conflicts)
	assert.Equal(t, []string{"192.168.0.5 nas.lan"}, merged)
}

func TestMerge_aShrinkingContributionDeletesWithoutATombstone(t *testing.T) {
	before, _ := Merge(KindHosts, []Contribution{
		{Member: "hq", Generation: 1, Values: []string{"192.168.0.5 nas.hq.lan", "192.168.0.10 printer.hq.lan"}},
	})
	after, _ := Merge(KindHosts, []Contribution{
		{Member: "hq", Generation: 2, Values: []string{"192.168.0.5 nas.hq.lan"}},
	})

	assert.Len(t, before, 2)
	assert.Equal(t, []string{"192.168.0.5 nas.hq.lan"}, after)
}
