package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver.
	"github.com/rs/zerolog/log"
	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver.

	"github.com/lovelaze/nebula-sync/internal/config"
)

//go:embed migrations/sqlite/*.sql migrations/postgres/*.sql
var migrationsFS embed.FS

const (
	sqliteDriverName   = "sqlite"
	postgresDriverName = "pgx"
	memoryPath         = ":memory:"

	busyTimeoutMillis = 5000
	journalWAL        = "WAL"
	journalDelete     = "DELETE"

	// postgres may still be starting when we are, typically under compose.
	postgresConnectTimeout = 60 * time.Second
	postgresRetryDelay     = 2 * time.Second

	// migrationLockID serialises migrations when several processes open the
	// same postgres database at once, such as an init container and the app.
	migrationLockID = 0x6e65_6275_6c61

	settingSchemaVersion = "schema_version"
	settingSeededFromEnv = "seeded_from_env"
)

var ErrUnknownDriver = errors.New("DB_DRIVER must be sqlite or postgres")

type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type Store struct {
	db     *database
	cipher *secretCipher
	cost   int
	absent func() []byte
}

func Open(ctx context.Context, conf *config.Store) (*Store, error) {
	key, err := conf.Key()
	if err != nil {
		return nil, err
	}

	cipher, err := newSecretCipher(key)
	if err != nil {
		return nil, err
	}

	if !cipher.enabled() {
		log.Warn().Msg("No encryption key configured, secrets are stored in plaintext")
	}

	db, location, err := openConfigured(ctx, conf)
	if err != nil {
		return nil, err
	}

	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}

	log.Info().Str("driver", db.dialect.name).Str("location", location).Msg("Opened configuration database")

	cost := clampPasswordCost(conf.PasswordCost)

	return &Store{db: db, cipher: cipher, cost: cost, absent: absentUserDigest(cost)}, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}

	if err := s.db.Close(); err != nil {
		return fmt.Errorf("close database: %w", err)
	}

	return nil
}

// Driver names the database the store is backed by.
func (s *Store) Driver() string {
	return s.db.dialect.name
}

// openConfigured opens the database conf asks for and returns it with a
// description of where it lives that is safe to log.
func openConfigured(ctx context.Context, conf *config.Store) (*database, string, error) {
	switch strings.ToLower(strings.TrimSpace(conf.Driver)) {
	case "", DriverSQLite:
		db, err := openSQLite(ctx, conf.Path)
		if err != nil {
			return nil, "", err
		}

		return &database{DB: db, dialect: sqliteDialect}, conf.Path, nil
	case DriverPostgres:
		dsn, err := conf.URL()
		if err != nil {
			return nil, "", err
		}

		db, err := openPostgres(ctx, dsn)
		if err != nil {
			return nil, "", err
		}

		return &database{DB: db, dialect: postgresDialect}, config.RedactDatabaseString(dsn), nil
	default:
		return nil, "", fmt.Errorf("%w, not %q", ErrUnknownDriver, conf.Driver)
	}
}

