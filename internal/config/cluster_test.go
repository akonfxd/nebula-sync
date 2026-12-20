package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClusterKeyPolicy_mergesOnlyTheRecordArrays(t *testing.T) {
	assert.Equal(t, PolicyMerge, ClusterKeyPolicy("dns.hosts"))
	assert.Equal(t, PolicyMerge, ClusterKeyPolicy("dns.cnameRecords"))
}

func TestClusterKeyPolicy_replacesPortablePolicy(t *testing.T) {
	for _, path := range []string{
		"dns.upstreams", "dns.blockESNI", "dns.dnssec", "dns.blockTTL",
		"dns.cache.size", "dns.blocking.mode", "dns.rateLimit.count",
		"dns.specialDomains.mozillaCanary", "dns.domain.local",
	} {
		assert.Equal(t, PolicyReplace, ClusterKeyPolicy(path), path)
	}
}

func TestClusterKeyPolicy_neverSharesWhatDescribesOneMachine(t *testing.T) {
	for _, path := range []string{
		"dns.revServers", "dns.interface", "dns.listeningMode", "dns.hostRecord",
		"dns.port", "dns.piholePTR", "dns.ignoreLocalhost", "dns.domain.name",
		"dns.reply.host.IPv4", "dns.reply.host.force4",
		"dns.reply.blocking.IPv4", "dns.reply.blocking.force6",
	} {
		assert.Equal(t, PolicyNever, ClusterKeyPolicy(path), path)
	}
}

func TestClusterKeyPolicy_anUnknownKeyIsNeverShared(t *testing.T) {
	assert.Equal(t, PolicyNever, ClusterKeyPolicy("dns.somethingPiHoleAddedLater"))
	assert.Equal(t, PolicyNever, ClusterKeyPolicy("dns"))
	assert.Equal(t, PolicyNever, ClusterKeyPolicy(""))
}

func TestClusterKeyPolicy_cannotReachPastAnUnsyncableSection(t *testing.T) {
	assert.Equal(t, PolicyNever, ClusterKeyPolicy(SectionWebserver+".api.password"))
	assert.Equal(t, PolicyNever, ClusterKeyPolicy(SectionFiles+".log.dnsmasq"))
}

func TestClusterMergeKeys_namesEveryMergedKey(t *testing.T) {
	keys := ClusterMergeKeys()

	assert.Len(t, keys, 2)
	assert.Contains(t, keys, "dns.hosts")
	assert.Contains(t, keys, "dns.cnameRecords")

	for _, key := range keys {
		assert.Equal(t, PolicyMerge, ClusterKeyPolicy(key))
	}
}
