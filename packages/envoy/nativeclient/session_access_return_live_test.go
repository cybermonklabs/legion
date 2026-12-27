//go:build natslive

package nativeclient_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestGoVAccessChangeCase5AHandleCallThatEndsInAnErrorOnRealNATS(t *testing.T) {
	t.Parallel()
	accessOpenHandle(t, true)
}

func TestGoVAccessChangeCase5AReportCallThatEndsInAnErrorOnRealNATS(t *testing.T) {
	t.Parallel()
	accessOpenReport(t, nativeclient.HostError)
}

func accessGatedRole(t *testing.T, tap *wireTap) (r *roleLive, late roleCall[native.RoleReceiptRequest], firstSeq uint64, open func()) {
	t.Helper()
	entered, gate := make(chan struct{}), make(chan struct{})
	var calls atomic.Uint32
	r = accessRole(t, tap, func(h *standIn) nativeclient.Host {
		return &unopenedHost{standIn: h, answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
			if c.Envelope.EventID == "live-event-1" && calls.Add(1) == 1 {
				close(entered)
				select {
				case <-gate:
				case <-ctx.Done():
				}
			}
			return "", false
		}}
	})
	accessStoreRole(r, roleCopy(11, 10))
	late = accessReceipt(r.liveRig, r.svc, roleName, 11)
	firstSeq = r.copyIn(r.ctx, newPublication(1), "")
	r.until("the open handle call", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	r.copyIn(r.ctx, newPublication(2), "")
	return r, late, firstSeq, func() { close(gate) }
}

func TestGoVAccessChangeCase4TwoChangesWaitForTheFirstContextOnRealNATS(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{true, false} {
		t.Run(map[bool]string{true: "the middle context registered", false: "the middle context did not register"}[registered], func(t *testing.T) {
			t.Parallel()
			tap := newWireTap()
			r, late, _, open := accessGatedRole(t, tap)
			n, m := contextOf(t, "DOCS", "INFRA"), contextOf(t, "DOCS", "INFRA", "OPS")
			var register *testnats.Withheld
			if !registered {
				register = r.proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbRegister, n), "")
			}
			r.moveTo(r.s, "DOCS", "INFRA")
			if registered {
				r.registered(r.s, n)
			} else {
				r.heldBack("the middle context's registration", register)
			}
			svcM := unopenedRoleServiceFor(r.liveRig, liveSession, m, 1, 7, 10, []stored{roleCopy(11, 10), roleCopy(12, 11)})
			r.moveTo(r.s, "DOCS", "INFRA", "OPS")
			r.registered(r.s, m)
			r.hold(m, liveHeldRole(1, 7, 10))
			accessUnread(t, r.liveRig, r.s, tap, m)
			accessUnread(t, r.liveRig, r.s, tap, n)
			accessStillHeld(t, r.liveRig, r.s, tap, r.ctx)
			open()
			r.copyIn(m, mailOf("OPS", 3), "")
			accessSawMail(r.liveRig, r.host, 1, 2, 3)
			accessStillHeld(t, r.liveRig, r.s, tap, r.ctx)
			if got := len(svcM.reads.all()); got != 0 {
				t.Fatalf("the last context sent %d role reads while the first one owes the receipt", got)
			}
			r.svc.commit(late)
			svcM.set(func(svc *roleService) { svc.position = 11 })
			svcM.commit(accessReceipt(r.liveRig, svcM, roleName, 11))
			svcM.commit(accessReceipt(r.liveRig, svcM, roleName, 12))
			accessSawRole(r.liveRig, r.host, 11, 12)
			r.released(r.s, r.ctx, "the first context retired")
			if register != nil {
				register.Release()
			}
			r.released(r.s, n, "the middle context retired")
		})
	}
}

