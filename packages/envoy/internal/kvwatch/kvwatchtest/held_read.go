package kvwatchtest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// FinishHeldRead ends the window of the read window holds, once the test has written in it, and
// waits for that read, w's, to complete: it lets the read begin (Release), waits until the read
// follows its bucket at its scan's end or waits past it for its consumer to deliver the newest
// record of its keys (kvwatch's completeRead), which waits tells (w was made with waits.Option),
// lets the updates the window holds through for a read that waits (LetThrough), and waits until w
// follows its bucket (AwaitFollowing). A read that completed at its scan's end did so without the
// window's writes, which the caller's assertions then find missing from the copy.
func FinishHeldRead(t testing.TB, window *WindowWatch, waits *ReadWait, w *kvwatch.Watcher) {
	t.Helper()
	window.Release()
	testwait.Until(t, "the read's scan to end: the read completes, or waits past it", func() (bool, bool) {
		ended := w.Following() || waits.Waiting()
		return ended, ended
	})
	if !w.Following() {
		window.LetThrough()
	}
	AwaitFollowing(t, "the read to complete", w)
}
