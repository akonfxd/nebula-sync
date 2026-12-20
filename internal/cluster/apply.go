package cluster

// Drift is a record the cluster owns that was changed on the Pi-hole itself.
// The local edit loses, because the cluster is the source of truth for what it
// owns, but it is reported so the console can say the record was reverted
// instead of leaving somebody wondering.
type Drift struct {
	Kind    Kind
	Name    string
	Local   string
	Cluster string
}

// Result is what Apply decided for one kind.
type Result struct {
	// Final is the array to write, foreign records first and merged records
	// after, so the same inputs always produce the same array.
	Final []string
	// Footprint is what to remember as this member's own, for the next Apply.
	// It is the merged set, never Final: Final includes records the cluster
	// does not own and must not adopt.
	Footprint []string
	// Changed is false when the write would be a no-op. Pi-hole watches
	// pihole.toml and reloads FTL when it changes, so a cluster that polls
	// every few minutes must not patch every few minutes.
	Changed bool
	Drift   []Drift
}

// Apply works out what a Pi-hole's record array should become, given what is
// on it now, what this member wrote last time, and what the cluster merged.
//
// Subtracting the previous footprint before adding the new one is what makes
// the write non-destructive and still able to delete:
//
//   - a record somebody typed into the Pi-hole is not in the footprint, so it
//     survives every apply
//   - a record this member used to publish and no longer does is in the
//     footprint and not in merged, so it leaves
//   - a record somebody deleted by hand that the cluster does not own stays
//     deleted, because nothing re-adds what the cluster does not own
//
// Changed compares as a set. Reordering an array has no effect on resolution,
// and rewriting it to fix the order would reload FTL for nothing.
func Apply(kind Kind, onPiHole, footprint, merged []string) Result {
	var (
		owned   = toSet(footprint)
		claimed = claimedNames(kind, merged)
		taken   = make(map[string]bool, len(onPiHole))
		final   = make([]string, 0, len(onPiHole)+len(merged))
		drift   []Drift
	)

	for _, value := range onPiHole {
		if owned[value] || taken[value] {
			continue
		}

		taken[value] = true

		if owned, collides := collidesWith(kind, claimed, value); collides {
			drift = append(drift, Drift{
				Kind:    kind,
				Name:    owned.name,
				Local:   value,
				Cluster: owned.value,
			})

			continue
		}

		final = append(final, value)
	}

	for _, value := range merged {
		if taken[value] {
			continue
		}

		taken[value] = true

		final = append(final, value)
	}

	return Result{
		Final:     final,
		Footprint: merged,
		Changed:   !sameSet(final, onPiHole),
		Drift:     drift,
	}
}

// claimedNames maps every name the merged set claims to the record claiming it.
func claimedNames(kind Kind, merged []string) map[string]string {
	claimed := make(map[string]string)

	for _, value := range merged {
		for _, name := range kind.Names(value) {
			if _, exists := claimed[name]; !exists {
				claimed[name] = value
			}
		}
	}

	return claimed
}

// clusterClaim is a name the merged set claims, and the record claiming it.
type clusterClaim struct {
	name  string
	value string
}

// collidesWith reports whether a record left on the Pi-hole claims a name the
// cluster also claims, which is what a local edit of an owned record looks
// like once the old value is no longer in the footprint.
func collidesWith(kind Kind, claimed map[string]string, value string) (clusterClaim, bool) {
	for _, name := range kind.Names(value) {
		if clusterValue, exists := claimed[name]; exists {
			return clusterClaim{name: name, value: clusterValue}, true
		}
	}

	return clusterClaim{}, false
}

func toSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}

	return set
}

func sameSet(left, right []string) bool {
	leftSet, rightSet := toSet(left), toSet(right)
	if len(leftSet) != len(rightSet) {
		return false
	}

	for value := range leftSet {
		if !rightSet[value] {
			return false
		}
	}

	return true
}
