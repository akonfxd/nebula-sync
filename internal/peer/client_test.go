package peer

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/cluster"
)

func TestClient_PairSendsTheExchangeAndReadsTheAnswer(t *testing.T) {
	var (
		path, method, authorization string
		body                        []byte
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, method = r.URL.Path, r.Method
		authorization = r.Header.Get("Authorization")
		body, _ = io.ReadAll(r.Body)

		writeJSON(w, http.StatusCreated, PairResponse{
			Name:    "branch",
			Token:   "token-for-hq",
			Scope:   cluster.Scope{cluster.KindHosts},
			Version: "1.2.3",
		})
	}))
	defer server.Close()

	answer, err := NewClient(server.Client()).Pair(t.Context(), server.URL, PairRequest{
		Code:  "the-code",
		Name:  "hq",
		URL:   "http://hq.test:8080",
		Token: "token-for-branch",
	})
	require.NoError(t, err)

	assert.Equal(t, PairPath, path)
	assert.Equal(t, http.MethodPost, method)
	assert.Empty(t, authorization, "pairing is authorised by the code, not by a credential")

	var received PairRequest
	require.NoError(t, json.Unmarshal(body, &received))
	assert.Equal(t, "the-code", received.Code)
	assert.Equal(t, "token-for-branch", received.Token)

	assert.Equal(t, "branch", answer.Name)
	assert.Equal(t, "token-for-hq", answer.Token)
	assert.Equal(t, cluster.Scope{cluster.KindHosts}, answer.Scope)
}

func TestClient_IdentityPresentsTheCredentialAsABearerToken(t *testing.T) {
	var presented string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented = r.Header.Get("Authorization")

		writeJSON(w, http.StatusOK, Identity{Name: "branch", Generation: 4})
	}))
	defer server.Close()

	identity, err := NewClient(server.Client()).Identity(t.Context(), server.URL, "the-token")
	require.NoError(t, err)

	assert.Equal(t, "Bearer the-token", presented)
	assert.Equal(t, "branch", identity.Name)
	assert.Equal(t, int64(4), identity.Generation)
}

func TestClient_RecordsReadsWhatAPeerPublishes(t *testing.T) {
	var path, presented string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, presented = r.URL.Path, r.Header.Get("Authorization")

		writeJSON(w, http.StatusOK, Records{
			Name:       "branch",
			Generation: 7,
			Records: map[cluster.Kind][]string{
				cluster.KindHosts:        {"10.0.0.5 nas.branch.lan"},
				cluster.KindCNAMERecords: {},
			},
		})
	}))
	defer server.Close()

	records, err := NewClient(server.Client()).Records(t.Context(), server.URL, "the-token")
	require.NoError(t, err)

	assert.Equal(t, RecordsPath, path)
	assert.Equal(t, "Bearer the-token", presented)
	assert.Equal(t, int64(7), records.Generation)

	hosts, published := records.Values(cluster.KindHosts)
	assert.True(t, published)
	assert.Equal(t, []string{"10.0.0.5 nas.branch.lan"}, hosts)
}

// Withholding a kind and publishing none of it are different answers, and the
// difference decides whether a consumer deletes what it stored. A map
// distinguishes them for free; a slice of records would not have.
func TestClient_RecordsTellsAWithheldKindFromAnEmptyOne(t *testing.T) {
	// Built by assignment rather than as a literal: the missing key is the
	// subject of the test, and a literal cannot say that.
	granted := map[cluster.Kind][]string{}
	granted[cluster.KindCNAMERecords] = []string{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, Records{Name: "branch", Records: granted})
	}))
	defer server.Close()

	records, err := NewClient(server.Client()).Records(t.Context(), server.URL, "the-token")
	require.NoError(t, err)

	_, hostsPublished := records.Values(cluster.KindHosts)
	assert.False(t, hostsPublished, "a kind the credential does not grant is absent, not empty")

	cnames, cnamesPublished := records.Values(cluster.KindCNAMERecords)
	assert.True(t, cnamesPublished, "a granted kind is published even when the member owns none")
	assert.Empty(t, cnames)
}

// A refusal has to come back as the peer's own words. "That code is spent" and
// "nothing answered at that address" send an operator to different places.
func TestClient_CarriesThePeersOwnRefusalBack(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden,
			map[string]string{"error": "join code is unknown, already used or expired"})
	}))
	defer server.Close()

	_, err := NewClient(server.Client()).Pair(t.Context(), server.URL, PairRequest{Code: "spent"})

	var refusal *Error
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, http.StatusForbidden, refusal.Status)
	assert.True(t, refusal.Unauthorized())
	assert.Contains(t, refusal.Error(), "already used or expired")
}

// A reverse proxy in front of a peer answers with html, and echoing that into
// the console would be noise rather than information.
func TestClient_DoesNotEchoAPageItCannotRead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html><body>502 Bad Gateway</body></html>"))
	}))
	defer server.Close()

	_, err := NewClient(server.Client()).Identity(t.Context(), server.URL, "the-token")

	var refusal *Error
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, http.StatusBadGateway, refusal.Status)
	assert.NotContains(t, refusal.Error(), "html")
}

func TestClient_SaysSoWhenTheAddressIsNotNebulaSync(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>a router login page</html>"))
	}))
	defer server.Close()

	_, err := NewClient(server.Client()).Identity(t.Context(), server.URL, "the-token")

	require.ErrorIs(t, err, ErrPeerResponse)
}

// A relative url would address this instance itself, which is the one request
// the pull loop must never make by accident.
func TestClient_RefusesAnAddressThatIsNotAbsoluteHTTP(t *testing.T) {
	client := NewClient(http.DefaultClient)

	for _, address := range []string{"", "branch.test:8080", "/cluster", "ftp://branch.test", "file:///etc"} {
		_, err := client.Identity(t.Context(), address, "the-token")

		assert.ErrorIs(t, err, ErrPeerURL, "address %q should be refused", address)
	}
}

func TestResolve_joinsTheProtocolPathOntoAPeerAddress(t *testing.T) {
	for _, address := range []struct{ given, want string }{
		{"http://branch.test:8080", "http://branch.test:8080" + IdentityPath},
		{"http://branch.test:8080/", "http://branch.test:8080" + IdentityPath},
		// Padded on purpose: an address pasted out of a chat window keeps its
		// whitespace, and a peer url has to survive that.
		{" http://branch.test:8080 ", "http://branch.test:8080" + IdentityPath},
		{"https://branch.test/sync", "https://branch.test/sync" + IdentityPath},
	} {
		endpoint, err := resolve(address.given, IdentityPath)

		require.NoError(t, err, address.given)
		assert.Equal(t, address.want, endpoint)
	}
}

// writeJSON takes no *testing.T on purpose: it runs on the server's goroutine,
// where a failed assertion is undefined behaviour. A payload that would not
// encode fails the test anyway, when the client cannot decode it.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
