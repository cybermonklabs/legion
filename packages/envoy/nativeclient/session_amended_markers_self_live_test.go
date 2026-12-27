//go:build natslive

package nativeclient_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestGoVAmendedMarkersCase5SelfContextUnknownBarrier(t *testing.T) {
	t.Parallel()
	for _, challenged := range []bool{false, true} {
		name := "registered"
		if challenged {
			name = "challenge"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			oldCtx := contextOf(t, "DOCS", "INFRA")
			oldReg := r.recordRegistration(oldCtx, tokenOf("DOCS", "INFRA"))
			floorCopy := r.copyIn(oldCtx, mailOf("INFRA", 1), "")
			r.writer.Position(liveSession, oldCtx, native.NativePosition{
				MailboxSubject:     mailboxOfLive(t, oldCtx),
				MailboxStreamID:    r.writer.MailboxIdentity(),
				MailboxSeq:         floorCopy,
				RegistrationSeq:    oldReg,
				RegistrationStream: r.writer.RegistrationStream(),
				ReadSeq:            floorCopy,
				SourceStreamID:     "source-stream",
				SourceSeq:          1,
				AccountedSeq:       floorCopy,
				AccountedAt:        time.Now().UTC(),
				Outcome:            native.OutcomeHandled,
				Activated:          true,
			})

			lossHex := strings.Repeat("5c", 32)
			lossKey, err := native.GapLossRecordKey(lossHex)
			if err != nil {
				t.Fatal(err)
			}
			markerSeq := seedStoredMarker(t, r, oldCtx, native.GapKindContextUnknown, r.ctx, lossHex, 0)
			c2 := mailOf("INFRA", 20)
			c2Seq := r.copyIn(oldCtx, c2, "")

			r.registeredPosition()
			svc := newRoleService(r)
			svc.position = 10
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
			tap := newWireTap()
			durable := r.durableHost()
			host := newAmendedMarkerHost(durable.run(nil))
			markerEntered, markerRelease := host.gateReport(lossKey)

			s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Host = host
				cfg.Roles = []nativeclient.HeldRole{liveHeldRole(1, 7, 10)}
			})
			if read := svc.read(1); read.req.Position != 10 {
				t.Fatalf("first role read %+v, want position 10", read.req)
			}
			r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, svc.live)

			testwait.Receive(t, "self-context context_unknown report entered", markerEntered)
			tailSubj := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
			heldTail := proxy.Withhold(tailSubj, "")
			close(markerRelease)
			r.awaitView(s, "the self-context marker passed", func(v nativeclient.ContextView) bool { return v.ReadSeq >= markerSeq })
			r.flushed(s)
			select {
			case <-heldTail.Held():
			default:
				t.Fatalf("the context passed its own context_unknown marker %d with no tail check", markerSeq)
			}

			svc.push(roleCopy(11, 10))
			testwait.Until(t, "role copy 11 queued behind the tail check", func() (nativeclient.RoleView, bool) {
				v, held, err := nativeclient.SessionRoleView(testwait.Context(t), s, r.ctx, roleProject, roleName)
				if err != nil || !held {
					t.Fatalf("the session's view of its role mailbox: held %t, %v", held, err)
				}
				if got := host.copies.all(); len(got) != 0 {
					t.Fatalf("Handle started before the tail check was answered: %+v", got)
				}
				return v, slices.Contains(v.Buffered, 11)
			})
			r.awaitView(s, "owner loop drained with barrier active", func(v nativeclient.ContextView) bool {
				if got := host.copies.all(); len(got) != 0 {
					t.Fatalf("Handle started before the tail check was answered: %+v", got)
				}
				return v.ReadSeq < c2Seq && v.Held != ""
			})
			if got := host.copies.all(); len(got) != 0 {
				t.Fatalf("Handle started before tail check answered: %+v", got)
			}

			if !challenged {
				heldTail.Release()
				r.until("both session copy and role copy delivered after registered tail", func() bool {
					copies := host.copies.all()
					return slices.ContainsFunc(copies, func(c nativeclient.Copy) bool { return c.MailboxSeq == c2Seq }) &&
						slices.ContainsFunc(copies, func(c nativeclient.Copy) bool { return c.MailboxSubject == svc.subject && c.MailboxSeq == 11 })
				})
				if regs := sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx)); len(regs) != 0 {
					t.Fatalf("registered tail triggered %d registrations, want 0", len(regs))
				}
				return
			}

			challengeEntered, challengeRelease := host.gateReport(nativeclient.GapContextRetired)
			r.writer.ContextRecord(listenerwire.CatchupContextRecord{
				SessionID:       liveSession,
				ContextID:       r.ctx,
				Kind:            listenerwire.CatchupContextRetirement,
				Change:          id.New(),
				Scope:           liveToken.Scope,
				Projects:        liveToken.Projects,
				Topics:          []string{liveSendSubject},
				NamedSeq:        &r.registration,
				MailboxStreamID: r.writer.MailboxIdentity(),
				TailSeq:         r.writer.MailboxTail(),
				TailAt:          time.Now(),
			})
			heldTail.Release()

			testwait.Receive(t, "challenge report entered", challengeEntered)
			r.flushed(s)
			if got := host.copies.all(); len(got) != 0 {
				t.Fatalf("Handle started during challenge recovery: %+v", got)
			}
			close(challengeRelease)

			r.until("both session copy and role copy delivered after challenge recovery", func() bool {
				copies := host.copies.all()
				return slices.ContainsFunc(copies, func(c nativeclient.Copy) bool { return c.MailboxSeq == c2Seq }) &&
					slices.ContainsFunc(copies, func(c nativeclient.Copy) bool { return c.MailboxSubject == svc.subject && c.MailboxSeq == 11 })
			})
			if regs := acknowledgingRegistrations(t, tap, r.ctx); len(regs) != 1 {
				t.Fatalf("challenge recovery sent %d acknowledging registrations, want 1", len(regs))
			}
			var sessionCount int
			for _, m := range durable.shown.all() {
				if m.digest == c2.digest(t) {
					sessionCount++
				}
			}
			if sessionCount != 1 {
				t.Fatalf("session copy %d shown %d times, want 1", c2Seq, sessionCount)
			}
		})
	}
}
