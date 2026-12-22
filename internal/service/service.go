package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/lovelaze/nebula-sync/internal/api"
	"github.com/lovelaze/nebula-sync/internal/cluster"
	"github.com/lovelaze/nebula-sync/internal/config"
	"github.com/lovelaze/nebula-sync/internal/fleet"
	"github.com/lovelaze/nebula-sync/internal/peer"
	"github.com/lovelaze/nebula-sync/internal/pihole"
	"github.com/lovelaze/nebula-sync/internal/pihole/model"
	"github.com/lovelaze/nebula-sync/internal/schedule"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/internal/sync"
	"github.com/lovelaze/nebula-sync/internal/sync/retry"
	"github.com/lovelaze/nebula-sync/internal/webhook"
	"github.com/lovelaze/nebula-sync/version"
)

const shutdownTimeout = 30 * time.Second

// runtime holds what the api may change while the process runs, and is replaced whole.
type runtime struct {
	target    sync.Target
	plan      sync.Plan
	conf      config.Config
	callbacks []sync.Callback
}

// contextHolder carries the process context to the cron callback.
type contextHolder struct {
	ctx context.Context
}

type Service struct {
	State *sync.State

	current    atomic.Pointer[runtime]
	root       atomic.Pointer[contextHolder]
	running    atomic.Bool
	scheduler  *schedule.Runner
	store      *store.Store
	server     *api.Server
	fleet      *fleet.Runner
	httpClient *http.Client
}

func NewService(target sync.Target, plan sync.Plan, conf config.Config, callbacks ...sync.Callback) *Service {
	service := &Service{State: sync.NewState()}
	service.current.Store(&runtime{target: target, plan: plan, conf: conf, callbacks: callbacks})
	service.scheduler = schedule.NewRunner(service.scheduledSync)

	return service
}

func Init(ctx context.Context) (*Service, error) {
	conf := config.Config{}
	if err := conf.LoadRuntime(); err != nil {
		return nil, err
	}

	if needsSetup(conf) {
		if err := runSetup(ctx, &conf); err != nil {
			return nil, err
		}
	}

	configStore, err := store.Open(ctx, conf.Store)
	if err != nil {
		return nil, err
	}

	service, err := initService(ctx, configStore, conf)
	if err != nil {
		_ = configStore.Close()

		return nil, err
	}

	return service, nil
}

func initService(ctx context.Context, configStore *store.Store, conf config.Config) (*Service, error) {
	if err := seedFromEnv(ctx, configStore, conf.API.Enabled); err != nil {
		return nil, err
	}

	snapshot, err := applySnapshot(ctx, configStore, &conf)
	if err != nil {
		return nil, err
	}

	httpClient := conf.Client.NewHTTPClient()
	retry.Init(conf.Client)

	// One peer client for the whole process, so every call honours the same timeout and tls.
	peers := peer.NewClient(httpClient)
	clusterRunner := fleet.New(configStore, peers)

	service := NewService(
		sync.NewTarget(pihole.NewClient(conf.Primary, httpClient), clusterRunner),
		newPlan(snapshot.Replicas, httpClient),
		conf,
		webhook.NewClient(conf.Sync.WebhookSettings),
	)

	service.store = configStore
	service.fleet = clusterRunner
	service.httpClient = httpClient

	if conf.API.Enabled {
		if err := ensureAdmin(ctx, configStore, conf.API); err != nil {
			return nil, err
		}

		service.server = api.NewServer(service.State, configStore, service, peers, conf.API)
	}

	return service, nil
}

// ensureAdmin creates the configured administrator on an empty database.
func ensureAdmin(ctx context.Context, configStore *store.Store, conf *config.API) error {
	password, err := conf.AdminSecret()
	if err != nil {
		return err
	}

	if conf.AdminUsername != "" && password != "" {
		created, err := configStore.EnsureAdmin(ctx, conf.AdminUsername, password)
		if err != nil {
			return err
		}

		if created {
			log.Info().Str("user", conf.AdminUsername).Msg("Created the configured administrator")
		}

		return nil
	}

	count, err := configStore.UserCount(ctx)
	if err != nil {
		return err
	}

	if count == 0 {
		log.Warn().Msg("No accounts exist, create the first one with POST /api/v1/auth/bootstrap")
	}

	return nil
}

func newPlan(replicas []store.Replica, httpClient *http.Client) sync.Plan {
	plan := sync.Plan{Replicas: make([]sync.ReplicaPlan, 0, len(replicas))}

	for _, replica := range replicas {
		settings := sync.NewSettings(replica.Profile)
		client := pihole.NewClient(replica.PiHole, httpClient)

		log.Debug().
			Str("target", client.String()).
			Str("profile", settings.Profile).
			Str("mode", settings.Mode).
			Msg("Replica configuration")

		plan.Replicas = append(plan.Replicas, sync.ReplicaPlan{Client: client, Settings: settings})
	}

	return plan
}

