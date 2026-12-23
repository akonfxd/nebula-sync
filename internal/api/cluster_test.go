package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/peer"
)

const selfURL = "http://hq.test:8080"

// peerDo sends a request the way another instance would: a bearer credential,
// no session cookie, and no Origin header. A peer is not a browser, and every
// one of those three differences matters to the middleware it passes through.
func (a *testAPI) peerDo(t *testing.T, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()

	var reader io.Reader

	if body != nil {
		encoded, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(encoded)
	}

	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp := httptest.NewRecorder()
	a.server.router.ServeHTTP(resp, req)

	return resp
}

// nameSelf gives this instance a cluster identity, which every pairing path
// requires before it will do anything at all.
func (a *testAPI) nameSelf(t *testing.T) clusterSelfResponse {
	t.Helper()

	resp := a.do(t, http.MethodPut, "/api/v1/cluster/self",
		clusterSelfRequest{Name: "hq", URL: selfURL})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	return decodeBody[clusterSelfResponse](t, resp)
}

func TestAPI_clusterIsOffUntilTheInstanceIsNamed(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)

	before := decodeBody[clusterSelfResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/self", nil))
	assert.False(t, before.Configured, "a single site install must not look broken")
	assert.Empty(t, before.Name)

	named := api.nameSelf(t)
	assert.True(t, named.Configured)
	assert.Equal(t, "hq", named.Name)

	after := decodeBody[clusterSelfResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/self", nil))
	assert.Equal(t, selfURL, after.URL)
}

func TestAPI_pairingNeedsAnIdentityBeforeItWillCallAnybody(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/peers",
		peerRequest{URL: "http://branch.test:8080", Code: "the-code"})

	assert.Equal(t, http.StatusConflict, resp.Code)
	assert.Empty(t, api.peers.pairCalls, "nothing should have been sent to the peer")
}

// This is the initiating half of the exchange. The credential this instance
// mints is the one the peer will present back here, so the test does not stop
// at the stored row: it replays that credential on the peer route and checks
// this instance accepts it.
func TestAPI_pairingKeepsOneCredentialAndIssuesTheOther(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	api.peers.pairReply = &peer.PairResponse{
		Name:    "branch",
		Token:   "token-branch-issued-to-hq",
		Scope:   cluster.Scope{cluster.KindHosts},
		Version: "1.2.3",
	}

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/peers", peerRequest{
		URL:      "http://branch.test:8080/",
		Code:     "the-code",
		Scope:    &cluster.Scope{cluster.KindCNAMERecords},
		Priority: ptr(5),
	})
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())

	paired := decodeBody[peerResponse](t, resp)
	assert.Equal(t, "branch", paired.Member.Name)
	assert.True(t, paired.Member.Paired)
	assert.Equal(t, cluster.Scope{cluster.KindCNAMERecords}, paired.Member.Scope,
		"the scope this side grants is this side's decision")
	assert.Equal(t, cluster.Scope{cluster.KindHosts}, paired.GrantedScope,
		"and what the peer grants back is reported, not stored")
	assert.Equal(t, "1.2.3", paired.PeerVersion)
	assert.Equal(t, 5, paired.Member.Priority)
	assert.Equal(t, "http://branch.test:8080", paired.Member.URL, "the url is stored in one spelling")

	require.Len(t, api.peers.pairCalls, 1)
	sent := api.peers.pairCalls[0]
	assert.Equal(t, "the-code", sent.Code)
	assert.Equal(t, "hq", sent.Name)
	assert.Equal(t, selfURL+"|to=http://branch.test:8080/", sent.URL)
	require.NotEmpty(t, sent.Token)

	// The credential handed to the peer is the one this instance will accept.
	identity := api.peerDo(t, http.MethodGet, peer.IdentityPath, sent.Token, nil)
	require.Equal(t, http.StatusOK, identity.Code, identity.Body.String())
	assert.Equal(t, cluster.Scope{cluster.KindCNAMERecords},
		decodeBody[peer.Identity](t, identity).Scope)

	// And the credential the peer issued is the one this instance will present.
	stored, err := api.store.ClusterMemberToken(t.Context(), paired.Member.ID)
	require.NoError(t, err)
	assert.Equal(t, "token-branch-issued-to-hq", stored)
}

