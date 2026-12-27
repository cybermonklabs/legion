//go:build natslive

package nativeclient_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const accessSecondRole = "reviewer"

func accessWaits(h *standIn, waits func(nativeclient.Copy) bool) *unopenedHost {
	return &unopenedHost{standIn: h, answer: func(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
		return nativeclient.HostWait, waits(c)
	}}
}

func accessSaw(r *liveRig, host *durableHost, prefix string, want []string) {
	r.t.Helper()
	r.until(fmt.Sprintf("the agent to see %q", want), func() bool {
		var got []string
		for _, m := range host.shown.all() {
			if strings.HasPrefix(m.event, prefix) {
				got = append(got, m.event)
			}
		}
		if len(got) > len(want) || !slices.Equal(got, want[:len(got)]) {
			r.t.Fatalf("the agent saw %q, want %q", got, want)
		}
		return len(got) == len(want)
	})
}

func accessSawMail(r *liveRig, host *durableHost, ns ...int) {
	r.t.Helper()
	var want []string
	for _, n := range ns {
		want = append(want, fmt.Sprintf("live-event-%d", n))
	}
	accessSaw(r, host, "live-event-", want)
}

func accessSawRole(r *liveRig, host *durableHost, seqs ...uint64) {
	r.t.Helper()
	var want []string
	for _, seq := range seqs {
		want = append(want, fmt.Sprintf("event-%d", seq))
	}
	accessSaw(r, host, "event-", want)
}

func accessKeptDigest(t *testing.T, r *liveRig, p publication, least int) {
	t.Helper()
	event, calls := fmt.Sprintf("live-event-%d", p.n), 0
	for _, c := range r.host.calls.all() {
		if c.copy == nil || c.copy.Envelope.EventID != event {
			continue
		}
		calls++
		if c.copy.PublicationDigest != p.digest(t) {
			t.Fatalf("%s came with digest %s, want %s", event, c.copy.PublicationDigest, p.digest(t))
		}
	}
	if calls < least {
		t.Fatalf("the host had %d calls of %s, want at least %d", calls, event, least)
	}
}

func accessUnpassed(t *testing.T, tap *wireTap, ctx string, seq uint64) {
	t.Helper()
	for _, p := range positionsWritten(t, tap.carried.all(), ctx) {
		if p.MailboxSeq >= seq || p.ReadSeq >= seq {
			t.Fatalf("context %s wrote %s, past copy %d", ctx, writeLine(p), seq)
		}
	}
}

func accessUnread(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap, ctx string) {
	t.Helper()
	r.flushed(s)
	if sent := tap.requestsSent(t, serviceSubject(t, listenerwire.CatchupVerbCatchup, ctx)); len(sent) != 0 {
		t.Fatalf("context %s sent the session reads %q while an earlier context owes work", ctx, requestLines(sent))
	}
}

