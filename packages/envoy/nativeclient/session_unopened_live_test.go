//go:build natslive

package nativeclient_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsdial"
	"github.com/sjawhar/envoy/natsgrant"
)

type unopenedHost struct {
	*standIn
	answer func(context.Context, nativeclient.Copy) (nativeclient.HostOutcome, bool)
}

func (h *unopenedHost) Handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	if outcome, take := h.answer(ctx, c); take {
		h.host.calls.add(hostCall{copy: &c})
		h.host.answers.add(hostAnswer{call: hostCall{copy: &c}, outcome: outcome})
		return outcome, nil
	}
	return h.standIn.Handle(ctx, c)
}

func unopenedWaitThenEnd(target func(nativeclient.Copy) bool) func(context.Context, nativeclient.Copy) (nativeclient.HostOutcome, bool) {
	var mu sync.Mutex
	seen := map[string]int{}
	return func(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
		if !target(c) {
			return "", false
		}
		mu.Lock()
		defer mu.Unlock()
		key := c.MailboxSubject + ":" + c.PublicationDigest
		seen[key]++
		if seen[key] == 1 {
			return nativeclient.HostWait, true
		}
		return nativeclient.HostUnopened, true
	}
}

func unopenedStoredTime(t *testing.T, r *liveRig, seq uint64) time.Time {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(t), native.MailboxStream, seq)
	if err != nil {
		t.Fatal(err)
	}
	return msg.Time
}

func unopenedCopies(calls []hostCall, mailbox string) []nativeclient.Copy {
	var out []nativeclient.Copy
	for _, call := range calls {
		if call.copy != nil && call.copy.MailboxSubject == mailbox {
			out = append(out, *call.copy)
		}
	}
	return out
}

func unopenedTimes(t *testing.T, calls []hostCall, mailbox string, times map[uint64]time.Time) {
	t.Helper()
	for _, c := range unopenedCopies(calls, mailbox) {
		want, exists := times[c.MailboxSeq]
		if !exists || !c.StoredAt.Equal(want) {
			t.Fatalf("Handle(%s:%d) stored time %s, want %s (known %t)", mailbox, c.MailboxSeq, c.StoredAt, want, exists)
		}
	}
}

func unopenedLetter(t *testing.T, r *liveRig, seq uint64, mailbox string) listenerwire.CatchupDeadLetterRecord {
	t.Helper()
	letters := r.deadLetters()
	if len(letters) != 1 || letters[0].MailboxSeq != seq || letters[0].MailboxSubject != mailbox || letters[0].MailboxStreamID != r.writer.MailboxIdentity() || letters[0].Reason != native.UnopenedReason {
		t.Fatalf("dead letters %+v, want one unopened record of %s:%d", letters, mailbox, seq)
	}
	return letters[0]
}

func unopenedBarrier(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap, seq uint64) {
	t.Helper()
	r.flushed(s)
	for _, p := range positionsWritten(t, tap.carried.all(), r.ctx) {
		if p.MailboxSeq >= seq || p.ReadSeq >= seq {
			t.Fatalf("position %+v passed unopened copy %d before its dead letter was acknowledged", p, seq)
		}
	}
	for _, c := range unopenedCopies(r.host.calls.all(), r.mailbox) {
		if c.MailboxSeq > seq {
			t.Fatalf("later Handle(%d) passed unopened copy %d before its dead letter was acknowledged", c.MailboxSeq, seq)
		}
	}
}

func unopenedStillWaits(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap, what string) {
	t.Helper()
	letters := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
	testwait.Until(t, what, func() (nativeclient.ContextView, bool) {
		if n := len(sentOn(tap.carried.all(), letters)); n != 0 {
			t.Fatalf("%s: the session sent %d dead letters while the host waits", what, n)
		}
		v, err := s.View(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return v, v.HostWaiting
	})
}

func unopenedPosition(t *testing.T, r *liveRig, tap *wireTap, seq uint64, outcome native.PositionOutcome) {
	t.Helper()
	written := positionsWritten(t, tap.carried.all(), r.ctx)
	at := slices.IndexFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq == seq && p.Outcome == outcome })
	if at < 0 || written[at].ReadSeq != seq || written[at].SourceStreamID != "source-stream" || written[at].SourceSeq != 1 {
		t.Fatalf("writes %q lack copy %d with %s and the original source pair source-stream:1", writeLines(written), seq, outcome)
	}
}

func unopenedReceipt(t *testing.T, req native.RoleReceiptRequest, seq, generation, epoch uint64) {
	t.Helper()
	if req.ReceiptSeq != seq || req.HolderGeneration != generation || req.HolderEpoch != epoch || req.Refusal == nil || req.Refusal.Reason != native.UnopenedReason || req.Refusal.Detail != "" {
		t.Fatalf("receipt %+v refusal %+v, want unopened %d under (%d,%d)", req, req.Refusal, seq, generation, epoch)
	}
}

func unopenedUnavailableOnWire(tap *wireTap) bool {
	for _, e := range wireOrder(tap.carried.all()) {
		if e.sent {
			continue
		}
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterAnswer](e.body)
		if err == nil && answer.Refusal != nil && answer.Refusal.Code == listenerwire.CatchupRefusalUnavailable {
			return true
		}
	}
	return false
}