// seedFromEnv fills an empty database from the environment, once.
func seedFromEnv(ctx context.Context, configStore *store.Store, hasConsole bool) error {
	seeded, err := configStore.Seeded(ctx)
	if err != nil {
		return err
	}

	if seeded {
		if ignored := config.IgnoredSyncEnvVars(); len(ignored) > 0 {
			log.Warn().
				Strs("vars", ignored).
				Msg("Stored configuration is authoritative, these environment variables are ignored")
		}

		return nil
	}

	envConf := config.Config{}
	if err := envConf.Load(); err != nil {
		if !hasConsole {
			return fmt.Errorf("no stored configuration and environment is incomplete: %w", err)
		}

		log.Warn().Err(err).Msg("Nothing is configured yet, add the instances in the console")

		return configStore.SeedEmpty(ctx)
	}

	if err := configStore.SeedFromEnv(ctx, &envConf); err != nil {
		return err
	}

	log.Info().Msg("Seeded configuration from environment")

	return nil
}

// applySnapshot copies the stored configuration into conf and returns it.
func applySnapshot(ctx context.Context, configStore *store.Store, conf *config.Config) (*store.Snapshot, error) {
	snapshot, err := configStore.LoadSnapshot(ctx)
	if err != nil {
		return nil, err
	}

	conf.Primary = snapshot.Primary
	conf.Sync = snapshot.Sync

	conf.Replicas = make([]model.PiHole, 0, len(snapshot.Replicas))
	for _, replica := range snapshot.Replicas {
		conf.Replicas = append(conf.Replicas, replica.PiHole)
	}

	return snapshot, nil
}

func (service *Service) Close() error {
	service.scheduler.Stop(0)

	if service.store == nil {
		return nil
	}

	return service.store.Close()
}

func (service *Service) Run(ctx context.Context) error {
	current := service.current.Load()

	log.Info().Msgf("Starting nebula-sync %s", version.Version)
	log.Debug().Str("config", current.conf.String()).Msgf("Settings")

	service.root.Store(&contextHolder{ctx: ctx})

	if service.server != nil {
		service.server.Start(ctx)
	}

	syncErr := service.syncOnce(ctx, store.SourceStartup)
	if errors.Is(syncErr, sync.ErrNoPrimary) {
		log.Warn().Msg("Nothing is configured yet, add the instances in the console")

		syncErr = nil
	}

	if err := service.applySchedule(current.conf.Sync.Cron); err != nil {
		return err
	}

	// Without the console there is nobody to fix a broken configuration, so this still exits.
	if syncErr != nil && service.server == nil {
		return syncErr
	}

	if syncErr != nil {
		log.Error().Err(syncErr).Msg("Initial sync failed, the api stays available")
	}

	if service.server == nil && service.scheduler.Spec() == "" {
		return nil
	}

	<-ctx.Done()

	log.Info().Msg("Shutting down...")
	service.scheduler.Stop(shutdownTimeout)

	return nil
}

// Reload rebuilds the sync plan, the callbacks and the schedule from the stored configuration.
func (service *Service) Reload(ctx context.Context) error {
	if service.store == nil {
		return errors.New("no configuration store attached")
	}

	conf := service.current.Load().conf

	snapshot, err := applySnapshot(ctx, service.store, &conf)
	if err != nil {
		return err
	}

	service.current.Store(&runtime{
		target:    sync.NewTarget(pihole.NewClient(conf.Primary, service.httpClient), service.fleet),
		plan:      newPlan(snapshot.Replicas, service.httpClient),
		conf:      conf,
		callbacks: []sync.Callback{webhook.NewClient(conf.Sync.WebhookSettings)},
	})

	log.Info().Int("replicas", len(snapshot.Replicas)).Msg("Reloaded stored configuration")

	return service.applySchedule(conf.Sync.Cron)
}

// hasPrimary reports whether there is a primary to sync from.
func (service *Service) hasPrimary() bool {
	return service.current.Load().conf.Primary.URL != nil
}

// configured reports whether a run has anything to do: a primary, or peers worth polling.
func (service *Service) configured(ctx context.Context) bool {
	return service.hasPrimary() || service.hasPeers(ctx)
}

// hasPeers asks the database rather than the runtime, which a pairing does not rebuild.
func (service *Service) hasPeers(ctx context.Context) bool {
	if service.store == nil {
		return false
	}

	count, err := service.store.ClusterPeerCount(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to count the cluster peers")

		return false
	}

	return count > 0
}

// Sync starts a sync in the background so a slow run does not hold the request open.
func (service *Service) Sync(ctx context.Context) error {
	if !service.configured(ctx) {
		return sync.ErrNoPrimary
	}

	if !service.running.CompareAndSwap(false, true) {
		return sync.ErrInProgress
	}

	runCtx := context.WithoutCancel(ctx)

	go func() {
		defer service.running.Store(false)

		if err := service.runSync(runCtx, store.SourceManual); err != nil {
			log.Error().Err(err).Msg("Requested sync failed")
		}
	}()

	return nil
}

