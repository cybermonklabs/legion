// Package store stands for internal/dispatch/store: a Queryer is what a read issues its
// statements on, and a Batch queues statements to send at once.
package store

import "context"

// Queryer is what a read issues its statements on.
type Queryer interface {
	Query(ctx context.Context, sql string) error
}

// Batch is statements queued to send at once.
type Batch struct{}
