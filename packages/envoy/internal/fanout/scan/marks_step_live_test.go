//go:build natslive

package scan_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A mark stops no delivery: the marked session's later sources are copied to each of its contexts
// while the mark stands.
func TestAMarkStopsNoDelivery(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_delivery", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	id, _ := w.mark(t, sid, 1, 1)
	if a := w.awaitAnswer(t, sid, id); a.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", a)
	}
	after := []uint64{w.directMail(t, sid), w.directMail(t, sid)}
	copies := w.awaitMailboxCopies(t, c, 2)
	var sources []uint64
	for _, m := range copies {
		sources = append(sources, sourceSeq(t, m.Header))
	}
	if !slices.Equal(sources, after) {
		t.Fatalf("while the mark stands the mailbox holds copies of %v, want %v", sources, after)
	}
}

// sourceSeq is a copy's Envoy-Source-Seq.
func sourceSeq(t *testing.T, header map[string][]string) uint64 {
	t.Helper()
	n, err := parseUint(natsgo.Header(header).Get(native.HeaderSourceSeq))
	if err != nil {
		t.Fatalf("a copy names the source %q: %v", natsgo.Header(header).Get(native.HeaderSourceSeq), err)
	}
	return n
}

// A marked session's copies keep the Nats-TTL of their own write, 72 hours, as every copy does:
// the mark extends no expiry.
func TestAMarkedSessionsCopiesKeepTheir72Hours(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_ttl", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	w.directMail(t, sid)
	w.awaitMailboxCopies(t, c, 1)
	id, _ := w.mark(t, sid, 1, 1)
	w.awaitAnswer(t, sid, id)
	w.directMail(t, sid)
	for i, m := range w.awaitMailboxCopies(t, c, 2) {
		if got := natsgo.Header(m.Header).Get(native.HeaderNatsTTL); got != native.FanoutCopyTTL {
			t.Errorf("copy %d of the marked session carries Nats-TTL %q, want %q", i, got, native.FanoutCopyTTL)
		}
	}
}

// A record's marked_at is its source's stored time: at the mark's application, after a retry of
// the same N is answered again, and after a later N updates the record.
func TestMarkedAtIsTheSourceTimestamp(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_marked_at", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	require := func(what string, n, p uint64) {
		t.Helper()
		rec := w.awaitRecord(t, sid, n)
		if want := w.storedAt(t, p); !rec.MarkedAt.Equal(want) || rec.Source.Seq != p {
			t.Errorf("%s: the record of N %d is marked at %s from %d, want its source's stored time %s at %d", what, n, rec.MarkedAt, rec.Source.Seq, want, p)
		}
	}
	id, first := w.mark(t, sid, 1, 1)
	w.awaitAnswer(t, sid, id)
	require("at the application", 1, first)
	time.Sleep(50 * time.Millisecond)
	retry, _ := w.mark(t, sid, 1, 1)
	if a := w.awaitAnswer(t, sid, retry); a.Applied == nil {
		t.Fatalf("the retry of N 1 is answered %+v, want applied again", a)
	}
	require("after the retry's answer", 1, first)
	time.Sleep(50 * time.Millisecond)
	later, second := w.mark(t, sid, 1, 2)
	w.awaitAnswer(t, sid, later)
	require("after the update to N 2", 2, second)
}

// The mark step calls part (2)'s seam: SetPending(sid, P) when the core decides the mark and
// EndPending once the put's answer settles the write; at the batch bound the mark is settled with
// no answer, and EndPending comes only once the put settles.
func TestTheMarkStepCallsSetPendingAndEndPending(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_seam", 0)
	w.owned(t, sid, ctxN(1), 1)
	seam := &scan.RecordingPendingSeam{}
	hooks := fanouttest.NewMarkHooks()
	cfg := marksOn()
	cfg.Pending, cfg.StoreHooks = seam, hooks.Hooks()
	p := w.startMarked(t, w.marksConfig("fanout-a", cfg))
	identity := p.Identity()

	id, first := w.mark(t, sid, 1, 1)
	if a := w.awaitAnswer(t, sid, id); a.Applied == nil {
		t.Fatalf("the first mark is answered %+v, want applied", a)
	}
	want := []scan.PendingCall{{Sid: sid, Pos: protocol.Position{StreamID: identity, Seq: first}}, {Sid: sid, End: true}}
	testwait.Until(t, "SetPending at P then EndPending at the write's outcome", func() ([]scan.PendingCall, bool) {
		calls := seam.Calls()
		return calls, slices.Equal(calls, want)
	})

	hold := hooks.HoldRecordWrite(sid)
	id, second := w.mark(t, sid, 1, 2)
	testwait.Receive(t, "the record put of N 2 to reach its hold", hold.Held())
	want = append(want, scan.PendingCall{Sid: sid, Pos: protocol.Position{StreamID: identity, Seq: second}})
	if calls := seam.Calls(); !slices.Equal(calls, want) {
		t.Fatalf("while the put is held the seam took %+v, want %+v", calls, want)
	}
	p.BatchBoundReached(sid)
	time.Sleep(time.Second)
	if calls := seam.Calls(); !slices.Equal(calls, want) {
		t.Fatalf("after the batch bound, before the put settled, the seam took %+v, want %+v", calls, want)
	}
	hold.Release()
	want = append(want, scan.PendingCall{Sid: sid, End: true})
	testwait.Until(t, "EndPending once the put settles", func() ([]scan.PendingCall, bool) {
		calls := seam.Calls()
		return calls, slices.Equal(calls, want)
	})
	w.awaitRecord(t, sid, 2)
	w.requireNoAnswer(t, "a mark the batch bound settled", sid, id, 2*time.Second)
	if pending := p.MarkPending(sid); pending != (marks.NotPending{}) {
		t.Errorf("once the put settled the view is pending on %T, want none", pending)
	}
}

