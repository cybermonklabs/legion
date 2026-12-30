package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type beforeWriteKey struct{}

// BeforeWrite checks a request before its storing transaction takes a connection.
// The function it returns, which may be nil, runs once that transaction has committed.
// It never runs after a rollback, or after a begin, a before-commit step or a COMMIT that failed.
type BeforeWrite func(ctx context.Context) (committed func(), err error)

// WithBeforeWrite runs check before each storing transaction opened under ctx.
// Single-statement writes use WriteQueryRow; read-only transactions do not run the check.
// A nil check clears the callback from derived work that has no request.
func WithBeforeWrite(ctx context.Context, check BeforeWrite) context.Context {
	return context.WithValue(ctx, beforeWriteKey{}, check)
}

func beforeWrite(ctx context.Context) (func(), error) {
	if check, ok := ctx.Value(beforeWriteKey{}).(BeforeWrite); ok && check != nil {
		return check(ctx)
	}
	return nil, nil
}

// WriteQueryRow admits a single-statement write before its implicit transaction takes a connection.
// A Scan that returns no error is that transaction's commit.
func (p *Pool) WriteQueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := p.guard(ctx); err != nil {
		return errRow{err: err}
	}
	committed, err := beforeWrite(ctx)
	if err != nil {
		return errRow{err: err}
	}
	row := p.conn.QueryRow(ctx, sql, args...)
	if committed == nil {
		return row
	}
	return committedRow{Row: row, committed: committed}
}

type committedRow struct {
	pgx.Row
	committed func()
}

func (r committedRow) Scan(dest ...any) error {
	if err := r.Row.Scan(dest...); err != nil {
		return err
	}
	r.committed()
	return nil
}
