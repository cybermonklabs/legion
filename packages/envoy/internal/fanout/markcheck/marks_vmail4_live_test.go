//go:build natslive

package markcheck

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// deposedPullBound bounds how long the new owner's end reader waits for the deposed owner's pending
// pull to take the end: that pull is at most store.EndPullExpiry old, and the deposed owner pulls
// again each expiry while it runs.
const deposedPullBound = 30 * time.Second

// deposedPull holds every pull of a partition's end reader on fanout-a, once armed, until the
// partition's end durable shows a delivery at or past the end put after the takeover, so the pull a
// deposed owner left pending, not the new owner's, takes that end. It holds each pull, not only the
// first after it is armed, since fanout-a's earlier owner of the partition may still be pulling.
type deposedPull struct {
	r         *Rig
	partition uint32
	armed     atomic.Bool
	end       atomic.Uint64
	took      atomic.Bool
}

// beforePull is the hold, store.EndReaderHooks.BeforePull.
func (d *deposedPull) beforePull(partition uint32) {
	if partition != d.partition || !d.armed.Load() || d.took.Load() {
		return
	}
	for until := time.Now().Add(deposedPullBound); d.armed.Load() && time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		if end := d.end.Load(); end != 0 && d.delivered() >= end {
			d.took.Store(true)
			return
		}
	}
}

// delivered is the stream sequence of the end durable's last delivery, 0 where it cannot be read.
func (d *deposedPull) delivered() uint64 {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ends := "KV_" + native.EndsBucket
	consumer, err := d.r.Ops.JetStream(ends).Consumer(ctx, ends, scan.EndReaderConsumerConfig(d.partition).Durable)
	if err != nil {
		return 0
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		return 0
	}
	return info.Delivered.Stream
}

// livenessSubject is the subject of partition's liveness key, which its owner renews.
func livenessSubject(partition uint32) string {
	return "$KV." + topology.FanoutLivenessBucket + "." + store.LivenessKey(partition)
}

