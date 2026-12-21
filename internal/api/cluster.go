package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/version"
)

const (
	defaultJoinCodeTTL = 15 * time.Minute
	// peerCallTimeout bounds a call to another site. It is generous because the
	// path runs over somebody's vpn, and bounded because an operator is waiting
	// on the answer.
	peerCallTimeout = 15 * time.Second
)

var errPeeringUnavailable = errors.New("this build cannot reach other instances")

// clusterSelfHandler reports this instance's own identity. An instance with no
// cluster identity is the normal single site case, so it answers 200 with
// configured false rather than 404.
func (s *Server) clusterSelfHandler(w http.ResponseWriter, r *http.Request) {
	self, err := s.store.ClusterSelf(r.Context())

	switch {
	case errors.Is(err, store.ErrSelfRequired):
		writeJSON(w, http.StatusOK, clusterSelfResponse{})

		return
	case err != nil:
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, newClusterSelfResponse(*self))
}

func (s *Server) updateClusterSelfHandler(w http.ResponseWriter, r *http.Request) {
	var body clusterSelfRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	self, err := s.store.SaveClusterSelf(r.Context(), body.Name, body.URL)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, newClusterSelfResponse(*self))
}

func (s *Server) clusterMembersHandler(w http.ResponseWriter, r *http.Request) {
	members, err := s.store.ClusterMembers(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	responses := make([]memberResponse, 0, len(members))
	for _, member := range members {
		responses = append(responses, newMemberResponse(member))
	}

	writeJSON(w, http.StatusOK, responses)
}

func (s *Server) updateClusterMemberHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}

	var body memberRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	current, err := s.store.ClusterMember(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	member, err := s.store.UpdateClusterMember(r.Context(), id, body.input(*current))
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, newMemberResponse(*member))
}

// deleteClusterMemberHandler is revocation. Removing the row takes away both
// credentials at once and re-keys nothing else, which is the whole reason the
// cluster has a token per peer instead of one shared secret.
func (s *Server) deleteClusterMemberHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}

	if err := s.store.DeleteClusterMember(r.Context(), id); err != nil {
		writeStoreError(w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// checkClusterMemberHandler presents the stored credential to the peer and
// reports what came back. It is the only way to tell a pairing that worked from
// one that merely returned 200.
func (s *Server) checkClusterMemberHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}

	if s.peers == nil {
		writeError(w, http.StatusServiceUnavailable, errPeeringUnavailable.Error())

		return
	}

	member, err := s.store.ClusterMember(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	token, err := s.store.ClusterMemberToken(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), peerCallTimeout)
	defer cancel()

	identity, err := s.peers.Identity(ctx, member.URL, token)
	if err != nil {
		writePeerError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, identityResponse{
		Name:       identity.Name,
		Version:    identity.Version,
		Generation: identity.Generation,
		Scope:      identity.Scope,
	})
}

func (s *Server) joinCodesHandler(w http.ResponseWriter, r *http.Request) {
	codes, err := s.store.JoinCodes(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	responses := make([]joinCodeResponse, 0, len(codes))
	for _, code := range codes {
		responses = append(responses, newJoinCodeResponse(code))
	}

	writeJSON(w, http.StatusOK, responses)
}

// createJoinCodeHandler mints an invitation and returns it in the clear, once.
func (s *Server) createJoinCodeHandler(w http.ResponseWriter, r *http.Request) {
	var body joinCodeRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	scope := cluster.FullScope()
	if body.Scope != nil {
		scope = *body.Scope
	}

	ttl := defaultJoinCodeTTL
	if body.TTLSeconds != nil {
		ttl = time.Duration(*body.TTLSeconds) * time.Second
	}

	priority := 0
	if body.Priority != nil {
		priority = *body.Priority
	}

	code, minted, err := s.store.CreateJoinCode(r.Context(), scope, priority, ttl)
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusCreated, mintedJoinCodeResponse{
		joinCodeResponse: newJoinCodeResponse(*minted),
		Code:             code,
	})
}