func unopenedRoleServiceFor(r *liveRig, sid, cid string, generation, epoch, position uint64, items []stored) *roleService {
	t := r.t
	t.Helper()
	subject, err := native.RoleMailboxSubject(roleProject, roleName)
	if err != nil {
		t.Fatal(err)
	}
	live, err := native.SessionLiveSubject(sid, cid)
	if err != nil {
		t.Fatal(err)
	}
	svc := &roleService{
		t: t, conn: r.cluster.Connect(t, 0, r.cluster.Operator), live: live, subject: subject,
		stream: r.writer.MailboxIdentity(), generation: generation, epoch: epoch, position: position,
		items:    slices.Clone(items),
		reads:    &recorded[roleCall[native.RoleCatchupRequest]]{},
		pages:    &recorded[servedPage]{},
		receipts: &recorded[roleCall[native.RoleReceiptRequest]]{},
		leases:   &recorded[roleCall[native.RoleLeaseReadRequest]]{},
	}
	t.Cleanup(func() {
		before := svc.conn.LastError()
		if err := svc.conn.Drain(); err != nil {
			t.Errorf("drain the peer role service stand-in: %v", err)
			return
		}
		testwait.Until(t, "the peer role service stand-in to close", func() (string, bool) {
			return svc.conn.Status().String(), svc.conn.IsClosed()
		})
		if err := svc.conn.LastError(); err != nil && err != before {
			t.Errorf("the peer role service stand-in's drain ended with %v", err)
		}
	})
	read, err := native.RoleCatchupSubject(sid, cid)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, sid, cid)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := native.RoleSessionSubject(native.RoleSessionVerbRead, sid, cid)
	if err != nil {
		t.Fatal(err)
	}
	standInSubscribe(t, svc.conn, read, native.DecodeRoleCatchupRequest, func(c roleCall[native.RoleCatchupRequest]) {
		svc.reads.add(c)
		svc.serve(c)
	})
	standInSubscribe(t, svc.conn, receipt, native.DecodeRoleReceiptRequest, svc.receipts.add)
	standInSubscribe(t, svc.conn, lease, native.DecodeRoleLeaseReadRequest, svc.leases.add)
	for _, s := range []string{read, receipt, lease} {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, s)
	}
	return svc
}

func unopenedHoldRoleClaim(t *testing.T, r *roleLive, generation, epoch, position uint64) {
	t.Helper()
	claim, err := json.Marshal(liveHeldRole(generation, epoch, position).Claim)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.holdRole(r.s, r.ctx, roleName, claim); err != nil {
		t.Fatalf("HoldRole at (%d, %d): %v", generation, epoch, err)
	}
}

func TestGoVUnopenedCase1OwnMessageDurabilityOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	first, later := r.store(41), r.store(42)
	times := map[uint64]time.Time{first: unopenedStoredTime(t, r, first), later: unopenedStoredTime(t, r, later)}
	proxy, tap := testnats.StartProxy(t, r.cluster.Servers[0].URL()), newWireTap()
	held := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx), "")
	host := &unopenedHost{standIn: r.durableHost().run(nil), answer: unopenedWaitThenEnd(func(c nativeclient.Copy) bool { return c.MailboxSeq == first })}
	s := r.startWith([]string{proxy.URL()}, t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
	r.until("unopened dead letter held before storage", func() bool {
		select {
		case <-held.Held():
			return true
		default:
			return false
		}
	})
	unopenedBarrier(t, r, s, tap, first)
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("dead letters stored before the request arrived: %+v", letters)
	}
	lost := proxy.WithholdServerMessage("", `"record_seq"`)
	held.Release()
	r.until("durable dead-letter answer held", func() bool {
		select {
		case <-lost.Held():
			return true
		default:
			return false
		}
	})
	unopenedLetter(t, r, first, r.mailbox)
	unopenedBarrier(t, r, s, tap, first)
	lost.Release()
	r.until("later mail after durable unopened completion", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool { return c.copy != nil && c.copy.MailboxSeq == later })
	})
	r.positionOf(r.ctx, "later mail position", func(p native.NativePosition) bool { return p.MailboxSeq == later })
	unopenedPosition(t, r, tap, first, native.OutcomeGap)
	copies := unopenedCopies(r.host.calls.all(), r.mailbox)
	if len(copies) != 3 || copies[0].MailboxSeq != first || copies[1].MailboxSeq != first || copies[2].MailboxSeq != later {
		t.Fatalf("Handle order %+v, want wait, unopened, then later mail", copies)
	}
	unopenedTimes(t, r.host.calls.all(), r.mailbox, times)
	if shown := host.host.shown.all(); len(shown) != 1 || shown[0].event != "live-event-42" {
		t.Fatalf("agent saw %+v, want later mail alone", shown)
	}
}

func TestGoVUnopenedCase2FullStoreBlocksLaterMailOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	first, later := r.store(41), r.store(42)
	times := map[uint64]time.Time{first: unopenedStoredTime(t, r, first), later: unopenedStoredTime(t, r, later)}
	proxy, tap := testnats.StartProxy(t, r.cluster.Servers[0].URL()), newWireTap()
	held := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx), "")
	host := &unopenedHost{standIn: r.durableHost().run(nil), answer: unopenedWaitThenEnd(func(c nativeclient.Copy) bool { return c.MailboxSeq == first })}
	s := r.startWith([]string{proxy.URL()}, t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
	r.until("unopened request before the full store", func() bool {
		select {
		case <-held.Held():
			return true
		default:
			return false
		}
	})
	stream, err := r.operator.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs == 0 {
		t.Fatalf("expected registration record in %s before full-store test", bus.Stream)
	}
	original := info.Config
	full := original
	full.Discard, full.MaxMsgs = jetstream.DiscardNew, int64(info.State.Msgs)
	if _, err := r.operator.UpdateStream(testwait.Context(t), full); err != nil {
		t.Fatal(err)
	}
	held.Release()
	r.until("real intake unavailable while its stream is full", func() bool {
		unopenedBarrier(t, r, s, tap, first)
		return unopenedUnavailableOnWire(tap)
	})
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("full store unexpectedly stored %+v", letters)
	}
	answerHeld := proxy.WithholdServerMessage("", `"record_seq"`)
	if _, err := r.operator.UpdateStream(testwait.Context(t), original); err != nil {
		t.Fatal(err)
	}
	r.until("durable answer held after store has room", func() bool {
		select {
		case <-answerHeld.Held():
			return true
		default:
			return false
		}
	})
	unopenedLetter(t, r, first, r.mailbox)
	unopenedBarrier(t, r, s, tap, first)
	answerHeld.Release()
	r.until("later mail once the held answer lands", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool { return c.copy != nil && c.copy.MailboxSeq == later })
	})
	r.positionOf(r.ctx, "later mail position", func(p native.NativePosition) bool { return p.MailboxSeq == later })
	unopenedLetter(t, r, first, r.mailbox)
	unopenedPosition(t, r, tap, first, native.OutcomeGap)
	unopenedTimes(t, r.host.calls.all(), r.mailbox, times)
}

