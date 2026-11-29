package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const bootstrapFileMode = 0o600

// Bootstrap is what the setup wizard decides about the database: the one piece
// of configuration that cannot live in the database itself. It is written to
// BOOTSTRAP_PATH once setup completes and read on every start after that.
type Bootstrap struct {
	Driver string `json:"driver"`
	Path   string `json:"path,omitempty"`
	URL    string `json:"url,omitempty"`
	// EncryptionKey is only kept here when the operator chose to; otherwise it
	// must come from ENCRYPTION_KEY or ENCRYPTION_KEY_FILE.
	EncryptionKey string `json:"encryptionKey,omitempty"`
}

// LoadBootstrap reads the bootstrap file, reporting false when there is none.
func LoadBootstrap(path string) (*Bootstrap, bool, error) {
	if path == "" {
		return nil, false, nil
	}

	raw, err := os.ReadFile(filepath.Clean(path))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}

	if err != nil {
		return nil, false, fmt.Errorf("read bootstrap file: %w", err)
	}

	var bootstrap Bootstrap
	if err := json.Unmarshal(raw, &bootstrap); err != nil {
		return nil, false, fmt.Errorf("parse bootstrap file %s: %w", path, err)
	}

	return &bootstrap, true, nil
}

// SaveBootstrap writes the file atomically and readable by its owner only,
// since it can hold a database password and the encryption key.
func SaveBootstrap(path string, bootstrap *Bootstrap) error {
	raw, err := json.MarshalIndent(bootstrap, "", "  ")
	if err != nil {
		return fmt.Errorf("encode bootstrap file: %w", err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create bootstrap directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".bootstrap-*")
	if err != nil {
		return fmt.Errorf("write bootstrap file: %w", err)
	}

	defer func() {
		_ = os.Remove(tmp.Name())
	}()

	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write bootstrap file: %w", err)
	}

	if err := tmp.Chmod(bootstrapFileMode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write bootstrap file: %w", err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write bootstrap file: %w", err)
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write bootstrap file: %w", err)
	}

	return nil
}

// DatabaseFromEnv reports whether the environment chooses the database itself,
// in which case it wins over the bootstrap file and setup has nothing to ask.
func DatabaseFromEnv() bool {
	return envSet("DB_DRIVER") || envSet("DB_URL") || envSet("DB_URL_FILE")
}

// KeyFromEnv reports whether the encryption key comes from the environment.
func KeyFromEnv() bool {
	return envSet("ENCRYPTION_KEY") || envSet("ENCRYPTION_KEY_FILE")
}

// SeedFromEnvAvailable reports whether the environment names a primary, which
// means it is meant to provision the database the way upstream always did.
func SeedFromEnvAvailable() bool {
	return envSet("PRIMARY") || envSet("PRIMARY_FILE")
}

// applyBootstrap fills in whatever the environment left to the bootstrap file.
func (s *Store) applyBootstrap(bootstrap *Bootstrap) {
	if !DatabaseFromEnv() {
		s.Driver = bootstrap.Driver

		if bootstrap.Path != "" {
			s.Path = bootstrap.Path
		}

		s.DatabaseURL = bootstrap.URL
		s.DatabaseURLFile = ""
	}

	if !KeyFromEnv() && bootstrap.EncryptionKey != "" {
		s.EncryptionKey = bootstrap.EncryptionKey
	}
}

func envSet(name string) bool {
	value, found := os.LookupEnv(name)

	return found && strings.TrimSpace(value) != ""
}
