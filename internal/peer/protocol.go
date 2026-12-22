// Package peer is the protocol two nebula-sync instances speak to each other.
package peer

import (
	"fmt"
	"net/http"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

const (
	// PairPath completes a pairing, and is the one peer route a stranger may call.
	PairPath = "/cluster/v1/pair"
	// IdentityPath says who this instance is and what the caller may read.
	IdentityPath = "/cluster/v1/identity"
	// RecordsPath is what this instance publishes, and the only route a pull needs.
	RecordsPath = "/cluster/v1/records"

	// AuthScheme is the bearer prefix peers present credentials with.
	AuthScheme = "Bearer"
)

// PairRequest is sent by the instance given a join code, to the one that minted it.
type PairRequest struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	URL   string `json:"url"`
	Token string `json:"token"`
}

// PairResponse answers with the other half: the credential for polling the responder, and its scope.
type PairResponse struct {
	Name    string        `json:"name"`
	Token   string        `json:"token"`
	Scope   cluster.Scope `json:"scope"`
	Version string        `json:"version"`
}

// Identity is what a credential-bearing caller learns about a peer, its own grant included.
type Identity struct {
	Name       string        `json:"name"`
	Version    string        `json:"version"`
	Generation int64         `json:"generation"`
	Scope      cluster.Scope `json:"scope"`
}

// Error is a peer's own refusal, carried back with the status it refused with.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("peer refused the request: %s", http.StatusText(e.Status))
	}

	return fmt.Sprintf("peer refused the request: %s", e.Message)
}

// Unauthorized reports a credential the peer would not accept.
func (e *Error) Unauthorized() bool {
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}

// Records is one member's complete published set; an ungranted kind is absent, not empty.
type Records struct {
	Name       string                    `json:"name"`
	Generation int64                     `json:"generation"`
	Version    string                    `json:"version"`
	Records    map[cluster.Kind][]string `json:"records"`
}

// Values returns what the member published for a kind, and whether it said anything at all.
func (r Records) Values(kind cluster.Kind) ([]string, bool) {
	values, published := r.Records[kind]

	return values, published
}
