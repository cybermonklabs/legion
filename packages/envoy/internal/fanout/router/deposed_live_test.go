//go:build natslive

package router_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// routerGapRig is a world whose router, router A, routed f, a topic no context follows, and the
// direct message m1, which partition 0's owner copied into the session's mailbox, committed
// neither, and crashed: its pull holds them on the router's durable, so the first delivery of the
// next router shows a gap from A's checkpoint, and it reads the sources it skipped from the
// stream, each by its own sequence (store.Owner.ReadSkipped). bConn, through bProxy, is the next
// router's connection, whose answers the test sets before it starts.
type routerGapRig struct {
	*world
	sid    string
	f, m1  uint64
	bConn  *natsgo.Conn
	bProxy *testnats.Proxy
}

func startRouterGapRig(t *testing.T) *routerGapRig {
	t.Helper()
	w := startWorld(t, 1, fanouttest.Options{})
	r := &routerGapRig{world: w, sid: w.sessionIn(t, "ses_gap", 0)}
	r.bConn, r.bProxy = w.rig.ConnectFanout(t, 2)
	w.startOwners(t, 0, w.config("owners", unbounded))
	cfg := w.config("router-a", unbounded)
	cfg.CheckpointEvery = time.Hour
	_, routerA := w.startRouter(t, 1, cfg)
	w.register(t, r.sid, ctxN(1), alpha)
	w.awaitMarker(t, r.sid, ctxN(1))
	r.f = w.topic(t, gamma)
	r.m1 = w.directMail(t, r.sid)
	w.awaitCopies(t, "router A's route of m1", r.sid, ctxN(1), r.m1)
	routerA.crash(t)
	return r
}

// (dl2) The router's read of a skipped range ends only at an answer at or past the delivery that
// showed the gap: a read that answers no message below it, as a deposed leader or a failed load
// answers it, decides nothing, and the router takes none of the later sources until a read reaches
// that delivery. It reads the gap again a retry interval later, and pulls nothing meanwhile. Router
// B takes the router over at once, and its first delivery shows the gap from A's checkpoint, the
// stream's start; its install deleted A's copy-fence version there, which the deleted list names,
// and its reads of f answer no message, which the deleted list does not name. While the answers
// hold, B reads f again, at most once a retry interval and with nothing more stored, and the
// mailbox holds no copy past m1; once they end, B's next read takes f and m2, stored before B
// started, and the mailbox holds m1 and m2 once each, in order. The answers end well before
// store.DamageRecheck after B's first read of f.
func TestASkippedRangeReadThatAnswersNoMessageTakesNoLaterSource(t *testing.T) {
	r := startRouterGapRig(t)
	m2 := r.directMail(t, r.sid)
	at := r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	var logs logtest.Recorder
	cfg := r.config("router-b", unbounded)
	cfg.Logger = slog.New(&logs)
	b, err := router.ActivateRouter(testnats.Context(t), r.bConn, cfg)
	if err != nil {
		t.Fatalf("router B's takeover: %v", err)
	}
	t.Cleanup(b.Close)
	start(t, "router B", r.bConn, b.Drain, b.Run)

	fanouttest.AwaitRereads(t, "router B's reads of the gap at f", at, cfg.RetryEvery, func() bool {
		return len(r.copiedSources(t, r.sid, ctxN(1))) > 1
	})
	if copied := r.copiedSources(t, r.sid, ctxN(1)); !slices.Equal(copied, []uint64{r.m1}) {
		t.Fatalf("while router B's reads of the gap answer no message, the mailbox holds copies of %v, want m1's alone (%d): B routed a source past the gap", copied, r.m1)
	}
	if stream, seq, ok := fanouttest.DamageAlert(logs.Records()); ok {
		t.Fatalf("router B alerted on %s at %d before a read store.DamageRecheck after its first miss", stream, seq)
	}
	at.Release()
	r.awaitCopies(t, "once router B's reads answer", r.sid, ctxN(1), r.m1, m2)
}

// (dl13) A skipped sequence that a message get and a deleted list reaching the delivery both miss
// is undecided: the router routes nothing past it and reads it again a retry interval later, and
// raises the damage alert, an Error log naming the stream and the sequence, and stops
// (store.ErrDamaged, store.DamagedError) only where a read store.DamageRecheck or more after the
// first, by its clock, misses it too (damageB). The alert is only a candidate for INFRA-7052's
// stream-damage entry: the replica whose router stopped so does not take the router again while
// the damage holds, and the mailbox holds no copy past m1.
func TestARouterStopsWhereTwoReadsThirtySecondsApartMissASkippedSequenceAndIsNotTakenAgain(t *testing.T) {
	r := startRouterGapRig(t)
	arm, _, _ := r.damageB(t)
	fanouttest.RequireNotTakenAgain(t, r.ops, store.RouterSlot, arm.Routing)
	r.requireCopies(t, "after router B's stop", r.sid, ctxN(1), r.m1)
}

