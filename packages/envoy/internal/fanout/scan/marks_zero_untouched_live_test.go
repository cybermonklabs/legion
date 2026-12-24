//go:build natslive

package scan_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// awaitUntouched waits until p's restored-untouched series reads n.
func awaitUntouched(t *testing.T, p *running, what string, n int) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		got := p.MarkStats().RestoredUntouched
		return got, got == n
	})
}

func TestRestoredUntouchedCountsUntilAnOwnerTouchesIt(t *testing.T) {
	t.Parallel()

	t.Run("a repair of envoy_session_marks: each restored record counts until its owner touches it", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		touched, kept := w.sessionIn(t, "ses_touched", 0), w.sessionIn(t, "ses_kept", 0)
		w.plantStanding(t, touched, 1)
		w.plantStanding(t, kept, 1)
		w.owned(t, touched, ctxN(1), 0)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		awaitGate(t, r.Partition)
		if n := r.MarkStats().RestoredUntouched; n != 0 {
			t.Fatalf("before any restore the series reads %d, want 0", n)
		}
		fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}}).Lift()
		awaitUntouched(t, r, "both restored standing records counted", 2)
		if answer := w.markAnswered(t, touched, 0, 2); answer.Applied == nil {
			t.Fatalf("the owner's mark of %s is answered %+v, want applied", touched, answer)
		}
		awaitWithin(t, 500*time.Millisecond, nil, 0, "the touched record no longer counted once its mark is answered", func() (int, bool) {
			got := r.MarkStats().RestoredUntouched
			return got, got == 1
		})
	})

	t.Run("after a whole restore, rule (1)'s survivor with a live context counts", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		survivor := w.sessionIn(t, "ses_survivor", 0)
		w.plantStanding(t, survivor, 1)
		w.owned(t, survivor, ctxN(1), 0)
		marksSnap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		fanoutSnap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
		fanouttest.RestoreMarks(t, w.ops, marksSnap, fanouttest.RestoreMarksOptions{}).Lift()
		w.restoreFanout(t, fanoutSnap)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		awaitUntouched(t, r, "the survivor counted after the whole restore", 1)
		c, ok := w.copyOf(t, survivor)
		if !ok || c.Restored != w.streamIdentity(t, "KV_"+native.MarksBucket) {
			t.Fatalf("the survivor's copy is %+v (found %t), want it flagged restored under the repair's identity", c, ok)
		}
	})
}
