package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"

	"github.com/lovelaze/nebula-sync/internal/api/ui"
	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/config"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/internal/sync"
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 10 * time.Second
	purgeInterval     = time.Hour
	defaultSessionTTL = 7 * 24 * time.Hour
)

// Controller is the running service, as the api is allowed to see it.
type Controller interface {
	// Sync runs a sync now, returning sync.ErrInProgress when one is already running.
	Sync(ctx context.Context) error
	// Reload rebuilds the sync plan and the schedule from the stored configuration.
	Reload(ctx context.Context) error
	// Schedule reports the active cron expression, empty when nothing is scheduled.
	Schedule() string
	// NextRun reports when the schedule fires next, zero when nothing is scheduled.
	NextRun() time.Time
	// Syncing reports whether a sync is running right now.
	Syncing() bool
	// PrimaryRecords reads the records on this instance's own primary, for the
	// console's reconcile and import views. It returns sync.ErrNoPrimary when
	// there is no primary, which for a cluster member is an ordinary state.
	PrimaryRecords(ctx context.Context) (map[cluster.Kind][]string, error)
}

// Peers is the other nebula-sync instances, as the api is allowed to reach
// them. It is an interface so that pairing can be tested without two processes.
type Peers interface {
	// Pair completes a pairing against a peer that minted a join code.
	Pair(ctx context.Context, baseURL string, request peer.PairRequest) (*peer.PairResponse, error)
	// Identity asks a peer who it is, with the credential held for it.
	Identity(ctx context.Context, baseURL, token string) (*peer.Identity, error)
}

type Server struct {
	state      *sync.State
	store      *store.Store
	controller Controller
	peers      Peers
	router     *chi.Mux
	addr       string
	sessionTTL time.Duration
	origins    []string
	logins     *limiter
	pairings   *limiter
}

func NewServer(
	state *sync.State,
	configStore *store.Store,
	controller Controller,
	peers Peers,
	conf *config.API,
) *Server {
	if conf == nil {
		conf = &config.API{}
	}

	ttl := conf.SessionTTL
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}

	server := &Server{
		state:      state,
		store:      configStore,
		controller: controller,
		peers:      peers,
		router:     chi.NewRouter(),
		addr:       conf.Addr,
		sessionTTL: ttl,
		origins:    conf.AllowedOrigins,
		logins:     newLimiter(loginAttempts, loginWindow),
		pairings:   newLimiter(pairAttempts, pairWindow),
	}

	server.routes()

	return server
}