func openSQLite(ctx context.Context, path string) (*sql.DB, error) {
	if path == memoryPath {
		db, err := sql.Open(sqliteDriverName, dataSourceName(path, ""))
		if err != nil {
			return nil, fmt.Errorf("open database: %w", err)
		}

		db.SetMaxOpenConns(1)

		return db, pingDatabase(ctx, db)
	}

	db, err := sql.Open(sqliteDriverName, dataSourceName(path, journalWAL))
	if err == nil {
		err = pingDatabase(ctx, db)
		if err == nil {
			return db, nil
		}

		_ = db.Close()
	}

	log.Warn().Err(err).Msg("Write-ahead logging unavailable, falling back to delete journal mode")

	db, err = sql.Open(sqliteDriverName, dataSourceName(path, journalDelete))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	if err := pingDatabase(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return db, nil
}

// openPostgres connects, retrying for a while so that the service can start
// alongside a database that is still coming up.
func openPostgres(ctx context.Context, dsn string) (*sql.DB, error) {
	if dsn == "" {
		return nil, errors.New("DB_DRIVER=postgres needs DB_URL or DB_URL_FILE")
	}

	db, err := sql.Open(postgresDriverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	deadline := time.Now().Add(postgresConnectTimeout)

	for {
		err = pingDatabase(ctx, db)
		if err == nil {
			return db, nil
		}

		// An answer from the server, such as a wrong password or a missing
		// database, will not fix itself by waiting.
		if pgErrorCode(err) != "" || time.Now().After(deadline) || ctx.Err() != nil {
			_ = db.Close()
			return nil, err
		}

		log.Warn().Err(err).Msg("Database not reachable yet, retrying")

		select {
		case <-ctx.Done():
			_ = db.Close()
			return nil, err
		case <-time.After(postgresRetryDelay):
		}
	}
}

func dataSourceName(path, journalMode string) string {
	pragmas := []string{
		"_pragma=busy_timeout(" + strconv.Itoa(busyTimeoutMillis) + ")",
		"_pragma=foreign_keys(1)",
	}

	if journalMode != "" {
		pragmas = append(pragmas, "_pragma=journal_mode("+journalMode+")")
	}

	return "file:" + filepath.ToSlash(path) + "?" + strings.Join(pragmas, "&")
}

func pingDatabase(ctx context.Context, db *sql.DB) error {
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}

	return nil
}

func migrate(ctx context.Context, db *database) error {
	if err := createSettingTable(ctx, db); err != nil {
		return err
	}

	names, err := migrationNames(db.dialect)
	if err != nil {
		return err
	}

	for _, name := range names {
		version, err := migrationVersion(name)
		if err != nil {
			return err
		}

		applied, err := applyMigration(ctx, db, name, version)
		if err != nil {
			return fmt.Errorf("apply migration %s: %w", name, err)
		}

		if applied {
			log.Info().Str("migration", name).Msg("Applied database migration")
		}
	}

	return nil
}

func createSettingTable(ctx context.Context, db *database) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("create setting table: %w", err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	if err := lockMigrations(ctx, tx); err != nil {
		return err
	}

	if _, err := tx.ExecContext(
		ctx,
		`CREATE TABLE IF NOT EXISTS setting (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	); err != nil {
		return fmt.Errorf("create setting table: %w", err)
	}

	return tx.Commit()
}

// lockMigrations holds a postgres advisory lock until tx ends, so that two
// processes migrating the same database take turns. SQLite needs nothing: its
// write transactions are already exclusive.
func lockMigrations(ctx context.Context, tx *transaction) error {
	if tx.dialect.name != DriverPostgres {
		return nil
	}

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?)`, int64(migrationLockID)); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}

	return nil
}

func migrationNames(d dialect) ([]string, error) {
	entries, err := fs.ReadDir(migrationsFS, d.migrationsDir)
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}

	slices.Sort(names)

	return names, nil
}

func migrationVersion(name string) (int, error) {
	prefix, _, found := strings.Cut(name, "_")
	if !found {
		return 0, fmt.Errorf("migration %s: name must start with a version prefix", name)
	}

	version, err := strconv.Atoi(prefix)
	if err != nil {
		return 0, fmt.Errorf("migration %s: %w", name, err)
	}

	return version, nil
}

// applyMigration runs one migration unless the database already has it. The
// version is read inside the transaction, after taking the lock, so a
// migration that another process just applied is skipped rather than repeated.
func applyMigration(ctx context.Context, db *database, name string, version int) (bool, error) {
	statements, err := migrationsFS.ReadFile(path.Join(db.dialect.migrationsDir, name))
	if err != nil {
		return false, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}

	defer func() {
		_ = tx.Rollback()
	}()

	if err := lockMigrations(ctx, tx); err != nil {
		return false, err
	}

	current, err := schemaVersion(ctx, tx)
	if err != nil {
		return false, err
	}

	if version <= current {
		return false, nil
	}

	// Executed on the raw transaction: migrations hold no placeholders to rebind.
	if _, err := tx.Tx.ExecContext(ctx, string(statements)); err != nil {
		return false, err
	}

	if err := setSetting(ctx, tx, settingSchemaVersion, strconv.Itoa(version)); err != nil {
		return false, err
	}

	return true, tx.Commit()
}

func schemaVersion(ctx context.Context, q querier) (int, error) {
	value, found, err := getSetting(ctx, q, settingSchemaVersion)
	if err != nil || !found {
		return 0, err
	}

	version, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("stored schema version %q: %w", value, err)
	}

	return version, nil
}

func getSetting(ctx context.Context, q querier, key string) (string, bool, error) {
	var value string

	err := q.QueryRowContext(ctx, `SELECT value FROM setting WHERE key = ?`, key).Scan(&value)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read setting %s: %w", key, err)
	default:
		return value, true, nil
	}
}

func setSetting(ctx context.Context, q querier, key, value string) error {
	query := `INSERT INTO setting (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`
	if _, err := q.ExecContext(ctx, query, key, value); err != nil {
		return fmt.Errorf("write setting %s: %w", key, err)
	}

	return nil
}
