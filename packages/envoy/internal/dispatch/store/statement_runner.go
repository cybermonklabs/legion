package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// StatementRunner runs one declared statement at a time, wherever RunOn placed it.
type StatementRunner interface {
	ExecStatement(ctx context.Context, statement Statement, args ...any) (pgconn.CommandTag, error)
	QueryStatement(ctx context.Context, statement Statement, args ...any) (pgx.Rows, error)
	QueryRowStatement(ctx context.Context, statement Statement, args ...any) pgx.Row
}

// RunOn answers where a statement of an operation that serves both kinds of caller runs: in db where
// db is a store transaction, and by itself, through the typed Pool entries, where db is the Pool.
// It opens no transaction, so two statements sent through it on the Pool commit separately.
func RunOn(db any) StatementRunner {
	switch db := db.(type) {
	case *Pool:
		return db
	case pgx.Tx:
		return transactionRunner{db}
	}
	return refusedRunner{fmt.Errorf("store: %T is neither the store's pool nor a transaction", db)}
}

type transactionRunner struct{ tx pgx.Tx }

func (r transactionRunner) ExecStatement(ctx context.Context, statement Statement, args ...any) (pgconn.CommandTag, error) {
	return statement.Exec(ctx, r.tx, args...)
}

func (r transactionRunner) QueryStatement(ctx context.Context, statement Statement, args ...any) (pgx.Rows, error) {
	return statement.Query(ctx, r.tx, args...)
}

func (r transactionRunner) QueryRowStatement(ctx context.Context, statement Statement, args ...any) pgx.Row {
	return statement.QueryRow(ctx, r.tx, args...)
}

type refusedRunner struct{ err error }

func (r refusedRunner) ExecStatement(context.Context, Statement, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, r.err
}

func (r refusedRunner) QueryStatement(context.Context, Statement, ...any) (pgx.Rows, error) {
	return nil, r.err
}

func (r refusedRunner) QueryRowStatement(context.Context, Statement, ...any) pgx.Row {
	return errRow{err: r.err}
}