func (service *Service) Syncing() bool {
	return service.running.Load()
}

func (service *Service) Schedule() string {
	return service.scheduler.Spec()
}

func (service *Service) NextRun() time.Time {
	return service.scheduler.Next()
}

// PrimaryRecords reads the records on this instance's own primary, for the
// console's import and reconcile views. It opens a session of its own rather
// than borrowing the sync's: a sync holds one only while it runs, and this is
// asked for between runs.
func (service *Service) PrimaryRecords(ctx context.Context) (map[cluster.Kind][]string, error) {
	current := service.current.Load()
	if current.conf.Primary.URL == nil {
		return nil, sync.ErrNoPrimary
	}

	client := pihole.NewClient(current.conf.Primary, service.httpClient)
	if err := client.PostAuth(ctx); err != nil {
		return nil, fmt.Errorf("sign in to the primary: %w", err)
	}

	defer func() { _ = client.DeleteSession(ctx) }()

	return fleet.Records(ctx, client)
}

func (service *Service) applySchedule(cron *string) error {
	spec := ""
	if cron != nil {
		spec = *cron
	}

	if err := service.scheduler.Set(spec); err != nil {
		return fmt.Errorf("apply schedule: %w", err)
	}

	return nil
}

func (service *Service) scheduledSync() {
	ctx := context.Background()
	if holder := service.root.Load(); holder != nil {
		ctx = holder.ctx
	}

	if err := service.syncOnce(ctx, store.SourceSchedule); err != nil {
		if errors.Is(err, sync.ErrInProgress) {
			log.Warn().Msg("Skipped the scheduled sync, one is already running")

			return
		}

		log.Error().Err(err).Msg("Scheduled sync failed")
	}
}

// syncOnce runs a sync and waits for it, refusing to overlap with another one.
func (service *Service) syncOnce(ctx context.Context, source string) error {
	if !service.configured(ctx) {
		return sync.ErrNoPrimary
	}

	if !service.running.CompareAndSwap(false, true) {
		return sync.ErrInProgress
	}

	defer service.running.Store(false)

	return service.runSync(ctx, source)
}

func (service *Service) runSync(ctx context.Context, source string) error {
	current := service.current.Load()
	started := time.Now()

	service.pollCluster(ctx)

	if !service.hasPrimary() {
		log.Info().Msg("No primary is configured, the cluster poll was the whole run")

		return nil
	}

	report, err := current.target.Sync(ctx, current.plan)

	service.State.Record(report, err)
	service.recordRun(ctx, source, started, report, err)
	runCallbacks(current.callbacks, err)

	if err == nil {
		log.Info().Msg("Sync completed")
	}

	return err
}

// pollCluster reads every peer before the sync, and never fails a run.
func (service *Service) pollCluster(ctx context.Context) {
	reports, err := service.fleet.Poll(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the cluster")

		return
	}

	if len(reports) == 0 {
		return
	}

	reached := 0

	for _, report := range reports {
		if report.Err != nil {
			log.Warn().Err(report.Err).
				Str("member", report.Member).
				Str("url", report.URL).
				Msg("Could not read a cluster member, keeping its last known records")

			continue
		}

		reached++

		log.Debug().
			Str("member", report.Member).
			Int64("generation", report.Generation).
			Msg("Read a cluster member")

		// Debug, not warn: a peer too old for the status route would otherwise
		// warn on every run forever, having published its records perfectly.
		if report.StatusErr != nil {
			log.Debug().Err(report.StatusErr).
				Str("member", report.Member).
				Msg("A cluster member published no status")
		}
	}

	log.Info().Int("reached", reached).Int("members", len(reports)).Msg("Polled the cluster")
}

func (service *Service) recordRun(
	ctx context.Context,
	source string,
	started time.Time,
	report *sync.Report,
	syncErr error,
) {
	if service.store == nil {
		return
	}

	run := store.Run{
		StartedAt:  started,
		FinishedAt: time.Now(),
		Duration:   time.Since(started),
		Source:     source,
		Success:    syncErr == nil,
		Replicas:   []store.RunReplica{},
	}

	if syncErr != nil {
		run.Error = syncErr.Error()
	}

	if report != nil {
		run.Mode = report.Mode

		for _, replica := range report.Replicas {
			stored := store.RunReplica{
				Target:   replica.Target,
				Profile:  replica.Profile,
				Mode:     replica.Mode,
				Duration: replica.Duration,
			}

			if replica.Err != nil {
				stored.Error = replica.Err.Error()
			}

			run.Replicas = append(run.Replicas, stored)
		}
	}

	if _, err := service.store.RecordRun(context.WithoutCancel(ctx), run); err != nil {
		log.Warn().Err(err).Msg("Failed to record the sync run")
	}
}

func runCallbacks(callbacks []sync.Callback, syncError error) {
	for _, callback := range callbacks {
		if syncError != nil {
			callback.OnFailure(syncError)
		} else {
			callback.OnSuccess()
		}
	}
}
