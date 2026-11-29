package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/lovelaze/nebula-sync/internal/api"
	"github.com/lovelaze/nebula-sync/internal/config"
	"github.com/lovelaze/nebula-sync/internal/pihole"
	"github.com/lovelaze/nebula-sync/internal/pihole/model"
	"github.com/lovelaze/nebula-sync/internal/schedule"
	"github.com/lovelaze/nebula-sync/internal/store"
	"github.com/lovelaze/nebula-sync/version"
)

const encryptionKeyBytes = 32

// needsSetup reports whether this start should run the wizard: the console is
// on, and nothing anywhere says what the database is or what it should hold.
// An existing install, or one provisioned from the environment, never sees it.
func needsSetup(conf config.Config) bool {
	switch {
	case conf.API == nil || !conf.API.Enabled || !conf.API.Setup:
		return false
	case conf.Store.Bootstrapped, config.DatabaseFromEnv(), config.SeedFromEnvAvailable():
		return false
	case conf.Store.Path == "" || conf.Store.Path == ":memory:":
		return false
	}

	_, err := os.Stat(conf.Store.Path)

	return errors.Is(err, os.ErrNotExist)
}

// runSetup serves the wizard and, once it completes, leaves conf pointing at
// the database it configured.
func runSetup(ctx context.Context, conf *config.Config) error {
	token := strings.TrimSpace(conf.API.SetupToken)
	if token == "" {
		generated, err := api.NewSetupToken()
		if err != nil {
			return fmt.Errorf("generate setup token: %w", err)
		}

		token = generated
	}

	key, err := newEncryptionKey()
	if err != nil {
		return err
	}

	wizard := &setupWizard{conf: conf, generatedKey: key}
	if err := api.RunSetup(ctx, conf.API, token, wizard); err != nil {
		return fmt.Errorf("setup: %w", err)
	}

	log.Info().Str("driver", conf.Store.Driver).Msg("Setup complete, starting the service")

	return nil
}

func newEncryptionKey() (string, error) {
	raw := make([]byte, encryptionKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate encryption key: %w", err)
	}

	return hex.EncodeToString(raw), nil
}

type setupWizard struct {
	conf         *config.Config
	generatedKey string
}

func (w *setupWizard) Defaults() api.SetupDefaults {
	defaults := api.SetupDefaults{
		Version:           version.Version,
		Database:          api.SetupDatabase{Driver: store.DriverSQLite, Path: w.conf.Store.Path},
		DatabaseFromEnv:   config.DatabaseFromEnv(),
		KeyFromEnv:        config.KeyFromEnv(),
		PasswordMinLength: store.MinPasswordLength,
		BootstrapPath:     w.conf.Store.BootstrapPath,
	}

	if !defaults.KeyFromEnv {
		defaults.GeneratedKey = w.generatedKey
	}

	if secret, err := w.conf.API.AdminSecret(); err == nil {
		defaults.AdminFromEnv = w.conf.API.AdminUsername != "" && secret != ""
	}

	return defaults
}

// storeConfig turns the wizard's answers into a store configuration.
func (w *setupWizard) storeConfig(database api.SetupDatabase, key string) (*config.Store, error) {
	conf := *w.conf.Store
	conf.DatabaseURLFile = ""

	switch strings.ToLower(strings.TrimSpace(database.Driver)) {
	case store.DriverSQLite, "":
		conf.Driver = store.DriverSQLite
		conf.DatabaseURL = ""

		if path := strings.TrimSpace(database.Path); path != "" {
			conf.Path = path
		}
	case store.DriverPostgres:
		dsn := strings.TrimSpace(database.URL)
		if dsn == "" {
			return nil, fmt.Errorf("%w: a postgres connection url is required", api.ErrSetupInput)
		}

		conf.Driver = store.DriverPostgres
		conf.DatabaseURL = dsn
	default:
		return nil, fmt.Errorf("%w: %w", api.ErrSetupInput, store.ErrUnknownDriver)
	}

	if !config.KeyFromEnv() {
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("%w: an encryption key is required", api.ErrSetupInput)
		}

		conf.EncryptionKey = key
		conf.EncryptionKeyFile = ""
	}

	return &conf, nil
}

