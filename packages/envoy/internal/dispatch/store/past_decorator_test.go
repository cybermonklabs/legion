package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type pastKey struct{}

func inThePast(ctx context.Context) context.Context { return context.WithValue(ctx, pastKey{}, true) }

// pastDecorator sends what runs under inThePast in the transactions that asof.Decorate opens, and binds nothing. Package
// asof imports this one, so a test here cannot use its decorator.
func pastDecorator(inner Conn) Conn { return pastConn{inner} }

type pastConn struct{ Conn }

func (c pastConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if ctx.Value(pastKey{}) == nil {
		return c.Conn.QueryRow(ctx, sql, args...)
	}
	tx, err := c.Conn.BeginRead(ctx)
	if err != nil {
		return errRow{err: err}
	}
	return pastRow{Row: tx.QueryRow(ctx, sql, args...), ctx: ctx, tx: tx}
}

func (c pastConn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, options)
	if err != nil || ctx.Value(pastKey{}) == nil {
		return tx, err
	}
	return pastTx{tx}, nil
}

type pastRow struct {
	pgx.Row
	ctx context.Context
	tx  pgx.Tx
}

func (r pastRow) Scan(dest ...any) error {
	defer func() { _ = r.tx.Rollback(r.ctx) }()
	return r.Row.Scan(dest...)
}

type pastTx struct{ pgx.Tx }

func (t pastTx) Unwrapped() pgx.Tx { return t.Tx }

func (t pastTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return pastTx{savepoint}, nil
}
