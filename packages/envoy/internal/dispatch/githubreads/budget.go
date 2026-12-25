package githubreads

import (
	"context"
	"errors"
	"sync/atomic"
)

// ErrBudgetSpent is the error of a request the budget its context carries refused (Spend): the
// request is not sent, and the GitHub client answers this error itself and notes no failed read
// for it (NoteFailure), since GitHub was not asked.
var ErrBudgetSpent = errors.New("githubreads: the GitHub request budget of this pass is spent")

type budget struct {
	size int64
	left atomic.Int64
}

type budgetKey struct{}

// WithBudget returns ctx carrying a budget of n requests to GitHub: the GitHub client spends one on
// each request it sends under it (Spend), a token mint and an installation lookup included, and
// refuses each request after the n-th. A budget replaces any budget ctx carried.
func WithBudget(ctx context.Context, n int) context.Context {
	b := &budget{size: int64(n)}
	b.left.Store(int64(n))
	return context.WithValue(ctx, budgetKey{}, b)
}

// Spend takes one request from the budget ctx carries, or answers ErrBudgetSpent where none is
// left. A ctx carrying no budget spends nothing and is never refused. It is safe for concurrent
// use.
func Spend(ctx context.Context) error {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok {
		return nil
	}
	if b.left.Add(-1) < 0 {
		return ErrBudgetSpent
	}
	return nil
}

// Spent answers how many requests the budget ctx carries has let through (Spend), at most its
// size, or 0 where ctx carries none. It is safe for concurrent use.
func Spent(ctx context.Context) int {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok {
		return 0
	}
	return int(b.size - max(b.left.Load(), 0))
}