func TestGoVUnopenedCase3CrashAfterStoredLetterOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	first, later := r.store(41), r.store(42)
	times := map[uint64]time.Time{first: unopenedStoredTime(t, r, first), later: unopenedStoredTime(t, r, later)}
	proxy, tap := testnats.StartProxy(t, r.cluster.Servers[0].URL()), newWireTap()
	key, err := native.NativePositionKeySubject(liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.Withhold(key, fmt.Sprintf(`"mailbox_seq":%d,`, first))
	host := &unopenedHost{standIn: r.durableHost().run(nil), answer: unopenedWaitThenEnd(func(c nativeclient.Copy) bool { return c.MailboxSeq == first })}
	s := r.startWith([]string{proxy.URL()}, t.Name()+"-before", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
	r.until("position held after real dead-letter storage", func() bool {
		select {
		case <-held.Held():
			return true
		default:
			return false
		}
	})
	letter := unopenedLetter(t, r, first, r.mailbox)
	if p := r.positionOf(r.ctx, "position before the crash", func(native.NativePosition) bool { return true }); p.MailboxSeq != r.marker {
		t.Fatalf("crash point position %+v passed the unopened copy", p)
	}
	if copies := unopenedCopies(r.host.calls.all(), r.mailbox); len(copies) != 2 {
		t.Fatalf("later mail started before the blocked position: %+v", copies)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	held.Drop()
	before := len(r.host.calls.all())
	again := newWireTap()
	s = r.startWith(r.cluster.URLs(), t.Name()+"-after", func(cfg *nativeclient.SessionConfig) { again.on(cfg); cfg.Host = host })
	r.until("restarted copy and later mail", func() bool {
		return slices.ContainsFunc(r.host.calls.all()[before:], func(c hostCall) bool { return c.copy != nil && c.copy.MailboxSeq == later })
	})
	r.positionOf(r.ctx, "later mail position after restart", func(p native.NativePosition) bool { return p.MailboxSeq == later })
	r.flushed(s)
	copies := unopenedCopies(r.host.calls.all()[before:], r.mailbox)
	if len(copies) != 2 || copies[0].MailboxSeq != first || copies[1].MailboxSeq != later {
		t.Fatalf("restart Handle order %+v, want unopened at once, then later mail", copies)
	}
	if got := unopenedLetter(t, r, first, r.mailbox); got != letter {
		t.Fatalf("restart changed the stored dead letter: %+v; before %+v", got, letter)
	}
	unopenedPosition(t, r, again, first, native.OutcomeGap)
	unopenedTimes(t, r.host.calls.all(), r.mailbox, times)
	if shown := host.host.shown.all(); len(shown) != 1 || shown[0].event != "live-event-42" {
		t.Fatalf("agent saw %+v across restart, want only later mail", shown)
	}
}

func TestGoVUnopenedCase4PredecessorProgressOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	chains := catchuptest.NewChains()
	inheritedChain(chains, inheritedP)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Chain = chains })
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: inheritedContext(t, inheritedP), Data: r.envelope(1)})
	mailbox, err := native.SessionMailboxSubject(inheritedP, inheritedContext(t, inheritedP))
	if err != nil {
		t.Fatal(err)
	}
	stored := unopenedStoredTime(t, r, seq)
	proxy, tap := testnats.StartProxy(t, r.cluster.Servers[0].URL()), newWireTap()
	held := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx), "")
	host := &unopenedHost{standIn: r.durableHost().run(nil), answer: unopenedWaitThenEnd(func(c nativeclient.Copy) bool { return c.MailboxSubject == mailbox })}
	s := r.startWith([]string{proxy.URL()}, t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host
		cfg.Periods.CatchupAnswer = 3 * sessionPeriods.Heartbeat
	})
	r.until("predecessor unopened request held", func() bool {
		select {
		case <-held.Held():
			return true
		default:
			return false
		}
	})
	r.flushed(s)
	inheritedReportedPast(t, tap, r.ctx, inheritedP, seq)
	if p := inheritedProgress(t, r, inheritedP); p.Progress >= seq {
		t.Fatalf("predecessor progress %+v passed before dead-letter storage", p)
	}
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("letter stored before its request arrived: %+v", letters)
	}
	tails := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	checked := len(sentOn(tap.carried.all(), tails))
	r.clock.Advance(sessionPeriods.Heartbeat)
	r.until("a tail check while the dead letter has no answer", func() bool { return len(sentOn(tap.carried.all(), tails)) > checked })
	inheritedReportedPast(t, tap, r.ctx, inheritedP, seq)
	answer := proxy.WithholdServerMessage("", `"record_seq"`)
	held.Release()
	r.until("predecessor durable answer held", func() bool {
		select {
		case <-answer.Held():
			return true
		default:
			return false
		}
	})
	unopenedLetter(t, r, seq, mailbox)
	r.flushed(s)
	inheritedReportedPast(t, tap, r.ctx, inheritedP, seq)
	answer.Release()
	r.inheritedReadsEnded(s, "predecessor unopened completed")
	inheritedTailReports(t, r, tap, inheritedP, seq)
	inheritedNoNativeReceipts(t, r, tap)
	unopenedTimes(t, r.host.calls.all(), mailbox, map[uint64]time.Time{seq: stored})
}

