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
	left atomic.Int64
}

type budgetKey struct{}

// WithBudget returns ctx carrying a budget of n requests to GitHub: the GitHub client spends one on
// each request it sends under it (Spend), a token mint and an installation lookup included, and
// refuses each request after the n-th. A budget replaces any budget ctx carried.
func WithBudget(ctx context.Context, n int) context.Context {
	b := &budget{}
	b.left.Store(int64(n))
	return context.WithValue(ctx, budgetKey{}, b)
}

// Spend takes one request from the budget ctx carries, or answers ErrBudgetSpent where none is
// left. A ctx carrying no budget spends nothing and is never refused. A request of a read attempt
// (Begin) counted under a reservation ctx carries (Reserve) uses the reservation while it holds a
// request, and the budget after; a request outside the attempt, such as the token mint before it,
// spends from the budget. It is safe for concurrent use.
func Spend(ctx context.Context) error {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok {
		return nil
	}
	_, attempt := ctx.Value(frameKey{}).(frame)
	if held, reserved := ctx.Value(reservationKey{}).(*reservation); attempt && reserved && held.take() {
		return nil
	}
	if b.left.Add(-1) < 0 {
		return ErrBudgetSpent
	}
	return nil
}

type reservation struct {
	b    *budget
	left atomic.Int64
}

func (r *reservation) take() bool {
	for {
		left := r.left.Load()
		if left <= 0 {
			return false
		}
		if r.left.CompareAndSwap(left, left-1) {
			return true
		}
	}
}

type reservationKey struct{}

// Reserve takes up to n requests from the budget ctx carries, and at least least of them, for a
// read attempt to come, and returns ctx carrying the reservation: the attempt's requests (Spend) use
// it first, and Release gives back what they left. ok is false where fewer than least (and at least
// one) are left, or ctx carries no budget.
func Reserve(ctx context.Context, n, least int) (context.Context, bool) {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok || n <= 0 {
		return ctx, false
	}
	for {
		left := b.left.Load()
		if left <= 0 || left < int64(least) {
			return ctx, false
		}
		took := min(left, int64(n))
		if reserveRace != nil {
			reserveRace()
		}
		if b.left.CompareAndSwap(left, left-took) {
			held := &reservation{b: b}
			held.left.Store(took)
			return context.WithValue(ctx, reservationKey{}, held), true
		}
	}
}

var reserveRace func()

// Release gives back to its budget what the reservation ctx carries (Reserve) holds unused, once.
func Release(ctx context.Context) {
	if held, reserved := ctx.Value(reservationKey{}).(*reservation); reserved {
		if unused := held.left.Swap(0); unused > 0 {
			Raise(context.WithValue(ctx, budgetKey{}, held.b), int(unused))
		}
	}
}

// Remaining is the requests the budget ctx carries has left, and false where ctx carries none.
func Remaining(ctx context.Context) (int, bool) {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok {
		return 0, false
	}
	return int(max(b.left.Load(), 0)), true
}

// Raise adds n requests to the budget ctx carries, for each holder of ctx at once; a negative n
// lowers it. A ctx carrying no budget is left as it is.
func Raise(ctx context.Context, n int) {
	b, ok := ctx.Value(budgetKey{}).(*budget)
	if !ok {
		return
	}
	for {
		left := b.left.Load()
		if b.left.CompareAndSwap(left, max(left, 0)+int64(n)) {
			return
		}
	}
}
