package store

import "context"

// ExecStatement runs a declared statement outside a transaction.
func (p *Pool) ExecStatement(ctx context.Context, statement Statement, args ...any) error {
	return p.pool.Exec(ctx, statement.sql, args...)
}

// QueryStatement runs a declared statement outside a transaction.
func (p *Pool) QueryStatement(ctx context.Context, statement Statement, args ...any) error {
	return p.pool.Query(ctx, statement.sql, args...)
}

// QueryRowStatement runs a declared statement outside a transaction.
func (p *Pool) QueryRowStatement(ctx context.Context, statement Statement, args ...any) error {
	return p.pool.QueryRow(ctx, statement.sql, args...)
}

// ExecLockWaitStatement takes a declared lock outside a transaction.
func (p *Pool) ExecLockWaitStatement(ctx context.Context, statement Statement, args ...any) error {
	return p.pool.Exec(ctx, statement.sql, args...)
}
