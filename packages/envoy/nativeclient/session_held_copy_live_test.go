//go:build natslive

package nativeclient_test

import (
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestGoVAccessChangeCase7HeldCopiesTheStreamLostOnRealNATS(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		issue                 bool
		projects, topics      []string
		replaced, reconnected bool
		sees                  []int
	}{
		{name: "the new view admits them", issue: true, projects: []string{"DOCS", "INFRA"}, topics: []string{accessIssueTopic}, sees: []int{1, 2, 3}},
		{name: "the new access does not permit them", issue: true, projects: []string{"DOCS"}, topics: []string{accessIssueTopic}, sees: []int{3}},
		{name: "the new registration does not name their topic", issue: true, projects: []string{"DOCS", "INFRA"}, topics: []string{liveSendSubject}, sees: []int{3}},
		{name: "the mailbox stream was replaced", projects: []string{"DOCS", "INFRA"}, topics: []string{liveSendSubject}, replaced: true, sees: []int{1, 2, 3}},
		{name: "direct mail has no topic", projects: []string{"DOCS", "INFRA"}, topics: []string{accessIssueTopic}, sees: []int{1, 2, 3}},
		{name: "the connection was lost and came back before the change", projects: []string{"DOCS", "INFRA"}, topics: []string{liveSendSubject}, reconnected: true, sees: []int{1, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			host, tap := r.durableHost(), newWireTap()
			first, second := newPublication(1), newPublication(2)
			if tc.issue {
				first, second = accessIssueMail(t, 1), accessIssueMail(t, 2)
			}
			var ready atomic.Bool
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Host = accessWaits(host.run(nil), func(c nativeclient.Copy) bool { return c.Envelope.EventID == "live-event-1" && !ready.Load() })
			})
			accessIdle(r, s)
			r.copyIn(r.ctx, first, "")
			secondSeq := r.copyIn(r.ctx, second, "")
			r.until("the host's wait", func() bool { return len(host.answers.all()) > 0 })
			r.view(s, "the copy queued behind the waiting one", func(v nativeclient.ContextView) bool { return slices.Contains(v.Live, secondSeq) })
			switch {
			case tc.replaced:
				identity := r.replaceMailboxes()
				r.clock.Advance(sessionPeriods.Heartbeat)
				r.viewOf(s, r.ctx, "the replaced stream's new identity", func(v nativeclient.ContextView) bool { return v.Held == identity })
			case tc.reconnected:
				proxy.Cut()
				r.viewOf(s, r.ctx, "the lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
				r.expireThrough(secondSeq)
				proxy.Restore()
				r.clock.Advance(liveReconnect)
				r.viewOf(s, r.ctx, "the connection back", func(v nativeclient.ContextView) bool { return v.Subscribed && v.Held != "" })
			default:
				r.expireThrough(secondSeq)
			}
			n, err := s.ChangeScope(testwait.Context(t), tokenOf(tc.projects...), tc.topics)
			if err != nil {
				t.Fatal(err)
			}
			ready.Store(true)
			later := mailOf("DOCS", 3)
			r.copyIn(n, later, "")
			accessSawMail(r, host, tc.sees...)
			p := r.positionOf(n, "the later mail handled", func(p native.NativePosition) bool { return p.SourceSeq == later.sourceSeq })
			if p.SourceStreamID != later.source {
				t.Fatalf("the new context stored %s, want the later mail's source", writeLine(p))
			}
			if tc.replaced {
				if got := receipts(t, tap.carried.all(), n, false); len(got) != 1 {
					t.Fatalf("the new context wrote the receipts %q, want the later mail's alone: copies of the earlier stream move no position", got)
				}
			}
			if len(tc.sees) > 1 {
				accessKeptDigest(t, r, first, 2)
				accessKeptDigest(t, r, second, 1)
			}
		})
	}
}

func TestGoVAccessChangeCase7HeldCopiesOutliveANewReadOfTheSameContextOnRealNATS(t *testing.T) {
	t.Parallel()
	for _, restarted := range []bool{true, false} {
		t.Run(map[bool]string{true: "its view starts again", false: "a tail check starts a read"}[restarted], func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			host, tap := r.durableHost(), newWireTap()
			first, second := newPublication(1), newPublication(2)
			var ready atomic.Bool
			s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Host = accessWaits(host.run(nil), func(c nativeclient.Copy) bool { return c.Envelope.EventID == "live-event-1" && !ready.Load() })
			})
			accessIdle(r, s)
			firstSeq := r.copyIn(r.ctx, first, "")
			r.until("the host's wait", func() bool { return len(host.answers.all()) > 0 })
			registration := r.registration
			if restarted {
				registration = r.recordRegistration(r.ctx, liveToken)
				storeRegistrationMarkerUnder(t, r, r.writer.NotificationsIdentity(), registration)
			}
			secondSeq := r.copyIn(r.ctx, second, "")
			r.view(s, "the copy queued behind the waiting one", func(v nativeclient.ContextView) bool { return slices.Contains(v.Live, secondSeq) })
			mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
			if err != nil {
				t.Fatal(err)
			}
			for _, seq := range []uint64{firstSeq, secondSeq} {
				if err := mailboxes.DeleteMsg(testwait.Context(t), seq); err != nil {
					t.Fatal(err)
				}
			}
			if !restarted {
				r.copyIn(r.ctx, newPublication(3), "")
				r.clock.Advance(sessionPeriods.Heartbeat)
				r.viewOf(s, r.ctx, "the read the tail check started", func(v nativeclient.ContextView) bool { return v.Reading })
			}
			ready.Store(true)
			if restarted {
				r.copyIn(r.ctx, newPublication(3), "")
			}
			accessSawMail(r, host, 1, 2, 3)
			accessKeptDigest(t, r, second, 1)
			r.positionOf(r.ctx, "the later mail handled", func(p native.NativePosition) bool { return p.SourceSeq == 3 })
			written := positionsWritten(t, tap.carried.all(), r.ctx)
			if again := slices.ContainsFunc(written, func(p native.NativePosition) bool {
				return p.Outcome == native.OutcomeRegistered && p.ReadSeq == 0 && p.RegistrationSeq == registration && p.MailboxSeq >= firstSeq
			}); again != restarted {
				t.Fatalf("the context wrote %q: its view started again under registration %d past copy %d is %t, want %t", writeLines(written), registration, firstSeq, again, restarted)
			}
		})
	}
}