// marks-v-mail (4): with fan-out running two partitions, mark sessions in both, taking one partition
// over partway; end one mark, mark that session again with a higher N from the same owner and
// binding, then take its partition over again, so that the stored end is read again while the new
// mark stands. Keep the deposed owner of that second takeover running with a pull pending on the
// partition's end reader, its writes of envoy_session_marks and its answers on the owner's lane
// dropped, and let an operator put, by compare-and-set, the end (b) of a third marked session of that
// partition right after the takeover. Pass: each mark is applied and answered across
// each takeover, the replayed end changes nothing and the new mark stands, and the third session's
// end (b) takes effect and is answered within fan-out's longest pull expiry and one re-wake interval
// after the takeover.
func TestMarksVMail4(t *testing.T) {
	t.Parallel()
	const taken = 1
	r := StartRig(t, RigOptions{Partitions: 2})
	ctx := testnats.Context(t)
	pull := &deposedPull{r: r, partition: taken}
	optsA := r.FanoutOptions("fanout-a")
	optsA.Marks.TestHooks = &service.MarksTestHooks{Ends: store.EndReaderHooks{BeforePull: pull.beforePull}}
	a := r.StartFanout(t, 0, optsA)
	r.AwaitMarksOn(t, a)
	b := r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))

	other, ended, operated := r.SessionIn(t, "ses_other", 0), r.SessionIn(t, "ses_ended", taken), r.SessionIn(t, "ses_operated", taken)
	for _, sid := range []string{other, ended, operated} {
		c := r.Context(sid, 1, 1)
		c.Register()
		r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
	}
	applied := func(sid string, n uint64, when string) {
		t.Helper()
		id, p := r.Mark(t, sid, 1, n)
		if answer := r.AwaitAnswer(t, sid, id); answer.Applied == nil {
			t.Fatalf("%s: the mark of %s at N %d (P %d) is answered %+v, want applied", when, sid, n, p, answer.MarkAnswer)
		}
	}
	stands := func(f *Fanout, sid string, n uint64, when string) {
		t.Helper()
		if rec, ok := r.Record(t, sid); !ok || rec.N != n || rec.Ended != nil {
			t.Fatalf("%s: %s's record reads %+v (present %t), want its mark at N %d standing", when, sid, rec, ok, n)
		}
		p := native.FanoutPartition(sid, r.partitions)
		view := testwait.Until(t, fmt.Sprintf("%s: %s, which owns %s's partition %d, to decide its view of it", when, f.Holder, sid, p), func() (protocol.MarkView, bool) {
			v := f.Owner(p).MarkView(sid)
			_, pending := v.(protocol.PendingView)
			return v, !pending
		})
		if v, ok := view.(protocol.Standing); !ok || v.Record.N != n {
			t.Fatalf("%s: %s, which owns %s's partition %d, holds the view %+v of it, want its mark at N %d standing", when, f.Holder, sid, p, view, n)
		}
	}
	applied(other, 1, "before the first takeover")
	applied(ended, 1, "before the first takeover")

	deposedA := a.Proxy.Withhold(livenessSubject(taken), "")
	t.Cleanup(deposedA.Drop)
	r.AwaitRuns(t, b, taken)
	stands(b, ended, 1, "after the first takeover")
	applied(operated, 1, "after the first takeover")
	applied(other, 2, "after the first takeover, in the partition not taken")

	if _, err := r.Owner.End(ctx, ended, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end of %s's mark: %v", ended, err)
	}
	testwait.Until(t, "the owner's end of "+ended+"'s mark at N 1 to take effect and be answered", func() (string, bool) {
		rec, ok := r.Record(t, ended)
		answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, ended)
		return fmt.Sprintf("record %+v (present %t), answers %+v", rec, ok, answers), ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseA && len(answers) > 0 && answers[0].Ended != nil
	})
	applied(ended, 2, "after its end, at a higher N of the same owner and binding")

	deposedA.Drop()
	pull.armed.Store(true)
	deposedB := b.Proxy.Withhold(livenessSubject(taken), "")
	// The deposed owner's state batches, which end on its checkpoint key, and its read of its owner key
	// get no answer, so it never learns of the takeover and its end reader keeps a pull pending. Its
	// mark writes and lane answers are dropped, so it cannot apply or answer the end that pull takes,
	// and the end takes effect only once the new owner's end reader reads it again.
	checkpoints := b.Proxy.Withhold("$KV."+native.FanoutBucket+"."+listenerwire.CheckpointKey(taken), "")
	ownerReads := b.Proxy.Withhold("$JS.API.STREAM.INFO.KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+store.OwnerKey(taken)+`"`)
	markWrites := b.Proxy.DropPublishes("$KV." + native.MarksBucket + ".")
	laneWrites := b.Proxy.DropPublishes(native.OwnerWakePrefix + nativeaccounts.RigOwner)
	takenOver := false
	t.Cleanup(func() {
		pull.armed.Store(false)
		deposedB.Drop()
		checkpoints.Release()
		ownerReads.Release()
		markWrites.Release()
		laneWrites.Release()
		if takenOver {
			for until := time.Now().Add(10 * time.Second); slices.Contains(b.Owned(), taken) && time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
			}
		}
	})
	r.AwaitRuns(t, a, taken)
	takenOver = true
	takenAt := time.Now()
	seq, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, operated, 2, fanouttest.OwnerActor, 1)
	if err != nil {
		t.Fatalf("the operator's end (b) of %s: %v", operated, err)
	}
	pull.end.Store(seq)

	bound := store.EndPullExpiry + r.Settings.ReWake
	answer := testwait.Until(t, "the operator's end of "+operated+" to be answered ended", func() (LaneEnd, bool) {
		for _, e := range r.EndAnswersOf(t, nativeaccounts.RigOwner, operated) {
			if e.Ended != nil && e.Echo.Case == native.MarkEndCaseB {
				return e, true
			}
		}
		return LaneEnd{}, false
	})
	if late := answer.Time.Sub(takenAt); late > bound {
		t.Errorf("the operator's end (b) of %s, put at %d right after the takeover, was answered %s after it, past fan-out's longest pull expiry and one re-wake interval, %s", operated, seq, late, bound)
	}
	if rec, ok := r.Record(t, operated); !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseB {
		t.Errorf("once its end (b) is answered, %s's record reads %+v (present %t), want it ended by case b", operated, rec, ok)
	}
	if !pull.took.Load() {
		t.Errorf("the end durable of partition %d showed no delivery of the end at %d within %s of the new owner's first pull: no pull the deposed owner left pending took it", taken, seq, deposedPullBound)
	}
	stands(a, ended, 2, "after the second takeover, which read its end at N 1 again")
	stands(a, other, 2, "after the second takeover")
}
