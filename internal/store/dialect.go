package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	DriverSQLite   = "sqlite"
	DriverPostgres = "postgres"

	pgUniqueViolation     = "23505"
	pgForeignKeyViolation = "23503"
)

// dialect is the little that differs between the supported databases. Every
// query in this package is written once, with ? placeholders, and rebound here.
type dialect struct {
	name          string
	migrationsDir string
	numbered      bool
}

const rebindGrowth = 8 // a rebound placeholder ($NN) is longer than a ?

var (
	sqliteDialect   = dialect{name: DriverSQLite, migrationsDir: "migrations/sqlite"}
	postgresDialect = dialect{name: DriverPostgres, migrationsDir: "migrations/postgres", numbered: true}
)

// rebind turns ? placeholders into $1, $2, … for databases that need them. A ?
// inside a quoted literal or identifier is left alone.
func (d dialect) rebind(query string) string {
	if !d.numbered || !strings.Contains(query, "?") {
		return query
	}

	var (
		out   strings.Builder
		quote rune
		n     int
	)

	out.Grow(len(query) + rebindGrowth)

	for _, r := range query {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case r == '?':
			n++
			_, _ = out.WriteString("$" + strconv.Itoa(n))

			continue
		}

		_, _ = out.WriteRune(r)
	}

	return out.String()
}

// database wraps *sql.DB so that every query is rebound for its dialect.
type database struct {
	*sql.DB
	dialect dialect
}

func (d *database) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return d.DB.ExecContext(ctx, d.dialect.rebind(query), args...)
}

func (d *database) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return d.DB.QueryContext(ctx, d.dialect.rebind(query), args...)
}

func (d *database) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.DB.QueryRowContext(ctx, d.dialect.rebind(query), args...)
}

func (d *database) BeginTx(ctx context.Context, opts *sql.TxOptions) (*transaction, error) {
	tx, err := d.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}

	return &transaction{Tx: tx, dialect: d.dialect}, nil
}

// transaction is the *sql.Tx counterpart of database.
type transaction struct {
	*sql.Tx
	dialect dialect
}

func (t *transaction) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return t.Tx.ExecContext(ctx, t.dialect.rebind(query), args...)
}

func (t *transaction) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return t.Tx.QueryContext(ctx, t.dialect.rebind(query), args...)
}

func (t *transaction) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return t.Tx.QueryRowContext(ctx, t.dialect.rebind(query), args...)
}

// insertID runs an INSERT … RETURNING id and returns the new row's id. Both
// databases support RETURNING, unlike LastInsertId, which postgres lacks.
func insertID(ctx context.Context, q querier, query string, args ...any) (int64, error) {
	var id int64
	if err := q.QueryRowContext(ctx, query+` RETURNING id`, args...).Scan(&id); err != nil {
		return 0, err
	}

	return id, nil
}

func pgErrorCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}

	return ""
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}

	if code := pgErrorCode(err); code != "" {
		return code == pgUniqueViolation
	}

	return strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}

func isForeignKeyViolation(err error) bool {
	if err == nil {
		return false
	}

	if code := pgErrorCode(err); code != "" {
		return code == pgForeignKeyViolation
	}

	return strings.Contains(strings.ToLower(err.Error()), "foreign key constraint")
}
