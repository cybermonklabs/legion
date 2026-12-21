// Package cireports stores the target and selection reports of verified CI runs, append-only and
// bounded, and reads a target check's answer at one commit from them (citarget.DeriveAt).
//
// Each report, row and overflow mark keeps the repository name GitHub gave the verified run, and
// every read and bound compares that name without case.
package cireports

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Querier is what the reads run on: a pool, a connection or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Beginner opens the transaction an append writes in.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// BoundError refuses a write that would store past a stored bound at Commit: Bound rows of one
// target (Kind "target", citarget.MaxTargetRows) or Bound selection reports (Kind "selection",
// citarget.MaxSelectionReports). The write stored none of its rows, and its transaction committed
// the permanent overflow marks before it was refused: one for each of Targets, the sorted targets
// of a refused target batch, or the commit's one for a refused selection report, which names no
// target.
type BoundError struct {
	Kind    string
	Bound   int
	Commit  string
	Targets []string
	// full and held are what the refusal's words name besides: the batch's target found at the
	// bound, and the rows or the reports the commit held.
	full string
	held int
}

func (e *BoundError) Error() string {
	if e.Kind == "selection" {
		return fmt.Sprintf("commit %s already holds %d stored selection reports, the per-commit selection bound of %d; this report was refused whole, and the commit is marked over the bound", e.Commit, e.held, e.Bound)
	}
	return fmt.Sprintf("target %s at commit %s already holds %d stored rows, the per-target report bound of %d; the whole batch was refused, and each of its %d targets is marked over the bound at that commit", e.full, e.Commit, e.held, e.Bound, len(e.Targets))
}

// ContradictionError refuses a target batch of an invocation already stored that observes Target
// otherwise: an invocation's identity is immutable. The batch stored none of its rows.
type ContradictionError struct {
	Target string
}

func (e *ContradictionError) Error() string {
	return fmt.Sprintf("target %s contradicts a previously recorded immutable invocation identity", e.Target)
}
