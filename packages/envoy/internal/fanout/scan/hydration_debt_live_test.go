//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func hydrationOwner(t *testing.T, w *world, holder, unavailable string) (*scan.Partition, *nats.Conn, *testnats.ReplacedAnswers) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, 0)
	var fault *testnats.ReplacedAnswers
	if unavailable != "" {
		fault = fanouttest.NoMessageForKey(t, proxy, unavailable, testnats.UntilReleased)
	}
	cfg := w.config(holder)
	cfg.Authority.PassEvery, cfg.FenceRefreshEvery = time.Hour, time.Hour
	owner, err := activatePartition(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	return owner, conn, fault
}

func TestHydrationDebtSurvivesLiveRetirementAndRestart(t *testing.T) {
	for _, expire := range []bool{false, true} {
		name := "hydration returns"
		if expire {
			name = "ordinary retention"
		}
		t.Run(name, func(t *testing.T) {
			w := startWorld(t, 1, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
			fanouttest.RequireStoresInMemory(t, w.rig)
			sid, healthy := w.sessionIn(t, "ses_debt", 0), w.sessionIn(t, "ses_other", 0)
			c := w.heads.Context(sid, native.ProjectScopePerson, false, project)
			c.Register(alpha)
			w.register(t, healthy, ctxN(1), alpha)
			a, aConn, _ := hydrationOwner(t, w, "debt-a", "")
			first := w.topic(t, alpha)
			copyMailboxThrough(t, a, first)
			now := time.Now()
			for _, at := range []time.Time{now, now.Add(2 * time.Hour)} {
				if err := a.CheckAbsence(testnats.Context(t), at); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.CommitStep(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			baseline := w.contextState(t, sid, ctxN(1))
			if baseline.AbsenceMs < uint64(time.Hour/time.Millisecond) {
				t.Fatalf("baseline absence clock was not seeded: %+v", baseline)
			}
			if err := a.Drain(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			aConn.Close()
			mail := w.directMail(t, sid)
			c.Write(c.Head())
			if expire {
				fanouttest.AwaitAgeGap(t, w.ops)
			}
			terminal := c.Retire()
			key, err := native.ContextAuthorityKey(sid, c.Ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			b, bConn, bFault := hydrationOwner(t, w, "debt-b", key)
			last := w.topic(t, alpha)
			copyMailboxThrough(t, b, last)
			w.requireCopies(t, "healthy session progresses", healthy, ctxN(1), first, last)
			w.requireCopies(t, "retained M remains undecided", sid, ctxN(1), first)
			assertHydrationDebt(t, w, b, sid, c.Ctx, baseline, mail, terminal)
			if err := b.Drain(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			bConn.Close()
			bFault.Release()
			cOwner, _, cFault := hydrationOwner(t, w, "debt-c", key)
			assertHydrationDebt(t, w, cOwner, sid, c.Ctx, baseline, mail, terminal)
			before := len(w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0)))
			for _, at := range []time.Time{now.Add(3 * time.Hour), now.Add(80 * time.Hour)} {
				if err := cOwner.CheckAbsence(testnats.Context(t), at); err != nil {
					t.Fatal(err)
				}
			}
			for _, msg := range w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0))[before:] {
				request, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
				if err != nil {
					t.Fatal(err)
				}
				if request.SessionID == sid {
					t.Fatalf("live T must stop absence retirement of replay-only R1: %+v", request)
				}
			}
			if expire {
				fanouttest.AgeOutControl(t, w.ops, terminal)
				fanouttest.AgeOut(t, w.ops, terminal)
			} else {
				cFault.Release()
			}
			turnUntil(t, cOwner, "ordered debt settlement", func() ([]uint64, bool) {
				_, held := cOwner.HoldPosition(sid)
				return w.copiedSources(t, sid, ctxN(1)), !held
			})
			want := []uint64{first, mail}
			if expire {
				want = []uint64{first}
				found := false
				for _, msg := range w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid, ctxN(1))) {
					header := nats.Header(msg.Header)
					found = found || header.Get(native.HeaderMarker) == native.MarkerGap && header.Get(native.HeaderGapKind) == native.GapKindRetention
				}
				if !found {
					t.Fatal("retention settled M without its gap marker")
				}
			}
			w.requireCopies(t, "M settles once and before T", sid, ctxN(1), want...)
			t.Logf("R1/M=%d/T=%d: baseline, absence and held debt survived restart; retention=%t", mail, terminal, expire)
		})
	}
	t.Run("saved absence without presence", func(t *testing.T) {
		w := startWorld(t, 1, fanouttest.Options{StoreRoom: fanouttest.ReplicaLossStoreRoom})
		fanouttest.RequireStoresInMemory(t, w.rig)
		sid := w.sessionIn(t, "ses_saved_absence", 0)
		c := w.heads.Context(sid, native.ProjectScopePerson, false, project)
		c.Register(alpha)
		w.register(t, sid, ctxN(2), alpha)
		a, aConn, _ := hydrationOwner(t, w, "absence-a", "")
		copyMailboxThrough(t, a, w.topic(t, alpha))
		now := time.Now()
		for _, at := range []time.Time{now, now.Add(2 * time.Hour)} {
			if err := a.CheckAbsence(testnats.Context(t), at); err != nil {
				t.Fatal(err)
			}
		}
		if err := a.CommitStep(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		baseline := w.contextState(t, sid, ctxN(2))
		if !baseline.PresenceAt.IsZero() || baseline.AbsenceMs < uint64(2*time.Hour/time.Millisecond) || baseline.AbsenceMs >= uint64(3*time.Hour/time.Millisecond) || baseline.Revision == nil {
			t.Fatalf("ctx2 needs saved absence without a presence record: %+v", baseline)
		}
		if err := a.Drain(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		aConn.Close()
		w.directMail(t, sid)
		terminal := c.Retire()
		key, err := native.ContextAuthorityKey(sid, c.Ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		b, _, _ := hydrationOwner(t, w, "absence-b", key)
		copyMailboxThrough(t, b, w.topic(t, alpha))
		retired, ok := b.CurrentContext(protocol.ContextKey{Session: sid, Context: c.Ctx})
		if !ok || retired.LivePending || retired.Status != listenerwire.FanoutContextStatusRetired || retired.RetiredSeq != terminal {
			t.Fatalf("ctx1 needs a qualified live retirement: %+v, %t", retired, ok)
		}
		current, ok := b.CurrentContext(protocol.ContextKey{Session: sid, Context: contextOf(t, sid, ctxN(2))})
		if !ok || current.LivePending || current.Status != listenerwire.FanoutContextStatusRegistered || current.Revision != *baseline.Revision || current.Absence != time.Duration(baseline.AbsenceMs)*time.Millisecond {
			t.Fatalf("ctx2 did not retain its saved registered clock: %+v, %t", current, ok)
		}
		before := len(w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0)))
		for _, at := range []time.Time{now.Add(3 * time.Hour), now.Add(73*time.Hour + 30*time.Minute)} {
			if err := b.CheckAbsence(testnats.Context(t), at); err != nil {
				t.Fatal(err)
			}
		}
		requests := 0
		for _, msg := range w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0))[before:] {
			request, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
			if err != nil {
				t.Fatal(err)
			}
			if request.SessionID != sid {
				continue
			}
			if request.ContextID == c.Ctx {
				t.Fatalf("live T must stop absence retirement of replay-only R1: %+v", request)
			}
			if request.ContextID != contextOf(t, sid, ctxN(2)) || request.Revision != *baseline.Revision {
				t.Fatalf("ctx2 absence retirement names another registration: %+v, want revision %d", request, *baseline.Revision)
			}
			requests++
		}
		if requests != 1 {
			t.Fatalf("ctx2 saved absence without presence must owe one retirement: got %d, current %+v", requests, b.CurrentState())
		}
	})
}

