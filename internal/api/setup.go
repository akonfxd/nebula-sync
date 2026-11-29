package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"

	"github.com/lovelaze/nebula-sync/internal/api/ui"
	"github.com/lovelaze/nebula-sync/internal/config"
	"github.com/lovelaze/nebula-sync/version"
)

const (
	setupTokenHeader = "X-Setup-Token" //nolint:gosec // the name of an http header, not a credential
	setupTokenBytes  = 12
	setupTestTimeout = 20 * time.Second
)

var ErrSetupInput = errors.New("invalid setup request")

// SetupDatabase is the database the wizard was asked to use.
type SetupDatabase struct {
	Driver string `json:"driver"`
	Path   string `json:"path"`
	URL    string `json:"url"`
}

// SetupDatabaseReport describes what a database already holds, so the wizard
// can tell a fresh database from one that is being reconnected.
type SetupDatabaseReport struct {
	Existing  bool `json:"existing"`
	Users     int  `json:"users"`
	Instances int  `json:"instances"`
}

type SetupInstance struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Password string `json:"password"`
}

type SetupAdmin struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// SetupInput is the whole wizard, submitted once at the end.
type SetupInput struct {
	Database      SetupDatabase   `json:"database"`
	EncryptionKey string          `json:"encryptionKey"`
	StoreKey      bool            `json:"storeKey"`
	Admin         *SetupAdmin     `json:"admin"`
	Primary       *SetupInstance  `json:"primary"`
	Replicas      []SetupInstance `json:"replicas"`
	FullSync      bool            `json:"fullSync"`
	RunGravity    bool            `json:"runGravity"`
	Cron          string          `json:"cron"`
}

// SetupDefaults is what the wizard starts from: what the environment already
// decided, and suggestions for the rest.
type SetupDefaults struct {
	Version           string        `json:"version"`
	Database          SetupDatabase `json:"database"`
	DatabaseFromEnv   bool          `json:"databaseFromEnv"`
	KeyFromEnv        bool          `json:"keyFromEnv"`
	GeneratedKey      string        `json:"generatedKey"`
	AdminFromEnv      bool          `json:"adminFromEnv"`
	PasswordMinLength int           `json:"passwordMinLength"`
	BootstrapPath     string        `json:"bootstrapPath"`
}

// Setupper does the work behind the wizard. The service implements it.
type Setupper interface {
	Defaults() SetupDefaults
	TestDatabase(ctx context.Context, database SetupDatabase, key string) (*SetupDatabaseReport, error)
	TestPiHole(ctx context.Context, url, password string) error
	Complete(ctx context.Context, input SetupInput) error
}

type setupServer struct {
	*Server

	token    string
	setupper Setupper
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
}

// NewSetupToken returns a random one-time token for the wizard.
func NewSetupToken() (string, error) {
	raw := make([]byte, setupTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	encoded := hex.EncodeToString(raw)

	return encoded[0:8] + "-" + encoded[8:16] + "-" + encoded[16:], nil
}

// RunSetup serves the first-start wizard until it completes or ctx ends. The
// listener is closed before it returns, so the real server can take the port.
func RunSetup(ctx context.Context, conf *config.API, token string, setupper Setupper) error {
	server := newSetupServer(conf, token, setupper)

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", conf.Addr)
	if err != nil {
		return err
	}

	httpServer := &http.Server{Handler: server.router, ReadHeaderTimeout: readHeaderTimeout}

	serveErr := make(chan error, 1)

	go func() {
		serveErr <- httpServer.Serve(listener)
	}()

	log.Warn().Str("addr", conf.Addr).Msg("Nothing is configured yet, open the console to run the setup wizard")
	log.Warn().Str("token", token).Msg("Setup token, the wizard asks for it")

	select {
	case <-ctx.Done():
	case <-server.done:
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return err
	}

	if ctx.Err() != nil {
		return ctx.Err()
	}

	return nil
}

func newSetupServer(conf *config.API, token string, setupper Setupper) *setupServer {
	server := &setupServer{
		Server: &Server{
			router:  chi.NewRouter(),
			addr:    conf.Addr,
			origins: conf.AllowedOrigins,
			logins:  newLimiter(loginAttempts, loginWindow),
		},
		token:    token,
		setupper: setupper,
		done:     make(chan struct{}),
	}

	server.setupRoutes()

	return server
}

func (s *setupServer) setupRoutes() {
	s.router.Use(recoverer, requestLog, securityHeaders)

	s.router.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	s.router.Route("/api/v1", func(r chi.Router) {
		r.Use(noStore, s.sameOrigin)

		r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
			writeError(w, http.StatusServiceUnavailable, "setup has not been completed yet")
		})
		r.MethodNotAllowed(apiMethodNotAllowed)

		r.Get("/info", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, infoResponse{Version: version.Version, Setup: true})
		})

		r.Group(func(r chi.Router) {
			r.Use(s.requireToken)

			r.Get("/setup", s.setupDefaultsHandler)
			r.Post("/setup/database", s.setupDatabaseHandler)
			r.Post("/setup/pihole", s.setupPiHoleHandler)
			r.Post("/setup", s.setupCompleteHandler)
		})
	})

	s.router.NotFound(ui.Handler().ServeHTTP)
}

// requireToken keeps the wizard to whoever can read the service's log.
func (s *setupServer) requireToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		given := strings.TrimSpace(r.Header.Get(setupTokenHeader))
		if subtle.ConstantTimeCompare([]byte(given), []byte(s.token)) == 1 {
			next.ServeHTTP(w, r)

			return
		}

		if !s.allowAttempt(w, "setup|"+clientIP(r)) {
			return
		}

		writeError(w, http.StatusForbidden, "the setup token is not correct, it is printed in the service log")
	})
}

func (s *setupServer) setupDefaultsHandler(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.setupper.Defaults())
}

func (s *setupServer) setupDatabaseHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Database      SetupDatabase `json:"database"`
		EncryptionKey string        `json:"encryptionKey"`
	}

	if !decodeJSON(w, r, &body) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), setupTestTimeout)
	defer cancel()

	report, err := s.setupper.TestDatabase(ctx, body.Database, body.EncryptionKey)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())

		return
	}

	writeJSON(w, http.StatusOK, report)
}

func (s *setupServer) setupPiHoleHandler(w http.ResponseWriter, r *http.Request) {
	var body SetupInstance
	if !decodeJSON(w, r, &body) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), setupTestTimeout)
	defer cancel()

	if err := s.setupper.TestPiHole(ctx, body.URL, body.Password); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *setupServer) setupCompleteHandler(w http.ResponseWriter, r *http.Request) {
	var body SetupInput
	if !decodeJSON(w, r, &body) {
		return
	}

	// One completion at a time: a double click must not seed twice.
	s.mu.Lock()
	defer s.mu.Unlock()

	select {
	case <-s.done:
		writeError(w, http.StatusConflict, "setup has already been completed")

		return
	default:
	}

	if err := s.setupper.Complete(r.Context(), body); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrSetupInput) {
			status = http.StatusBadRequest
		}

		writeError(w, status, err.Error())

		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"complete": true})

	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}

	s.once.Do(func() { close(s.done) })
}
