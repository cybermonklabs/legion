package githubreads

import (
	"context"
	"errors"
	"sync/atomic"
)

var ErrBudgetSpent = errors.New("githubreads: the GitHub request budget of this pass is spent")

type budget struct {
	left atomic.Int64
}

type budgetKey struct{}

func WithBudget(ctx context.Context, n int) context.Context {
	b := &budget{}
	b.left.Store(int64(n))
	return context.WithValue(ctx, budgetKey{}, b)
}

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
