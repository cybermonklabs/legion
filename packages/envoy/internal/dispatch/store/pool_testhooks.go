//go:build testhooks

package store

import (
	"context"
	"sync/atomic"
)

// xidWindowMark is holding's record that a test's statement tracer saw the transaction write
// (OpenXidWindow), which is what gives it its transaction id. The release that clears holding's
// connection clears it too (clear).
type xidWindowMark struct {
	written atomic.Bool
}

// clear ends the xid window: the transaction that held it has ended.
func (m *xidWindowMark) clear() { m.written.Store(false) }

// InXidWindow reports whether ctx's caller holds one of this pool's connections and its
// transaction is inside its xid window: a test's statement tracer saw a statement of it write
// (OpenXidWindow), so it holds a transaction id from there until it ends. storetest.XidTracer's
// openWindow reads it before it opens a window (store.OpenXidWindow), and a rig that wraps a
// collaborator can read it to refuse a call made inside the window; no rig wraps one today.
// Nothing in production opens a window, so there it is always false, and nothing in production
// reads it.
func InXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.connection.Load() && state.wrote.written.Load()
}

// OpenXidWindow is the xid window rigs' hook: storetest.XidTracer, a pgx tracer a test installs on
// its pool, calls it with the context of the first statement whose own result says it wrote, inline
// or in a batch, and from then until the transaction ends InXidWindow answers true for that context
// and every context derived from it. It reports whether it marked anything: a context the pool
// cannot see, or one that holds no connection, has nothing to mark. No production code calls it.
func OpenXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok || !state.connection.Load() {
		return false
	}
	state.wrote.written.Store(true)
	return true
}
