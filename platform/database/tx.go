package database

import (
	"context"
	"database/sql"

	"github.com/irfanali17899/fintech/platform/errdefs"
)

type TxRunner interface {
	InTx(ctx context.Context, fn func(tx *sql.Tx) error) error
	InSnapshot(ctx context.Context, fn func(tx *sql.Tx) error) error
}

// InTx runs fn inside a transaction. Commit on nil, rollback on error or panic.
func InTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	return inTx(ctx, db, nil, fn)
}

func inTx(ctx context.Context, db *sql.DB, opts *sql.TxOptions, fn func(tx *sql.Tx) error) (err error) {
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return errdefs.Internalf(err, "begin tx")
	}

	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback()
			return
		}
		err = tx.Commit()
	}()

	return fn(tx)
}

func (d *DB) InTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return InTx(ctx, d.DB, fn)
}

// InSnapshot runs fn in a read-only REPEATABLE READ transaction: every query
// in it sees the database as of the first one.
func (d *DB) InSnapshot(ctx context.Context, fn func(tx *sql.Tx) error) error {
	return inTx(ctx, d.DB, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, fn)
}
