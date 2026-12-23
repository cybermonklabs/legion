//go:build testhooks

package poolguard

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

// InXidWindow reports whether a held mark has had its transaction ID window opened. The xid
// window rigs read it. Nothing in production opens a window, and the production build has no
// InXidWindow.
func InXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	return ok && state.connection.Load() && state.wrote.written.Load()
}

// OpenXidWindow marks a held connection's transaction ID window and reports whether it did so.
// xidwindowtest.XidTracer, a pgx tracer a test installs on its pool, calls it. No production
// code calls it.
func OpenXidWindow(ctx context.Context) bool {
	state, ok := ctx.Value(holdingKey{}).(*holding)
	if !ok || !state.connection.Load() {
		return false
	}
	state.wrote.written.Store(true)
	return true
}
