//go:build testhooks

package privateprojects

import "time"

// SetLockWaitForTest sets the longest that a pass of w waits in all for locks that other transactions
// hold, two seconds in production. PostgreSQL ends such a wait by its own clock, so a test that moves
// w's clock through many passes spends that time in each. Call it before Run.
func (w *Writer) SetLockWaitForTest(wait time.Duration) { w.lockWait = wait }
