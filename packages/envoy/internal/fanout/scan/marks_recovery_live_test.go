//go:build natslive

// A recovery in place keeps the partition's marked sessions: the core built in place of the old one
// takes every marked view the old core held, the old core's presence and the presence tail read
// again, so no marked context retires for absence, a pending view stays pending, and a presence
// lapse is decided once, from the put the old core read.

package scan_test

import (
	"context"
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
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recoveryPresenceAge is envoy_presence's age here: past three absence bounds, so the bounds pass on
// the owner's clock before the presence put the recovery carries expires.
const recoveryPresenceAge = 10 * 24 * time.Hour

// recoveringOwner activates partition 0 of cfg on a connection of its own through a proxy, one that
// reconnects after the proxy's cut, with no pass and no fence refresh due under a writer hold. The
// test takes the owner's steps itself, so each check of absence runs at the time the test names.
func (w *marksWorld) recoveringOwner(t *testing.T, cfg scan.Config) (*scan.Partition, *natsgo.Conn, *testnats.Proxy) {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, 0, func(o *natsgo.Options) error { o.AllowReconnect = true; return nil }, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(10*time.Millisecond))
	cfg.FenceRefreshEvery, cfg.Authority.PassEvery = time.Hour, time.Hour
	p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as %s: %v", cfg.Holder, err)
	}
	t.Cleanup(p.Close)
	return p, conn, proxy
}

// turnUntil takes p's turns, as Run takes them between its pulls, until read holds: each turn serves
// the marks loop's views hand-off and lets go each answer the partition no longer holds back.
func turnUntil[T any](t *testing.T, p *scan.Partition, what string, read func() (T, bool)) T {
	t.Helper()
	return testwait.Until(t, what, func() (T, bool) {
		ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
		defer cancel()
		if err := p.Turn(ctx); err != nil {
			t.Fatalf("%s: the owner's turn: %v", what, err)
		}
		return read()
	})
}

