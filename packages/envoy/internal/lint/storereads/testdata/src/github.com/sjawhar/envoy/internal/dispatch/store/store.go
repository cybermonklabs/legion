// Package store stands for internal/dispatch/store: a Queryer is what a read issues its
// statements on.
package store

import "context"

// Queryer is what a read issues its statements on.
type Queryer interface {
	Query(ctx context.Context, sql string) error
}

// Pool is the store's connection pool, on which a read opens a transaction of its own.
type Pool struct{}
