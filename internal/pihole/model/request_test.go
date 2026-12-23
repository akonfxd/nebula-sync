package model

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pinning answers detailed=true for a replica that pins dns.hosts and dns.rateLimit.count.
const pinning = `{"config": {
  "dns": {
    "hosts":     {"value": [], "flags": {"env_var": true}},
    "upstreams": {"value": [], "flags": {"env_var": false}},
    "rateLimit": {
      "count":    {"value": 1000, "flags": {"env_var": true}},
      "interval": {"value": 60,   "flags": {"env_var": false}}
    }
  },
  "ntp": {"ipv4": {"active": {"value": true, "flags": {"env_var": true}}}}
}}`

func pinningDetails(t *testing.T) *ConfigDetails {
	t.Helper()

	var details ConfigDetails
	require.NoError(t, json.Unmarshal([]byte(pinning), &details))

	return &details
}

func fullRequest() *PatchConfigRequest {
	return &PatchConfigRequest{Config: PatchConfig{
		DNS: map[string]any{
			"hosts":     []any{"10.0.0.1 nas.lan"},
			"upstreams": []any{"9.9.9.9"},
			"rateLimit": map[string]any{"count": 50, "interval": 30},
		},
		NTP:  map[string]any{"ipv4": map[string]any{"active": false}},
		Misc: map[string]any{"etc_dnsmasq_d": false},
	}}
}

// FTL refuses a whole PATCH over one pinned key that would change, so every pinned key has to go.
func TestPatchConfigRequest_WithoutPinned_dropsEveryPinnedKeyAndKeepsTheRest(t *testing.T) {
	request, dropped := fullRequest().WithoutPinned(pinningDetails(t))

	assert.Equal(t, []string{"dns.hosts", "dns.rateLimit.count", "ntp.ipv4.active"}, dropped)
	assert.Equal(t, map[string]any{
		"upstreams": []any{"9.9.9.9"},
		"rateLimit": map[string]any{"interval": 30},
	}, request.Config.DNS)
	assert.Nil(t, request.Config.NTP, "a section left with nothing to write is not written")
	assert.Equal(t, map[string]any{"etc_dnsmasq_d": false}, request.Config.Misc, "not pinned, not touched")
}

// The primary's response is shared by every replica of a run; one replica's pins must not reach the next.
func TestPatchConfigRequest_WithoutPinned_leavesTheOriginalRequestAlone(t *testing.T) {
	original := fullRequest()

	_, _ = original.WithoutPinned(pinningDetails(t))

	assert.Equal(t, fullRequest(), original)
}

// A Pi-hole that did not answer in detail pins nothing, which is what the sync did before.
func TestPatchConfigRequest_WithoutPinned_writesEverythingWithoutDetails(t *testing.T) {
	request, dropped := fullRequest().WithoutPinned(nil)

	assert.Empty(t, dropped)
	assert.Equal(t, fullRequest(), request)

	request, dropped = fullRequest().WithoutPinned(&ConfigDetails{Config: map[string]any{
		"dns": map[string]any{"hosts": []any{"bare value, no flags"}},
	}})

	assert.Empty(t, dropped)
	assert.Equal(t, fullRequest(), request)
}

// An empty subsection the profile asked for is still sent; only one emptied by pins disappears.
func TestPatchConfigRequest_WithoutPinned_keepsAnEmptySubsectionItWasGiven(t *testing.T) {
	request := &PatchConfigRequest{Config: PatchConfig{DNS: map[string]any{"cache": map[string]any{}}}}

	kept, dropped := request.WithoutPinned(pinningDetails(t))

	assert.Empty(t, dropped)
	assert.Equal(t, map[string]any{"cache": map[string]any{}}, kept.Config.DNS)
}
