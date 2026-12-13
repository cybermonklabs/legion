//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// attemptFaults is empty: the production build arms no conflict fault on an attempt
// (SetConflictFault is the testhooks build's alone).
type attemptFaults struct{}

// hasFault answers false: no fault is armed.
func (*Attempt) hasFault() bool { return false }

// takeFault answers no SQLSTATE: no fault is armed, so no operation is refused by one.
func (*Attempt) takeFault(ConflictPlace, int, string) string { return "" }

// conflictSQL answers no statement: takeFault answers no SQLSTATE, so no caller reaches it.
func conflictSQL(string) string { return "" }

// isConflictSQL answers false: the production build runs no conflictSQL statement.
func isConflictSQL(string) bool { return false }

// armCommitConflict arms nothing: takeFault answers no SQLSTATE, so no caller reaches it.
func armCommitConflict(context.Context, pgx.Tx, string) error { return nil }

// replaceWithConflict leaves batch as it is: takeFault answers no SQLSTATE, so no caller reaches it.
func replaceWithConflict(*pgx.Batch, int, string) {}
