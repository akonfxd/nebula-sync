package model

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The answer Pi-hole gives to GET /config?detailed=true, trimmed to the keys
// this program reads. Written as json rather than as a Go literal so it is
// still recognisable as the thing on the wire.
const detailedConfig = `{
  "config": {
    "dns": {
      "hosts": {
        "description": "Array of custom DNS records",
        "type": "string array",
        "value": ["10.0.0.1 nas.hq.lan"],
        "default": [],
        "modified": true,
        "flags": {"restart_dnsmasq": true, "session_reset": false, "env_var": false, "write_only": false}
      },
      "upstreams": {
        "type": "string array",
        "value": ["127.0.0.1#5335"],
        "flags": {"restart_dnsmasq": true, "session_reset": false, "env_var": true, "write_only": false}
      },
      "cache": {
        "size": {
          "type": "integer",
          "value": 10000,
          "flags": {"restart_dnsmasq": true, "session_reset": false, "env_var": false, "write_only": false}
        }
      }
    }
  }
}`

func detailsFrom(t *testing.T, payload string) *ConfigDetails {
	t.Helper()

	var details ConfigDetails
	require.NoError(t, json.Unmarshal([]byte(payload), &details))

	return &details
}

func TestConfigDetails_Value(t *testing.T) {
	details := detailsFrom(t, detailedConfig)

	value, found := details.Value("dns.hosts")
	require.True(t, found)
	assert.Equal(t, []any{"10.0.0.1 nas.hq.lan"}, value)
}

// A nested key is why Leaf walks the path instead of taking a section and a
// key: dns.cache.size is three levels deep and so are a dozen others.
func TestConfigDetails_Value_readsANestedKey(t *testing.T) {
	details := detailsFrom(t, detailedConfig)

	value, found := details.Value("dns.cache.size")
	require.True(t, found)
	assert.InEpsilon(t, 10000.0, value, 0.0001)
}

func TestConfigDetails_Value_reportsAMissingKey(t *testing.T) {
	details := detailsFrom(t, detailedConfig)

	_, found := details.Value("dns.cnameRecords")
	assert.False(t, found)

	_, found = details.Value("dhcp.active")
	assert.False(t, found)
}

// A Pi-hole that ignored the detailed parameter answers with the bare value.
// Reading that as the value rather than as a missing key is what keeps this
// working against a build that has no flags to report.
func TestConfigDetails_Value_readsAnUndetailedAnswer(t *testing.T) {
	details := detailsFrom(t, `{"config": {"dns": {"hosts": ["10.0.0.1 nas.hq.lan"]}}}`)

	value, found := details.Value("dns.hosts")
	require.True(t, found)
	assert.Equal(t, []any{"10.0.0.1 nas.hq.lan"}, value)
	assert.False(t, details.EnvPinned("dns.hosts"), "no flags means nothing is known to be pinned")
}

func TestConfigDetails_EnvPinned(t *testing.T) {
	details := detailsFrom(t, detailedConfig)

	assert.True(t, details.EnvPinned("dns.upstreams"))
	assert.False(t, details.EnvPinned("dns.hosts"))
	assert.False(t, details.EnvPinned("dns.cnameRecords"), "a key that is not there is not pinned")
}

// The flag is only ever trusted when it is true. Anything else - a missing
// flags object, a non-boolean, a nil receiver - means "not known to be pinned",
// because the cost of a false positive is refusing to write a key that was
// perfectly writable.
func TestConfigDetails_EnvPinned_isFalseForEveryUnreadableShape(t *testing.T) {
	for name, payload := range map[string]string{
		"no flags":            `{"config": {"dns": {"hosts": {"value": []}}}}`,
		"flags not an object": `{"config": {"dns": {"hosts": {"value": [], "flags": "yes"}}}}`,
		"env_var not a bool":  `{"config": {"dns": {"hosts": {"value": [], "flags": {"env_var": "true"}}}}}`,
		"empty config":        `{"config": {}}`,
	} {
		t.Run(name, func(t *testing.T) {
			assert.False(t, detailsFrom(t, payload).EnvPinned("dns.hosts"))
		})
	}

	var nilDetails *ConfigDetails
	assert.False(t, nilDetails.EnvPinned("dns.hosts"))
}
