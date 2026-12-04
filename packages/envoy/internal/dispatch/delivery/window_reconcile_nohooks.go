//go:build !testhooks

package delivery

// makeResetSignals makes nothing: the production build has no test reset hook, so the reconcile's
// resetCh and resetWake stay nil and Run wakes on its own wake alone.
func (r *WindowReconcile) makeResetSignals() {}