func accessIdle(r *liveRig, s *nativeclient.Session) {
	r.t.Helper()
	r.awaitView(s, "the start's read to end", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(r.t, testnats.CatchupStoreAccount, live)
}

func accessSent(t *testing.T, tap *wireTap, verb listenerwire.CatchupVerb, ctx string) []wireMessage {
	t.Helper()
	return sentOn(tap.carried.all(), serviceSubject(t, verb, ctx))
}

func accessStillHeld(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap, ctx string) {
	t.Helper()
	r.flushed(s)
	if _, held := r.views(s)[ctx]; !held || len(accessSent(t, tap, listenerwire.CatchupVerbRetire, ctx)) != 0 {
		t.Fatalf("context %s is held %t with %d retirements sent, want it held and none sent while it owes work", ctx, held, len(accessSent(t, tap, listenerwire.CatchupVerbRetire, ctx)))
	}
}

func accessStillOpen(t *testing.T, r *liveRig, s *nativeclient.Session, ctx string) {
	t.Helper()
	r.flushed(s)
	if _, held := r.views(s)[ctx]; !held {
		t.Fatalf("the connection of context %s closed while it owes a role receipt", ctx)
	}
}

const accessIssueTopic = "notifications.dispatch.issue.INFRA.INFRA-12.updated"

func accessIssueMail(t *testing.T, n int) publication {
	t.Helper()
	p := newPublication(n)
	p.subject = accessIssueTopic
	body, err := json.Marshal(listenerwire.Envelope{
		EventID: fmt.Sprintf("live-event-%d", n), Source: "dispatch", SourceEventID: fmt.Sprintf("live-source-%d", n), Topic: accessIssueTopic,
		DedupeKey: fmt.Sprintf("live-dedupe-%d", n), IssuedAt: time.Now().Unix(), PayloadSummary: fmt.Sprintf("issue message %d", n), TraceID: "trace",
	})
	if err != nil {
		t.Fatal(err)
	}
	p.body = body
	return p
}

func accessPositionKey(t *testing.T, ctx string) string {
	t.Helper()
	key, err := native.NativePositionKeySubject(liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func accessBesideRole(t *testing.T, svc *roleService, items ...stored) *roleService {
	t.Helper()
	subject, err := native.RoleMailboxSubject(roleProject, accessSecondRole)
	if err != nil {
		t.Fatal(err)
	}
	beside := &roleService{
		t: t, conn: svc.conn, live: svc.live, subject: subject, role: accessSecondRole, stream: svc.stream,
		generation: svc.generation, epoch: svc.epoch, position: 10, items: items, pages: &recorded[servedPage]{},
	}
	svc.set(func(svc *roleService) { svc.beside = beside })
	return beside
}

func accessReceipt(r *liveRig, svc *roleService, role string, seq uint64) roleCall[native.RoleReceiptRequest] {
	r.t.Helper()
	matches := func(q native.RoleReceiptRequest) bool { return q.Role == role && q.ReceiptSeq == seq }
	r.until(fmt.Sprintf("%s's receipt of %d", role, seq), func() bool {
		return slices.ContainsFunc(svc.receipts.all(), func(c roleCall[native.RoleReceiptRequest]) bool { return matches(c.req) })
	})
	return nth(r.t, fmt.Sprintf("%s's receipt of %d", role, seq), svc.receipts, 1, matches)
}

func accessRoleReads(svc *roleService, role string) int {
	n := 0
	for _, q := range svc.requests() {
		if q.Role == role {
			n++
		}
	}
	return n
}

func accessRole(t *testing.T, tap *wireTap, host func(*standIn) nativeclient.Host, more ...nativeclient.HeldRole) *roleLive {
	t.Helper()
	return startRoleLiveWith(t, liveHeldRole(1, 7, 10), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Roles = append(cfg.Roles, more...)
		if host != nil {
			cfg.Host = host(cfg.Host.(*standIn))
		}
	}, func(svc *roleService) { accessBesideRole(t, svc) })
}

func accessStoreRole(r *roleLive, items ...stored) {
	r.t.Helper()
	r.svc.store(items...)
	r.svc.push(items...)
}

func TestGoVAccessChangeCase1AWaitingSessionMessageOnRealNATS(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		projects []string
		sees     []int
	}{
		{"the new context may read it", []string{"DOCS", "INFRA"}, []int{1, 2, 3}},
		{"the new context may not read it", []string{"DOCS"}, []int{3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			host, tap := r.durableHost(), newWireTap()
			first, second := newPublication(1), newPublication(2)
			firstSeq := r.copyIn(r.ctx, first, "")
			r.copyIn(r.ctx, second, "")
			var ready atomic.Bool
			s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Host = accessWaits(host.run(nil), func(c nativeclient.Copy) bool { return c.Envelope.EventID == "live-event-1" && !ready.Load() })
			})
			r.until("the host's wait", func() bool { return len(host.answers.all()) > 0 })
			n := r.moveTo(s, tc.projects...)
			r.released(s, r.ctx, "the old context retired while the host's last answer is wait")
			if ready.Load() || len(host.shown.all()) != 0 {
				t.Fatalf("the agent saw %+v before the host was ready", host.shown.all())
			}
			ready.Store(true)
			later := r.copyIn(n, mailOf("DOCS", 3), "")
			accessSawMail(r, host, tc.sees...)
			r.positionOf(n, "the later mail handled", func(p native.NativePosition) bool { return p.ReadSeq >= later })
			accessUnpassed(t, tap, r.ctx, firstSeq)
			accessKeptDigest(t, r, first, 1)
			if len(tc.sees) == 1 {
				for _, m := range host.answers.all() {
					if m.call.copy != nil && m.call.copy.Envelope.EventID == "live-event-2" {
						t.Fatal("the new context gave the host a copy that its access does not permit")
					}
				}
			}
		})
	}
}

