// Package peer is the protocol two nebula-sync instances speak to each other.
//
// The wire types live here, next to the client, so that the handler answering
// a request and the client making it cannot drift apart: a field renamed on one
// side stops compiling on the other.
//
// Every route in here is reached over whatever private network the sites
// already share. This package does no discovery, no NAT traversal and no
// relaying - a peer is a url and a credential.
package peer

import (
	"fmt"
	"net/http"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

const (
	// PairPath completes a pairing. It is the one peer route a stranger may
	// call, and a one-time join code is what makes it answerable.
	PairPath = "/cluster/v1/pair"
	// IdentityPath says who this instance is and what the caller may read. It
	// is the cheapest way to prove a credential works end to end.
	IdentityPath = "/cluster/v1/identity"

	// AuthScheme is the bearer prefix peers present credentials with.
	AuthScheme = "Bearer"
)

// PairRequest is sent by the instance that was given a join code, to the
// instance that minted it. Token is the credential the recipient will present
// when polling the sender: pairing hands out credentials in both directions at
// once, so neither operator has to copy one by hand.
type PairRequest struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	URL   string `json:"url"`
	Token string `json:"token"`
}

// PairResponse answers with the other half of the exchange. Token is the
// credential the sender will present when polling the responder, and Scope is
// what that credential will be allowed to read.
type PairResponse struct {
	Name    string        `json:"name"`
	Token   string        `json:"token"`
	Scope   cluster.Scope `json:"scope"`
	Version string        `json:"version"`
}

// Identity is what a credential-bearing caller learns about a peer. Scope is
// the caller's own grant, echoed back, so a peer that was narrowed finds out
// from the peer that narrowed it rather than from an empty answer later.
type Identity struct {
	Name       string        `json:"name"`
	Version    string        `json:"version"`
	Generation int64         `json:"generation"`
	Scope      cluster.Scope `json:"scope"`
}

// Error is a peer's own refusal, carried back with the status it refused with.
// Telling "that code is spent" apart from "nothing answered at that address" is
// the difference between an operator fixing the invite and chasing the network.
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

// Unauthorized reports a credential the peer would not accept, which is the one
// failure retrying cannot help with.
func (e *Error) Unauthorized() bool {
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}
