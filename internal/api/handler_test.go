package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/config"
	"github.com/lovelaze/nebula-sync/internal/sync"
)

func TestHealthHandler_healthy(t *testing.T) {
	state := sync.NewState()
	state.Record(nil, nil)

	require.Len(t, state.Outcomes(), 1)
	require.True(t, state.Outcomes()[0].Success)

	server := NewServer(state, nil, nil, nil, &config.API{Addr: ":0"})

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	resp := httptest.NewRecorder()

	server.router.ServeHTTP(resp, req)

	result := resp.Result()
	defer result.Body.Close()

	assert.Equal(t, http.StatusOK, result.StatusCode)
}

func TestHealthHandler_unhealthy(t *testing.T) {
	state := sync.NewState()
	state.Record(nil, errors.New("test error"))

	require.Len(t, state.Outcomes(), 1)
	require.False(t, state.Outcomes()[0].Success)

	server := NewServer(state, nil, nil, nil, &config.API{Addr: ":0"})

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	resp := httptest.NewRecorder()

	server.router.ServeHTTP(resp, req)

	result := resp.Result()
	defer result.Body.Close()

	assert.Equal(t, http.StatusInternalServerError, result.StatusCode)
}
