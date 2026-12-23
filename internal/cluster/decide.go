package cluster

// Decisions are an administrator's answers to ties: per contested name, the member to keep.
type Decisions map[string]string

// Resolve is Merge with ties settled by decisions; an undecided tie keeps Merge's order, so
// resolution never breaks while the question waits, and every tie is marked for the console.
func Resolve(kind Kind, contributions []Contribution, decisions Decisions) ([]string, []Conflict) {
	merged, conflicts := Merge(kind, decide(kind, contributions, decisions))

	priority := make(map[string]int, len(contributions))
	for _, contribution := range contributions {
		priority[contribution.Member] = contribution.Priority
	}

	for i := range conflicts {
		conflict := &conflicts[i]
		if priority[conflict.Winner] != priority[conflict.Loser] {
			continue
		}

		chosen, answered := decisions[conflict.Name]
		conflict.Tie = true
		conflict.Decided = answered && chosen == conflict.Winner
	}

	return merged, conflicts
}

// decide moves each member's records for the names decided in its favour to the front of its
// equal-priority group: a decision can only reorder equals, never beat a higher priority.
func decide(kind Kind, contributions []Contribution, decisions Decisions) []Contribution {
	if len(decisions) == 0 {
		return contributions
	}

	ordered := make([]Contribution, 0, len(contributions)+len(decisions))

	for start := 0; start < len(contributions); {
		end := start
		for end < len(contributions) && contributions[end].Priority == contributions[start].Priority {
			end++
		}

		var front, back []Contribution

		for _, contribution := range contributions[start:end] {
			parts := splitDecided(kind, contribution, decisions)
			if len(parts.won) > 0 {
				front = append(front, withValues(contribution, parts.won))
			}

			back = append(back, withValues(contribution, parts.rest))
		}

		ordered = append(append(ordered, front...), back...)
		start = end
	}

	return ordered
}

// split is one member's records, those decided in its favour apart from the rest.
type split struct {
	won  []string
	rest []string
}

// splitDecided separates the records naming anything decided for this member from the rest.
func splitDecided(kind Kind, contribution Contribution, decisions Decisions) split {
	var parts split

	for _, value := range contribution.Values {
		if decidedFor(kind, value, contribution.Member, decisions) {
			parts.won = append(parts.won, value)
		} else {
			parts.rest = append(parts.rest, value)
		}
	}

	return parts
}

func decidedFor(kind Kind, value, member string, decisions Decisions) bool {
	for _, name := range kind.Names(value) {
		if decisions[name] == member {
			return true
		}
	}

	return false
}

func withValues(contribution Contribution, values []string) Contribution {
	contribution.Values = values

	return contribution
}
