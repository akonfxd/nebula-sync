package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lovelaze/nebula-sync/internal/config"
)

// postgresTestURL, when set, runs every store test against postgres instead of
// sqlite, for example:
//
//	NEBULA_TEST_POSTGRES_URL=postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable
const postgresTestURL = "NEBULA_TEST_POSTGRES_URL"

var memorySchemas sync.Map

// usePostgres points conf at a postgres schema of its own when the suite runs
// against postgres. The schema is derived from the sqlite path, so a test that
// reopens the same path reopens the same database.
func usePostgres(t *testing.T, conf *config.Store) {
	t.Helper()

	base := os.Getenv(postgresTestURL)
	if base == "" {
		return
	}

	key := conf.Path
	if key == memoryPath {
		// Every :memory: database is a fresh one.
		counter, _ := memorySchemas.LoadOrStore(t.Name(), new(int))
		n, ok := counter.(*int)
		require.True(t, ok)
		*n++
		key = t.Name() + ":memory:" + string(rune('a'+*n))
	}

	sum := sha256.Sum256([]byte(t.Name() + "|" + key))
	schema := "t_" + hex.EncodeToString(sum[:8])

	admin, err := sql.Open(postgresDriverName, base)
	require.NoError(t, err)

	defer admin.Close()

	_, err = admin.ExecContext(t.Context(), `CREATE SCHEMA IF NOT EXISTS `+schema)
	require.NoError(t, err)

	t.Cleanup(func() {
		cleanup, err := sql.Open(postgresDriverName, base)
		if err == nil {
			_, _ = cleanup.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`)
			_ = cleanup.Close()
		}
	})

	parsed, err := url.Parse(base)
	require.NoError(t, err)

	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()

	conf.Driver = DriverPostgres
	conf.DatabaseURL = parsed.String()
}
