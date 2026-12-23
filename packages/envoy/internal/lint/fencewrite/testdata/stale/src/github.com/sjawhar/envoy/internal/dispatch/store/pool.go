// Package store stands in for the store: its Pool is the shared pool.
package store

import "context"

// Tx is a transaction: it has a Commit.
type Tx interface {
	Commit(ctx context.Context) error
}

// Pool is the shared pool.
type Pool struct{}

func (p *Pool) Query(ctx context.Context, sql string, args ...any) error { return nil }

func (p *Pool) Begin(ctx context.Context) (Tx, error) { return nil, nil }
