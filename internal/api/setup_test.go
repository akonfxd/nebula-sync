package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/config"
)

const testSetupToken = "aaaa-bbbb-cccc"

type fakeSetupper struct {
	completed []SetupInput
	err       error
}

func (f *fakeSetupper) Defaults() SetupDefaults { return SetupDefaults{GeneratedKey: "k"} }

func (f *fakeSetupper) TestDatabase(context.Context, SetupDatabase, string) (*SetupDatabaseReport, error) {
	return &SetupDatabaseReport{}, f.err
}

func (f *fakeSetupper) TestPiHole(context.Context, string, string) error { return f.err }

func (f *fakeSetupper) Complete(_ context.Context, input SetupInput) error {
	if f.err != nil {
		return f.err
	}

	f.completed = append(f.completed, input)

	return nil
}

func setupRequest(t *testing.T, server *setupServer, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()

	var encoded []byte

	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		require.NoError(t, err)
	}

	req := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	req.Header.Set("Origin", testOrigin)

	if token != "" {
		req.Header.Set(setupTokenHeader, token)
	}

	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	return resp
}

func TestSetup_infoAnnouncesSetup(t *testing.T) {
	server := newSetupServer(&config.API{}, testSetupToken, &fakeSetupper{})

	resp := setupRequest(t, server, http.MethodGet, "/api/v1/info", "", nil)
	require.Equal(t, http.StatusOK, resp.Code)
	assert.True(t, decodeBody[infoResponse](t, resp).Setup)

	health := setupRequest(t, server, http.MethodGet, "/health", "", nil)
	assert.Equal(t, http.StatusOK, health.Code)
}

func TestSetup_requiresTheToken(t *testing.T) {
	setupper := &fakeSetupper{}
	server := newSetupServer(&config.API{}, testSetupToken, setupper)

	for _, token := range []string{"", "wrong"} {
		resp := setupRequest(t, server, http.MethodGet, "/api/v1/setup", token, nil)
		assert.Equal(t, http.StatusForbidden, resp.Code, token)

		resp = setupRequest(t, server, http.MethodPost, "/api/v1/setup", token, SetupInput{})
		assert.Equal(t, http.StatusForbidden, resp.Code, token)
	}

	assert.Empty(t, setupper.completed)

	resp := setupRequest(t, server, http.MethodGet, "/api/v1/setup", testSetupToken, nil)
	assert.Equal(t, http.StatusOK, resp.Code)
}

func TestSetup_tokenGuessingIsRateLimited(t *testing.T) {
	server := newSetupServer(&config.API{}, testSetupToken, &fakeSetupper{})

	var last int
	for range loginAttempts + 1 {
		last = setupRequest(t, server, http.MethodGet, "/api/v1/setup", "wrong", nil).Code
	}

	assert.Equal(t, http.StatusTooManyRequests, last)
}

func TestSetup_completesOnce(t *testing.T) {
	setupper := &fakeSetupper{}
	server := newSetupServer(&config.API{}, testSetupToken, setupper)

	resp := setupRequest(t, server, http.MethodPost, "/api/v1/setup", testSetupToken, SetupInput{FullSync: true})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())

	select {
	case <-server.done:
	default:
		t.Fatal("completing setup did not release the wizard")
	}

	again := setupRequest(t, server, http.MethodPost, "/api/v1/setup", testSetupToken, SetupInput{})
	assert.Equal(t, http.StatusConflict, again.Code)
	assert.Len(t, setupper.completed, 1)
}

func TestSetup_badInputIsAClientError(t *testing.T) {
	server := newSetupServer(&config.API{}, testSetupToken, &fakeSetupper{err: ErrSetupInput})

	resp := setupRequest(t, server, http.MethodPost, "/api/v1/setup", testSetupToken, SetupInput{})
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func TestSetup_restOfTheAPIWaits(t *testing.T) {
	server := newSetupServer(&config.API{}, testSetupToken, &fakeSetupper{})

	resp := setupRequest(t, server, http.MethodGet, "/api/v1/instances", testSetupToken, nil)
	assert.Equal(t, http.StatusServiceUnavailable, resp.Code)
}

func TestSetup_crossOriginWritesAreRefused(t *testing.T) {
	server := newSetupServer(&config.API{}, testSetupToken, &fakeSetupper{})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/setup", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set(setupTokenHeader, testSetupToken)

	resp := httptest.NewRecorder()
	server.router.ServeHTTP(resp, req)

	assert.Equal(t, http.StatusForbidden, resp.Code)
}