// The invite is the code plus this site's own address, so the other side pastes one thing.
func TestAPI_aMintedJoinCodeComesWithAnInvite(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))

	assert.Equal(t, minted.Code+"@"+selfURL, minted.Invite)
}

func TestAPI_pairingAcceptsAnInviteInPlaceOfAnAddressAndACode(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	api.peers.pairReply = &peer.PairResponse{Name: "branch", Token: "token", Scope: cluster.FullScope()}

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/peers",
		peerRequest{Invite: "the-code@http://branch.test:8080"})
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())

	require.Len(t, api.peers.pairCalls, 1)
	assert.Equal(t, "the-code", api.peers.pairCalls[0].Code)
	assert.Equal(t, "http://branch.test:8080", decodeBody[peerResponse](t, resp).Member.URL)
}

// An invite next to an address or a code is two answers to one question; neither is guessed at.
func TestAPI_pairingRefusesAnInviteThatIsNotOneOrIsNotAlone(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	for _, body := range []peerRequest{
		{Invite: "a-bare-code"},
		{Invite: "the-code@branch.test:8080"},
		{Invite: "the-code@http://branch.test:8080", Code: "other-code"},
		{Invite: "the-code@http://branch.test:8080", URL: "http://elsewhere.test:8080"},
	} {
		resp := api.do(t, http.MethodPost, "/api/v1/cluster/peers", body)
		assert.Equal(t, http.StatusBadRequest, resp.Code, "%+v: %s", body, resp.Body.String())
	}

	assert.Empty(t, api.peers.pairCalls, "nothing is sent to a peer on a refused invite")
}

// This is the receiving half, driven over the wire rather than through the
// store: a stranger calls in with a code the console minted, and leaves with a
// working credential.
func TestAPI_aJoinCodeAdmitsAPeerOverTheWire(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t, api.do(t, http.MethodPost, "/api/v1/cluster/join-codes",
		joinCodeRequest{Scope: &cluster.Scope{cluster.KindHosts}, Priority: ptr(3)}))
	require.NotEmpty(t, minted.Code)

	resp := api.peerDo(t, http.MethodPost, peer.PairPath, "", peer.PairRequest{
		Code:  minted.Code,
		Name:  "branch",
		URL:   "http://branch.test:8080",
		Token: "token-branch-issued-to-hq",
	})
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())

	answer := decodeBody[peer.PairResponse](t, resp)
	assert.Equal(t, "hq", answer.Name)
	assert.Equal(t, cluster.Scope{cluster.KindHosts}, answer.Scope)
	require.NotEmpty(t, answer.Token)

	// The token just handed out works, and reports the grant the invitation carried.
	identity := api.peerDo(t, http.MethodGet, peer.IdentityPath, answer.Token, nil)
	require.Equal(t, http.StatusOK, identity.Code, identity.Body.String())
	assert.Equal(t, cluster.Scope{cluster.KindHosts}, decodeBody[peer.Identity](t, identity).Scope)

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	require.Len(t, members, 2)
	branch := namedMember(t, members, "branch")
	assert.True(t, branch.Paired)
	assert.Equal(t, 3, branch.Priority, "the priority rode on the invitation")

	// The same code a second time is refused, and the peer's own client can
	// tell that apart from a network failure.
	replay := api.peerDo(t, http.MethodPost, peer.PairPath, "", peer.PairRequest{
		Code:  minted.Code,
		Name:  "other",
		URL:   "http://other.test:8080",
		Token: "another-token",
	})
	assert.Equal(t, http.StatusForbidden, replay.Code)
}

// The pair route is the one route a stranger may call, and a stranger sends no
// Origin header. Were it mounted under /api/v1 the same-origin check would
// reject every legitimate peer, so this test pins where it lives.
func TestAPI_theCsrfDefenceDoesNotApplyToPeers(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))

	resp := api.peerDo(t, http.MethodPost, peer.PairPath, "", peer.PairRequest{
		Code: minted.Code, Name: "branch", URL: "http://branch.test:8080", Token: "a-token",
	})

	assert.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	assert.Empty(t, resp.Header().Get("Set-Cookie"), "a peer route must not start a session")
}

