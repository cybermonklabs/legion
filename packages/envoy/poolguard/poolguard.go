package poolguard

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/errgroup"
)

var ErrNestedAcquire = errors.New("this caller already holds a connection of the pool: a second one would deadlock it")

type holding struct {
	connection atomic.Bool
	wrote      atomic.Bool
}
type holdingKey struct{}

func WithTransactionTracking(ctx context.Context) context.Context {
	if ctx.Value(holdingKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, holdingKey{}, &holding{})
}

func Tracked(ctx context.Context) bool {
	_, ok := ctx.Value(holdingKey{}).(*holding)
	return ok
}

// RequestOf returns the opaque identity of the request that ctx belongs to, nil where ctx is not
// tracked. Two contexts with equal identities belong to one request, and it says nothing else.
func RequestOf(ctx context.Context) any {
	if state, ok := ctx.Value(holdingKey{}).(*holding); ok {
		return state
	}
	return nil
}

func ForConcurrentWorker(ctx context.Context) context.Context {
	return context.WithValue(ctx, holdingKey{}, &holding{})
}

func Hold(ctx context.Context) func() {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok {
		return func() {}
	}
	state.connection.Store(true)
	return sync.OnceFunc(func() {
		state.connection.Store(false)
		state.wrote.Store(false)
	})
}

func HoldsConnection(ctx context.Context) (context.Context, func()) {
	ctx = WithTransactionTracking(ctx)
	return ctx, Hold(ctx)
}

func HoldsPooledConnection(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.connection.Load()
}

func Check(ctx context.Context) error {
	if HoldsPooledConnection(ctx) {
		return ErrNestedAcquire
	}
	return nil
}

func InXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.connection.Load() && state.wrote.Load()
}

func OpenXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok || !state.connection.Load() {
		return false
	}
	state.wrote.Store(true)
	return true
}

var loggedSites sync.Map

func logReadRefusal(err error) {
	var caller [1]uintptr
	if runtime.Callers(3, caller[:]) == 0 {
		return
	}
	if _, seen := loggedSites.LoadOrStore(caller[0], struct{}{}); !seen {
		slog.Error("dispatch: second pooled connection requested while one is held", "error", err, "stack", string(debug.Stack()))
	}
}

func ForConcurrentRead(ctx context.Context) (context.Context, error) {
	if err := Check(ctx); err != nil {
		logReadRefusal(err)
		return nil, err
	}
	return context.WithValue(ctx, holdingKey{}, &holding{}), nil
}

func ReadSideBySide(ctx context.Context, reads ...func(context.Context) error) error {
	if len(reads) > 0 {
		if err := Check(ctx); err != nil {
			logReadRefusal(err)
			return err
		}
	}
	group, groupCtx := errgroup.WithContext(ctx)
	for _, read := range reads {
		readCtx, err := ForConcurrentRead(groupCtx)
		if err != nil {
			_ = group.Wait()
			return err
		}
		group.Go(func() error { return read(readCtx) })
	}
	return group.Wait()
}
