//go:build natslive

package nativeclient_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type answeringHost struct {
	*standIn
	answer func(context.Context, nativeclient.Copy) (nativeclient.HostOutcome, bool)
}

func (h *answeringHost) Handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	if outcome, take := h.answer(ctx, c); take {
		h.host.calls.add(hostCall{copy: &c})
		h.host.answers.add(hostAnswer{call: hostCall{copy: &c}, outcome: outcome})
		return outcome, nil
	}
	return h.standIn.Handle(ctx, c)
}

func storedTimeOf(t *testing.T, r *liveRig, seq uint64) time.Time {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(t), native.MailboxStream, seq)
	if err != nil {
		t.Fatal(err)
	}
	return msg.Time
}

func copiesOf(calls []hostCall, mailbox string) []nativeclient.Copy {
	var out []nativeclient.Copy
	for _, call := range calls {
		if call.copy != nil && call.copy.MailboxSubject == mailbox {
			out = append(out, *call.copy)
		}
	}
	return out
}

func wantStoredTimes(t *testing.T, calls []hostCall, mailbox string, times map[uint64]time.Time) {
	t.Helper()
	for _, c := range copiesOf(calls, mailbox) {
		want, exists := times[c.MailboxSeq]
		if !exists || !c.StoredAt.Equal(want) {
			t.Fatalf("Handle(%s:%d) stored time %s, want %s (known %t)", mailbox, c.MailboxSeq, c.StoredAt, want, exists)
		}
	}
}

func wantHeldAt(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap, seq uint64) {
	t.Helper()
	r.flushed(s)
	for _, p := range positionsWritten(t, tap.carried.all(), r.ctx) {
		if p.MailboxSeq >= seq || p.ReadSeq >= seq {
			t.Fatalf("position %+v passed copy %d, which the host has not answered for", p, seq)
		}
	}
	for _, c := range copiesOf(r.host.calls.all(), r.mailbox) {
		if c.MailboxSeq > seq {
			t.Fatalf("later Handle(%d) passed copy %d, which the host has not answered for", c.MailboxSeq, seq)
		}
	}
}

func hostStillWaits(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap, what string) {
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

func roleServiceFor(r *liveRig, sid, cid string, generation, epoch, position uint64, items []stored) *roleService {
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

func holdRoleClaim(t *testing.T, r *roleLive, generation, epoch, position uint64) {
	t.Helper()
	claim, err := json.Marshal(liveHeldRole(generation, epoch, position).Claim)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.holdRole(r.s, r.ctx, roleName, claim); err != nil {
		t.Fatalf("HoldRole at (%d, %d): %v", generation, epoch, err)
	}
}

func TestGoVAfterCrashCase1TheLibraryEndsNoWaitOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	entered72, release72 := make(chan struct{}), make(chan struct{})
	entered73, release73 := make(chan struct{}), make(chan struct{})
	var calls atomic.Uint32
	var end atomic.Bool
	host := &answeringHost{standIn: r.durableHost().run(nil), answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
		if end.Load() {
			return "", false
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
	stored := storedTimeOf(t, r, first)
	hostStillWaits(t, r, s, tap, "initial wait recorded")
	r.clock.Advance(sessionPeriods.Retry)
	testwait.Receive(t, "second handle open before 72h clock advance", entered72)
	r.advanceTo(stored.Add(72 * time.Hour))
	close(release72)
	hostStillWaits(t, r, s, tap, "wait recorded at 72h")
	wantHeldAt(t, r, s, tap, first)
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("library ended wait at 72h: %+v", letters)
	}
	r.clock.Advance(sessionPeriods.Retry)
	testwait.Receive(t, "third handle open before 73h clock advance", entered73)
	r.advanceTo(stored.Add(73 * time.Hour))
	close(release73)
	hostStillWaits(t, r, s, tap, "wait recorded at 73h")
	wantHeldAt(t, r, s, tap, first)
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("library ended wait at 73h: %+v", letters)
	}
	r.clock.Advance(sessionPeriods.Retry)
	testwait.Until(t, "host asked again past 73h", func() (uint32, bool) { got := calls.Load(); return got, got >= 4 })
	hostStillWaits(t, r, s, tap, "wait recorded past 73h")
	wantHeldAt(t, r, s, tap, first)
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("library ended wait past 73h: %+v", letters)
	}
	end.Store(true)
	r.clock.Advance(sessionPeriods.Retry)
	r.positionOf(r.ctx, "position past the message once the host applied it", func(p native.NativePosition) bool { return p.MailboxSeq == first && p.Outcome == native.OutcomeHandled })
	wantStoredTimes(t, r.host.calls.all(), r.mailbox, map[uint64]time.Time{first: stored})
}

func TestGoVAfterCrashCase1AnUnknownAnswerIsAnErrorOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	var attempts atomic.Uint32
	host := &answeringHost{standIn: r.durableHost().run(nil), answer: func(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
		if c.Envelope.EventID != "live-event-41" {
			return "", false
		}
		if attempts.Add(1) <= 2 {
			return nativeclient.HostOutcome("expired"), true
		}
		return "", false
	}}
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
	r.awaitView(s, "initial read complete", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	first, later := r.store(41), r.store(42)
	for n := uint32(1); n <= 2; n++ {
		testwait.Until(t, "invalid reason reached Handle", func() (uint32, bool) { got := attempts.Load(); return got, got >= n })
		hostStillWaits(t, r, s, tap, "invalid reason waiting for retry")
		wantHeldAt(t, r, s, tap, first)
		if letters := r.deadLetters(); len(letters) != 0 {
			t.Fatalf("unlisted host reason stored %+v", letters)
		}
		r.clock.Advance(sessionPeriods.Retry)
	}
	r.until("a valid answer releases later mail", func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool { return c.copy != nil && c.copy.MailboxSeq == later })
	})
	r.positionOf(r.ctx, "later mail position", func(p native.NativePosition) bool { return p.MailboxSeq == later })
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("the unknown answer stored %+v", letters)
	}
	wantStoredTimes(t, r.host.calls.all(), r.mailbox, map[uint64]time.Time{first: storedTimeOf(t, r, first), later: storedTimeOf(t, r, later)})
}

func TestGoVAfterCrashCase2AnOpenMessageAcrossAPairChangeOnRealNATS(t *testing.T) {
	t.Parallel()
	oldMsg := stored{seq: 30, pred: 10, publication: "role-old-30"}
	oldEntered, oldGate := make(chan struct{}), make(chan struct{})
	otherEntered, otherGate := make(chan struct{}), make(chan struct{})
	var oldOnce, otherOnce sync.Once
	tap := newWireTap()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = &answeringHost{
			standIn: cfg.Host.(*standIn),
			answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
				if !strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) {
					return "", false
				}
				if c.Envelope.EventID == "event-30" {
					oldOnce.Do(func() { close(oldEntered) })
					select {
					case <-oldGate:
					case <-ctx.Done():
						return nativeclient.HostWait, true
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
	holdRoleClaim(t, r, 2, 1, 10)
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
	wantStoredTimes(t, r.host.calls.all(), r.svc.subject, map[uint64]time.Time{30: storedAt(30)})
}
