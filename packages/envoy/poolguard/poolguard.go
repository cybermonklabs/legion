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

// Pin is a connection one request keeps between its statements, so its calls run on one
// connection however many statements they send (store.PinConnection). The mark carries it, and
// the pool that pinned it serves the request's calls on it.
type Pin interface {
	// Held reports whether the pin holds a connection or a call runs on it.
	Held() bool
}

type holding struct {
	connection atomic.Bool
	wrote      atomic.Bool
	pin        Pin
	// request is the mark ForConcurrentRead split this one from, nil for a mark of its own: a
	// refusal of the request (RefuseRequest) is kept there, so it reaches every read the request
	// runs side by side.
	request *holding
	refusal atomic.Pointer[error]
}

// owner is the mark a refusal is kept on: the request's own, for a mark split from it.
func (h *holding) owner() *holding {
	if h.request != nil {
		return h.request
	}
	return h
}

type holdingKey struct{}

// WithTransactionTracking marks a sequential caller, preserving an existing mark.
func WithTransactionTracking(ctx context.Context) context.Context {
	if ctx.Value(holdingKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, holdingKey{}, &holding{})
}

// WithPin returns ctx with a fresh mark that carries pin (store.PinConnection).
func WithPin(ctx context.Context, pin Pin) context.Context {
	return context.WithValue(ctx, holdingKey{}, &holding{pin: pin})
}

// PinOf is the pin ctx's mark carries, or nil.
func PinOf(ctx context.Context) Pin {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok {
		return nil
	}
	return state.pin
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

// ConnectionHeld reports whether ctx's caller holds a connection: one its mark holds
// (HoldsPooledConnection), or its request's pinned connection while that holds one.
func ConnectionHeld(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && (state.connection.Load() || (state.pin != nil && state.pin.Held()))
}

// Check refuses a second acquisition while ctx's mark holds a connection.
func Check(ctx context.Context) error {
	if HoldsPooledConnection(ctx) {
		return ErrNestedAcquire
	}
	return nil
}

// RefuseRequest records refusal on ctx's request: every connection the request asks for from
// then on, its reads side by side included, is refused with it, and so is its commit
// (store.CommitRefusal). The first refusal recorded stands. A context with no mark records nothing.
func RefuseRequest(ctx context.Context, refusal error) {
	if state, ok := ctx.Value(holdingKey{}).(*holding); ok {
		state.owner().refusal.CompareAndSwap(nil, &refusal)
	}
}

// Refused is the refusal RefuseRequest recorded on ctx's request, or nil.
func Refused(ctx context.Context) error {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok {
		return nil
	}
	if refusal := state.owner().refusal.Load(); refusal != nil {
		return *refusal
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

// ForConcurrentRead returns a fresh mark split from ctx's, or refuses a caller already holding a
// connection (ConnectionHeld). The split mark keeps the request's refusal (RefuseRequest).
func ForConcurrentRead(ctx context.Context) (context.Context, error) {
	if ConnectionHeld(ctx) {
		logReadRefusal(ErrNestedAcquire)
		return nil, ErrNestedAcquire
	}
	split := &holding{}
	if state, ok := ctx.Value(holdingKey{}).(*holding); ok {
		split.request = state.owner()
	}
	return context.WithValue(ctx, holdingKey{}, split), nil
}

// ReadSideBySide runs each read on its own mark and returns the first error. Under a read limit
// (WithReadLimit) at most that many of them run at once, counting the caller's own read where the
// caller is itself one read of a limited group, which gives its place back while its reads run.
func ReadSideBySide(ctx context.Context, reads ...func(context.Context) error) error {
	if len(reads) > 0 && ConnectionHeld(ctx) {
		logReadRefusal(ErrNestedAcquire)
		return ErrNestedAcquire
	}
	limit := readLimitOf(ctx)
	var waiting *readPlace
	if limit != nil {
		if waiting, _ = ctx.Value(readPlaceKey{}).(*readPlace); waiting != nil && !waiting.let() {
			waiting = nil
		}
	}
	group, groupCtx := errgroup.WithContext(ctx)
	for _, read := range reads {
		readCtx, err := ForConcurrentRead(groupCtx)
		if err != nil {
			_ = group.Wait()
			_ = waiting.take(ctx)
			return err
		}
		if limit == nil {
			group.Go(func() error { return read(readCtx) })
			continue
		}
		place := &readPlace{limit: limit}
		readCtx = context.WithValue(readCtx, readPlaceKey{}, place)
		group.Go(func() error {
			if err := place.take(readCtx); err != nil {
				return err
			}
			defer place.let()
			return read(readCtx)
		})
	}
	err := group.Wait()
	if takeErr := waiting.take(ctx); err == nil {
		err = takeErr
	}
	return err
}

type readLimitKey struct{}

type readPlaceKey struct{}

type readLimit chan struct{}

// WithReadLimit returns ctx under which ReadSideBySide runs at most n reads at once, however
// deeply its groups nest. A context already under a limit keeps it.
func WithReadLimit(ctx context.Context, n int) context.Context {
	if readLimitOf(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, readLimitKey{}, readLimit(make(chan struct{}, max(n, 1))))
}

func readLimitOf(ctx context.Context) readLimit {
	limit, _ := ctx.Value(readLimitKey{}).(readLimit)
	return limit
}

// readPlace is one read's place under a read limit, held while the read runs.
type readPlace struct {
	limit readLimit
	held  atomic.Bool
}

func (p *readPlace) take(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	select {
	case p.limit <- struct{}{}:
		p.held.Store(true)
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (p *readPlace) let() bool {
	if p == nil || !p.held.CompareAndSwap(true, false) {
		return false
	}
	<-p.limit
	return true
}