// The two audiences are kept apart on purpose: cookies are attached by the
// browser and need a csrf defence, bearer tokens are attached by nothing and
// carry their own authority. Letting either credential work on the other's
// routes would give up that separation.
func TestAPI_consoleAndPeerCredentialsDoNotCrossOver(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))
	answer := decodeBody[peer.PairResponse](t, api.peerDo(t, http.MethodPost, peer.PairPath, "",
		peer.PairRequest{Code: minted.Code, Name: "branch", URL: "http://branch.test:8080", Token: "a-token"}))

	// A signed-in browser cannot read a peer route.
	assert.Equal(t, http.StatusUnauthorized,
		api.do(t, http.MethodGet, peer.IdentityPath, nil).Code)

	// And a peer credential cannot read the console.
	for _, path := range []string{"/api/v1/cluster/members", "/api/v1/instances", "/api/v1/status"} {
		resp := api.peerDo(t, http.MethodGet, path, answer.Token, nil)

		assert.Equal(t, http.StatusUnauthorized, resp.Code, path)
	}
}

// Deleting the row is the whole of revocation: both credentials go at once and
// nothing else in the cluster is re-keyed. A shared secret could not do this.
func TestAPI_deletingAMemberRevokesItsCredentialImmediately(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))
	answer := decodeBody[peer.PairResponse](t, api.peerDo(t, http.MethodPost, peer.PairPath, "",
		peer.PairRequest{Code: minted.Code, Name: "branch", URL: "http://branch.test:8080", Token: "a-token"}))

	require.Equal(t, http.StatusOK,
		api.peerDo(t, http.MethodGet, peer.IdentityPath, answer.Token, nil).Code)

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	branch := namedMember(t, members, "branch")

	require.Equal(t, http.StatusNoContent,
		api.do(t, http.MethodDelete, "/api/v1/cluster/members/"+itoa(branch.ID), nil).Code)

	assert.Equal(t, http.StatusUnauthorized,
		api.peerDo(t, http.MethodGet, peer.IdentityPath, answer.Token, nil).Code)
}

// Disabling has to revoke too, or the console offers a switch that quietly does
// nothing to a peer that is already polling.
func TestAPI_disablingAMemberRevokesItTo(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))
	answer := decodeBody[peer.PairResponse](t, api.peerDo(t, http.MethodPost, peer.PairPath, "",
		peer.PairRequest{Code: minted.Code, Name: "branch", URL: "http://branch.test:8080", Token: "a-token"}))

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	branch := namedMember(t, members, "branch")

	resp := api.do(t, http.MethodPut, "/api/v1/cluster/members/"+itoa(branch.ID),
		memberRequest{Name: branch.Name, URL: branch.URL, Enabled: ptr(false)})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	assert.Equal(t, http.StatusUnauthorized,
		api.peerDo(t, http.MethodGet, peer.IdentityPath, answer.Token, nil).Code)
}

// The same discipline as the Pi-hole password: no response has a field for a
// credential, and the raw body is checked rather than the decoded struct.
func TestAPI_noClusterResponseCarriesACredential(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))
	answer := decodeBody[peer.PairResponse](t, api.peerDo(t, http.MethodPost, peer.PairPath, "",
		peer.PairRequest{
			Code: minted.Code, Name: "branch", URL: "http://branch.test:8080",
			Token: "token-branch-issued-to-hq",
		}))

	for _, path := range []string{"/api/v1/cluster/members", "/api/v1/cluster/self", "/api/v1/cluster/join-codes"} {
		body := api.do(t, http.MethodGet, path, nil).Body.String()

		assert.NotContains(t, body, "token-branch-issued-to-hq", path)
		assert.NotContains(t, body, answer.Token, path)
		assert.NotContains(t, body, minted.Code, path)
	}
}

func TestAPI_pairingRefusesThisInstancesOwnAddress(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/peers",
		peerRequest{URL: selfURL, Code: "the-code"})

	assert.Equal(t, http.StatusConflict, resp.Code)
	assert.Empty(t, api.peers.pairCalls, "a join code must not be spent on a loop")
}

func TestAPI_pairingRefusesAnAddressItIsAlreadyPairedWith(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	api.peers.pairReply = &peer.PairResponse{Name: "branch", Token: "a-token"}
	require.Equal(t, http.StatusCreated, api.do(t, http.MethodPost, "/api/v1/cluster/peers",
		peerRequest{URL: "http://branch.test:8080", Code: "first-code"}).Code)

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/peers",
		peerRequest{URL: "http://branch.test:8080/", Code: "second-code"})

	assert.Equal(t, http.StatusConflict, resp.Code)
	assert.Contains(t, resp.Body.String(), "already paired with branch")
	assert.Len(t, api.peers.pairCalls, 1, "the second code must not be spent")
}