func TestGoVAccessChangeCase1AWaitingRoleMessageOnRealNATS(t *testing.T) {
	t.Parallel()
	for _, permitted := range []bool{true, false} {
		t.Run(map[bool]string{true: "the new context may read it", false: "the new context may not read it"}[permitted], func(t *testing.T) {
			t.Parallel()
			var ready atomic.Bool
			tap := newWireTap()
			r := accessRole(t, tap, func(h *standIn) nativeclient.Host {
				return accessWaits(h, func(c nativeclient.Copy) bool {
					return strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix) && !ready.Load()
				})
			})
			accessStoreRole(r, roleCopy(11, 10))
			r.until("the host's wait", func() bool { return len(r.host.answers.all()) > 0 })
			projects := []string{"DOCS"}
			if permitted {
				projects = append(projects, "INFRA")
			}
			n := contextOf(t, projects...)
			svcN := unopenedRoleServiceFor(r.liveRig, liveSession, n, 1, 7, 10, []stored{roleCopy(11, 10), roleCopy(12, 11)})
			r.moveTo(r.s, projects...)
			r.released(r.s, r.ctx, "the old context retired while the host's last answer is wait")
			if got := len(r.svc.receipts.all()); got != 0 {
				t.Fatalf("the old context sent %d role receipts of a waiting message", got)
			}
			ready.Store(true)
			r.copyIn(n, mailOf("DOCS", 3), "")
			accessSawMail(r.liveRig, r.host, 3)
			if !permitted {
				accessSawRole(r.liveRig, r.host)
				return
			}
			r.hold(n, liveHeldRole(1, 7, 10))
			svcN.commit(accessReceipt(r.liveRig, svcN, roleName, 11))
			svcN.commit(accessReceipt(r.liveRig, svcN, roleName, 12))
			accessSawRole(r.liveRig, r.host, 11, 12)
			svcN.wantWrites(11, 12)
			var digest string
			for _, a := range r.host.answers.all() {
				if c := a.call.copy; c != nil && c.MailboxSubject == svcN.subject && c.MailboxSeq == 11 {
					if digest != "" && c.PublicationDigest != digest {
						t.Fatalf("role copy 11 came with digests %s and %s", digest, c.PublicationDigest)
					}
					digest = c.PublicationDigest
				}
			}
		})
	}
}

func TestGoVAccessChangeCase2ALatePositionWriteOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host, tap := r.durableHost(), newWireTap()
	firstSeq := r.copyIn(r.ctx, newPublication(1), "")
	r.copyIn(r.ctx, newPublication(2), "")
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(accessPositionKey(t, r.ctx), fmt.Sprintf(`"mailbox_seq":%d,`, firstSeq))
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.heldBack("the old context's owed write", held)
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	accessUnread(t, r, s, tap, n)
	accessStillHeld(t, r, s, tap, r.ctx)
	accessSawMail(r, host, 1)
	held.Release()
	r.copyIn(n, mailOf("DOCS", 3), "")
	accessSawMail(r, host, 1, 2, 3)
	if p := r.positionOf(r.ctx, "the old context's last write", func(native.NativePosition) bool { return true }); p.MailboxSeq != firstSeq || p.Outcome != native.OutcomeHandled {
		t.Fatalf("the old context stored %s, want copy %d handled", writeLine(p), firstSeq)
	}
	r.released(s, r.ctx, "the old context retired")
}

