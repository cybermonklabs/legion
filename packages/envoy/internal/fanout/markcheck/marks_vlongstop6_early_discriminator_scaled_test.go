//go:build natslive && markcheck_scaled

package markcheck

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestMarksVLongStop6EarlyDiscriminator(t *testing.T) {
	r := StartRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	h := &heldRun{r: r, l: l, scraper: startLagScraper(t)}
	allowMarkerTTLs(t, r)
	r.StartCatchup(t, l.catchupArgs()...)

	writes := fanouttest.NewMarkHooks()
	var armPause atomic.Bool
	paused, resumeA := make(chan struct{}), make(chan struct{})
	var pauseOnce, resumeOnce sync.Once
	releaseA := func() { resumeOnce.Do(func() { close(resumeA) }) }
	defer releaseA()
	optsA := r.HookedFanoutOptions(h.holder(), CopyHooks{
		Writes: writes,
		Hold: scan.HoldHooks{
			Turn: func(_ context.Context, partition uint32, _ *scan.Partition) {
				if partition == 0 && armPause.Load() {
					pauseOnce.Do(func() { close(paused) })
					<-resumeA
				}
			},
		},
	})
	a := r.StartFanout(t, 0, optsA)
	r.AwaitMarksOn(t, a)
	h.scraper.Watch(t, a)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	holdCreate := writes.HoldRecordWrite(heldSession)
	defer holdCreate.Release()
	_, p := r.Mark(t, heldSession, 1, 1)
	testwait.Receive(t, "the deposed owner's create of A to be held after its copy", holdCreate.Held())
	for i := range vcopyPastBound {
		if _, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_6_filler", []byte(`{"test":"past bound `+strconv.Itoa(i)+`"}`)); err != nil {
			t.Fatalf("store filler %d: %v", i, err)
		}
	}
	r.AwaitCheckpointPast(t, 0, p)

	h.scraper.Watch(t, nil)
	armPause.Store(true)
	testwait.Receive(t, "the deposed owner's partition loop to pause", paused)
	refuseLive := a.Proxy.RefuseRequests("$KV."+topology.FanoutLivenessBucket+"."+store.LivenessKey(0), "")
	defer refuseLive.Release()
	testwait.Until(t, "the deposed owner's liveness key to age out", func() (bool, bool) {
		_, ok := vcopyRawKey(t, r, topology.FanoutLivenessBucket, store.LivenessKey(0))
		return ok, !ok
	})
	h.stopped = time.Now()
	h.retired = retireOwn(t, r, h.contexts)
	defer func() {
		if h.f != nil {
			h.f.Stop(t)
		}
		a.Crash(t, holdCreate.Release, releaseA)
	}()

	awaitPendingWrittenBack := func(what string) {
		t.Helper()
		testwait.Until(t, what, func() (marks.Pending, bool) {
			owner := h.f.Owner(0)
			if owner == nil {
				return nil, false
			}
			pending := owner.MarkPending(heldSession)
			_, ok := pending.(marks.PendingWrittenBack)
			return pending, ok
		})
		if _, ok := vcopyRawKey(t, r, native.FanoutBucket, native.MarkHeldKeyPrefix+heldSession); ok {
			t.Fatalf("%s: markheld.%s stands, want A held pending instead", what, heldSession)
		}
	}

	h.startLate(t, h.quietOptions())
	awaitPendingWrittenBack("the takeover's reconcile to leave A's view pending")
	h.restart(t, h.quietOptions())
	awaitPendingWrittenBack("the restarted replica to keep A's view pending")
	h.requireSixthEarlyFiring(t)
}