// A peer's refusal has to reach the operator in the peer's own words. "That
// code is spent" and "nothing is listening there" need different fixes.
func TestAPI_pairingReportsWhatThePeerSaid(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	api.peers.pairErr = &peer.Error{
		Status:  http.StatusForbidden,
		Message: "join code is unknown, already used or expired",
	}

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/peers",
		peerRequest{URL: "http://branch.test:8080", Code: "spent"})

	assert.Equal(t, http.StatusBadGateway, resp.Code)
	assert.Contains(t, resp.Body.String(), "already used or expired")

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	assert.Len(t, members, 1, "only this instance's own row should exist")
}

func TestAPI_checkPresentsTheStoredCredentialToThePeer(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	api.peers.pairReply = &peer.PairResponse{Name: "branch", Token: "token-branch-issued-to-hq"}
	paired := decodeBody[peerResponse](t, api.do(t, http.MethodPost, "/api/v1/cluster/peers",
		peerRequest{URL: "http://branch.test:8080", Code: "the-code"}))

	api.peers.identityReply = &peer.Identity{Name: "branch", Version: "1.2.3", Generation: 7}

	resp := api.do(t, http.MethodPost,
		"/api/v1/cluster/members/"+itoa(paired.Member.ID)+"/check", nil)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	identity := decodeBody[identityResponse](t, resp)
	assert.Equal(t, "branch", identity.Name)
	assert.Equal(t, int64(7), identity.Generation)
	assert.Equal(t, "token-branch-issued-to-hq", api.peers.identityToken,
		"check must present the decrypted credential, not a placeholder")
}

func TestAPI_checkSaysSoWhenThereIsNoCredentialToPresent(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	self := api.nameSelf(t)

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	require.Len(t, members, 1)
	require.Equal(t, self.Name, members[0].Name)

	resp := api.do(t, http.MethodPost, "/api/v1/cluster/members/"+itoa(members[0].ID)+"/check", nil)

	assert.Equal(t, http.StatusConflict, resp.Code)
}

func TestAPI_checkCarriesAnUnreachablePeerBackAsAGatewayFailure(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	api.peers.pairReply = &peer.PairResponse{Name: "branch", Token: "a-token"}
	paired := decodeBody[peerResponse](t, api.do(t, http.MethodPost, "/api/v1/cluster/peers",
		peerRequest{URL: "http://branch.test:8080", Code: "the-code"}))

	api.peers.identityErr = errors.New("dial tcp: i/o timeout")

	resp := api.do(t, http.MethodPost,
		"/api/v1/cluster/members/"+itoa(paired.Member.ID)+"/check", nil)

	assert.Equal(t, http.StatusBadGateway, resp.Code)
	assert.Contains(t, resp.Body.String(), "i/o timeout")
}

func TestAPI_theClusterIdentityCannotBeDeleted(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	require.Len(t, members, 1)

	resp := api.do(t, http.MethodDelete, "/api/v1/cluster/members/"+itoa(members[0].ID), nil)

	assert.Equal(t, http.StatusConflict, resp.Code)
}

func TestAPI_aViewerCannotChangeTheCluster(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)
	api.addViewer(t)

	resp := api.do(t, http.MethodPost, "/api/v1/auth/login",
		credentials{Username: "viewer", Password: viewerPassword})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	// Reading the cluster is fine.
	assert.Equal(t, http.StatusOK, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil).Code)

	for _, write := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, "/api/v1/cluster/self", clusterSelfRequest{Name: "theirs", URL: selfURL}},
		{http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}},
		{http.MethodGet, "/api/v1/cluster/join-codes", nil},
		{http.MethodPost, "/api/v1/cluster/peers", peerRequest{URL: "http://x.test", Code: "c"}},
		{http.MethodDelete, "/api/v1/cluster/members/1", nil},
		{http.MethodPost, "/api/v1/cluster/members/1/check", nil},
	} {
		got := api.do(t, write.method, write.path, write.body)

		assert.Equal(t, http.StatusForbidden, got.Code, write.method+" "+write.path)
	}
}