func (s *Server) routes() {
	s.router.Use(recoverer, requestLog, securityHeaders)

	s.router.Get("/health", s.healthHandler)

	s.router.Route("/api/v1", func(r chi.Router) {
		r.Use(noStore, s.sameOrigin)

		// Without this an unknown /api path would fall through to the console
		// and answer a fetch with a page of html.
		r.NotFound(apiNotFound)
		r.MethodNotAllowed(apiMethodNotAllowed)

		r.Get("/info", s.infoHandler)
		r.Post("/auth/bootstrap", s.bootstrapHandler)
		r.Post("/auth/login", s.loginHandler)

		r.Group(func(r chi.Router) {
			r.Use(s.authenticated)

			r.Get("/auth/session", sessionHandler)
			r.Post("/auth/logout", s.logoutHandler)
			r.Post("/auth/password", s.passwordHandler)

			r.Get("/schema", schemaHandler)
			r.Get("/status", s.statusHandler)
			r.Get("/runs", s.runsHandler)
			r.Get("/schedule", s.scheduleHandler)
			r.Get("/instances", s.instancesHandler)
			r.Get("/profiles", s.profilesHandler)
			r.Get("/cluster/self", s.clusterSelfHandler)
			r.Get("/cluster/members", s.clusterMembersHandler)
			r.Get("/cluster/settings", s.clusterSettingsHandler)
			r.Get("/cluster/records", s.clusterRecordsHandler)
			r.Get("/cluster/conflicts", s.clusterConflictsHandler)
			r.Get("/cluster/status", s.clusterStatusHandler)
			r.Get("/cluster/events", s.clusterEventsHandler)
			r.Get("/cluster/pending", s.clusterPendingHandler)

			r.Group(func(r chi.Router) {
				r.Use(adminOnly)

				r.Post("/sync", s.syncHandler)
				r.Put("/schedule", s.updateScheduleHandler)

				r.Post("/instances", s.createInstanceHandler)
				r.Put("/instances/{id}", s.updateInstanceHandler)
				r.Delete("/instances/{id}", s.deleteInstanceHandler)

				r.Post("/profiles", s.createProfileHandler)
				r.Put("/profiles/{id}", s.updateProfileHandler)
				r.Delete("/profiles/{id}", s.deleteProfileHandler)

				r.Put("/cluster/self", s.updateClusterSelfHandler)
				r.Put("/cluster/members/{id}", s.updateClusterMemberHandler)
				r.Delete("/cluster/members/{id}", s.deleteClusterMemberHandler)
				r.Post("/cluster/members/{id}/check", s.checkClusterMemberHandler)
				r.Get("/cluster/join-codes", s.joinCodesHandler)
				r.Post("/cluster/join-codes", s.createJoinCodeHandler)
				r.Delete("/cluster/join-codes/{id}", s.deleteJoinCodeHandler)
				r.Post("/cluster/peers", s.createClusterPeerHandler)
				r.Put("/cluster/settings", s.updateClusterSettingsHandler)
				r.Post("/cluster/records", s.createClusterRecordHandler)
				r.Delete("/cluster/records", s.deleteClusterRecordHandler)
				r.Get("/cluster/primary-records", s.clusterPrimaryRecordsHandler)
				r.Post("/cluster/records/import", s.importClusterRecordsHandler)
				r.Delete("/cluster/events", s.clearClusterEventsHandler)
				r.Put("/cluster/decisions", s.decideClusterTieHandler)
				r.Delete("/cluster/decisions", s.undoClusterDecisionHandler)
				r.Post("/cluster/pending/dismiss", s.dismissLocalRecordHandler)

				r.Get("/users", s.usersHandler)
				r.Post("/users", s.createUserHandler)
				r.Put("/users/{id}", s.updateUserHandler)
				r.Delete("/users/{id}", s.deleteUserHandler)
			})
		})
	})

	s.peerRoutes()

	s.router.NotFound(ui.Handler().ServeHTTP)
}

// peerRoutes are for other nebula-sync instances, and are mounted outside
// /api/v1 on purpose: that group's same-origin check exists to stop a browser
// from being used as a confused deputy, and a peer sends no cookie and no
// Origin. Applying it here would reject every legitimate peer instead.
func (s *Server) peerRoutes() {
	s.router.Route("/cluster/v1", func(r chi.Router) {
		r.Use(noStore)

		r.NotFound(apiNotFound)
		r.MethodNotAllowed(apiMethodNotAllowed)

		r.Post("/pair", s.peerPairHandler)

		r.Group(func(r chi.Router) {
			r.Use(s.peerAuthenticated)

			r.Get("/identity", s.peerIdentityHandler)
			r.Get("/records", s.peerRecordsHandler)
			r.Get("/status", s.peerStatusHandler)
		})
	})
}

func apiNotFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "no such endpoint")
}

func apiMethodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func (s *Server) Start(ctx context.Context) {
	server := &http.Server{
		Handler:           s.router,
		Addr:              s.addr,
		ReadHeaderTimeout: readHeaderTimeout,
	}

	if ui.Built() {
		log.Info().Str("addr", s.addr).Msg("Serving the console")
	} else {
		log.Warn().Msg("No console was built into this binary, serving the api only")
	}

	go func() {
		log.Debug().Str("addr", s.addr).Msg("Starting http server")

		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error().Err(err).Msg("Http server stopped unexpectedly")
		}
	}()

	go s.purgeExpired(ctx)

	go func() {
		<-ctx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Error().Err(err).Msg("Failed to shut down http server")
		}
	}()
}

// purgeExpired drops what has run out of life, so neither table can grow
// without bound: sessions nobody can use, and join codes nobody can redeem.
func (s *Server) purgeExpired(ctx context.Context) {
	if s.store == nil {
		return
	}

	ticker := time.NewTicker(purgeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			purge(ctx, "sessions", s.store.PurgeExpiredSessions)
			purge(ctx, "join codes", s.store.PurgeExpiredJoinCodes)
		}
	}
}

func purge(ctx context.Context, what string, drop func(context.Context) (int64, error)) {
	purged, err := drop(ctx)
	if err != nil {
		log.Warn().Err(err).Str("table", what).Msg("Failed to purge expired rows")

		return
	}

	if purged > 0 {
		log.Debug().Int64("rows", purged).Str("table", what).Msg("Purged expired rows")
	}
}