func (s *Server) deleteJoinCodeHandler(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}

	if err := s.store.DeleteJoinCode(r.Context(), id); err != nil {
		writeStoreError(w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// createClusterPeerHandler is this side of the pairing exchange: it mints the
// credential the peer will present here, sends it with the peer's own join
// code, and keeps the credential the peer sends back.
//
// The exchange is not atomic across two sites and cannot be: if the peer
// accepts and the local write then fails, the peer holds a member this instance
// does not. The guards below catch the cases that cause that in practice -
// pairing with yourself, and pairing twice with the same address.
func (s *Server) createClusterPeerHandler(w http.ResponseWriter, r *http.Request) {
	var body peerRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	if s.peers == nil {
		writeError(w, http.StatusServiceUnavailable, errPeeringUnavailable.Error())

		return
	}

	self, err := s.store.ClusterSelf(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	if !s.peerAddressIsNew(w, r, *self, body.URL) {
		return
	}

	// Minted before the call, because the peer stores only its digest and this
	// instance is the only side that will ever hold it in the clear.
	inbound, err := store.MintClusterToken()
	if err != nil {
		writeStoreError(w, err)

		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), peerCallTimeout)
	defer cancel()

	answer, err := s.peers.Pair(ctx, body.URL, peer.PairRequest{
		Code:  body.Code,
		Name:  self.Name,
		URL:   self.URL,
		Token: inbound,
	})
	if err != nil {
		writePeerError(w, err)

		return
	}

	member, err := s.store.CreateClusterMember(r.Context(), peerMemberInput(body, *answer, inbound))
	if err != nil {
		writePairedButUnsaved(w, err)

		return
	}

	writeJSON(w, http.StatusCreated, peerResponse{
		Member:       newMemberResponse(*member),
		GrantedScope: answer.Scope,
		PeerVersion:  answer.Version,
	})
}

func peerMemberInput(body peerRequest, answer peer.PairResponse, inbound string) store.MemberInput {
	scope := cluster.FullScope()
	if body.Scope != nil {
		scope = *body.Scope
	}

	priority := 0
	if body.Priority != nil {
		priority = *body.Priority
	}

	return store.MemberInput{
		Name:          answer.Name,
		URL:           body.URL,
		OutboundToken: &answer.Token,
		InboundToken:  &inbound,
		Scope:         &scope,
		Enabled:       true,
		Priority:      priority,
	}
}

// peerAddressIsNew refuses the two mistakes that spend a join code for nothing.
func (s *Server) peerAddressIsNew(w http.ResponseWriter, r *http.Request, self store.Member, target string) bool {
	if sameAddress(self.URL, target) {
		writeError(w, http.StatusConflict, "that is this instance's own address")

		return false
	}

	members, err := s.store.ClusterMembers(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return false
	}

	for _, member := range members {
		if !member.IsSelf && sameAddress(member.URL, target) {
			writeError(w, http.StatusConflict, "already paired with "+member.Name+" at that address")

			return false
		}
	}

	return true
}

func sameAddress(left, right string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(left), "/"),
		strings.TrimSuffix(strings.TrimSpace(right), "/"))
}

// writePairedButUnsaved explains the one asymmetric outcome plainly, because
// the fix is on this side and the operator cannot guess it from a 409.
func writePairedButUnsaved(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrMemberExists) {
		writeError(w, http.StatusConflict,
			"the peer accepted the pairing but a member of that name already exists here: "+
				"remove it and pair again with a new code")

		return
	}

	writeStoreError(w, err)
}

// writePeerError keeps the peer's own refusal readable instead of flattening
// every remote failure into a 500 of this instance's own.
func writePeerError(w http.ResponseWriter, err error) {
	var refusal *peer.Error
	if errors.As(err, &refusal) {
		writeError(w, http.StatusBadGateway, refusal.Error())

		return
	}

	if errors.Is(err, peer.ErrPeerURL) {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	log.Debug().Err(err).Msg("Peer call failed")
	writeError(w, http.StatusBadGateway, "could not reach the peer: "+err.Error())
}

// peerPairHandler is the other side of the exchange, and the one route a
// stranger may call. The join code is the whole authorisation: it is one-time,
// short-lived, and it carries the grant this instance is giving away.
func (s *Server) peerPairHandler(w http.ResponseWriter, r *http.Request) {
	if !s.allowPairing(w, r) {
		return
	}

	var body peer.PairRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	if body.Token == "" {
		writeError(w, http.StatusBadRequest, "a token for this instance to present is required")

		return
	}

	// Minted before the code is spent so that the digest stored against the new
	// member and the token returned to the peer are written in one transaction.
	outbound, err := store.MintClusterToken()
	if err != nil {
		writeStoreError(w, err)

		return
	}

	member, err := s.store.RedeemJoinCode(r.Context(), body.Code, store.MemberInput{
		Name:          body.Name,
		URL:           body.URL,
		OutboundToken: &body.Token,
		InboundToken:  &outbound,
		Enabled:       true,
	})
	if err != nil {
		writeStoreError(w, err)

		return
	}

	self, err := s.store.ClusterSelf(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusCreated, peer.PairResponse{
		Name:    self.Name,
		Token:   outbound,
		Scope:   member.Scope,
		Version: version.Version,
	})
}

// peerIdentityHandler answers a peer that holds a credential. The scope it
// reports is the caller's own grant, so a peer learns it was narrowed from the
// instance that narrowed it rather than from an empty answer later.
func (s *Server) peerIdentityHandler(w http.ResponseWriter, r *http.Request) {
	member, ok := memberFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "peer authentication required")

		return
	}

	self, err := s.store.ClusterSelf(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, peer.Identity{
		Name:       self.Name,
		Version:    version.Version,
		Generation: self.Generation,
		Scope:      member.Scope,
	})
}

// allowPairing rate limits the unauthenticated route. A join code has far too
// much entropy to guess, so this is not the defence - it is what keeps a
// stranger from making this instance mint and hash codes all day.
func (s *Server) allowPairing(w http.ResponseWriter, r *http.Request) bool {
	allowed, retryAfter := s.pairings.allow(clientIP(r))
	if allowed {
		return true
	}

	writeRetryAfter(w, retryAfter, "too many pairing attempts, try again later")

	return false
}