func TestGoVUnopenedCase4UnansweredRoleReceiptOnRealNATS(t *testing.T) {
	t.Parallel()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		cfg.Host = &unopenedHost{
			standIn: cfg.Host.(*standIn),
			answer:  unopenedWaitThenEnd(func(c nativeclient.Copy) bool { return strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) }),
		}
	})
	r.svc.set(func(svc *roleService) { svc.items = []stored{roleCopy(30, 10)} })
	r.svc.push(roleCopy(30, 10))
	r.until("role unopened receipt", func() bool { return r.svc.receiptsOf(30) > 0 })
	first := r.svc.receipt(30, 1)
	unopenedReceipt(t, first.req, 30, 1, 7)
	own := r.store(1)
	r.until("own mail while the role receipt has no answer", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool {
			return c.copy != nil && c.copy.MailboxSubject == r.mailbox && c.copy.MailboxSeq == own
		})
	})
	r.positionOf(r.ctx, "own mail position while role receipt is unanswered", func(p native.NativePosition) bool { return p.MailboxSeq == own })
	r.clock.Advance(sessionPeriods.RoleAnswer)
	r.svc.answerLease(r.svc.lease(1), heldBy(1, 7))
	again := r.svc.receipt(30, 2)
	if !again.req.Equal(first.req) {
		t.Fatalf("retry %+v, want unchanged unopened receipt %+v", again.req, first.req)
	}
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("role unopened sent catch-up dead letters: %+v", letters)
	}
	r.svc.commit(again)
	r.awaitRole("role refusal durably complete", func(v nativeclient.RoleView) bool { return v.Committed == 30 && v.Pending == 0 })
	r.svc.wantWrites(30)
	unopenedTimes(t, r.host.calls.all(), r.svc.subject, map[uint64]time.Time{30: storedAt(30)})
	unopenedTimes(t, r.host.calls.all(), r.mailbox, map[uint64]time.Time{own: unopenedStoredTime(t, r.liveRig, own)})
}

func TestGoVUnopenedCase5MissingStoredCopyOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	first, later := r.store(41), r.store(42)
	times := map[uint64]time.Time{first: unopenedStoredTime(t, r, first), later: unopenedStoredTime(t, r, later)}
	proxy, tap := testnats.StartProxy(t, r.cluster.Servers[0].URL()), newWireTap()
	deadLetterSubj := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
	held := proxy.Withhold(deadLetterSubj, "")
	key, err := native.NativePositionKeySubject(liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	host := &unopenedHost{standIn: r.durableHost().run(nil), answer: unopenedWaitThenEnd(func(c nativeclient.Copy) bool { return c.MailboxSeq == first })}
	s := r.startWith([]string{proxy.URL()}, t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
	r.until("missing-copy request held", func() bool {
		select {
		case <-held.Held():
			return true
		default:
			return false
		}
	})
	mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := mailboxes.DeleteMsg(testwait.Context(t), first); err != nil {
		t.Fatal(err)
	}
	held.Release()
	r.until("unavailable while missing copy is not yet confirmed gone", func() bool {
		unopenedBarrier(t, r, s, tap, first)
		return unopenedUnavailableOnWire(tap)
	})
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("unavailable missing copy produced dead letters: %+v", letters)
	}
	position := proxy.Withhold(key, fmt.Sprintf(`"mailbox_seq":%d,`, first))
	r.expireThrough(first)
	r.until("accounted position held after copy_not_found", func() bool {
		if n := finalAnswerCodeCounts(r.counts.all(), string(listenerwire.CatchupRefusalCopyNotFound)); n != 0 {
			v, err := s.View(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if v.MailboxSeq != first {
				t.Fatalf("after copy_not_found the context stands at %d, want it past the missing copy %d", v.MailboxSeq, first)
			}
		}
		select {
		case <-position.Held():
			return true
		default:
			return false
		}
	})
	r.flushed(s)
	unopenedPosition(t, r, tap, first, native.OutcomeAccounted)
	if got := finalAnswerCodeCounts(r.counts.all(), string(listenerwire.CatchupRefusalCopyNotFound)); got != 1 {
		t.Fatalf("copy_not_found count %d, want exactly one", got)
	}
	if copies := unopenedCopies(r.host.calls.all(), r.mailbox); len(copies) != 2 {
		t.Fatalf("later mail crossed the unacknowledged accounted position: %+v", copies)
	}
	position.Release()
	r.until("later mail after missing-copy completion", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool { return c.copy != nil && c.copy.MailboxSeq == later })
	})
	r.positionOf(r.ctx, "later mail position", func(p native.NativePosition) bool { return p.MailboxSeq == later })
	r.settled()
	beforeHeartbeat := len(sentOn(tap.carried.all(), deadLetterSubj))
	r.clock.Advance(sessionPeriods.Heartbeat)
	r.until("heartbeat tail answered without retrying terminal missing copy", func() bool {
		return len(sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx))) >= 2
	})
	r.flushed(s)
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("missing stored copy produced dead letters: %+v", letters)
	}
	if after := len(sentOn(tap.carried.all(), deadLetterSubj)); after != beforeHeartbeat {
		t.Fatalf("terminal copy_not_found retried after heartbeat: before %d, after %d", beforeHeartbeat, after)
	}
	unopenedTimes(t, r.host.calls.all(), r.mailbox, times)
}

func TestGoVUnopenedCase6SameLaneCallsStayOrderedOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	gate, entered := make(chan struct{}), make(chan struct{})
	var calls atomic.Uint32
	target := unopenedWaitThenEnd(func(nativeclient.Copy) bool { return true })
	host := &unopenedHost{standIn: r.durableHost().run(nil), answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-gate:
			case <-ctx.Done():
				return nativeclient.HostWait, true
			}
		}
		return target(ctx, c)
	}}
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
	r.awaitView(s, "initial read complete", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	first := r.store(41)
	testwait.Receive(t, "earlier host call open", entered)
	later := r.store(42)
	r.view(s, "later copy buffered behind the open call", func(v nativeclient.ContextView) bool { return slices.Contains(v.Live, later) })
	r.flushed(s)
	if calls.Load() != 1 || len(sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx))) != 0 {
		t.Fatal("a later same-lane call or dead letter escaped the open earlier call")
	}
	close(gate)
	r.until("both messages retried in stored order", func() bool { return len(unopenedCopies(r.host.calls.all(), r.mailbox)) >= 4 })
	r.positionOf(r.ctx, "second unopened gap position", func(p native.NativePosition) bool { return p.MailboxSeq == later && p.Outcome == native.OutcomeGap })
	copies := unopenedCopies(r.host.calls.all(), r.mailbox)
	var seqs []uint64
	for _, c := range copies {
		seqs = append(seqs, c.MailboxSeq)
	}
	if !slices.Equal(seqs, []uint64{first, first, later, later}) {
		t.Fatalf("Go lane Handle order %v, want the first message's retry before any later call", seqs)
	}
	unopenedTimes(t, r.host.calls.all(), r.mailbox, map[uint64]time.Time{first: unopenedStoredTime(t, r, first), later: unopenedStoredTime(t, r, later)})
}

