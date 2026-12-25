// Package tx stands in for a transaction of another module: an interface whose Commit runs its
// statements inside it.
package tx

import "context"

// Tx is a transaction.
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) error
	Commit(ctx context.Context) error
}

// Stamp is a value of another module, whose value and pointer methods a call can run.
type Stamp struct{ at int }

func (s Stamp) Text() string { return "" }

func (s *Stamp) Set(at int) { s.at = at }
