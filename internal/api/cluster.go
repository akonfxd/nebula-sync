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
	// peerCallTimeout bounds a call to another site, which runs over somebody's vpn.
	peerCallTimeout = 15 * time.Second
)

var errPeeringUnavailable = errors.New("this build cannot reach other instances")

// clusterSelfHandler reports this instance's own identity, 200 with configured false when it has none.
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

	staleAfter, err := s.store.ClusterStaleAfter(r.Context())
	if err != nil {
		writeStoreError(w, err)

		return
	}

	responses := make([]memberResponse, 0, len(members))
	for _, member := range members {
		responses = append(responses, newMemberResponse(member, staleAfter))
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

	writeJSON(w, http.StatusOK, newMemberResponse(*member, s.staleAfter(r)))
}

// deleteClusterMemberHandler is revocation: the row goes, both credentials with it.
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

// checkClusterMemberHandler presents the stored credential to the peer and reports what came back.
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

	response := mintedJoinCodeResponse{joinCodeResponse: newJoinCodeResponse(*minted), Code: code}
	if self, err := s.store.ClusterSelf(r.Context()); err == nil {
		response.Invite = peer.Invite(code, self.URL)
	}

	writeJSON(w, http.StatusCreated, response)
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

// createClusterPeerHandler is this side of the pairing exchange, which cannot be atomic across sites.
func (s *Server) createClusterPeerHandler(w http.ResponseWriter, r *http.Request) {
	var body peerRequest
	if !decodeJSON(w, r, &body) {
		return
	}

	if s.peers == nil {
		writeError(w, http.StatusServiceUnavailable, errPeeringUnavailable.Error())

		return
	}

	if !resolveInvite(w, &body) {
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

	// Minted before the call: this instance is the only side that holds it in the clear.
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
		Member:       newMemberResponse(*member, s.staleAfter(r)),
		GrantedScope: answer.Scope,
		PeerVersion:  answer.Version,
	})
}

// resolveInvite fills the address and code from an invite, when the request carries one instead.
func resolveInvite(w http.ResponseWriter, body *peerRequest) bool {
	if body.Invite == "" {
		return true
	}

	if body.URL != "" || body.Code != "" {
		writeError(w, http.StatusBadRequest, "give an invite, or an address and a code, not both")

		return false
	}

	parsed, ok := peer.ParseInvite(body.Invite)
	if !ok {
		writeError(w, http.StatusBadRequest, "not an invite: expected <join code>@<address>")

		return false
	}

	body.URL, body.Code = parsed.Address, parsed.Code

	return true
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

// writePairedButUnsaved explains the one asymmetric outcome, whose fix is on this side.
func writePairedButUnsaved(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrMemberExists) {
		writeError(w, http.StatusConflict,
			"the peer accepted the pairing but a member of that name already exists here: "+
				"remove it and pair again with a new code")

		return
	}

	writeStoreError(w, err)
}

// writePeerError keeps the peer's own refusal readable instead of flattening it to a 500.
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

// peerPairHandler is the other side of the exchange, authorised by the join code alone.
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

	// Minted before the code is spent, so the digest and the member are written in one transaction.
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

// peerIdentityHandler answers a peer that holds a credential, echoing the caller's own grant.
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

// allowPairing rate limits the unauthenticated route, which the join code already secures.
func (s *Server) allowPairing(w http.ResponseWriter, r *http.Request) bool {
	allowed, retryAfter := s.pairings.allow(clientIP(r))
	if allowed {
		return true
	}

	writeRetryAfter(w, retryAfter, "too many pairing attempts, try again later")

	return false
}

// peerRecordsHandler publishes this instance's own records, from cluster_record and never a Pi-hole.
func (s *Server) peerRecordsHandler(w http.ResponseWriter, r *http.Request) {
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

	published := make(map[cluster.Kind][]string, len(cluster.Kinds()))

	for _, kind := range cluster.Kinds() {
		if !member.Scope.Allows(kind) {
			continue
		}

		values, err := s.store.ClusterRecords(r.Context(), kind)
		if err != nil {
			writeStoreError(w, err)

			return
		}

		published[kind] = values
	}

	writeJSON(w, http.StatusOK, peer.Records{
		Name:       self.Name,
		Generation: self.Generation,
		Version:    version.Version,
		Records:    published,
	})
}