func unopenedRoleEnds(t *testing.T, r *roleLive) {
	t.Helper()
	r.until("the receipt's refusal to end the role", func() bool {
		if n := r.svc.receiptsOf(30); n != 1 {
			t.Fatalf("the role service got %d receipts of copy 30, want the one it refused for good", n)
		}
		return r.roleView().Ended
	})
	r.countOf(nativeclient.CountRoleEnded, 1)
}

func TestGoVUnopenedCase7OtherHolderGetsCopyAsNewOnRealNATS(t *testing.T) {
	t.Parallel()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		cfg.Host = &unopenedHost{
			standIn: cfg.Host.(*standIn),
			answer:  unopenedWaitThenEnd(func(c nativeclient.Copy) bool { return strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) }),
		}
	})
	copy30 := roleCopy(30, 10)
	r.svc.set(func(svc *roleService) { svc.items = []stored{copy30} })
	r.svc.push(copy30)
	r.until("old holder unopened receipt", func() bool { return r.svc.receiptsOf(30) > 0 })
	first := r.svc.receipt(30, 1)
	unopenedReceipt(t, first.req, 30, 1, 7)

	r.svc.set(func(svc *roleService) { svc.epoch = 8 })
	r.svc.answer(first, refused(30, native.ReceiptRefusalOtherHolder))
	unopenedRoleEnds(t, r)
	if v := r.roleView(); !v.Ended || v.Pending != 0 || len(v.Queued) != 0 || v.Committed != 10 {
		t.Fatalf("old holder role view %+v, want ended hold with no pending receipt at 10", v)
	}
	r.svc.wantWrites()

	own := r.store(1)
	r.until("old holder own mail goes on after role moved", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool {
			return c.copy != nil && c.copy.MailboxSubject == r.mailbox && c.copy.MailboxSeq == own
		})
	})
	r.positionOf(r.ctx, "old holder own mail position", func(p native.NativePosition) bool { return p.MailboxSeq == own })

	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	peerKey, err := native.NativePositionKeySubject(peerSession, peerCtx)
	if err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, "$JS.API.DIRECT.GET.KV_"+native.PositionsBucket+"."+peerKey)
	peerSvc := unopenedRoleServiceFor(r.liveRig, peerSession, peerCtx, 1, 8, 10, []stored{copy30})
	peerHost := newFakeHost()
	peerClock := clocktest.Held()
	peerHeld := nativeclient.HeldRole{Role: roleName, Claim: listenerwire.RoleClaimAnswer{
		Protocol:         1,
		Holder:           listenerwire.RoleClaimHolder{Session: peerSession},
		HolderGeneration: 1,
		HolderEpoch:      8,
		Projects:         map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}},
	}}
	peerSessionHandle, err := nativeclient.Start(testwait.Context(t), nativeclient.SessionConfig{
		Session:         peerSession,
		Token:           liveToken,
		Topics:          []string{contracts.AgentSubject("INFRA", peerSession)},
		Servers:         r.cluster.URLs(),
		Plan:            natsdial.Plan{DialBound: 10 * time.Second, PassBudget: 30 * time.Second, RedialWait: time.Second},
		NATS:            append(r.cluster.Session(t, peerSession, peerCtx).Options(t), nats.Name(t.Name()+"-peer")),
		Clock:           nativeclient.AdaptClock(peerClock),
		Host:            peerHost,
		Presence:        native.Presence{Plugin: "nativeclient-live", PluginVersion: "1"},
		Periods:         sessionPeriods,
		PresencePeriod:  time.Hour,
		ReconnectPeriod: liveReconnect,
		Roles:           []nativeclient.HeldRole{peerHeld},
	})
	if err != nil {
		t.Fatalf("start next holder session: %v", err)
	}
	t.Cleanup(func() { _ = peerSessionHandle.Close() })
	testwait.Until(t, "next holder receives copy 30 as new", func() (int, bool) {
		peerClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 || armed[0].After(now.Add(time.Second)) {
				return time.Time{}, false
			}
			if armed[0].Before(now) {
				return now, true
			}
			return armed[0], true
		})
		return len(unopenedCopies(peerHost.calls.all(), peerSvc.subject)), len(unopenedCopies(peerHost.calls.all(), peerSvc.subject)) >= 1
	})
	gotPeer := unopenedCopies(peerHost.calls.all(), peerSvc.subject)
	if len(gotPeer) != 1 || gotPeer[0].MailboxSeq != 30 || !gotPeer[0].StoredAt.Equal(storedAt(30)) {
		t.Fatalf("next holder got %+v, want copy 30 once as new with stored time %s", gotPeer, storedAt(30))
	}
	peerReceipt := peerSvc.receipt(30, 1)
	if want := request(30, 1, 8); !peerReceipt.req.Equal(want) {
		t.Fatalf("next holder receipt %+v refusal %+v, want handled receipt %+v", peerReceipt.req, peerReceipt.req.Refusal, want)
	}
	peerSvc.commit(peerReceipt)
	peerSvc.wantWrites(30)
	r.flushed(r.s)
	if n := r.svc.receiptsOf(30); n != 1 {
		t.Fatalf("old holder sent %d receipts after moving away, want 1", n)
	}
}