// A refused: off answer where wake-key does not read is keyed by the process key, and fan-out
// creates no wake-key for it.
func TestAnAnswerWithNoWakeKeyUsesTheProcessKey(t *testing.T) {
	t.Parallel()
	w := startMarksWorldWith(t, fanouttest.Options{}, false)
	sid := w.sessionIn(t, "ses_process_key", 0)
	w.owned(t, sid, ctxN(1), 1)
	cfg := marksOn()
	cfg.OwnerLanes = []string{"another-owner"}
	p := w.startPartition(t, 0, w.marksConfig("fanout-a", cfg), 0)
	testwait.Until(t, "the marks gate past the guard", func() (scan.GateAnswer, bool) {
		answer := p.MarksGate().MarksOn(testnats.Context(t))
		_, held := answer.(scan.Held)
		return answer, held
	})
	id, _ := w.mark(t, sid, 1, 1)
	answer := w.awaitAnswer(t, sid, id)
	if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalOff {
		t.Fatalf("the undeclared owner's mark is answered %+v, want refused: off", answer)
	}
	_, msgID, _ := w.answerTo(t, sid, id)
	if want := marks.MarkAnswerID(scan.ProcessKey(), sid, native.OwnerWakePrefix+nativeaccounts.RigOwner, 1, id); msgID != want {
		t.Errorf("the answer's Nats-Msg-Id is %q, want %q, keyed by the process key", msgID, want)
	}
	if _, ok := w.fanoutKey(t, native.WakeKeyKey); ok {
		t.Errorf("envoy_fanout holds a wake-key after the answer, want none created")
	}
}

// heldBelow is a session hold that holds every session's sources from its position on.
type heldBelow struct{ at protocol.Position }

func (h heldBelow) HoldPosition(string) (protocol.Position, bool) { return h.at, true }