func TestGoVAccessChangeCase4AReturnWhileTheFirstRunOwesWorkOnRealNATS(t *testing.T) {
	t.Parallel()
	tap := newWireTap()
	r, late, firstSeq, open := accessGatedRole(t, tap)
	n := r.moveTo(r.s, "DOCS", "INFRA")
	r.registered(r.s, n)
	if back := r.moveTo(r.s, "INFRA"); back != r.ctx {
		t.Fatalf("the return named context %s, want %s", back, r.ctx)
	}
	r.flushed(r.s)
	if got := len(accessSent(t, tap, listenerwire.CatchupVerbRegister, r.ctx)); got != 0 {
		t.Fatalf("the returned context sent %d registrations while its earlier run's call is open", got)
	}
	r.hold(r.ctx, liveHeldRole(1, 7, 10))
	open()
	r.svc.store(roleCopy(12, 11))
	r.copyIn(r.ctx, newPublication(3), "")
	accessSawMail(r.liveRig, r.host, 1, 2, 3)
	r.flushed(r.s)
	if got := r.svc.receiptsOf(12); got != 0 {
		t.Fatalf("the returned context sent %d receipts of copy 12 before the one its earlier run owes", got)
	}
	r.svc.commit(late)
	r.flushed(r.s)
	if got := r.svc.receiptsOf(12); got != 0 {
		t.Fatalf("the returned context sent %d receipts of copy 12 on the answer to a request of its earlier run", got)
	}
	leases := 0
	r.until("the receipt of copy 11 again", func() bool {
		for _, c := range r.svc.leases.all()[leases:] {
			r.svc.answerLease(c, heldBy(1, 7))
			leases++
		}
		return r.svc.receiptsOf(11) > 1
	})
	r.svc.commit(nth(t, "the receipt of copy 11 again", r.svc.receipts, 2, func(q native.RoleReceiptRequest) bool { return q.ReceiptSeq == 11 }))
	r.svc.commit(accessReceipt(r.liveRig, r.svc, roleName, 12))
	accessSawRole(r.liveRig, r.host, 11, 12)
	r.svc.wantWrites(11, 12)
	r.svc.wantNoops(11)
	r.released(r.s, n, "the context the session left retired")
	accessStillHeld(t, r.liveRig, r.s, tap, r.ctx)
	written := positionsWritten(t, tap.carried.all(), r.ctx)
	start := 0
	for i := 1; i < len(written) && start == 0; i++ {
		if written[i] == written[i-1] {
			start = i
		}
	}
	if start == 0 || written[start].MailboxSeq != firstSeq {
		t.Fatalf("the context wrote %q, want its new run to start by confirming copy %d, the last one its earlier run wrote", writeLines(written), firstSeq)
	}
	for i := start + 1; i < len(written); i++ {
		if written[i].MailboxSeq < written[i-1].MailboxSeq || written[i].ReadSeq < written[i-1].ReadSeq {
			t.Fatalf("a write of the earlier run moved the new one back: %q", writeLines(written))
		}
	}
}

func TestGoVAccessChangeCase4AReturnAfterASentRetirementOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host, tap := r.durableHost(), newWireTap()
	r.copyIn(r.ctx, newPublication(1), "")
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	accessSawMail(r, host, 1)
	held := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbRetire, r.ctx), "")
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	r.heldBack("the first context's retirement", held)
	r.moveTo(s, "INFRA")
	r.settled()
	r.clock.Advance(sessionPeriods.CatchupAnswer)
	r.until("the retirement sent again", func() bool {
		if got := len(accessSent(t, tap, listenerwire.CatchupVerbRegister, r.ctx)); got != 0 {
			t.Fatalf("the returned context sent %d registrations before its retirement's final answer", got)
		}
		return len(accessSent(t, tap, listenerwire.CatchupVerbRetire, r.ctx)) >= 2
	})
	r.flushed(s)
	var sent []listenerwire.CatchupRetireRequest
	for _, m := range accessSent(t, tap, listenerwire.CatchupVerbRetire, r.ctx) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](m.body)
		if err != nil {
			t.Fatal(err)
		}
		sent = append(sent, req)
	}
	if sent[0].Change != sent[1].Change || sent[0].RequestID == sent[1].RequestID {
		t.Fatalf("the retirement went as %+v, want one change id under two request ids", sent)
	}
	if got := len(accessSent(t, tap, listenerwire.CatchupVerbRegister, r.ctx)); got != 0 {
		t.Fatalf("the returned context sent %d registrations before its retirement's final answer", got)
	}
	held.Release()
	r.registered(s, r.ctx)
	r.copyIn(r.ctx, newPublication(2), "")
	accessSawMail(r, host, 1, 2)
	r.released(s, n, "the context the session left retired")
	told := 0
	for _, c := range r.host.calls.all() {
		if c.gap != nil && c.gap.Kind == nativeclient.GapContextRetired && c.gap.Context == r.ctx {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("the host had %d context_retired reports of the returned context, want one", told)
	}
}