// damageB runs replica B as an arm, which takes the router once A's liveness ages out, on a clock
// whose time the test moves (advance) and whose waits run on the wall clock, with every read of f
// answered no message (at) and no deleted list naming f: router B reads f again with no alert until
// the test moves the clock past store.DamageRecheck, and at its next read alerts, naming the stream
// and f, and stops (store.ErrDamaged, store.DamagedError), with no copy past m1.
func (r *routerGapRig) damageB(t *testing.T) (arm *router.Arm, advance func(time.Duration), at *testnats.ReplacedAnswers) {
	t.Helper()
	r.directMail(t, r.sid)
	at = r.bProxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(r.f), testnats.UntilReleased)
	held := clocktest.Held()
	var logs logtest.Recorder
	cfg := r.config("replica-b", unbounded)
	cfg.Logger = slog.New(&logs)
	cfg.Clock = clocktest.WithNow(clock.Real(), held.Now)
	arm, err := router.New(r.bConn, cfg)
	if err != nil {
		t.Fatalf("the arm of %s: %v", cfg.Holder, err)
	}
	t.Cleanup(func() { _ = arm.Drain(context.Background()) })
	start(t, "the arm of "+cfg.Holder, r.bConn, arm.Drain, arm.Run)

	fanouttest.RequireReplaced(t, "router B's first read of f", at)
	if !fanouttest.AwaitRereads(t, "router B's reads of f", at, cfg.RetryEvery, func() bool { return !arm.Routing() }) {
		t.Fatalf("router B stopped with %v before a read store.DamageRecheck after its first miss of f", fanouttest.LoggedError(logs.Records(), store.ErrDamaged))
	}
	if stream, seq, ok := fanouttest.DamageAlert(logs.Records()); ok {
		t.Fatalf("router B alerted on %s at %d before a read store.DamageRecheck after its first miss", stream, seq)
	}
	r.requireCopies(t, "while router B's reads of f miss it", r.sid, ctxN(1), r.m1)
	held.Advance(store.DamageRecheck)
	testwait.Until(t, "router B to stop at f", func() (bool, bool) {
		routing := arm.Routing()
		return routing, !routing
	})
	if stream, seq, ok := fanouttest.DamageAlert(logs.Records()); !ok || stream != bus.Stream || seq != r.f {
		t.Fatalf("router B's alert names %s at %d (alerted: %t), want %s at %d", stream, seq, ok, bus.Stream, r.f)
	}
	var damaged *store.DamagedError
	if stop := fanouttest.LoggedError(logs.Records(), store.ErrDamaged); !errors.As(stop, &damaged) || damaged.Stream != bus.Stream || damaged.Seq != r.f {
		t.Fatalf("router B stopped with %v, want its stop at the damaged record of %s at %d", stop, bus.Stream, r.f)
	}
	r.requireCopies(t, "after router B's stop", r.sid, ctxN(1), r.m1)
	return arm, held.Advance, at
}

// (dl13) A replica whose router stopped at damage holds the router (store.DamageHold): it reads
// the damaged record again each store.DamageRelease, on its clock, and takes the router again
// within store.DamageRelease once the record reads whole, the deleted list names it, or the
// stream's first sequence passes it, and not while none of these holds. Router B stops at the
// damaged f (damageB); B reads f again only once store.DamageRelease has passed, and holds the
// router while every read of f answers no message; then each row ends the damage, and B takes the
// router again once store.DamageRelease more has passed (fanouttest.RequireDamageRelease).
func TestADamagedRouterIsTakenAgainOnceItsRecordReadsWholeIsDeletedOrLeaves(t *testing.T) {
	for _, row := range []struct {
		name string
		end  func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers)
	}{
		{"the record reads whole", func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) { at.Release() }},
		{"the deleted list names the record", func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) {
			if err := r.notifications(t).DeleteMsg(testnats.Context(t), r.f); err != nil {
				t.Fatalf("delete f at %d: %v", r.f, err)
			}
		}},
		{"the stream's first sequence passes the record", func(t *testing.T, r *routerGapRig, at *testnats.ReplacedAnswers) {
			if err := r.notifications(t).Purge(testnats.Context(t), jetstream.WithPurgeSequence(r.f+1)); err != nil {
				t.Fatalf("take the stream's front past f, at %d: %v", r.f, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRouterGapRig(t)
			arm, advance, at := r.damageB(t)
			fanouttest.RequireNotTakenAgain(t, r.ops, store.RouterSlot, arm.Routing)
			fanouttest.RequireDamageRelease(t, r.ops, store.RouterSlot, advance, at, func() { row.end(t, r, at) })
		})
	}
}

// notifications is ENVOY_NOTIFICATIONS as the operator reaches it.
func (r *routerGapRig) notifications(t *testing.T) jetstream.Stream {
	t.Helper()
	stream, err := r.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open %s: %v", bus.Stream, err)
	}
	return stream
}