func assertHydrationDebt(t *testing.T, w *world, p *scan.Partition, sid, cid string, baseline listenerwire.FanoutContextState, mail, terminal uint64) {
	t.Helper()
	key := protocol.ContextKey{Session: sid, Context: cid}
	st, ok := p.CurrentContext(key)
	if !ok || st.LivePending || st.Status != listenerwire.FanoutContextStatusRetired || st.RetiredSeq != terminal {
		t.Fatalf("current view did not reconstruct live T independently of old debt: %+v, %t", st, ok)
	}
	if done, err := p.Retire(testnats.Context(t), sid); err != nil || !done {
		t.Fatalf("the retire step must not wait for old copy hydration: done=%t, %v", done, err)
	}
	stored := w.contextState(t, sid, ctxN(1))
	if stored.HoldSeq == nil || *stored.HoldSeq > mail || stored.Cut == nil || baseline.Cut == nil || *stored.Cut != *baseline.Cut ||
		stored.Change != baseline.Change || stored.CutStreamID != baseline.CutStreamID || stored.RegistrationOrigin != baseline.RegistrationOrigin ||
		stored.RegistrationRevision == nil || *stored.RegistrationRevision != *baseline.RegistrationRevision || stored.AbsenceMs != baseline.AbsenceMs {
		t.Fatalf("live T replaced durable R1 identity, clock or M debt: got %+v, baseline %+v", stored, baseline)
	}
}