func TestAPI_joinCodesAreListedAndCanBeCancelled(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))
	assert.Equal(t, cluster.FullScope(), minted.Scope, "an invitation grants everything unless narrowed")
	assert.True(t, minted.ExpiresAt.After(minted.CreatedAt))

	codes := decodeBody[[]joinCodeResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/join-codes", nil))
	require.Len(t, codes, 1)
	assert.False(t, codes[0].Expired)
	assert.Nil(t, codes[0].UsedAt)

	require.Equal(t, http.StatusNoContent,
		api.do(t, http.MethodDelete, "/api/v1/cluster/join-codes/"+itoa(minted.ID), nil).Code)

	assert.Empty(t, decodeBody[[]joinCodeResponse](t,
		api.do(t, http.MethodGet, "/api/v1/cluster/join-codes", nil)))
}

func TestAPI_pairRouteRefusesARequestWithNoTokenForThisInstance(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))

	resp := api.peerDo(t, http.MethodPost, peer.PairPath, "", peer.PairRequest{
		Code: minted.Code, Name: "branch", URL: "http://branch.test:8080",
	})

	assert.Equal(t, http.StatusBadRequest, resp.Code)

	codes := decodeBody[[]joinCodeResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/join-codes", nil))
	require.Len(t, codes, 1)
	assert.Nil(t, codes[0].UsedAt, "a malformed request must not cost the operator an invitation")
}

func TestAPI_peerRoutesRefuseAMalformedAuthorizationHeader(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	for _, header := range []string{"", "Basic abcdef", "Bearer", "abcdef"} {
		req := httptest.NewRequest(http.MethodGet, peer.IdentityPath, nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}

		resp := httptest.NewRecorder()
		api.server.router.ServeHTTP(resp, req)

		assert.Equal(t, http.StatusUnauthorized, resp.Code, "header %q", header)
	}
}

// admitPeer runs the receiving half of a pairing and returns the credential the
// peer now holds, which is the only way into the routes a pull uses.
func (a *testAPI) admitPeer(t *testing.T, scope cluster.Scope) string {
	t.Helper()

	minted := decodeBody[mintedJoinCodeResponse](t, a.do(t, http.MethodPost, "/api/v1/cluster/join-codes",
		joinCodeRequest{Scope: &scope}))
	require.NotEmpty(t, minted.Code)

	resp := a.peerDo(t, http.MethodPost, peer.PairPath, "", peer.PairRequest{
		Code:  minted.Code,
		Name:  "branch",
		URL:   "http://branch.test:8080",
		Token: "token-branch-issued-to-hq",
	})
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())

	return decodeBody[peer.PairResponse](t, resp).Token
}

func TestAPI_aPeerReadsTheRecordsThisInstanceOwns(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	token := api.admitPeer(t, cluster.FullScope())

	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))
	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindCNAMERecords, "files.hq.lan,nas.hq.lan"))

	resp := api.peerDo(t, http.MethodGet, peer.RecordsPath, token, nil)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	records := decodeBody[peer.Records](t, resp)
	assert.Equal(t, "hq", records.Name)
	assert.Equal(t, int64(2), records.Generation, "two records were added, so the generation moved twice")

	hosts, published := records.Values(cluster.KindHosts)
	require.True(t, published)
	assert.Equal(t, []string{"10.0.0.1 nas.hq.lan"}, hosts)

	cnames, published := records.Values(cluster.KindCNAMERecords)
	require.True(t, published)
	assert.Equal(t, []string{"files.hq.lan,nas.hq.lan"}, cnames)
}

// This is what the per-kind scope is for: a site shares its blocklists with
// everybody and its internal hostnames with nobody. A narrowed peer has no way
// to enumerate the kind it was not granted.
func TestAPI_aNarrowedPeerCannotSeeTheKindItWasNotGranted(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	token := api.admitPeer(t, cluster.Scope{cluster.KindCNAMERecords})

	require.NoError(t, api.store.AddClusterRecord(t.Context(), cluster.KindHosts, "10.0.0.1 nas.hq.lan"))

	resp := api.peerDo(t, http.MethodGet, peer.RecordsPath, token, nil)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	assert.NotContains(t, resp.Body.String(), "nas.hq.lan")

	records := decodeBody[peer.Records](t, resp)

	_, published := records.Values(cluster.KindHosts)
	assert.False(t, published, "a withheld kind is absent, not empty: empty would read as a deletion")

	cnames, published := records.Values(cluster.KindCNAMERecords)
	assert.True(t, published)
	assert.Empty(t, cnames, "a granted kind is published even when there is nothing in it")
}

