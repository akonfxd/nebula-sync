package cluster

// Scope is the set of kinds a peer may read here, held by the credential it presents.
type Scope []Kind

// FullScope grants every kind there is.
func FullScope() Scope {
	return Scope(Kinds())
}

// Allows reports whether kind may be read; an empty scope allows nothing.
func (s Scope) Allows(kind Kind) bool {
	for _, granted := range s {
		if granted == kind {
			return true
		}
	}

	return false
}

// Normalize drops duplicates and returns the kinds in Kinds order, refusing an unknown kind.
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
