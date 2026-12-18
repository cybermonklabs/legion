//go:build !testhooks

package poolguard

// xidWindowMark is empty: the production build opens no xid window (OpenXidWindow is the testhooks
// build's alone), so holding has nothing to record.
type xidWindowMark struct{}

// clear does nothing: there is no window to end.
func (*xidWindowMark) clear() {}