func TestAPI_theRecordsRouteNeedsAPeerCredential(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	assert.Equal(t, http.StatusUnauthorized,
		api.peerDo(t, http.MethodGet, peer.RecordsPath, "", nil).Code)
	assert.Equal(t, http.StatusUnauthorized,
		api.peerDo(t, http.MethodGet, peer.RecordsPath, "not-a-credential", nil).Code)
	assert.Equal(t, http.StatusUnauthorized,
		api.do(t, http.MethodGet, peer.RecordsPath, nil).Code,
		"a signed-in browser is not a peer")
}

func namedMember(t *testing.T, members []memberResponse, name string) memberResponse {
	t.Helper()

	for _, member := range members {
		if member.Name == name {
			return member
		}
	}

	t.Fatalf("no cluster member named %q", name)

	return memberResponse{}
}

func itoa(id int64) string {
	return strconv.FormatInt(id, 10)
}

func ptr[T any](value T) *T {
	return &value
}

// Accept is the console's half of a cluster profile: what this instance takes
// from a member, which the member itself neither sets nor sees.
func TestAPI_narrowingWhatIsAcceptedFromAMemberLeavesItsOwnGrantAlone(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	answer := ""

	for _, name := range []string{"branch", "home"} {
		minted := decodeBody[mintedJoinCodeResponse](t,
			api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))
		paired := decodeBody[peer.PairResponse](t, api.peerDo(t, http.MethodPost, peer.PairPath, "",
			peer.PairRequest{
				Code: minted.Code, Name: name, URL: "http://" + name + ".test:8080", Token: "token-" + name,
			}))

		if name == "branch" {
			answer = paired.Token
		}
	}

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	branch := namedMember(t, members, "branch")
	require.Equal(t, cluster.FullScope(), branch.Accept, "a member nobody narrowed is accepted for everything")

	resp := api.do(t, http.MethodPut, "/api/v1/cluster/members/"+itoa(branch.ID),
		memberRequest{
			Name: branch.Name, URL: branch.URL,
			Accept: ptr(cluster.Scope{cluster.KindCNAMERecords}), Enabled: ptr(true),
		})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	narrowed := decodeBody[memberResponse](t, resp)
	assert.Equal(t, cluster.Scope{cluster.KindCNAMERecords}, narrowed.Accept)
	assert.Equal(t, cluster.FullScope(), narrowed.Scope,
		"what the peer may read here is a separate grant and was not touched")

	// And the peer still reads what it was granted, because accept is about the
	// direction the records travel in, not about the credential.
	records := decodeBody[peer.Records](t,
		api.peerDo(t, http.MethodGet, peer.RecordsPath, answer, nil))
	_, published := records.Values(cluster.KindHosts)
	assert.True(t, published)

	// Accept is per member. Narrowing one says nothing about the others.
	after := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	assert.Equal(t, cluster.FullScope(), namedMember(t, after, "home").Accept)
}

func TestAPI_refusesAnAcceptItDoesNotKnow(t *testing.T) {
	api := newTestAPI(t)
	api.bootstrap(t)
	api.nameSelf(t)

	minted := decodeBody[mintedJoinCodeResponse](t,
		api.do(t, http.MethodPost, "/api/v1/cluster/join-codes", joinCodeRequest{}))
	_ = decodeBody[peer.PairResponse](t, api.peerDo(t, http.MethodPost, peer.PairPath, "",
		peer.PairRequest{Code: minted.Code, Name: "branch", URL: "http://branch.test:8080", Token: "a-token"}))

	members := decodeBody[[]memberResponse](t, api.do(t, http.MethodGet, "/api/v1/cluster/members", nil))
	branch := namedMember(t, members, "branch")

	resp := api.do(t, http.MethodPut, "/api/v1/cluster/members/"+itoa(branch.ID),
		memberRequest{
			Name: branch.Name, URL: branch.URL,
			Accept: ptr(cluster.Scope{cluster.Kind("blocklists")}), Enabled: ptr(true),
		})

	assert.Equal(t, http.StatusBadRequest, resp.Code, resp.Body.String())
}
