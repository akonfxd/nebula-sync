package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/api"
	"github.com/lovelaze/nebula-sync/internal/config"
	"github.com/lovelaze/nebula-sync/internal/store"
)

const setupTestKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

// clearSetupEnv makes the test independent of whatever the shell exports.
func clearSetupEnv(t *testing.T) {
	t.Helper()

	for _, name := range []string{
		"DB_DRIVER", "DB_URL", "DB_URL_FILE", "ENCRYPTION_KEY", "ENCRYPTION_KEY_FILE",
		"PRIMARY", "PRIMARY_FILE", "API_ADMIN_USERNAME", "API_ADMIN_PASSWORD",
	} {
		t.Setenv(name, "")
	}
}

func setupTestConfig(t *testing.T) *config.Config {
	t.Helper()

	dir := t.TempDir()

	return &config.Config{
		API: &config.API{Enabled: true, Setup: true},
		Store: &config.Store{
			Driver:        store.DriverSQLite,
			Path:          filepath.Join(dir, "nebula-sync.db"),
			BootstrapPath: filepath.Join(dir, "nebula-sync.setup.json"),
			PasswordCost:  store.MinPasswordCost,
		},
		Client: &config.Client{},
	}
}

func TestNeedsSetup(t *testing.T) {
	clearSetupEnv(t)

	conf := setupTestConfig(t)
	assert.True(t, needsSetup(*conf), "fresh install")

	conf.API.Setup = false
	assert.False(t, needsSetup(*conf), "disabled")
	conf.API.Setup = true

	conf.API.Enabled = false
	assert.False(t, needsSetup(*conf), "no console")
	conf.API.Enabled = true

	conf.Store.Bootstrapped = true
	assert.False(t, needsSetup(*conf), "already set up")
	conf.Store.Bootstrapped = false

	t.Setenv("PRIMARY", "http://ph.test|pw")
	assert.False(t, needsSetup(*conf), "seeded from the environment")
	t.Setenv("PRIMARY", "")

	t.Setenv("DB_DRIVER", "postgres")
	assert.False(t, needsSetup(*conf), "database chosen by the environment")
	t.Setenv("DB_DRIVER", "")

	require.NoError(t, os.WriteFile(conf.Store.Path, nil, 0o600))
	assert.False(t, needsSetup(*conf), "an existing database from before the wizard")
}

func setupInput(conf *config.Config) api.SetupInput {
	return api.SetupInput{
		Database:      api.SetupDatabase{Driver: store.DriverSQLite, Path: conf.Store.Path},
		EncryptionKey: setupTestKey,
		StoreKey:      true,
		Admin:         &api.SetupAdmin{Username: "admin", Password: "a-long-password"},
		Primary:       &api.SetupInstance{URL: "http://primary.test/", Password: "p"},
		Replicas:      []api.SetupInstance{{URL: "http://replica.test", Password: "r"}},
		FullSync:      true,
		RunGravity:    true,
		Cron:          "*/15 * * * *",
	}
}

func TestSetupWizard_CompleteProvisionsAndRecordsBootstrap(t *testing.T) {
	clearSetupEnv(t)

	conf := setupTestConfig(t)
	wizard := &setupWizard{conf: conf, generatedKey: setupTestKey}

	require.NoError(t, wizard.Complete(t.Context(), setupInput(conf)))

	bootstrap, found, err := config.LoadBootstrap(conf.Store.BootstrapPath)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, store.DriverSQLite, bootstrap.Driver)
	assert.Equal(t, setupTestKey, bootstrap.EncryptionKey)
	assert.True(t, conf.Store.Bootstrapped)
	assert.False(t, needsSetup(*conf))

	info, err := os.Stat(conf.Store.BootstrapPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	configStore, err := store.Open(t.Context(), conf.Store)
	require.NoError(t, err)

	defer configStore.Close()

	snapshot, err := configStore.LoadSnapshot(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "http://primary.test", snapshot.Primary.URL.String())
	assert.Equal(t, "p", snapshot.Primary.Password)
	require.Len(t, snapshot.Replicas, 1)
	assert.True(t, snapshot.Sync.FullSync)
	assert.True(t, snapshot.Sync.RunGravity)
	require.NotNil(t, snapshot.Sync.Cron)
	assert.Equal(t, "*/15 * * * *", *snapshot.Sync.Cron)

	users, err := configStore.UserCount(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, users)
}