func TestGoVUnopenedCase7NewerPairRefusalRetriesUnderNewPairOnRealNATS(t *testing.T) {
	t.Parallel()
	enteredNewPair, releaseNewPair := make(chan struct{}), make(chan struct{})
	var enteredOnce sync.Once
	var roleAttempts atomic.Uint32
	tap := newWireTap()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = &unopenedHost{
			standIn: cfg.Host.(*standIn),
			answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
				if !strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) {
					return "", false
				}
				switch roleAttempts.Add(1) {
				case 1:
					return nativeclient.HostWait, true
				case 2:
					return nativeclient.HostUnopened, true
				default:
					enteredOnce.Do(func() { close(enteredNewPair) })
					select {
					case <-releaseNewPair:
					case <-ctx.Done():
						return nativeclient.HostWait, true
					}
					return nativeclient.HostUnopened, true
				}
			},
		}
	})
	r.svc.set(func(svc *roleService) { svc.items = []stored{roleCopy(30, 10)} })
	r.svc.push(roleCopy(30, 10))
	r.until("old pair unopened receipt", func() bool { return r.svc.receiptsOf(30) > 0 })
	first := r.svc.receipt(30, 1)
	unopenedReceipt(t, first.req, 30, 1, 7)

	r.svc.set(func(svc *roleService) { svc.epoch = 9 })
	r.svc.commit(first)
	unopenedRoleEnds(t, r)
	if v := r.roleView(); !v.Ended || v.Pending != 0 || len(v.Queued) != 0 || v.Committed != 10 {
		t.Fatalf("role view %+v after other_pair, want ended hold with no pending receipt at 10", v)
	}
	r.svc.wantWrites()

	own := r.store(1)
	r.until("own mail proceeds while role is ended", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool {
			return c.copy != nil && c.copy.MailboxSubject == r.mailbox && c.copy.MailboxSeq == own
		})
	})
	r.positionOf(r.ctx, "own mail position", func(p native.NativePosition) bool { return p.MailboxSeq == own })

	unopenedHoldRoleClaim(t, r, 1, 9, 10)
	testwait.Receive(t, "copy 30 delivered again under new pair", enteredNewPair)
	r.flushed(r.s)
	receiptSubj, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(sentOn(tap.carried.all(), receiptSubj)); n != 1 {
		t.Fatalf("session sent %d receipts on the wire before the host answered under the new pair, want 1", n)
	}
	if n := r.svc.receiptsOf(30); n != 1 {
		t.Fatalf("role service received %d receipts before the host answered under the new pair, want 1", n)
	}
	close(releaseNewPair)
	second := r.svc.receipt(30, 2)
	unopenedReceipt(t, second.req, 30, 1, 9)
	r.svc.commit(second)
	r.awaitRole("new pair refusal committed", func(v nativeclient.RoleView) bool { return v.HolderEpoch == 9 && v.Committed == 30 && v.Pending == 0 })
	r.svc.wantWrites(30)
	unopenedTimes(t, r.host.calls.all(), r.svc.subject, map[uint64]time.Time{30: storedAt(30)})
}

func TestGoVUnopenedCase8WaitThrough73HoursOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	entered72, release72 := make(chan struct{}), make(chan struct{})
	entered73, release73 := make(chan struct{}), make(chan struct{})
	var calls atomic.Uint32
	var end atomic.Bool
	host := &unopenedHost{standIn: r.durableHost().run(nil), answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
		if end.Load() {
			return nativeclient.HostUnopened, true
		}
		switch calls.Add(1) {
		case 2:
			close(entered72)
			select {
			case <-release72:
			case <-ctx.Done():
			}
		case 3:
			close(entered73)
			select {
			case <-release73:
			case <-ctx.Done():
			}
		}
		return nativeclient.HostWait, true
	}}
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host
		cfg.Periods.Heartbeat, cfg.Periods.CatchupAnswer = 100*time.Hour, 100*time.Hour
		cfg.PresencePeriod = 100 * time.Hour
	})
	r.awaitView(s, "initial read complete", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	first := r.store(41)
	stored := unopenedStoredTime(t, r, first)
	unopenedStillWaits(t, r, s, tap, "initial wait recorded")
	r.clock.Advance(sessionPeriods.Retry)
	testwait.Receive(t, "second handle open before 72h clock advance", entered72)
	r.advanceTo(stored.Add(72 * time.Hour))
	close(release72)
	unopenedStillWaits(t, r, s, tap, "wait recorded at 72h")
	unopenedBarrier(t, r, s, tap, first)
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("library ended wait at 72h: %+v", letters)
	}
	r.clock.Advance(sessionPeriods.Retry)
	testwait.Receive(t, "third handle open before 73h clock advance", entered73)
	r.advanceTo(stored.Add(73 * time.Hour))
	close(release73)
	unopenedStillWaits(t, r, s, tap, "wait recorded at 73h")
	unopenedBarrier(t, r, s, tap, first)
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("library ended wait at 73h: %+v", letters)
	}
	r.clock.Advance(sessionPeriods.Retry)
	testwait.Until(t, "host asked again past 73h", func() (uint32, bool) { got := calls.Load(); return got, got >= 4 })
	unopenedStillWaits(t, r, s, tap, "wait recorded past 73h")
	unopenedBarrier(t, r, s, tap, first)
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("library ended wait past 73h: %+v", letters)
	}
	end.Store(true)
	r.clock.Advance(sessionPeriods.Retry)
	r.until("host-approved unopened completion", func() bool { return len(r.deadLetters()) == 1 })
	r.positionOf(r.ctx, "unopened gap position", func(p native.NativePosition) bool { return p.MailboxSeq == first && p.Outcome == native.OutcomeGap })
	unopenedPosition(t, r, tap, first, native.OutcomeGap)
	unopenedLetter(t, r, first, r.mailbox)
	unopenedTimes(t, r.host.calls.all(), r.mailbox, map[uint64]time.Time{first: stored})
}