func TestGoVAccessChangeCase2ALateRoleReceiptBesideASecondRoleOnRealNATS(t *testing.T) {
	t.Parallel()
	for _, already := range []bool{false, true} {
		t.Run(map[bool]string{false: "after applied", true: "after already_applied"}[already], func(t *testing.T) {
			t.Parallel()
			second := liveHeldRole(1, 7, 10)
			second.Role = accessSecondRole
			tap := newWireTap()
			r := accessRole(t, tap, nil, second)
			sees := []uint64{11, 20, 12}
			if already {
				digest, err := native.ComputePublicationDigest("s9", native.MsgIDPublicationID("role-publication-11"), roleOrigin)
				if err != nil {
					t.Fatal(err)
				}
				r.host.record.put(hostKey{session: liveSession, digest: digest.String()}, r.host.clock.Now())
				sees = sees[1:]
			}
			accessStoreRole(r, roleCopy(11, 10))
			late := accessReceipt(r.liveRig, r.svc, roleName, 11)
			n := contextOf(t, "DOCS", "INFRA")
			svcN := unopenedRoleServiceFor(r.liveRig, liveSession, n, 1, 7, 10, []stored{roleCopy(11, 10), roleCopy(12, 11)})
			besideN := accessBesideRole(t, svcN, roleCopy(20, 10))
			r.moveTo(r.s, "DOCS", "INFRA")
			r.registered(r.s, n)
			r.hold(n, liveHeldRole(1, 7, 10))
			r.hold(n, second)
			r.copyIn(n, mailOf("DOCS", 3), "")
			accessSawMail(r.liveRig, r.host, 3)
			besideN.commit(accessReceipt(r.liveRig, svcN, accessSecondRole, 20))
			accessSawRole(r.liveRig, r.host, sees[:len(sees)-1]...)
			accessStillOpen(t, r.liveRig, r.s, r.ctx)
			if got := accessRoleReads(svcN, roleName); got != 0 {
				t.Fatalf("the new context sent %d reads of the role mailbox whose receipt the old one owes", got)
			}
			r.svc.commit(late)
			svcN.set(func(svc *roleService) { svc.position = 11 })
			svcN.commit(accessReceipt(r.liveRig, svcN, roleName, 11))
			svcN.commit(accessReceipt(r.liveRig, svcN, roleName, 12))
			accessSawRole(r.liveRig, r.host, sees...)
			r.svc.wantWrites(11)
			svcN.wantNoops(11)
			svcN.wantWrites(12)
			r.released(r.s, r.ctx, "the old context retired once its receipt was durable")
		})
	}
}

func accessOpenHandle(t *testing.T, fails bool) {
	t.Helper()
	r := newLiveRig(t, true)
	r.position()
	host, tap := r.durableHost(), newWireTap()
	first := newPublication(1)
	firstSeq := r.copyIn(r.ctx, first, "")
	r.copyIn(r.ctx, newPublication(2), "")
	entered, gate := make(chan struct{}), make(chan struct{})
	var calls atomic.Uint32
	var cancelled atomic.Bool
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = &unopenedHost{standIn: host.run(nil), answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
			if c.Envelope.EventID != "live-event-1" || calls.Add(1) != 1 {
				return "", false
			}
			close(entered)
			select {
			case <-gate:
			case <-ctx.Done():
				cancelled.Store(true)
			}
			return nativeclient.HostError, fails
		}}
	})
	testwait.Receive(t, "the open handle call", entered)
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	accessUnread(t, r, s, tap, n)
	accessStillHeld(t, r, s, tap, r.ctx)
	if cancelled.Load() || calls.Load() != 1 {
		t.Fatalf("the change cancelled the open call (%t) or gave its message out %d times", cancelled.Load(), calls.Load())
	}
	close(gate)
	r.copyIn(n, mailOf("DOCS", 3), "")
	accessSawMail(r, host, 1, 2, 3)
	r.released(s, r.ctx, "the old context retired")
	if fails {
		accessUnpassed(t, tap, r.ctx, firstSeq)
		accessKeptDigest(t, r, first, 2)
		return
	}
	written := positionsWritten(t, tap.carried.all(), r.ctx)
	if last := written[len(written)-1]; last.MailboxSeq != firstSeq || last.Outcome != native.OutcomeHandled || calls.Load() != 1 {
		t.Fatalf("after applied the old context wrote %s and the host had %d calls of copy 1, want copy %d handled there once", writeLine(last), calls.Load(), firstSeq)
	}
}

func TestGoVAccessChangeCase2AnOpenHandleCallOnRealNATS(t *testing.T) {
	t.Parallel()
	accessOpenHandle(t, false)
}

