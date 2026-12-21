package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScope_FullScopeCoversEveryKind(t *testing.T) {
	scope := FullScope()

	for _, kind := range Kinds() {
		assert.True(t, scope.Allows(kind), "full scope should allow %s", kind)
	}
}

func TestScope_FullScopeCannotBeMutatedThroughKinds(t *testing.T) {
	scope := FullScope()
	scope[0] = "tampered"

	assert.True(t, FullScope().Allows(KindHosts),
		"a caller that edited one full scope must not have edited the next one")
}

// An empty grant has to mean nothing rather than everything. The opposite
// reading would make a credential that was narrowed to zero kinds the most
// powerful one in the cluster.
func TestScope_AnEmptyScopeAllowsNothing(t *testing.T) {
	assert.False(t, Scope{}.Allows(KindHosts))
	assert.False(t, Scope(nil).Allows(KindCNAMERecords))
}

func TestScope_AllowsOnlyWhatItNames(t *testing.T) {
	scope := Scope{KindHosts}

	assert.True(t, scope.Allows(KindHosts))
	assert.False(t, scope.Allows(KindCNAMERecords))
}

func TestScope_NormalizeDropsDuplicatesAndOrdersByKinds(t *testing.T) {
	normalized, ok := Scope{KindCNAMERecords, KindHosts, KindHosts}.Normalize()

	require.True(t, ok)
	assert.Equal(t, Scope{KindHosts, KindCNAMERecords}, normalized)
}

func TestScope_NormalizeRefusesAnUnknownKind(t *testing.T) {
	_, ok := Scope{KindHosts, "regex"}.Normalize()

	assert.False(t, ok, "an unsupported kind must be refused, not silently dropped")
}

// Stored as json, a nil slice becomes null and an empty one becomes [].
// Normalize returns the second so that nothing downstream has to tell an
// absent grant from an empty one.
func TestScope_NormalizeTurnsNilIntoAnEmptyScope(t *testing.T) {
	normalized, ok := Scope(nil).Normalize()

	require.True(t, ok)
	assert.NotNil(t, normalized)
	assert.Empty(t, normalized)
}