func TestGoVAccessChangeCase6ACrashAfterTheHostRecordedAMessageOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host, tap := r.durableHost(), newWireTap()
	firstSeq := r.copyIn(r.ctx, newPublication(1), "")
	r.copyIn(r.ctx, newPublication(2), "")
	crash := newCrash("live-event-1", crashAfterRecord)
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name()+"-before", func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(crash)
	})
	testwait.Receive(t, "the message recorded and not answered", crash.reached)
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	r.flushed(s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	accessUnpassed(t, tap, r.ctx, firstSeq)
	r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name()+"-after", func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Token = tokenOf("DOCS", "INFRA")
		cfg.Host = host.run(nil)
	})
	r.copyIn(n, mailOf("DOCS", 3), "")
	accessSawMail(r, host, 1, 2, 3)
}

func TestGoVAccessChangeCase6ACrashWithARecordedMessageAndAnUnsavedMarkerOnRealNATS(t *testing.T) {
	t.Parallel()
	tap := newWireTap()
	crash := newCrash("event-11", crashAfterRecord)
	var before *amendedMarkerHost
	r := accessRole(t, tap, func(h *standIn) nativeclient.Host {
		h.crash = crash
		before = newAmendedMarkerHost(h)
		before.waitOnce["all"] = true
		return before
	})
	marker := storeFanoutMarker(t, r.liveRig, native.FanoutMarker{
		Kind: native.GapKindRetention, MailboxSubject: r.mailbox, MailboxStreamID: r.writer.MailboxIdentity(),
		GapStreamID: r.writer.NotificationsIdentity(), GapFirstSeq: 1, Nonce: id.New(),
	}, "")
	r.copyIn(r.ctx, newPublication(2), "")
	r.until("the marker's unsaved report", func() bool { return len(before.gaps.all()) > 0 })
	accessStoreRole(r, roleCopy(11, 10))
	testwait.Receive(t, "the role message recorded and not answered", crash.reached)
	n := r.moveTo(r.s, "DOCS", "INFRA")
	r.registered(r.s, n)
	r.flushed(r.s)
	if err := r.s.Close(); err != nil {
		t.Fatal(err)
	}
	accessUnpassed(t, tap, r.ctx, marker)
	if got := r.svc.receiptsOf(11); got != 0 {
		t.Fatalf("the old context sent %d receipts of role copy 11 before the host answered", got)
	}
	unopenedRoleServiceFor(r.liveRig, liveSession, n, 1, 7, 10, []stored{roleCopy(11, 10)})
	after := newAmendedMarkerHost(r.host.run(nil))
	r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name()+"-after", func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Token = tokenOf("DOCS", "INFRA")
		cfg.Host = after
		cfg.Roles = []nativeclient.HeldRole{liveHeldRole(1, 7, 10)}
	})
	r.copyIn(n, mailOf("DOCS", 3), "")
	accessSawMail(r.liveRig, r.host, 2, 3)
	r.wantRepeats("copy 11")
	accessSawRole(r.liveRig, r.host, 11)
	told := 0
	for _, g := range after.gaps.all() {
		if g.MailboxSubject == r.mailbox && g.MailboxSeq == marker {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("after the restart the host was told of the marker at %d %d times, want once: %+v", marker, told, after.gaps.all())
	}
}

func TestGoVAccessChangeCase6ACrashWithAnUnsavedStoredMarkerOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	tap := newWireTap()
	marker := storeFanoutMarker(t, r, native.FanoutMarker{
		Kind: native.GapKindRetention, MailboxSubject: r.mailbox, MailboxStreamID: r.writer.MailboxIdentity(),
		GapStreamID: r.writer.NotificationsIdentity(), GapFirstSeq: 1, Nonce: id.New(),
	}, "")
	var saved atomic.Bool
	var told atomic.Uint32
	r.host.report = func(_ context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
		if g.MailboxSubject != r.mailbox || g.MailboxSeq != marker {
			return nativeclient.HostApplied, nil
		}
		if !saved.Load() {
			return nativeclient.HostWait, nil
		}
		told.Add(1)
		return nativeclient.HostApplied, nil
	}
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name()+"-before", tap.on)
	r.until("the marker's unsaved report", func() bool { return len(r.host.calls.all()) > 0 })
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	r.flushed(s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	accessUnpassed(t, tap, r.ctx, marker)
	saved.Store(true)
	r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name()+"-after", func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Token = tokenOf("DOCS", "INFRA")
	})
	r.until("the old mailbox's marker told after the restart", func() bool { return told.Load() > 0 })
}