// A recovery in place (RecoverAfterHold, after ENVOY_MAILBOXES is restored under a new identity
// while the owner's connection is held) keeps the partition's marked sessions. Two sessions' marks
// stand, a third session's written-back view is pending and a fourth session is not marked; one
// marked session's live presence put is read and a check of absence reads the presence tail; then
// the owner recovers in place and mail is stored for that session. The owner's clock passing three
// absence bounds retires the unmarked session's context, owes no marked context a retirement and
// leaves the pending view pending; no lapse comes before the put expires, then exactly one lapse
// wake carrying the put's revision, and no wake of that session again within the re-wake interval.
// A fifth session's retire, its mark's record write held and its context retired at an owner's
// request, is not done before the rebuild nor after it, the session still pending on that write,
// and once the write lands retire ends the mark (m) and is done.
func TestAnInPlaceRecoveryKeepsTheMarkedSessions(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{PresenceAge: recoveryPresenceAge})
	lapsing, absent := w.sessionIn(t, "ses_recovered_lapse", 0), w.sessionIn(t, "ses_recovered_absent", 0)
	pending, unmarked := w.sessionIn(t, "ses_recovered_pending", 0), w.sessionIn(t, "ses_recovered_unmarked", 0)
	retiring := w.sessionIn(t, "ses_recovered_retire", 0)
	contexts := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{lapsing, absent, pending, unmarked, retiring} {
		contexts[sid] = w.owned(t, sid, ctxN(1), 1)
	}
	var wakes wakeLog
	hooks := fanouttest.NewMarkHooks()
	marksCfg := marksOn()
	marksCfg.StoreHooks = hooks.Hooks()
	cfg := w.marksConfig("fanout-a", marksCfg)
	cfg.MarksHooks.MarkWakeDecided = wakes.take
	var owner *scan.Partition
	cfg.RetireEnd = func(ctx context.Context, sid string) (bool, error) { return owner.RetireEnd(ctx, sid) }
	p, conn, proxy := w.recoveringOwner(t, cfg)
	owner = p
	awaitGate(t, p)
	held := hooks.HoldRecordWrite(retiring)
	w.mark(t, retiring, 1, 1)
	ids := map[string]string{}
	for _, sid := range []string{lapsing, absent} {
		ids[sid], _ = w.mark(t, sid, 1, 1)
	}
	// Stored after both marks, the unmarked session's copy is the restored mailbox stream's newest,
	// so the rebuild after the restore decides no mark again.
	copyMailboxThrough(t, p, w.directMail(t, unmarked))
	turnUntil(t, p, "fan-out's answers to both marks", func() (map[string]native.MarkAnswer, bool) {
		answers := map[string]native.MarkAnswer{}
		for sid, id := range ids {
			if a, _, ok := w.answerTo(t, sid, id); ok {
				answers[sid] = a
			}
		}
		return answers, len(answers) == len(ids)
	})
	for sid, id := range ids {
		if a, _, _ := w.answerTo(t, sid, id); a.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, a)
		}
	}
	at := protocol.Position{StreamID: w.notifications, Seq: 1}
	written := native.MarkPending{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, N: 1, PublicationID: hexOf(make([]byte, 16)),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: at.StreamID, Seq: at.Seq}, MarkedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
	}
	p.SetMarkView(pending, protocol.PendingView{Kind: marks.PendingWrittenBack{Mark: written}}, &at)
	writtenBack := func() (marks.Pending, bool) {
		got := p.MarkPending(pending)
		_, ok := got.(marks.PendingWrittenBack)
		return got, ok
	}
	turnUntil(t, p, "the written-back view of "+pending+" to stand pending", writtenBack)
	retire := func(what string) bool {
		t.Helper()
		ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
		defer cancel()
		done, err := p.Retire(ctx, retiring)
		if err != nil {
			t.Fatalf("%s: the retire step of %s: %v", what, retiring, err)
		}
		return done
	}
	turnUntil(t, p, "the record write of "+retiring+"'s mark to be held", func() (bool, bool) {
		select {
		case <-held.Held():
			return true, true
		default:
			return false, false
		}
	})
	copyMailboxThrough(t, p, w.retireByRequest(t, contexts[retiring]))
	if st := p.State().Contexts[protocol.ContextKey{Session: retiring, Context: contexts[retiring].Ctx}]; st.Status != listenerwire.FanoutContextStatusRetired {
		t.Fatalf("once the owner took %s's retirement its heads view holds %+v, want retired", retiring, st)
	}
	for range 3 {
		if retire("before the rebuild") {
			t.Fatalf("retire of %s while its mark's write is held answered done before the rebuild", retiring)
		}
	}

	check := func(now time.Time) {
		t.Helper()
		ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
		defer cancel()
		if err := p.CheckAbsence(ctx, now); err != nil {
			t.Fatalf("the owner's check of absence at %s: %v", now, err)
		}
	}
	put := fanouttest.PutPresence(t, w.ops, lapsing, "instance-a")
	putAt := w.messageTime(t, "KV_"+native.PresenceBucket, put)
	testwait.Until(t, "a check of absence to read the presence put of "+lapsing+" with the presence tail", func() (uint64, bool) {
		check(time.Now())
		if err := p.CommitStep(within(t, 10*time.Second)); err != nil {
			t.Fatalf("commit after the check of absence: %v", err)
		}
		c := w.fullCheckpoint(t, 0)
		if c.PresenceSeq == nil {
			return 0, false
		}
		return *c.PresenceSeq, *c.PresenceSeq >= put
	})

	snapshot, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatalf("snapshot %s: %v", native.MailboxStream, err)
	}
	term, reconnects := p.Term(), conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "the owner's storage connection to drop", func() (bool, bool) { return conn.IsConnected(), !conn.IsConnected() })
	fanouttest.RestoreMailbox(t, w.ops, snapshot, "mailboxes-recovered-in-place")
	fanouttest.RequireRenewal(t, w.ops, 0, cfg.Holder, term)
	proxy.Restore()
	testwait.Until(t, "the owner's storage connection to reconnect", func() (uint64, bool) {
		return conn.Stats().Reconnects, conn.IsConnected() && conn.Stats().Reconnects > reconnects
	})
	ctx, cancel := context.WithTimeout(testnats.Context(t), 20*time.Second)
	defer cancel()
	if began, err := p.RecoverAfterHold(ctx); err != nil || !began {
		t.Fatalf("the owner's recovery after the mailbox restore: began %t, %v; want a recovery in place", began, err)
	}
	for done := false; !done; {
		if done, err = p.RebuildStep(ctx); err != nil {
			t.Fatalf("the rebuild after the recovery in place: %v", err)
		}
	}
	if p.Term() != term {
		t.Fatalf("the restore moved the owner's term from %d to %d, want a recovery in place", term, p.Term())
	}
	for range 3 {
		if retire("after the rebuild") {
			t.Fatalf("retire of %s while its mark's write is held answered done after the rebuild", retiring)
		}
	}
	if _, own := p.MarkPending(retiring).(marks.PendingOwnPut); !own {
		t.Fatalf("after the rebuild MarkPending(%s) answers %T, want PendingOwnPut", retiring, p.MarkPending(retiring))
	}
	held.Release()
	turnUntil(t, p, "retire of "+retiring+" to answer done once its mark's write lands", func() (bool, bool) {
		done := retire("once the mark's write lands")
		return done, done
	})
	w.requireEndedM(t, "once the mark's write lands", retiring, 1, 1)
	copyMailboxThrough(t, p, w.directMail(t, lapsing))

	lapses := func() []protocol.MarkWake {
		var out []protocol.MarkWake
		for _, wake := range wakes.of(lapsing) {
			if wake.WakeKind == protocol.WakeLapse {
				out = append(out, wake)
			}
		}
		return out
	}
	from := time.Now()
	for now := from; !now.After(from.Add(3 * protocol.AbsenceLimit)); now = now.Add(protocol.AbsenceLimit / 3) {
		check(now)
	}
	check(from.Add(3*protocol.AbsenceLimit + time.Hour))
	if got := lapses(); len(got) != 0 {
		t.Fatalf("the owner decided the lapses %+v of %s while its presence put, read before the recovery, still stood", got, lapsing)
	}
	if got := w.retirementsOf(t, unmarked); len(got) == 0 {
		t.Fatalf("past three absence bounds after the recovery the owner requested no retirement of the unmarked %s's context", unmarked)
	}
	retired := map[string]map[string][]uint64{}
	for _, sid := range []string{lapsing, absent, pending} {
		if got := w.retirementsOf(t, sid); len(got) != 0 {
			retired[sid] = got
		}
	}
	if len(retired) != 0 {
		t.Fatalf("past three absence bounds after the recovery the owner requested the retirements %v of marked sessions' contexts, by session and context, want none", retired)
	}
	if got, ok := writtenBack(); !ok {
		t.Fatalf("past three absence bounds after the recovery %s's view is pending on %+v, want its written-back write", pending, got)
	}

	check(putAt.Add(recoveryPresenceAge - time.Minute))
	if got := lapses(); len(got) != 0 {
		t.Fatalf("the owner decided the lapses %+v of %s a minute before its presence put expired", got, lapsing)
	}
	lapsedAt := putAt.Add(recoveryPresenceAge + time.Second)
	check(lapsedAt)
	if got := lapses(); len(got) != 1 || got[0].PresenceRev != put {
		t.Fatalf("once its presence put expired the owner decided the lapses %+v of %s, want one carrying the presence revision %d", got, lapsing, put)
	}
	decided := len(wakes.of(lapsing))
	check(lapsedAt.Add(protocol.RewakeInterval - time.Minute))
	if later := wakes.of(lapsing)[decided:]; len(later) != 0 {
		t.Fatalf("within the re-wake interval of its lapse the owner decided the wakes %+v of %s, want none", later, lapsing)
	}
}