func accessOpenReport(t *testing.T, outcome nativeclient.HostOutcome) {
	t.Helper()
	r := newLiveRig(t, true)
	r.voidSibling()
	tap := newWireTap()
	r.copyIn(r.ctx, newPublication(1), "")
	entered, gate := make(chan struct{}), make(chan struct{})
	var reports atomic.Uint32
	var cancelled atomic.Bool
	r.host.report = func(ctx context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
		if g.Kind != native.GapKindRetention || reports.Add(1) != 1 {
			return nativeclient.HostApplied, nil
		}
		close(entered)
		select {
		case <-gate:
		case <-ctx.Done():
			cancelled.Store(true)
		}
		return outcome, nil
	}
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	r.until("the open report of a session gap", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	accessUnread(t, r, s, tap, n)
	accessStillHeld(t, r, s, tap, r.ctx)
	if cancelled.Load() || len(unopenedCopies(r.host.calls.all(), r.mailbox)) != 0 {
		t.Fatalf("the change cancelled the open report (%t) or handed over %q", cancelled.Load(), shown(r.host.calls.all()))
	}
	close(gate)
	r.copyIn(n, mailOf("DOCS", 3), "")
	r.until("the later mail", func() bool { return len(unopenedCopies(r.host.calls.all(), mailboxOfLive(t, n))) > 0 })
	r.released(s, r.ctx, "the old context retired")
	var events []string
	told := 0
	for _, c := range r.host.calls.all() {
		switch {
		case c.copy != nil:
			events = append(events, c.copy.Envelope.EventID)
		case c.gap != nil && c.gap.Kind == native.GapKindRetention:
			told++
			if len(events) != 0 && told == 1 {
				t.Fatalf("the host had %q before the loss", events)
			}
		}
	}
	if !slices.Equal(events, []string{"live-event-1", "live-event-3"}) {
		t.Fatalf("the host had copies %q, want 1 and 3 once each", events)
	}
	if outcome == nativeclient.HostError && told < 2 {
		t.Fatalf("the host was told of the loss %d times, want again after the call that failed", told)
	}
}

func TestGoVAccessChangeCase2AnOpenReportCallOnRealNATS(t *testing.T) {
	t.Parallel()
	accessOpenReport(t, nativeclient.HostApplied)
}

func TestGoVAccessChangeCase2AnUnsavedStreamLossBehindAWaitingMessageOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	tap := newWireTap()
	var ready, saved atomic.Bool
	var waits atomic.Uint32
	r.host.handle = func(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
		if c.Envelope.EventID == "live-event-1" && !ready.Load() {
			return nativeclient.HostWait, nil
		}
		return nativeclient.HostApplied, nil
	}
	r.host.report = func(_ context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
		if g.Kind == native.GapKindStreamReplaced && !saved.Load() {
			waits.Add(1)
			return nativeclient.HostWait, nil
		}
		return nativeclient.HostApplied, nil
	}
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	accessIdle(r, s)
	r.copyIn(r.ctx, newPublication(1), "")
	queued := r.copyIn(r.ctx, newPublication(2), "")
	r.until("the host's wait", func() bool { return len(r.host.calls.all()) > 0 })
	r.view(s, "the copy queued behind the waiting one", func(v nativeclient.ContextView) bool { return slices.Contains(v.Live, queued) })
	identity := r.replaceMailboxes()
	r.clock.Advance(sessionPeriods.Heartbeat)
	r.viewOf(s, r.ctx, "the replaced stream's new identity", func(v nativeclient.ContextView) bool { return v.Held == identity })
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	ready.Store(true)
	r.until("three reports the host did not save", func() bool { return waits.Load() >= 3 })
	accessUnread(t, r, s, tap, n)
	accessStillHeld(t, r, s, tap, r.ctx)
	before := len(r.host.calls.all())
	saved.Store(true)
	r.copyIn(n, mailOf("DOCS", 3), "")
	r.until("the later mail", func() bool { return len(unopenedCopies(r.host.calls.all(), mailboxOfLive(t, n))) > 0 })
	calls := r.host.calls.all()[before:]
	at := slices.IndexFunc(calls, func(c hostCall) bool { return c.gap != nil && c.gap.Kind == native.GapKindStreamReplaced })
	var events []string
	for i, c := range calls {
		if c.copy != nil {
			if i < at || at < 0 {
				t.Fatalf("the host had %q before it saved the loss", shown(calls))
			}
			events = append(events, c.copy.Envelope.EventID)
		}
	}
	if !slices.Equal(events, []string{"live-event-1", "live-event-2", "live-event-3"}) {
		t.Fatalf("after the saved loss the host had %q, want the two held copies and then the later mail", events)
	}
	r.released(s, r.ctx, "the old context retired")
}

