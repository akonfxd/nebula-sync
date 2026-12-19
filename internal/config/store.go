package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/kelseyhightower/envconfig"
)

type Store struct {
	// Driver is sqlite (the default, a file at Path) or postgres (a server at DatabaseURL).
	Driver            string `default:"sqlite"         envconfig:"DB_DRIVER"`
	Path              string `default:"nebula-sync.db" envconfig:"DB_PATH"`
	DatabaseURL       string `                         envconfig:"DB_URL"`
	DatabaseURLFile   string `                         envconfig:"DB_URL_FILE"`
	EncryptionKey     string `                         envconfig:"ENCRYPTION_KEY"`
	EncryptionKeyFile string `                         envconfig:"ENCRYPTION_KEY_FILE"`
	// BootstrapPath is where the setup wizard records the database it chose.
	BootstrapPath string `default:"nebula-sync.setup.json" envconfig:"BOOTSTRAP_PATH"`
	// PasswordCost is the bcrypt work factor for console accounts. Lower it on
	// slow hardware, where the default makes signing in take seconds.
	PasswordCost int `default:"12" envconfig:"PASSWORD_COST"`

	// Bootstrapped reports that a bootstrap file was found and applied.
	Bootstrapped bool `ignored:"true"`
}

func (c *Config) loadStore() error {
	store := Store{}

	if err := envconfig.Process("", &store); err != nil {
		return fmt.Errorf("store env vars: %w", err)
	}

	bootstrap, found, err := LoadBootstrap(store.BootstrapPath)
	if err != nil {
		return err
	}

	if found {
		store.applyBootstrap(bootstrap)
		store.Bootstrapped = true
	}

	c.Store = &store

	return nil
}

func (s *Store) Key() (string, error) {
	if s.EncryptionKeyFile == "" {
		return s.EncryptionKey, nil
	}

	value, err := os.ReadFile(filepath.Clean(s.EncryptionKeyFile))
	if err != nil {
		return "", fmt.Errorf("read encryption key file: %w", err)
	}

	return strings.TrimSpace(string(value)), nil
}

// URL returns the postgres connection string, read from DB_URL_FILE when set.
func (s *Store) URL() (string, error) {
	if s.DatabaseURLFile == "" {
		return s.DatabaseURL, nil
	}

	value, err := os.ReadFile(filepath.Clean(s.DatabaseURLFile))
	if err != nil {
		return "", fmt.Errorf("read database url file: %w", err)
	}

	return strings.TrimSpace(string(value)), nil
}

// RedactDatabaseString hides the password in a postgres connection string so it can be logged.
func RedactDatabaseString(dsn string) string {
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme == "" {
		return redactValue(dsn)
	}

	return parsed.Redacted()
}

func (s *Store) String() string {
	return fmt.Sprintf(
		"{Driver:%s Path:%s DatabaseURL:%s DatabaseURLFile:%s EncryptionKey:%s EncryptionKeyFile:%s PasswordCost:%d}",
		s.Driver,
		s.Path,
		RedactDatabaseString(s.DatabaseURL),
		s.DatabaseURLFile,
		redactValue(s.EncryptionKey),
		s.EncryptionKeyFile,
		s.PasswordCost,
	)
}
