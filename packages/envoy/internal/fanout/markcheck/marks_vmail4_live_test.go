//go:build natslive

package markcheck

import (
	"context"
	"fmt"
	"slices"
	"sync"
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

type deposedPull struct {
	r           *Rig
	partition   uint32
	armed       atomic.Bool
	bAllowed    atomic.Bool
	prior       uint64
	resetMu     sync.Mutex
	resetTimes  []time.Time
	aHeld       chan struct{}
	bHeld       chan struct{}
	bStopped    chan struct{}
	bAllowOne   chan struct{}
	releaseA    chan struct{}
	started     chan struct{}
	setupFailed chan string
	done        chan struct{}
	aHeldOnce   sync.Once
	bHeldOnce   sync.Once
	bStopOnce   sync.Once
	startedOnce sync.Once
	failedOnce  sync.Once
	allowOnce   sync.Once
	aOnce       sync.Once
	doneOnce    sync.Once
}

func (d *deposedPull) close() {
	d.doneOnce.Do(func() { close(d.done) })
}

func (d *deposedPull) allowOne() {
	d.allowOnce.Do(func() { close(d.bAllowOne) })
}

func (d *deposedPull) release() {
	d.aOnce.Do(func() { close(d.releaseA) })
}

func (d *deposedPull) resetAnswer(answer testnats.Answer) testnats.Answer {
	d.resetMu.Lock()
	d.resetTimes = append(d.resetTimes, time.Now())
	d.resetMu.Unlock()
	return answer
}

func (d *deposedPull) takeoverStarted(partition uint32) {
	if partition == d.partition && d.armed.Load() {
		d.startedOnce.Do(func() { close(d.started) })
	}
}

func (d *deposedPull) beforePullA(partition uint32) {
	if partition != d.partition || !d.armed.Load() {
		return
	}
	select {
	case <-d.releaseA:
		return
	case <-d.done:
		return
	default:
	}
	select {
	case <-d.started:
	case <-d.done:
		return
	}
	d.resetMu.Lock()
	if len(d.resetTimes) < 2 {
		d.resetMu.Unlock()
		select {
		case <-time.After(20 * time.Millisecond):
		case <-d.done:
		}
		return
	}
	resets := len(d.resetTimes)
	elapsed := d.resetTimes[1].Sub(d.resetTimes[0])
	d.resetMu.Unlock()
	if resets != 2 || elapsed >= store.EndPullExpiry {
		d.failedOnce.Do(func() {
			d.setupFailed <- fmt.Sprintf("observed %d resets, first two %s apart; need exactly two less than %s apart", resets, elapsed, store.EndPullExpiry)
		})
		<-d.done
		return
	}
	if d.delivered() < d.prior {
		return
	}
	d.aHeldOnce.Do(func() { close(d.aHeld) })
	select {
	case <-d.releaseA:
	case <-d.done:
	}
}

func (d *deposedPull) beforePullB(partition uint32) {
	if partition != d.partition || !d.armed.Load() {
		return
	}
	d.bHeldOnce.Do(func() { close(d.bHeld) })
	if !d.bAllowed.Swap(true) {
		select {
		case <-d.bAllowOne:
		case <-d.done:
		}
		return
	}
	d.bStopOnce.Do(func() { close(d.bStopped) })
	<-d.done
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
	pull := &deposedPull{
		r: r, partition: taken, aHeld: make(chan struct{}), bHeld: make(chan struct{}), bStopped: make(chan struct{}),
		bAllowOne: make(chan struct{}), releaseA: make(chan struct{}), started: make(chan struct{}),
		setupFailed: make(chan string, 1), done: make(chan struct{}),
	}
	defer pull.close()
	optsA := r.FanoutOptions("fanout-a")
	optsA.Marks.TestHooks = &service.MarksTestHooks{Ends: store.EndReaderHooks{BeforePull: pull.beforePullA}}
	optsA.LagReadHooks.BeforeTakeoverEndC = pull.takeoverStarted
	a := r.StartFanout(t, 0, optsA)
	r.AwaitMarksOn(t, a)
	optsB := r.FanoutOptions("fanout-b")
	optsB.Marks.TestHooks = &service.MarksTestHooks{Ends: store.EndReaderHooks{BeforePull: pull.beforePullB}}
	b := r.StartFanout(t, 1, optsB)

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

	testwait.Until(t, "fanout-a's first owner of partition 1 to stop before its retake", func() ([]uint32, bool) {
		owned := a.Owned()
		return owned, !slices.Contains(owned, taken)
	})
	pull.prior = pull.delivered()
	resetSubject := "$JS.API.CONSUMER.RESET.KV_" + native.EndsBucket + "." + scan.EndReaderConsumerConfig(taken).Durable
	resetReplies := a.Proxy.RewriteAnswers(resetSubject, "", pull.resetAnswer)
	defer resetReplies.Release()
	pull.armed.Store(true)
	testwait.Receive(t, "fanout-b's end reader to park before its one allowed pull", pull.bHeld)
	deposedA.Drop()
	deposedB := b.Proxy.Withhold(livenessSubject(taken), "")
	// The deposed owner's state batches, which end on its checkpoint key, and its read of its owner key
	// get no answer, so it never learns of the takeover and its end reader keeps a pull pending. Its
	// mark writes and lane answers are dropped, so it cannot apply or answer the end that pull takes,
	// and the end takes effect only once the new owner's end reader reads it again.
	checkpoints := b.Proxy.Withhold("$KV."+native.FanoutBucket+"."+listenerwire.CheckpointKey(taken), "")
	ownerReads := b.Proxy.Withhold("$JS.API.STREAM.INFO.KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+store.OwnerKey(taken)+`"`)
	markWrites := b.Proxy.DropPublishes("$KV." + native.MarksBucket + ".")
	laneWrites := b.Proxy.DropPublishes(native.OwnerWakePrefix + nativeaccounts.RigOwner)
	bResets := b.Proxy.Withhold(resetSubject, "")
	takenOver := false
	t.Cleanup(func() {
		pull.close()
		bResets.Drop()
		resetReplies.Release()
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
	testwait.Until(t, "fanout-a to consume its initial explicit end-reader reset and hold its next pull", func() (string, bool) {
		select {
		case failure := <-pull.setupFailed:
			t.Fatalf("the initial explicit reset's order against the expiry reset is not proved: %s", failure)
		case <-pull.aHeld:
			return "the reset was acknowledged and its kept end read before the pull was held", true
		default:
		}
		return "waiting for two reset acknowledgements and the kept end's replay", false
	})
	pullSubject := "$JS.API.CONSUMER.MSG.NEXT.KV_" + native.EndsBucket + "." + scan.EndReaderConsumerConfig(taken).Durable
	beforePulls := len(b.Proxy.Traffic().PullRequests)
	pull.allowOne()
	testwait.Until(t, "fanout-b's one pull to reach the server", func() (int, bool) {
		traffic := b.Proxy.Traffic()
		for _, request := range traffic.PullRequests[beforePulls:] {
			if request.Subject == pullSubject {
				return len(traffic.PullRequests), true
			}
		}
		return len(traffic.PullRequests), false
	})
	seq, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, operated, 2, fanouttest.OwnerActor, 1)
	if err != nil {
		t.Fatalf("the operator's end (b) of %s: %v", operated, err)
	}
	testwait.Until(t, "fanout-b's pending pull to take the operator end", func() (uint64, bool) {
		delivered := pull.delivered()
		return delivered, delivered >= seq
	})
	testwait.Until(t, "fanout-b to stop pulling before fanout-a reads the end again", func() (string, bool) {
		select {
		case <-pull.bStopped:
			return "the next pull is held", true
		case <-bResets.Held():
			return "the next reset is held", true
		default:
			return "waiting for the deposed reader's barrier", false
		}
	})
	pull.release()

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
	stands(a, ended, 2, "after the second takeover, which read its end at N 1 again")
	stands(a, other, 2, "after the second takeover")
}