func TestGoVAccessChangeCase3AWriteThatNeverLandsAndThenLandsLateOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host, tap := r.durableHost(), newWireTap()
	first := newPublication(1)
	firstSeq := r.copyIn(r.ctx, first, "")
	r.copyIn(r.ctx, newPublication(2), "")
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(accessPositionKey(t, r.ctx), fmt.Sprintf(`"mailbox_seq":%d,`, firstSeq))
	retire := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbRetire, r.ctx), "")
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.heldBack("the old context's owed write", held)
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	accessUnread(t, r, s, tap, n)
	r.clock.Advance(2 * sessionPeriods.Heartbeat)
	r.copyIn(n, mailOf("DOCS", 3), "")
	accessSawMail(r, host, 1, 2, 3)
	accessKeptDigest(t, r, first, 2)
	if p := r.positionOf(r.ctx, "the old context's stored position", func(native.NativePosition) bool { return true }); p.MailboxSeq >= firstSeq {
		t.Fatalf("the withheld write is stored already: %s", writeLine(p))
	}
	handled := r.positionOf(n, "the later mail handled", func(p native.NativePosition) bool { return p.SourceSeq == 3 })
	held.Release()
	r.positionOf(r.ctx, "the late write stored", func(p native.NativePosition) bool { return p.MailboxSeq == firstSeq })
	r.flushed(s)
	r.copyIn(n, mailOf("DOCS", 4), "")
	r.copyIn(n, mailOf("DOCS", 5), "")
	accessSawMail(r, host, 1, 2, 3, 4, 5)
	if p := r.positionOf(n, "the mail after the late write handled", func(p native.NativePosition) bool { return p.SourceSeq == 5 }); p.ReadSeq <= handled.ReadSeq {
		t.Fatalf("the late write moved the new context from %s to %s", writeLine(handled), writeLine(p))
	}
	retire.Release()
	r.released(s, r.ctx, "the old context retired")
}