func TestGoVUnopenedCase8AnotherHostReasonIsAnErrorOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	var attempts atomic.Uint32
	host := &unopenedHost{standIn: r.durableHost().run(nil), answer: func(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
		if c.Envelope.EventID != "live-event-41" {
			return "", false
		}
		if attempts.Add(1) <= 2 {
			return nativeclient.HostOutcome("expired"), true
		}
		return nativeclient.HostUnopened, true
	}}
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
	r.awaitView(s, "initial read complete", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	first, later := r.store(41), r.store(42)
	for n := uint32(1); n <= 2; n++ {
		testwait.Until(t, "invalid reason reached Handle", func() (uint32, bool) { got := attempts.Load(); return got, got >= n })
		unopenedStillWaits(t, r, s, tap, "invalid reason waiting for retry")
		unopenedBarrier(t, r, s, tap, first)
		if letters := r.deadLetters(); len(letters) != 0 {
			t.Fatalf("unlisted host reason stored %+v", letters)
		}
		r.clock.Advance(sessionPeriods.Retry)
	}
	r.until("valid unopened answer releases later mail", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool { return c.copy != nil && c.copy.MailboxSeq == later })
	})
	r.positionOf(r.ctx, "later mail position", func(p native.NativePosition) bool { return p.MailboxSeq == later })
	unopenedPosition(t, r, tap, first, native.OutcomeGap)
	unopenedLetter(t, r, first, r.mailbox)
	unopenedTimes(t, r.host.calls.all(), r.mailbox, map[uint64]time.Time{first: unopenedStoredTime(t, r, first), later: unopenedStoredTime(t, r, later)})
}

func TestGoVUnopenedCase9PendingReceiptAcrossPairChangeOnRealNATS(t *testing.T) {
	t.Parallel()
	oldMsg := stored{seq: 30, pred: 10, publication: "role-old-30"}
	otherEntered, otherGate := make(chan struct{}), make(chan struct{})
	var otherOnce sync.Once
	oldAnswer := unopenedWaitThenEnd(func(c nativeclient.Copy) bool {
		return strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) && c.Envelope.EventID == "event-30"
	})
	tap := newWireTap()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = &unopenedHost{
			standIn: cfg.Host.(*standIn),
			answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
				if strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) && c.Envelope.EventID == "live-event-99" {
					otherOnce.Do(func() { close(otherEntered) })
					select {
					case <-otherGate:
					case <-ctx.Done():
						return nativeclient.HostWait, true
					}
					return "", false
				}
				return oldAnswer(ctx, c)
			},
		}
	})
	snap := r.snapshot(native.MailboxStream)
	otherMsg := stored{seq: 30, pred: 10, publication: "role-other-30", body: r.envelope(99)}
	receiptSubj, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	inFlight := r.proxy.Withhold(receiptSubj, "")
	r.svc.set(func(svc *roleService) { svc.items = []stored{oldMsg} })
	r.svc.push(oldMsg)
	r.until("old pair unopened receipt in flight", func() bool {
		select {
		case <-inFlight.Held():
			return true
		default:
			return false
		}
	})
	if v := r.roleView(); v.Pending != 30 || v.HolderGeneration != 1 || v.HolderEpoch != 7 {
		t.Fatalf("role view %+v, want pending receipt 30 at (1, 7)", v)
	}

	r.restore(native.MailboxStream, snap)
	newStream := id.New()
	r.writer.SetMailboxIdentity(newStream)
	r.svc.set(func(svc *roleService) {
		svc.stream = newStream
		svc.generation, svc.epoch = 2, 1
		svc.items = []stored{otherMsg}
	})
	unopenedHoldRoleClaim(t, r, 2, 1, 10)
	inFlight.Release()
	late := r.svc.receipt(30, 1)
	unopenedReceipt(t, late.req, 30, 1, 7)
	decided := r.svc.decide(late)
	if decided.Outcome != native.ReceiptOutcomeRefused || decided.Reason != native.ReceiptRefusalOtherPair {
		t.Fatalf("late old-pair receipt answered %+v, want refused %s", decided, native.ReceiptRefusalOtherPair)
	}
	encoded, err := native.EncodeRoleReceiptAnswer(decided)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.answer(late, string(encoded))
	r.svc.wantWrites()

	r.until("replacement message at seq 30 reached host", func() bool {
		select {
		case <-otherEntered:
			return true
		default:
			return false
		}
	})
	r.clock.Advance(sessionPeriods.RoleAnswer)
	r.flushed(r.s)
	if n := len(sentOn(tap.carried.all(), receiptSubj)); n != 1 {
		t.Fatalf("sent %d receipts on the wire before replacement was handled, want only the late old-pair request", n)
	}
	if n := r.svc.receiptsOf(30); n != 1 {
		t.Fatalf("role service received %d receipts for seq 30 before replacement was handled, want 1", n)
	}
	r.svc.wantWrites()

	close(otherGate)
	newReceipt := r.wantReceipt(30, 2, 2, 1)
	r.svc.commit(newReceipt)
	r.awaitRole("replacement message committed under new pair", func(v nativeclient.RoleView) bool {
		return v.HolderGeneration == 2 && v.HolderEpoch == 1 && v.Committed == 30 && v.Pending == 0
	})
	r.svc.wantWrites(30)
	if !slices.ContainsFunc(r.host.answers.all(), func(a hostAnswer) bool {
		return a.call.copy != nil && a.call.copy.MailboxSubject == r.svc.subject && a.call.copy.MailboxSeq == 30 && a.call.copy.Envelope.EventID == "live-event-99" && a.outcome == nativeclient.HostApplied
	}) {
		t.Fatalf("replacement message at seq 30 was not handled as new: %+v", r.host.answers.all())
	}
	unopenedTimes(t, r.host.calls.all(), r.svc.subject, map[uint64]time.Time{30: storedAt(30)})
}

func TestGoVUnopenedCase9HostAppliedAcrossPairChangeOnRealNATS(t *testing.T) {
	t.Parallel()
	unopenedCase9OpenHostAcrossPairChange(t, false)
}

func TestGoVUnopenedCase9HostUnopenedAcrossPairChangeOnRealNATS(t *testing.T) {
	t.Parallel()
	unopenedCase9OpenHostAcrossPairChange(t, true)
}