func TestSetupWizard_CompleteWithoutPiholes(t *testing.T) {
	clearSetupEnv(t)

	conf := setupTestConfig(t)
	input := setupInput(conf)
	input.Primary = nil
	input.Replicas = nil

	require.NoError(t, (&setupWizard{conf: conf}).Complete(t.Context(), input))

	configStore, err := store.Open(t.Context(), conf.Store)
	require.NoError(t, err)

	defer configStore.Close()

	instances, err := configStore.Instances(t.Context())
	require.NoError(t, err)
	assert.Empty(t, instances)

	profiles, err := configStore.Profiles(t.Context())
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	assert.True(t, profiles[0].Default)
}

func TestSetupWizard_InvalidInputLeavesNothingBehind(t *testing.T) {
	clearSetupEnv(t)

	for name, mutate := range map[string]func(*api.SetupInput){
		"weak password":      func(in *api.SetupInput) { in.Admin.Password = "short" },
		"no admin":           func(in *api.SetupInput) { in.Admin = nil },
		"bad cron":           func(in *api.SetupInput) { in.Cron = "every tuesday" },
		"replica no primary": func(in *api.SetupInput) { in.Primary = nil },
		"bad url":            func(in *api.SetupInput) { in.Replicas[0].URL = "ftp://x" },
		"no key":             func(in *api.SetupInput) { in.EncryptionKey = "" },
		"postgres no url":    func(in *api.SetupInput) { in.Database = api.SetupDatabase{Driver: "postgres"} },
		"unknown database":   func(in *api.SetupInput) { in.Database.Driver = "mysql" },
	} {
		t.Run(name, func(t *testing.T) {
			conf := setupTestConfig(t)
			input := setupInput(conf)
			mutate(&input)

			err := (&setupWizard{conf: conf}).Complete(t.Context(), input)
			require.ErrorIs(t, err, api.ErrSetupInput)

			_, statErr := os.Stat(conf.Store.Path)
			require.ErrorIs(t, statErr, os.ErrNotExist, "sqlite file left behind")

			_, found, _ := config.LoadBootstrap(conf.Store.BootstrapPath)
			assert.False(t, found, "bootstrap written")
			assert.True(t, needsSetup(*conf), "setup would not run again")
		})
	}
}

func TestSetupWizard_ReconnectKeepsExistingConfiguration(t *testing.T) {
	clearSetupEnv(t)

	conf := setupTestConfig(t)
	require.NoError(t, (&setupWizard{conf: conf}).Complete(t.Context(), setupInput(conf)))

	// Same database, wizard run again, as after losing only the bootstrap file.
	require.NoError(t, os.Remove(conf.Store.BootstrapPath))

	again := setupTestConfig(t)
	again.Store.BootstrapPath = conf.Store.BootstrapPath
	wizard := &setupWizard{conf: again}

	report, err := wizard.TestDatabase(t.Context(), api.SetupDatabase{Path: conf.Store.Path}, setupTestKey)
	require.NoError(t, err)
	assert.True(t, report.Existing)
	assert.Equal(t, 1, report.Users)
	assert.Equal(t, 2, report.Instances)

	_, err = wizard.TestDatabase(t.Context(), api.SetupDatabase{Path: conf.Store.Path},
		"ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff")
	require.Error(t, err, "a wrong key must be caught before it is saved")

	input := setupInput(again)
	input.Database.Path = conf.Store.Path
	input.Admin = nil // the database already has its administrator
	input.Primary = &api.SetupInstance{URL: "http://other.test", Password: "x"}
	input.Replicas = nil
	require.NoError(t, wizard.Complete(t.Context(), input))

	configStore, err := store.Open(t.Context(), again.Store)
	require.NoError(t, err)

	defer configStore.Close()

	snapshot, err := configStore.LoadSnapshot(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "http://primary.test", snapshot.Primary.URL.String(), "existing data was overwritten")
}

func TestSetupWizard_TestDatabaseDoesNotCreateTheFile(t *testing.T) {
	clearSetupEnv(t)

	conf := setupTestConfig(t)
	wizard := &setupWizard{conf: conf}

	report, err := wizard.TestDatabase(t.Context(), api.SetupDatabase{Path: conf.Store.Path}, setupTestKey)
	require.NoError(t, err)
	assert.False(t, report.Existing)

	_, statErr := os.Stat(conf.Store.Path)
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}