func TestGoVAccessChangeCase3AWriteWhoseAnswerIsLostOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host, tap := r.durableHost(), newWireTap()
	firstSeq := r.copyIn(r.ctx, newPublication(1), "")
	r.copyIn(r.ctx, newPublication(2), "")
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	entered, gate := make(chan struct{}), make(chan struct{})
	var calls atomic.Uint32
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = &unopenedHost{standIn: host.run(nil), answer: func(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, bool) {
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
	testwait.Receive(t, "the open handle call", entered)
	positions, err := r.operator.Stream(testwait.Context(t), positionsStream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := positions.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	lost := proxy.WithholdPublishAck(positionsStream, info.State.LastSeq+1)
	close(gate)
	r.heldBack("the answer of the old context's stored write", lost)
	if p := r.positionOf(r.ctx, "the stored write", func(native.NativePosition) bool { return true }); p.MailboxSeq != firstSeq {
		t.Fatalf("the write whose answer is held stored %s, want copy %d", writeLine(p), firstSeq)
	}
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	accessUnread(t, r, s, tap, n)
	r.clock.Advance(2 * sessionPeriods.Heartbeat)
	r.copyIn(n, mailOf("DOCS", 3), "")
	accessSawMail(r, host, 1, 2, 3)
	r.released(s, r.ctx, "the old context retired")
}

func TestGoVAccessChangeCase3TheOldConnectionEndsForGoodOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host, tap := r.durableHost(), newWireTap()
	first := newPublication(1)
	firstSeq := r.copyIn(r.ctx, first, "")
	r.copyIn(r.ctx, newPublication(2), "")
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(accessPositionKey(t, r.ctx), fmt.Sprintf(`"mailbox_seq":%d,`, firstSeq))
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.heldBack("the old context's owed write", held)
	old := r.conns.all()
	if len(old) != 1 {
		t.Fatalf("the session holds %d connections before the change, want the old context's", len(old))
	}
	n := r.moveTo(s, "DOCS", "INFRA")
	r.registered(s, n)
	accessUnread(t, r, s, tap, n)
	ended := r.clock.Now()
	old[0].Close()
	r.copyIn(n, mailOf("DOCS", 3), "")
	accessSawMail(r, host, 1, 2, 3)
	accessKeptDigest(t, r, first, 2)
	if now := r.clock.Now(); !now.Before(ended.Add(liveReconnect)) {
		t.Fatalf("the change waited %s after the old connection ended", now.Sub(ended))
	}
}

func TestGoVAccessChangeCase3ARoleReceiptThatNeverArrivesOnRealNATS(t *testing.T) {
	t.Parallel()
	tap := newWireTap()
	r := accessRole(t, tap, nil)
	receipts, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	lost := r.proxy.Withhold(receipts, "")
	accessStoreRole(r, roleCopy(11, 10))
	r.heldBack("the old context's receipt", lost)
	n := contextOf(t, "DOCS", "INFRA")
	svcN := unopenedRoleServiceFor(r.liveRig, liveSession, n, 1, 7, 10, []stored{roleCopy(11, 10), roleCopy(12, 11)})
	r.moveTo(r.s, "DOCS", "INFRA")
	r.registered(r.s, n)
	r.hold(n, liveHeldRole(1, 7, 10))
	accessStillOpen(t, r.liveRig, r.s, r.ctx)
	if got := len(svcN.reads.all()); got != 0 {
		t.Fatalf("the new context sent %d role reads before the old one's receipt ended", got)
	}
	r.clock.Advance(2 * sessionPeriods.Heartbeat)
	svcN.commit(accessReceipt(r.liveRig, svcN, roleName, 11))
	svcN.commit(accessReceipt(r.liveRig, svcN, roleName, 12))
	accessSawRole(r.liveRig, r.host, 11, 12)
	r.wantRepeats("copy 11")
	svcN.wantWrites(11, 12)
	r.svc.wantWrites()
	r.released(r.s, r.ctx, "the old context retired")
}

func TestGoVAccessChangeCase3ALateRoleReceiptOnRealNATS(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{true, false} {
		t.Run(map[bool]string{true: "before the new context's role read", false: "after the new context's role read"}[before], func(t *testing.T) {
			t.Parallel()
			tap := newWireTap()
			r := accessRole(t, tap, nil)
			items := []stored{roleCopy(11, 10), roleCopy(12, 11)}
			accessStoreRole(r, items...)
			late := accessReceipt(r.liveRig, r.svc, roleName, 11)
			accessSawRole(r.liveRig, r.host, 11, 12)
			r.awaitRole("the receipt of 12 behind the one of 11", func(v nativeclient.RoleView) bool {
				return v.Pending == 11 && slices.Equal(v.Queued, []uint64{12})
			})
			n := r.moveTo(r.s, "DOCS", "INFRA")
			r.registered(r.s, n)
			r.clock.Advance(2 * sessionPeriods.Heartbeat)
			if before {
				r.svc.commit(late)
				svcN := unopenedRoleServiceFor(r.liveRig, liveSession, n, 1, 7, 11, items)
				r.hold(n, liveHeldRole(1, 7, 11))
				svcN.commit(accessReceipt(r.liveRig, svcN, roleName, 12))
				svcN.wantWrites(12)
				r.wantRepeats("copy 12")
			} else {
				svcN := unopenedRoleServiceFor(r.liveRig, liveSession, n, 1, 7, 10, items)
				r.hold(n, liveHeldRole(1, 7, 10))
				again := accessReceipt(r.liveRig, svcN, roleName, 11)
				r.svc.commit(late)
				svcN.set(func(svc *roleService) { svc.position = 11 })
				svcN.commit(again)
				svcN.commit(accessReceipt(r.liveRig, svcN, roleName, 12))
				svcN.wantNoops(11)
				svcN.wantWrites(12)
				r.wantRepeats("copy 11", "copy 12")
			}
			accessSawRole(r.liveRig, r.host, 11, 12)
			r.svc.wantWrites(11)
			if got := r.svc.receiptsOf(12); got != 0 {
				t.Fatalf("the old context sent %d receipts of copy 12 past the receipt it still owed", got)
			}
			r.copyIn(n, mailOf("DOCS", 3), "")
			accessSawMail(r.liveRig, r.host, 3)
			r.released(r.s, r.ctx, "the old context retired")
		})
	}
}
