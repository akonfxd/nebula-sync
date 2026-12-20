package cluster

// Conflict is one record that lost to another member's claim on the same name.
// It is reported rather than resolved silently: alternating between applies
// would flap DNS, and a hostname two sites both insist on is usually a
// mistake somebody needs to see.
type Conflict struct {
	Kind    Kind
	Name    string
	Winner  string
	Loser   string
	Kept    string
	Dropped string
}

// Merge unions contributions into the set every member of the cluster should
// hold. Because each member publishes its complete owned set, the union is the
// whole truth: there is nothing to carry forward from a previous merge.
//
// Contributions must arrive in descending member priority. When two members
// claim the same name the earlier one keeps it and the later is returned as a
// conflict, so the result depends on that order and not on map iteration.
//
// Two members publishing the byte-identical record is duplication, not a
// conflict, and collapses to one entry.
func Merge(kind Kind, contributions []Contribution) ([]string, []Conflict) {
	var (
		claimedBy = make(map[string]string)
		seen      = make(map[string]bool)
		merged    []string
		conflicts []Conflict
	)

	for _, contribution := range contributions {
		for _, value := range contribution.Values {
			names := kind.Names(value)
			if len(names) == 0 || seen[value] {
				continue
			}

			if held, taken := firstClaimed(claimedBy, names); taken {
				conflicts = append(conflicts, Conflict{
					Kind:    kind,
					Name:    held.name,
					Winner:  held.member,
					Loser:   contribution.Member,
					Kept:    keptFor(kind, merged, held.name),
					Dropped: value,
				})

				continue
			}

			for _, name := range names {
				claimedBy[name] = contribution.Member
			}

			seen[value] = true
			merged = append(merged, value)
		}
	}

	return merged, conflicts
}

// claim is a name and the member holding it.
type claim struct {
	name   string
	member string
}

// firstClaimed reports the first of these names that another member already
// holds, so a partial overlap between two host records is still a conflict.
func firstClaimed(claimedBy map[string]string, names []string) (claim, bool) {
	for _, name := range names {
		if owner, taken := claimedBy[name]; taken {
			return claim{name: name, member: owner}, true
		}
	}

	return claim{}, false
}

// keptFor finds the already merged record that claimed a name, so a conflict
// can report what was kept alongside what was dropped.
func keptFor(kind Kind, merged []string, name string) string {
	for _, value := range merged {
		for _, candidate := range kind.Names(value) {
			if candidate == name {
				return value
			}
		}
	}

	return ""
}
