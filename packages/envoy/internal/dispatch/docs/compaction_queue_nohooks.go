//go:build !testhooks

package docs

// pauseState is empty: the production build has no Quiesce, so nothing holds the compaction
// queue. The testhooks build's twin is what Quiesce holds it with (compactionQueue.hold).
type pauseState struct{}

// held answers false: nothing holds the queue.
func (*pauseState) held() bool { return false }

// stepStarted does nothing: no Quiesce waits for a step.
func (*pauseState) stepStarted() {}

// stepEnded does nothing: no Quiesce waits for a step.
func (*pauseState) stepEnded() {}
