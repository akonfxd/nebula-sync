package cluster

// Conflict is one record that lost to another member's claim on the same name.
type Conflict struct {
	Kind    Kind
	Name    string
	Winner  string
	Loser   string
	Kept    string
	Dropped string
	// Tie is a conflict between equal priorities, which only an administrator can settle.
	Tie bool
	// Decided is a tie settled by an administrator's choice, which is the winner.
	Decided bool
}

// Merge unions contributions, which must arrive in descending member priority, into one set.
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

// firstClaimed reports the first of these names another member already holds.
func firstClaimed(claimedBy map[string]string, names []string) (claim, bool) {
	for _, name := range names {
		if owner, taken := claimedBy[name]; taken {
			return claim{name: name, member: owner}, true
		}
	}

	return claim{}, false
}

// keptFor finds the merged record that claimed a name, for a conflict to report.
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
