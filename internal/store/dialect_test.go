package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDialect_rebind(t *testing.T) {
	query := `SELECT '?' AS literal, "a?b" FROM t WHERE a = ? AND b IN (?, ?)`

	assert.Equal(t, query, sqliteDialect.rebind(query))
	assert.Equal(t,
		`SELECT '?' AS literal, "a?b" FROM t WHERE a = $1 AND b IN ($2, $3)`,
		postgresDialect.rebind(query))
}

// Both dialects must describe the same schema history, or a database could
// not be moved from one to the other.
func TestMigrations_sameVersionsForEveryDialect(t *testing.T) {
	sqlite, err := migrationNames(sqliteDialect)
	require.NoError(t, err)

	postgres, err := migrationNames(postgresDialect)
	require.NoError(t, err)

	assert.Equal(t, sqlite, postgres)
}

func TestViolations_postgresCodes(t *testing.T) {
	unique := &pgconn.PgError{Code: pgUniqueViolation}
	foreign := &pgconn.PgError{Code: pgForeignKeyViolation}

	assert.True(t, isUniqueViolation(unique))
	assert.False(t, isUniqueViolation(foreign))
	assert.True(t, isForeignKeyViolation(foreign))
	assert.False(t, isForeignKeyViolation(unique))
	assert.True(t, isUniqueViolation(errors.New("UNIQUE constraint failed: user.username")))
	assert.False(t, isUniqueViolation(nil))
}
