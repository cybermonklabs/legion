package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const shadowReadBound = 5 * time.Second
const shadowSavepoint = "shadow_prefix_read"

type shadowConn interface {
	store.Queryer
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type prefixRead struct {
	ctx  context.Context
	conn shadowConn
}

func ledgerRead(ctx context.Context) prefixRead {
	read := prefixRead{ctx: ctx}
	if ledger := ledgerFrom(ctx); ledger != nil {
		read.conn = ledger.tx
	}
	return read
}

func (sh *roomShadow) readPrefix(read prefixRead) ([]byte, error) {
	if read.conn == nil {
		ctx, cancel := context.WithTimeout(read.ctx, sh.readBound)
		defer cancel()
		rooms, err := sh.service.store.Pool.Rooms()
		if err != nil {
			return nil, err
		}
		tx, err := rooms.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, fmt.Errorf("begin shadow prefix read: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		return sh.materializePrefix(ctx, tx)
	}
	budgeted := budgetedRead{conn: read.conn, deadline: time.Now().Add(sh.readBound)}
	if _, err := read.conn.Exec(read.ctx, "savepoint "+shadowSavepoint); err != nil {
		return nil, fmt.Errorf("open shadow prefix savepoint: %w", err)
	}
	stored, err := sh.materializePrefix(read.ctx, budgeted)
	if _, undo := read.conn.Exec(read.ctx, "rollback to savepoint "+shadowSavepoint+"; release savepoint "+shadowSavepoint); undo != nil {
		return nil, errors.Join(err, fmt.Errorf("roll back shadow prefix savepoint: %w", undo))
	}
	return stored, err
}

func (sh *roomShadow) materializePrefix(ctx context.Context, q store.Queryer) ([]byte, error) {
	history, err := readHistoryHead(ctx, q, sh.room)
	if err != nil {
		return nil, err
	}
	if history.generation != sh.generation || history.head < int64(sh.prefix) {
		return nil, errPrefixFolded
	}
	return sh.service.persistence.pgVersioned().materializeThrough(ctx, q, sh.room, sh.prefix)
}

var errPrefixReadPastBound = errors.New("the read of the write's prefix ran past its bound")

type budgetedRead struct {
	conn     shadowConn
	deadline time.Time
}

func (b budgetedRead) budget(ctx context.Context) error {
	left := time.Until(b.deadline)
	if left <= 0 {
		return errPrefixReadPastBound
	}
	_, err := b.conn.Exec(ctx, store.StatementTimeoutSetting(left))
	return err
}

func (b budgetedRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := b.budget(ctx); err != nil {
		return nil, err
	}
	return b.conn.Query(ctx, sql, args...)
}

func (b budgetedRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := b.budget(ctx); err != nil {
		return refusedRow{err: err}
	}
	return b.conn.QueryRow(ctx, sql, args...)
}

type refusedRow struct{ err error }

func (r refusedRow) Scan(...any) error { return r.err }