// A mark with writes held below it by the session hold is answered refused: off at once where the
// setting is off, where it is on and the start guard's probe is refused, and where both allow
// marks but the owner is not in ENVOY_FANOUT_OWNER_LANES: none of those answers reads mark state,
// so none waits behind a hold, the gate's among them (a stale none beside a standing mark holds it)
// and that of a failed marks-on read while wake-key is missing.
func TestRefusedOffComesAheadOfEveryHold(t *testing.T) {
	t.Parallel()
	underGate := func(t *testing.T, w *marksWorld, c *scan.MarksLoopConfig) {
		c.MarksOnObject = newObjectStandIn(t, 200).reader(t, "none")
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+"ses_stale_0", recordValue(t, "ses_stale_0", 1))
	}
	underFailedRead := func(t *testing.T, w *marksWorld, c *scan.MarksLoopConfig) {
		c.MarksOnObject = newObjectStandIn(t, 403).reader(t, "gs://marks/on")
		fanouttest.HeldPurge(t, w.ops, "$KV."+native.FanoutBucket+"."+native.WakeKeyKey)
	}
	for _, row := range []struct {
		name   string
		cfg    func(*scan.MarksLoopConfig)
		before func(*testnats.Proxy)
		hold   func(*testing.T, *marksWorld, *scan.MarksLoopConfig)
		gated  bool
	}{
		{name: "the setting off", cfg: func(c *scan.MarksLoopConfig) { c.Setting = false }},
		{name: "the guard refused", before: func(p *testnats.Proxy) {
			p.RefuseRequests("$JS.API.STREAM.INFO.KV_"+native.MarksBucket, "")
		}},
		{name: "an undeclared owner", cfg: func(c *scan.MarksLoopConfig) { c.OwnerLanes = []string{"another-owner"} }},
		{name: "the setting off under the gate", cfg: func(c *scan.MarksLoopConfig) { c.Setting = false }, hold: underGate},
		{name: "the guard refused under the gate", before: func(p *testnats.Proxy) {
			p.RefuseRequests("$JS.API.STREAM.INFO.KV_"+native.MarksBucket, "")
		}, hold: underGate},
		{name: "an undeclared owner under the gate", cfg: func(c *scan.MarksLoopConfig) { c.OwnerLanes = []string{"another-owner"} }, hold: underGate, gated: true},
		{name: "the setting off under a failed marks-on read", cfg: func(c *scan.MarksLoopConfig) { c.Setting = false }, hold: underFailedRead},
		{name: "an undeclared owner under a failed marks-on read", cfg: func(c *scan.MarksLoopConfig) { c.OwnerLanes = []string{"another-owner"} }, hold: underFailedRead},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_off", 0)
			w.owned(t, sid, ctxN(1), 1)
			w.directMail(t, sid)
			cfg := marksOn()
			cfg.Holds = heldBelow{at: protocol.Position{StreamID: w.notifications, Seq: 1}}
			if row.cfg != nil {
				row.cfg(cfg)
			}
			if row.hold != nil {
				row.hold(t, w, cfg)
			}
			p, _ := w.startVia(t, w.marksConfig("fanout-a", cfg), row.before)
			if row.hold != nil && row.before == nil {
				testwait.Until(t, "partition 0's planted_key holding the mark state under "+row.name, func() ([]string, bool) {
					held := plantedHolds(p)
					return held, len(held) > 0
				})
			}
			if row.gated {
				// The undeclared owner's refusal is the stepped mark's own: the gate, read past the
				// setting, answers held once the partition reads the gate partition 0 shut.
				testwait.Until(t, "the gate held under "+row.name, func() (scan.GateAnswer, bool) {
					a := p.MarksGate().MarksOn(testnats.Context(t))
					return a, a == scan.GateAnswer(scan.Held{})
				})
			}
			id, _ := w.mark(t, sid, 1, 1)
			answer := w.awaitAnswer(t, sid, id)
			if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalOff {
				t.Fatalf("with %s the mark is answered %+v, want refused: off", row.name, answer)
			}
			if _, _, ok := w.record(t, sid); ok {
				t.Errorf("with %s a record stands, want none", row.name)
			}
		})
	}
	t.Run("a partition set on meets a mark before partition 0, still off, has created wake-key", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, ends: true, object: 200})
		sid := w.sessionIn(t, "ses_early", 1)
		c := w.owned(t, sid, ctxN(1), 1)
		zero := w.start(t, 0, w.marksConfig("replica-off", w.marks(t, false)), 0, nil)
		w.start(t, 1, w.marksConfig("replica-on", w.marks(t, true)), 1, nil)
		w.requireNeverOnSettle(t, 0)
		id, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "before partition 0 has created wake-key", sid, id, 3*time.Second)
		after := w.directMail(t, sid)
		w.awaitMailboxCopies(t, c, 1)
		testwait.Until(t, "partition 1's checkpoint passing the mail after the mark", func() (uint64, bool) {
			at := w.checkpoint(t, 1)
			return at, at >= after
		})
		zero.crash()
		w.start(t, 2, w.marksConfig("replica-turned-on", w.marks(t, true)), 0, nil)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the owner's retry once wake-key reads is answered %+v, want applied", answer)
		}
	})
}

// A mark whose publication_id the body's decoder refuses, 31 characters or upper case, with that
// same value in its Nats-Msg-Id so the reader rule passes it, is answered refused:
// bad_publication_id with no publication id in its echo, and writes no record and no copy.
func TestAMalformedPublicationIDIsRefused(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_bad_id", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	for n, id := range []string{strings.Repeat("a", 31), strings.Repeat("A", 32)} {
		body := []byte(`{"v":1,"kind":"mark","publication_id":"` + id + `","actor":"` + fanouttest.OwnerActor + `","n":` + string(rune('1'+n)) + `,"binding_generation":1}`)
		w.markWith(t, sid, id, body)
		answer := testwait.Until(t, "the answer to the mark with publication id "+id, func() (native.MarkAnswer, bool) {
			for _, m := range w.lane(t) {
				if a := m.msg.MarkAnswer; a != nil && a.Echo.N == uint64(n+1) {
					return *a, true
				}
			}
			return native.MarkAnswer{}, false
		})
		if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalBadPublicationID || answer.Echo.PublicationID != "" {
			t.Errorf("the mark with publication id %q is answered %+v, want refused: bad_publication_id with no publication id", id, answer)
		}
	}
	if _, _, ok := w.record(t, sid); ok {
		t.Errorf("a record stands after the malformed marks, want none")
	}
	if _, ok := w.copyOf(t, sid); ok {
		t.Errorf("a copy stands after the malformed marks, want none")
	}
}
