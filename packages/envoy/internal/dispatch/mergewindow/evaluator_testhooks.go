//go:build testhooks

package mergewindow

import "context"

// ResetForTest clears the evaluator's in-memory worker memo and permission-log dedupe set under its
// own lock so post-reset passes ask the conflict worker afresh.
func (e *Evaluator) ResetForTest(_ context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.work = nil
	e.permissionLogged = nil
	return nil
}