// TestDatabase connects without seeding anything. A sqlite file that does not
// exist yet is not created: only its directory is checked, so an abandoned
// wizard leaves nothing behind that would skip it next time.
func (w *setupWizard) TestDatabase(
	ctx context.Context,
	database api.SetupDatabase,
	key string,
) (*api.SetupDatabaseReport, error) {
	conf, err := w.storeConfig(database, key)
	if err != nil {
		return nil, err
	}

	if conf.Driver == store.DriverSQLite {
		if _, err := os.Stat(conf.Path); errors.Is(err, os.ErrNotExist) {
			return &api.SetupDatabaseReport{}, checkWritableDir(filepath.Dir(conf.Path))
		}
	}

	configStore, err := store.Open(ctx, conf)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = configStore.Close()
	}()

	return inspectStore(ctx, configStore)
}

func inspectStore(ctx context.Context, configStore *store.Store) (*api.SetupDatabaseReport, error) {
	seeded, err := configStore.Seeded(ctx)
	if err != nil || !seeded {
		return &api.SetupDatabaseReport{}, err
	}

	users, err := configStore.UserCount(ctx)
	if err != nil {
		return nil, err
	}

	instances, err := configStore.Instances(ctx)
	if err != nil {
		return nil, err
	}

	// Decrypting every stored password is the only way to know the key fits.
	if _, err := configStore.LoadSnapshot(ctx); err != nil {
		return nil, fmt.Errorf("this database already holds a configuration that the encryption key cannot read: %w", err)
	}

	return &api.SetupDatabaseReport{Existing: true, Users: users, Instances: len(instances)}, nil
}

func checkWritableDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cannot create %s: %w", dir, err)
	}

	probe, err := os.CreateTemp(dir, ".nebula-sync-probe-*")
	if err != nil {
		return fmt.Errorf("cannot write to %s: %w", dir, err)
	}

	_ = probe.Close()

	return os.Remove(probe.Name())
}

func (w *setupWizard) TestPiHole(ctx context.Context, rawURL, password string) error {
	piHole, err := setupPiHole(api.SetupInstance{URL: rawURL, Password: password})
	if err != nil {
		return err
	}

	client := pihole.NewClient(piHole, w.conf.Client.NewHTTPClient())
	if err := client.PostAuth(ctx); err != nil {
		return fmt.Errorf("could not sign in to %s: %w", piHole.URL, err)
	}

	_ = client.DeleteSession(ctx)

	return nil
}

