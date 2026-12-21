package kvwatch_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The scan's idle wait, which the scan's end stopped (endScan), signals the same channel as the wait
// the read then arms for the newest record of its keys (completeRead), as its callback does when it
// had started before the stop. That signal must end nothing: idleExpired measures the wait from the
// scan's end, on the watcher's clock, and arms it again for what remains. Only the wait's own signal,
// once its timeout has gone, ends the read and arms its re-read.
func TestARetiredScanWaitDoesNotEndTheReadsWaitForItsNewestRecord(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	now := newClock()
	r := startHeldRead(t, kv, heldReadSetup{options: []kvwatch.Option{kvwatch.WithStreamProbeInterval(0), kvwatch.WithNow(now.Now)}})
	if r.w.Following() {
		t.Fatal("the read completed at its scan's end, before its watcher delivered the record stored after its create")
	}
	idles := r.timers.idleWaits()
	if len(idles) != 2 || !idles[0].stopped.Load() {
		t.Fatalf("%d idle waits armed, the scan's stopped %v; want the scan's, stopped, and the wait past its end",
			len(idles), len(idles) > 0 && idles[0].stopped.Load())
	}

	idles[0].fire()
	eventually(t, "the retired signal to be taken: the wait armed again, or the read read again", func() bool {
		return len(r.timers.idleWaits()) == 3 || len(r.timers.armed(readAgainAfter)) > 0
	})
	if rereads := len(r.timers.armed(readAgainAfter)); rereads != 0 {
		t.Fatalf("the scan's retired wait ended the wait past the scan: the read was read again (%d re-reads armed)", rereads)
	}
	if err := r.w.ReadErr(); err != nil {
		t.Fatalf("ReadErr after the retired signal = %v, want nil: the read is still waiting", err)
	}

	now.advance(kvwatch.ScanIdleTimeout)
	r.timers.lastIdle(t).fire()
	eventually(t, "the wait, once its timeout has gone, to read the bucket again", func() bool {
		return len(r.timers.armed(readAgainAfter)) == 1
	})
	if done := len(r.into.completions()); done != 0 {
		t.Fatalf("%d reads completed, want none", done)
	}
}
