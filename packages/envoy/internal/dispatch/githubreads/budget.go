package githubreads

import (
	"context"
	"errors"
	"sync/atomic"
)

// ErrBudgetSpent is the error of a request the budget its context carries refused (Spend): the
// request is not sent.
var ErrBudgetSpent = errors.New("githubreads: the GitHub request budget of this pass is spent")

type budget struct {
	n    int64
	left atomic.Int64
}

type budgetKey struct{}

// WithBudget returns ctx carrying a budget of n requests to GitHub: the GitHub client spends one on
// each request it sends under it (Spend), a token mint and an installation lookup included, and
// refuses each request after the n-th. A budget replaces any budget ctx carried.
func WithBudget(ctx context.Context, n int) context.Context {
	b := &budget{n: int64(n)}
	b.left.Store(int64(n))
	return context.WithValue(ctx, budgetKey{}, b)
}

// Spend takes one request from the budget ctx carries, or answers ErrBudgetSpent where none is
// left, and records that refusal in ctx's register (NoteRefused) under the pass's key. A ctx
// carrying no budget spends nothing and is never refused. It is safe for concurrent use.
func Spend(ctx context.Context) error {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok {
		return nil
	}
	if b.left.Add(-1) < 0 {
		NoteRefused(ctx, Refusal{Key: PassKey, Reason: ReasonPassBudget})
		return ErrBudgetSpent
	}
	return nil
}

// Spent is how many requests the budget ctx carries has let through (Spend), or 0 where ctx
// carries none.
func Spent(ctx context.Context) int {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok {
		return 0
	}
	return int(b.n - max(b.left.Load(), 0))
}
