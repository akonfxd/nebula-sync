// Package cluster merges the records that nebula-sync instances on separate
// networks share with each other.
//
// Nothing here talks to a database, a Pi-hole or a peer. The whole of the
// cluster's correctness is in Merge and Apply, so both are pure functions over
// the record values Pi-hole itself stores.
package cluster

import "strings"

// Kind is a class of record that members share. Only keys Pi-hole holds as an
// array of strings can be merged, which is what limits this to two.
type Kind string

const (
	// KindHosts is dns.hosts: "IP NAME [NAME ...]".
	KindHosts Kind = "hosts"
	// KindCNAMERecords is dns.cnameRecords: "ALIAS,TARGET[,TTL]".
	KindCNAMERecords Kind = "cnameRecords"
)

const (
	// minHostFields is an address and at least one name.
	minHostFields = 2
	// minCNAMEFields is an alias and a target, the ttl being optional.
	minCNAMEFields = 2
)

// Kinds lists every shared kind, in a stable order.
func Kinds() []Kind {
	return []Kind{KindHosts, KindCNAMERecords}
}

// ConfigPath is the dotted configuration key this kind lives at.
func (k Kind) ConfigPath() string {
	return "dns." + string(k)
}

// Valid reports whether a kind is one this package knows.
func (k Kind) Valid() bool {
	for _, known := range Kinds() {
		if k == known {
			return true
		}
	}

	return false
}

// Names returns the DNS names a record claims, lowercased because DNS names
// are case-insensitive while the stored value keeps whatever case it was
// written in. A record no member can own - malformed, or missing a name -
// returns nothing, and callers skip it rather than guess.
//
// A host record may carry several names for one address, so two records
// conflict when their name sets overlap at all, not only when they match.
func (k Kind) Names(value string) []string {
	switch k {
	case KindHosts:
		fields := strings.Fields(value)
		if len(fields) < minHostFields {
			return nil
		}

		return lowerAll(fields[1:])
	case KindCNAMERecords:
		parts := strings.Split(value, ",")
		if len(parts) < minCNAMEFields {
			return nil
		}

		alias := strings.TrimSpace(parts[0])
		if alias == "" || strings.TrimSpace(parts[1]) == "" {
			return nil
		}

		return []string{strings.ToLower(alias)}
	default:
		return nil
	}
}

func lowerAll(values []string) []string {
	out := make([]string, 0, len(values))

	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, strings.ToLower(trimmed))
		}
	}

	if len(out) == 0 {
		return nil
	}

	return out
}

// Contribution is everything one member published for one kind. A member
// always publishes its complete owned set, so a contribution that shrinks is
// how a deletion travels: there are no tombstones, and a consumer replaces a
// member's slice whole rather than diffing it.
type Contribution struct {
	Member     string
	Generation int64
	Values     []string
}