func TestGoVAccessChangeCase7ACopyQueuedFromAPageOutlivesANewStartOfTheViewOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host, tap := r.durableHost(), newWireTap()
	first, second := newPublication(1), newPublication(2)
	firstSeq := r.copyIn(r.ctx, first, "")
	storeRegistrationMarkerUnder(t, r, r.writer.NotificationsIdentity(), r.registration+1)
	secondSeq := r.copyIn(r.ctx, second, "")
	var ready atomic.Bool
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = accessWaits(host.run(nil), func(c nativeclient.Copy) bool { return c.Envelope.EventID == "live-event-1" && !ready.Load() })
	})
	r.until("the host's wait", func() bool { return len(host.answers.all()) > 0 })
	if _, _, read := r.readResult(tap, serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx), prefixOf(t, r.ctx), 0); read.LastFrameSeq != secondSeq {
		t.Fatalf("the first page ended at %d, want it to bring copy %d", read.LastFrameSeq, secondSeq)
	}
	r.flushed(s)
	r.view(s, "the page queued behind the waiting copy", func(v nativeclient.ContextView) bool {
		return v.HostWaiting && v.Reading && v.RegistrationSeq == r.registration
	})
	registration := r.recordRegistration(r.ctx, liveToken)
	storeRegistrationMarkerUnder(t, r, r.writer.NotificationsIdentity(), registration)
	mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range []uint64{firstSeq, secondSeq} {
		if err := mailboxes.DeleteMsg(testwait.Context(t), seq); err != nil {
			t.Fatal(err)
		}
	}
	ready.Store(true)
	r.copyIn(r.ctx, newPublication(3), "")
	accessSawMail(r, host, 1, 2, 3)
	accessKeptDigest(t, r, second, 1)
	r.positionOf(r.ctx, "the later mail handled", func(p native.NativePosition) bool { return p.SourceSeq == 3 })
	written := positionsWritten(t, tap.carried.all(), r.ctx)
	if !slices.ContainsFunc(written, func(p native.NativePosition) bool {
		return p.Outcome == native.OutcomeRegistered && p.ReadSeq == 0 && p.RegistrationSeq == registration && p.MailboxSeq >= firstSeq && p.MailboxSeq < secondSeq
	}) {
		t.Fatalf("the context wrote %q, want its view started again under registration %d between copies %d and %d", writeLines(written), registration, firstSeq, secondSeq)
	}
}

func TestGoVAccessChangeAHeldKnownRefusalEndsWithinTheBoundOnRealNATS(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host, tap := r.durableHost(), newWireTap()
	refused := r.malformed()
	r.copyIn(r.ctx, newPublication(2), "")
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	letters := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx), "")
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.heldBack("the refused copy's dead letter", letters)
	reply, body := letters.Request()
	letter, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](body)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := listenerwire.EncodeCatchup(listenerwire.CatchupDeadLetterAnswer{
		RequestID: letter.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalSubjectNotVisible},
	})
	if err != nil {
		t.Fatal(err)
	}
	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	route, err := native.RoleCatchupSubject(peerSession, peerCtx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.operator.Conn().Subscribe(route, func(msg *nats.Msg) {
		if err := msg.Respond(msg.Data); err != nil {
			t.Errorf("answer the withheld dead letter: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, route)
	peer := r.cluster.Connect(t, 1, r.cluster.Session(t, peerSession, peerCtx))
	if err := peer.PublishMsg(&nats.Msg{Subject: route, Reply: reply, Data: answer}); err != nil {
		t.Fatal(err)
	}
	r.until("the known refusal counted", func() bool {
		return finalAnswerCodeCounts(r.counts.all(), string(listenerwire.CatchupRefusalSubjectNotVisible)) == 1
	})
	n := r.moveTo(s, "DOCS")
	r.registered(s, n)
	accessUnread(t, r, s, tap, n)
	accessStillHeld(t, r, s, tap, r.ctx)
	r.clock.Advance(2 * sessionPeriods.Heartbeat)
	later := r.copyIn(n, mailOf("DOCS", 3), "")
	accessSawMail(r, host, 3)
	r.positionOf(n, "the later mail handled past the closed project's copies", func(p native.NativePosition) bool { return p.ReadSeq >= later })
	accessUnpassed(t, tap, r.ctx, refused)
	if stored := r.deadLetters(); len(stored) != 0 {
		t.Fatalf("the held refusal stored %+v, want no dead letter", stored)
	}
	for _, p := range append(positionsWritten(t, tap.carried.all(), r.ctx), positionsWritten(t, tap.carried.all(), n)...) {
		if p.Outcome == native.OutcomeRefused {
			t.Fatalf("a context wrote %s, a refusal the service never stored", writeLine(p))
		}
	}
	r.released(s, r.ctx, "the old context retired")
}
