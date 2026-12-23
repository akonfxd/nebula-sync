// Package cluster merges the records that nebula-sync instances on separate networks share.
package cluster

import "strings"

// Kind is a class of record that members share, limited to keys Pi-hole holds as string arrays.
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

// Names returns the DNS names a record claims, lowercased; a record no member can own returns none.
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

// Contribution is one member's complete published set for one kind.
type Contribution struct {
	Member     string
	Generation int64
	// Priority is the member's, which only Resolve reads: Merge goes by order alone.
	Priority int
	Values   []string
}