func setupPiHole(instance api.SetupInstance) (model.PiHole, error) {
	parsed, err := url.Parse(strings.TrimSpace(instance.URL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return model.PiHole{}, fmt.Errorf("%w: %q is not an http or https url", api.ErrSetupInput, instance.URL)
	}

	if instance.Password == "" {
		return model.PiHole{}, fmt.Errorf("%w: %s needs a password", api.ErrSetupInput, parsed.Host)
	}

	parsed.Path = strings.TrimSuffix(parsed.Path, "/")

	return model.PiHole{URL: parsed, Password: instance.Password}, nil
}

// setupSeed builds the configuration the wizard describes, in the same shape
// the environment would have produced.
func setupSeed(input api.SetupInput) (*config.Config, error) {
	seed := &config.Config{
		Sync: &config.Sync{
			FullSync:        input.FullSync,
			RunGravity:      input.RunGravity,
			GravitySettings: &config.GravitySettings{},
			ConfigSettings:  &config.ConfigSettings{},
		},
	}

	if cron := strings.TrimSpace(input.Cron); cron != "" {
		if err := schedule.Validate(cron); err != nil {
			return nil, fmt.Errorf("%w: %w", api.ErrSetupInput, err)
		}

		seed.Sync.Cron = &cron
	}

	if input.Primary != nil && strings.TrimSpace(input.Primary.URL) != "" {
		primary, err := setupPiHole(*input.Primary)
		if err != nil {
			return nil, err
		}

		seed.Primary = primary
	} else if len(input.Replicas) > 0 {
		return nil, fmt.Errorf("%w: replicas need a primary to sync from", api.ErrSetupInput)
	}

	for _, instance := range input.Replicas {
		replica, err := setupPiHole(instance)
		if err != nil {
			return nil, err
		}

		seed.Replicas = append(seed.Replicas, replica)
	}

	return seed, nil
}

// Complete writes everything, and records the bootstrap file last: until it
// exists, a restart simply runs the wizard again.
func (w *setupWizard) Complete(ctx context.Context, input api.SetupInput) error {
	conf, err := w.storeConfig(input.Database, input.EncryptionKey)
	if err != nil {
		return err
	}

	seed, err := setupSeed(input)
	if err != nil {
		return err
	}

	adminFromEnv := w.Defaults().AdminFromEnv
	if input.Admin != nil && len(input.Admin.Password) < store.MinPasswordLength {
		return fmt.Errorf("%w: %w", api.ErrSetupInput, store.ErrWeakPassword)
	}

	cleanup := createdSQLiteCleanup(conf)

	if err := provision(ctx, conf, seed, input.Admin, adminFromEnv); err != nil {
		cleanup()
		return err
	}

	if err := w.saveBootstrap(conf, input.StoreKey); err != nil {
		cleanup()
		return err
	}

	conf.Bootstrapped = true
	w.conf.Store = conf

	if !input.StoreKey && !config.KeyFromEnv() {
		log.Warn().Msg("The encryption key was not saved, set ENCRYPTION_KEY before the next restart")
	}

	return nil
}

// createdSQLiteCleanup removes a sqlite database the completion would create
// fresh, and does nothing for an existing one or for postgres.
func createdSQLiteCleanup(conf *config.Store) func() {
	if conf.Driver != store.DriverSQLite {
		return func() {}
	}

	if _, err := os.Stat(conf.Path); !errors.Is(err, os.ErrNotExist) {
		return func() {}
	}

	return func() { removeSQLite(conf.Path) }
}

func (w *setupWizard) saveBootstrap(conf *config.Store, storeKey bool) error {
	bootstrap := &config.Bootstrap{Driver: conf.Driver}

	switch conf.Driver {
	case store.DriverPostgres:
		bootstrap.URL = conf.DatabaseURL
	default:
		bootstrap.Path = conf.Path
	}

	if storeKey && !config.KeyFromEnv() {
		bootstrap.EncryptionKey = conf.EncryptionKey
	}

	return config.SaveBootstrap(w.conf.Store.BootstrapPath, bootstrap)
}

func provision(
	ctx context.Context,
	conf *config.Store,
	seed *config.Config,
	admin *api.SetupAdmin,
	adminFromEnv bool,
) error {
	configStore, err := store.Open(ctx, conf)
	if err != nil {
		return err
	}

	defer func() {
		_ = configStore.Close()
	}()

	report, err := inspectStore(ctx, configStore)
	if err != nil {
		return err
	}

	// An existing database that already has accounts needs no new one. Checked
	// before seeding, so a missing administrator never leaves a half-made database.
	needsAdmin := !adminFromEnv && report.Users == 0
	if needsAdmin && (admin == nil || strings.TrimSpace(admin.Username) == "") {
		return fmt.Errorf("%w: an administrator account is required", api.ErrSetupInput)
	}

	// Reconnecting to a database that is already configured keeps what it holds.
	if !report.Existing {
		if err := configStore.SeedFromEnv(ctx, seed); err != nil {
			return err
		}
	}

	if !needsAdmin {
		return nil
	}

	return provisionAdmin(ctx, configStore, admin)
}

func provisionAdmin(ctx context.Context, configStore *store.Store, admin *api.SetupAdmin) error {
	if _, err := configStore.CreateUser(ctx, strings.TrimSpace(admin.Username), admin.Password, store.RoleAdmin); err != nil {
		if errors.Is(err, store.ErrWeakPassword) || errors.Is(err, store.ErrUserExists) {
			return fmt.Errorf("%w: %w", api.ErrSetupInput, err)
		}

		return err
	}

	return nil
}

func removeSQLite(path string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
}
