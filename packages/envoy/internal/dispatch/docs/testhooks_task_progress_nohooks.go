//go:build !testhooks

package docs

import "context"

// taskProgressWorker is empty: the production build records no round of the task progress worker
// and holds it under no pause.
type taskProgressWorker struct{}

// taskProgressWorker answers nil: the production build has no worker state to hold.
func (*testHooks) taskProgressWorker() *taskProgressWorker { return nil }

// askedPause answers nil, a channel no pause is ever asked on.
func (*taskProgressWorker) askedPause() <-chan struct{} { return nil }

// bootRoundEnded records nothing.
func (*taskProgressWorker) bootRoundEnded(bool) {}

// endedWhileHeld holds nothing and answers false: no pause is ever asked of the production build's
// worker.
func (*taskProgressWorker) endedWhileHeld(context.Context) bool { return false }
