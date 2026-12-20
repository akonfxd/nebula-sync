package config

import "strings"

// KeyPolicy says how one configuration key may cross a cluster boundary.
type KeyPolicy string

const (
	// PolicyNever keeps a key local: it describes the machine or the network
	// it runs on, so replicating it would describe the wrong place.
	PolicyNever KeyPolicy = "never"
	// PolicyReplace lets the value travel whole, as a local sync already does.
	PolicyReplace KeyPolicy = "replace"
	// PolicyMerge unions the value across members instead of overwriting it.
	PolicyMerge KeyPolicy = "merge"
)

// clusterMergeKeys are the only keys a cluster merges rather than replaces.
// Both hold records every site adds its own entries to, and both are arrays of
// strings that PATCH /config accepts whole.
var clusterMergeKeys = map[string]bool{
	SectionDNS + ".hosts":        true,
	SectionDNS + ".cnameRecords": true,
}

// clusterReplaceKeys are the keys that mean the same thing on every host.
// Anything absent from this map and from clusterMergeKeys is PolicyNever:
// Pi-hole adds keys between releases, and a denylist would quietly replicate
// the next host-specific one across every network.
var clusterReplaceKeys = map[string]bool{
	SectionDNS + ".upstreams":                         true,
	SectionDNS + ".CNAMEdeepInspect":                  true,
	SectionDNS + ".blockESNI":                         true,
	SectionDNS + ".EDNS0ECS":                          true,
	SectionDNS + ".showDNSSEC":                        true,
	SectionDNS + ".analyzeOnlyAandAAAA":               true,
	SectionDNS + ".replyWhenBusy":                     true,
	SectionDNS + ".blockTTL":                          true,
	SectionDNS + ".domainNeeded":                      true,
	SectionDNS + ".expandHosts":                       true,
	SectionDNS + ".bogusPriv":                         true,
	SectionDNS + ".dnssec":                            true,
	SectionDNS + ".queryLogging":                      true,
	SectionDNS + ".localise":                          true,
	SectionDNS + ".domain.local":                      true,
	SectionDNS + ".cache.size":                        true,
	SectionDNS + ".cache.optimizer":                   true,
	SectionDNS + ".cache.upstreamBlockedTTL":          true,
	SectionDNS + ".cache.rrtype":                      true,
	SectionDNS + ".blocking.active":                   true,
	SectionDNS + ".blocking.mode":                     true,
	SectionDNS + ".blocking.edns":                     true,
	SectionDNS + ".specialDomains.mozillaCanary":      true,
	SectionDNS + ".specialDomains.iCloudPrivateRelay": true,
	SectionDNS + ".specialDomains.designatedResolver": true,
	SectionDNS + ".rateLimit.count":                   true,
	SectionDNS + ".rateLimit.interval":                true,
}

// ClusterKeyPolicy reports how a key may travel between cluster members. The
// path is dotted from the section down, as "dns.cache.size".
//
// A key of a section that cannot be synchronized at all is never eligible,
// whatever the maps above say: the cluster is a wider blast radius than a
// local sync, not a narrower one.
func ClusterKeyPolicy(path string) KeyPolicy {
	section, _, found := strings.Cut(path, ".")
	if !found || !SectionSyncable(section) {
		return PolicyNever
	}

	switch {
	case clusterMergeKeys[path]:
		return PolicyMerge
	case clusterReplaceKeys[path]:
		return PolicyReplace
	default:
		return PolicyNever
	}
}

// ClusterMergeKeys lists the merged keys, for the console and for tests.
func ClusterMergeKeys() []string {
	keys := make([]string, 0, len(clusterMergeKeys))
	for key := range clusterMergeKeys {
		keys = append(keys, key)
	}

	return keys
}
