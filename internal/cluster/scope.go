package cluster

// Scope is the set of kinds a peer may read from this instance. It belongs to
// the credential the peer presents, not to what this instance accepts back:
// what a member takes from the cluster is a sync profile, and lives elsewhere.
//
// Keeping the grant on the inbound credential is what lets a site share its
// blocklists with everybody and its hostnames with nobody - a peer scoped to
// one kind has no way to enumerate the other.
type Scope []Kind

// FullScope grants every kind there is.
func FullScope() Scope {
	return Scope(Kinds())
}

// Allows reports whether kind may be read under this scope. An empty scope
// allows nothing, so a credential with no grant is useless rather than
// unlimited.
func (s Scope) Allows(kind Kind) bool {
	for _, granted := range s {
		if granted == kind {
			return true
		}
	}

	return false
}

// Normalize drops duplicates and returns the kinds in Kinds order, so that two
// scopes written differently store and compare the same. It reports false for
// a kind this build does not know, which is how a peer or a console asking for
// something unsupported is refused rather than silently granted less.
func (s Scope) Normalize() (Scope, bool) {
	normalized := Scope{}

	for _, kind := range s {
		if !kind.Valid() {
			return nil, false
		}
	}

	for _, known := range Kinds() {
		if s.Allows(known) {
			normalized = append(normalized, known)
		}
	}

	return normalized, true
}
