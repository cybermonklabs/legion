// Package poolguard tracks a caller's pooled connection and refuses a second acquisition.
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

// ErrNestedAcquire reports a second connection requested under a held mark.
var ErrNestedAcquire = errors.New("this caller already holds a connection of the pool: a second one would deadlock it")

// holding is a caller's mark. slot records that the caller holds a slot of a write limit (Dispatch
// store's WithWriteLimiter), from the begin or the acquire that took it until the transaction ends
// or the connection is released, so a begin or an acquire under the mark meanwhile takes no second
// one (HoldsWriteSlot, MarkWriteSlot).
type holding struct {
	connection atomic.Bool
	wrote      atomic.Bool
	slot       atomic.Bool
}
type holdingKey struct{}

// WithTransactionTracking marks a sequential caller, preserving an existing mark.
func WithTransactionTracking(ctx context.Context) context.Context {
	if ctx.Value(holdingKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, holdingKey{}, &holding{})
}

// Tracked reports whether ctx carries a connection mark.
func Tracked(ctx context.Context) bool {
	_, ok := ctx.Value(holdingKey{}).(*holding)
	return ok
}

// ForConcurrentWorker returns a context with a fresh mark for an independent worker.
func ForConcurrentWorker(ctx context.Context) context.Context {
	return context.WithValue(ctx, holdingKey{}, &holding{})
}

// Hold marks the caller as holding a connection until its non-nil release is called.
// The release is safe to call more than once.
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

// HoldsConnection marks ctx and holds its mark until the release is called.
func HoldsConnection(ctx context.Context) (context.Context, func()) {
	ctx = WithTransactionTracking(ctx)
	return ctx, Hold(ctx)
}

// HoldsPooledConnection reports whether the mark currently holds a connection.
func HoldsPooledConnection(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.connection.Load()
}

// Check refuses a second acquisition while ctx's mark holds a connection.
func Check(ctx context.Context) error {
	if HoldsPooledConnection(ctx) {
		return ErrNestedAcquire
	}
	return nil
}

// InXidWindow reports whether a held mark has had its transaction ID window opened.
func InXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.connection.Load() && state.wrote.Load()
}

// OpenXidWindow marks a held connection's transaction ID window and reports whether it did so.
func OpenXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok || !state.connection.Load() {
		return false
	}
	state.wrote.Store(true)
	return true
}

// HoldsWriteSlot reports whether ctx's mark records a write slot its caller holds (MarkWriteSlot).
func HoldsWriteSlot(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.slot.Load()
}

// MarkWriteSlot records on ctx's mark that its caller holds a write slot, and answers the release
// that clears the record, which is safe to call more than once. A context with no mark records
// nothing, and its release does nothing.
func MarkWriteSlot(ctx context.Context) func() {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok {
		return func() {}
	}
	state.slot.Store(true)
	return sync.OnceFunc(func() { state.slot.Store(false) })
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

// ForConcurrentRead returns a fresh mark, or refuses a caller already holding a connection.
func ForConcurrentRead(ctx context.Context) (context.Context, error) {
	if err := Check(ctx); err != nil {
		logReadRefusal(err)
		return nil, err
	}
	return context.WithValue(ctx, holdingKey{}, &holding{}), nil
}

// ReadSideBySide runs each read on its own mark and returns the first error.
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