func unopenedCase9OpenHostAcrossPairChange(t *testing.T, answerUnopened bool) {
	t.Helper()
	oldMsg := stored{seq: 30, pred: 10, publication: "role-old-30"}
	oldEntered, oldGate := make(chan struct{}), make(chan struct{})
	otherEntered, otherGate := make(chan struct{}), make(chan struct{})
	var oldAttempts atomic.Uint32
	var oldOnce, otherOnce sync.Once
	tap := newWireTap()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = &unopenedHost{
			standIn: cfg.Host.(*standIn),
			answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
				if !strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) {
					return "", false
				}
				if c.Envelope.EventID == "event-30" {
					if answerUnopened && oldAttempts.Add(1) == 1 {
						return nativeclient.HostWait, true
					}
					oldOnce.Do(func() { close(oldEntered) })
					select {
					case <-oldGate:
					case <-ctx.Done():
						return nativeclient.HostWait, true
					}
					if answerUnopened {
						return nativeclient.HostUnopened, true
					}
					return "", false
				}
				if c.Envelope.EventID == "live-event-99" {
					otherOnce.Do(func() { close(otherEntered) })
					select {
					case <-otherGate:
					case <-ctx.Done():
						return nativeclient.HostWait, true
					}
					return "", false
				}
				return "", false
			},
		}
	})
	snap := r.snapshot(native.MailboxStream)
	otherMsg := stored{seq: 30, pred: 10, publication: "role-other-30", body: r.envelope(99)}
	r.svc.set(func(svc *roleService) { svc.items = []stored{oldMsg} })
	r.svc.push(oldMsg)
	r.until("old message open in Handle", func() bool {
		select {
		case <-oldEntered:
			return true
		default:
			return false
		}
	})

	r.restore(native.MailboxStream, snap)
	newStream := id.New()
	r.writer.SetMailboxIdentity(newStream)
	r.svc.set(func(svc *roleService) {
		svc.stream = newStream
		svc.generation, svc.epoch = 2, 1
		svc.items = []stored{otherMsg}
	})
	unopenedHoldRoleClaim(t, r, 2, 1, 10)
	close(oldGate)

	r.until("replacement message at seq 30 reached host as new", func() bool {
		if n := r.svc.receiptsOf(30); n != 0 {
			t.Fatalf("the role service got %d receipts of seq 30 before the host answered for its new message", n)
		}
		select {
		case <-otherEntered:
			return true
		default:
			return false
		}
	})
	r.clock.Advance(sessionPeriods.RoleAnswer)
	r.flushed(r.s)
	receiptSubj, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(sentOn(tap.carried.all(), receiptSubj)); n != 0 {
		t.Fatalf("old message's late answer sent %d receipts on the wire after pair change, want 0", n)
	}
	if n := r.svc.receiptsOf(30); n != 0 {
		t.Fatalf("old message's late answer sent %d receipts for seq 30 after pair change, want 0", n)
	}
	r.svc.wantWrites()

	close(otherGate)
	newReceipt := r.wantReceipt(30, 1, 2, 1)
	r.svc.commit(newReceipt)
	r.awaitRole("replacement message committed under new pair", func(v nativeclient.RoleView) bool {
		return v.HolderGeneration == 2 && v.HolderEpoch == 1 && v.Committed == 30 && v.Pending == 0
	})
	r.svc.wantWrites(30)
	if !slices.ContainsFunc(r.host.answers.all(), func(a hostAnswer) bool {
		return a.call.copy != nil && a.call.copy.MailboxSubject == r.svc.subject && a.call.copy.MailboxSeq == 30 && a.call.copy.Envelope.EventID == "live-event-99" && a.outcome == nativeclient.HostApplied
	}) {
		t.Fatalf("replacement message at seq 30 was not handled as new: %+v", r.host.answers.all())
	}
	unopenedTimes(t, r.host.calls.all(), r.svc.subject, map[uint64]time.Time{30: storedAt(30)})
}

func TestGoVUnopenedReplayHasNoStorageEffectsOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	seq := r.store(1)
	host := &unopenedHost{standIn: r.durableHost().run(nil), answer: func(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
		return nativeclient.HostUnopened, c.Replay != ""
	}}
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
	r.positionOf(r.ctx, "original copy handled", func(p native.NativePosition) bool { return p.MailboxSeq == seq })
	r.awaitView(s, "original view complete", func(v nativeclient.ContextView) bool { return !v.Reading })
	r.settled()
	r.flushed(s)
	before := len(positionsWritten(t, tap.carried.all(), r.ctx))
	subject, err := listenerwire.CatchupReplaySubject(replayIdentity)
	if err != nil {
		t.Fatal(err)
	}
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupReplayRequest{RequestID: id.New(), SessionID: liveSession, ContextID: r.ctx, AfterSeq: 0})
	if err != nil {
		t.Fatal(err)
	}
	operator := r.cluster.Connect(t, 2, r.cluster.Operator, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	reply, err := operator.RequestWithContext(testwait.Context(t), subject, body)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](reply.Data)
	if err != nil || answer.Result == nil {
		t.Fatalf("operator replay answer %s: %v", reply.Data, err)
	}
	r.until("replayed copy answered unopened", func() bool {
		return slices.ContainsFunc(host.host.answers.all(), func(a hostAnswer) bool {
			return a.call.copy != nil && a.call.copy.Replay == replayIdentity && a.outcome == nativeclient.HostUnopened
		})
	})
	r.flushed(s)
	if written := positionsWritten(t, tap.carried.all(), r.ctx); len(written) != before {
		t.Fatalf("replay added position writes: %q", writeLines(written[before:]))
	}
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("replay stored dead letters: %+v", letters)
	}
	if sent := sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)); len(sent) != 0 {
		t.Fatalf("replay sent %d dead-letter requests, want 0", len(sent))
	}
	for _, report := range inheritedReports(t, tap, r.ctx) {
		if len(report) != 0 {
			t.Fatalf("replay reported predecessor progress: %+v", report)
		}
	}
	unopenedTimes(t, r.host.calls.all(), r.mailbox, map[uint64]time.Time{seq: unopenedStoredTime(t, r, seq)})
}
