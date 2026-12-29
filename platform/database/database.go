package database

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/XSAM/otelsql"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	"go.opentelemetry.io/otel/attribute"
)

// DBTX is satisfied by both *sql.DB and *sql.Tx.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type DB struct{ *sql.DB }

func Connect(ctx context.Context, dbURL string) (*DB, error) {
	// every query is a span and the pool's state is a metric, through the
	// global OpenTelemetry providers (no-ops until telemetry is started)
	sys := otelsql.WithAttributes(attribute.String("db.system.name", "postgresql"))
	db, err := otelsql.Open("pgx", dbURL, sys, otelsql.WithSpanOptions(otelsql.SpanOptions{
		OmitConnResetSession: true, // pool housekeeping, not work
		OmitRows:             true, // one span per query is enough
		DisableErrSkip:       true, // driver.ErrSkip is a fallback signal, not an error
	}))
	if err != nil {
		return nil, err
	}
	if _, err := otelsql.RegisterDBStatsMetrics(db, sys); err != nil {
		db.Close()
		return nil, err
	}

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, err
	}

	// connection pool settings
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(25)
	db.SetConnMaxLifetime(5 * time.Minute)

	return &DB{db}, nil
}

func IsUniqueViolation(err error) bool {
	var pqErr *pgconn.PgError
	return errors.As(err, &pqErr) && pqErr.Code == "23505"
}

func IsRestrictViolation(err error) bool {
	var pqErr *pgconn.PgError
	return errors.As(err, &pqErr) && pqErr.Code == "23001"
}

// IsSuperuser reports whether the connected role is a Postgres superuser,
// which bypasses every grant and can switch triggers off.
func (d *DB) IsSuperuser(ctx context.Context) (bool, error) {
	var super bool
	err := d.QueryRowContext(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&super)
	return super, err
}
