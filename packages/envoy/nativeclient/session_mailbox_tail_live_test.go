//go:build natslive

package nativeclient_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func mailboxStreamThrough(t *testing.T, r *liveRig, through uint64) {
	t.Helper()
	peer, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.SessionMailboxSubject(peerSession, peer)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	until, bounded := ctx.Deadline()
	for seq := r.writer.MailboxTail(); seq < through; seq++ {
		left := time.Duration(1<<63 - 1)
		if bounded {
			left = time.Until(until)
			if left <= 0 {
				t.Fatalf("publish mailbox stream through %d: test deadline reached", through)
			}
		}
		if _, err := r.operator.PublishAsync(subject, nil, jetstream.WithStallWait(left)); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-r.operator.PublishAsyncComplete():
	case <-ctx.Done():
		t.Fatalf("publish mailbox stream through %d: %v", through, ctx.Err())
	}
	r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, native.MailboxStream, 3, through)
	if got := r.writer.MailboxTail(); got != through {
		t.Fatalf("mailbox stream tail %d, want %d", got, through)
	}
}

// A merged read can end above the context's own mailbox even when its marker activates it mid-read.
// Keeping the lower-tail rejection freezes accounted_at; replacing accounted_seq with that tail lowers it.
func TestLibsVMergedViewAQuietMailboxKeepsTheMergedWatermarkForEightyHours(t *testing.T) {
	t.Parallel()
	x := registeredRig(t, 35)
	stream, err := x.operator.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testwait.Context(t), jetstream.WithPurgeSequence(100)); err != nil {
		t.Fatal(err)
	}
	x.marker = storeRegistrationMarkerUnder(t, x.liveRig, x.writer.NotificationsIdentity(), x.pair.Seq)
	mailboxStreamThrough(t, x.liveRig, 149)
	sibling := x.writer.SessionCopy(catchuptest.SessionCopy{SessionID: liveSession, ContextID: contextOf(t, "DOCS"), SourceSeq: 1, Data: x.envelope(1)})
	if x.marker != 100 || sibling != 150 {
		t.Fatalf("marker %d and sibling copy %d, want 100 and 150", x.marker, sibling)
	}
	service := clocktest.New(time.Now().UTC().Truncate(time.Millisecond).Add(serviceAhead))
	firstAt := service.Now()
	x.s.now = service.Now
	x.storePosition(native.NativePosition{ReadSeq: 99, AccountedSeq: 99, AccountedAt: firstAt.Add(-2 * time.Hour), Outcome: native.OutcomeRegistered})
	s := x.start(t, "quiet-watermark", func(cfg *nativeclient.SessionConfig) {
		cfg.Periods.Heartbeat = 30 * time.Minute
		cfg.Periods.CatchupAnswer = nativeclient.DefaultStoreAnswer
		cfg.PresencePeriod = 200 * time.Hour
	}, liveSendSubject)
	answerTail := func() listenerwire.CatchupTailResult {
		t.Helper()
		c := x.s.next(t, listenerwire.CatchupVerbTail)
		request := c.tailID(t)
		x.s.tailRegistered(t, c, x.pair, 99, firstAt.Add(-2*time.Hour))
		var result listenerwire.CatchupTailResult
		x.until("the mailbox tail answer on the session's wire", func() bool {
			a, ok := deliveredAnswer(x.tap.carried.all(), prefixOf(t, x.ctx), request, func(a listenerwire.CatchupTailAnswer) bool { return a.RequestID == request })
			if ok && a.Result != nil {
				result = *a.Result
			}
			return ok && a.Result != nil
		})
		return result
	}
	if tail := answerTail(); tail.TailSeq != 150 || !tail.TailAt.Equal(firstAt) {
		t.Fatalf("the merged tail answer %+v, want 150 at %s", tail, firstAt)
	}
	x.awaitView(s, "the merged read ended after activation", func(v nativeclient.ContextView) bool {
		return v.Activated && !v.Reading && v.ReadSeq == 150
	})
	x.settled(t, s, x.tap)
	readSubject := serviceSubject(t, listenerwire.CatchupVerbCatchup, x.ctx)
	_, initial, result := x.readResult(x.tap, readSubject, prefixOf(t, x.ctx), 0)
	if initial.ReadSeq == nil || *initial.ReadSeq != 99 || result.TailSeq != 150 || result.LastFrameSeq != 150 {
		t.Fatalf("the merged read %+v answered %+v, want a read from 99 through sibling copy 150", initial, result)
	}
	if p, _, ok := x.storedPosition(x.ctx); !ok || p.AccountedSeq != 150 || !p.AccountedAt.Equal(firstAt) || p.MailboxSeq != 100 {
		t.Fatalf("after the merged read the stored position is %+v (found %t), want mailbox 100 and watermark 150 at %s", p, ok, firstAt)
	}
	writes := len(positionsWritten(t, x.tap.carried.all(), x.ctx))
	for halfHour := 1; halfHour <= 160; halfHour++ {
		x.liveRig.settled()
		service.Set(firstAt.Add(time.Duration(halfHour) * 30 * time.Minute))
		beforeReads := len(sentOn(x.tap.carried.all(), readSubject))
		ownRead := halfHour%4 == 0 || halfHour == 3
		if ownRead {
			before := x.clock.Now()
			conns := x.conns.all()
			conns[len(conns)-1].Close()
			x.awaitView(s, "the connection closed before its own-mailbox read", func(v nativeclient.ContextView) bool { return !v.Subscribed })
			due := armedWithin(t, x.clock, "the quiet reconnect deadline", before.Add(liveReconnect), x.clock.Now().Add(liveReconnect))
			x.advanceTo(due)
		} else {
			before := x.clock.Now()
			due := armedWithin(t, x.clock, "the quiet heartbeat deadline", before, before.Add(30*time.Minute))
			x.advanceTo(due)
		}
		tail := answerTail()
		if tail.TailSeq != 100 || !tail.TailAt.Equal(service.Now()) {
			t.Fatalf("half hour %d: tail answer %+v, want own marker 100 at %s", halfHour, tail, service.Now())
		}
		testwait.Until(t, "the quiet tail answer processed", func() (struct{}, bool) {
			return struct{}{}, len(armedBetween(x.clock.Armed(), time.Time{}, x.clock.Now().Add(nativeclient.DefaultStoreAnswer))) == 0
		})
		x.awaitView(s, "the quiet read ended", func(v nativeclient.ContextView) bool { return v.Subscribed && !v.Reading })
		x.liveRig.settled()
		x.settled(t, s, x.tap)
		if ownRead {
			_, req, read := x.readResult(x.tap, readSubject, prefixOf(t, x.ctx), beforeReads)
			if req.MailboxSeq == nil || *req.MailboxSeq != 100 || read.TailSeq != 100 || read.LastFrameSeq != 100 {
				t.Fatalf("half hour %d: quiet own read %+v answered %+v, want an empty own read at marker 100", halfHour, req, read)
			}
		} else if got := len(sentOn(x.tap.carried.all(), readSubject)); got != beforeReads {
			t.Fatalf("half hour %d: the quiet heartbeat started %d reads", halfHour, got-beforeReads)
		}
		wantAt := firstAt.Add(time.Duration(halfHour/2) * time.Hour)
		p, _, ok := x.storedPosition(x.ctx)
		if !ok || p.AccountedSeq != 150 || !p.AccountedAt.Equal(wantAt) || p.ReadSeq != 150 || p.MailboxSeq != 100 {
			t.Fatalf("half hour %d: stored position %+v (found %t), want mailbox 100, read 150 and watermark 150 at %s", halfHour, p, ok, wantAt)
		}
		wantWrites := writes + halfHour/2
		if got := len(positionsWritten(t, x.tap.carried.all(), x.ctx)); got != wantWrites {
			t.Fatalf("half hour %d: %d position writes, want %d with one hourly watermark", halfHour, got, wantWrites)
		}
		if calls := x.h.calls.all(); len(calls) != 0 {
			t.Fatalf("half hour %d: the quiet host was called with %q", halfHour, shown(calls))
		}
	}
	if p, _, ok := x.storedPosition(x.ctx); !ok || !p.AccountedAt.Equal(firstAt.Add(80*time.Hour)) || p.AccountedSeq != 150 {
		t.Fatalf("after 80 quiet hours stored position %+v (found %t), want watermark 150 at %s", p, ok, firstAt.Add(80*time.Hour))
	}
}

// A restored stream's mailbox tail can be below restored_through, including zero.
// The old tail-answer codec refuses the identity that the session needs to reach its rebuilt marker.
func TestLibsVMergedViewAQuietRestoredMailboxTakesItsIdentityBeforeItsNewMarker(t *testing.T) {
	t.Parallel()
	for _, kept := range []bool{true, false} {
		t.Run(fmt.Sprintf("kept-item=%t", kept), func(t *testing.T) {
			t.Parallel()
			x := registeredRig(t, 35)
			stream, err := x.operator.Stream(testwait.Context(t), native.MailboxStream)
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.Purge(testwait.Context(t), jetstream.WithPurgeSequence(40)); err != nil {
				t.Fatal(err)
			}
			x.marker = storeRegistrationMarkerUnder(t, x.liveRig, x.writer.NotificationsIdentity(), x.pair.Seq)
			if x.marker != 40 {
				t.Fatalf("kept marker %d, want 40", x.marker)
			}
			x.storePosition(native.NativePosition{MailboxSeq: 40, ReadSeq: 40, AccountedSeq: 40, Outcome: native.OutcomeAccounted, Activated: true})
			if kept {
				mailboxStreamThrough(t, x.liveRig, 5000)
			} else if err := stream.Purge(testwait.Context(t), jetstream.WithPurgeSequence(5001)); err != nil {
				t.Fatal(err)
			}
			identity := id.New()
			x.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{RecoveryID: id.New(), PreviousStreamID: x.writer.MailboxIdentity(), StreamID: identity, RestoredThrough: 5000})
			x.s.restore(identity, 5000)
			s := x.start(t, "quiet-restore", nil, liveSendSubject)
			x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
			tail := x.tailResult(x.tap, serviceSubject(t, listenerwire.CatchupVerbTail, x.ctx), prefixOf(t, x.ctx), 0)
			wantTail := uint64(0)
			if kept {
				wantTail = 40
			}
			if tail.MailboxStreamID != identity || tail.TailSeq != wantTail || tail.RestoredThrough == nil || *tail.RestoredThrough != 5000 {
				t.Fatalf("restored tail answer %+v, want identity %s, tail %d and restored_through 5000", tail, identity, wantTail)
			}
			before := x.awaitView(s, "the quiet restored identity held before its marker", func(v nativeclient.ContextView) bool {
				return v.Held == identity && v.MailboxStreamID == identity && !v.Reading
			})
			if before.Activated || before.MailboxSeq != 0 || before.ReadSeq != wantTail || before.AccountedSeq != wantTail || len(x.h.agentShown()) != 0 {
				t.Fatalf("before a new marker the restored view is %+v and the agent saw %v", before, x.h.agentShown())
			}
			x.settled(t, s, x.tap)
			var reset *native.NativePosition
			for _, p := range positionsWritten(t, x.tap.carried.all(), x.ctx) {
				if p.MailboxStreamID == identity {
					reset = &p
					break
				}
			}
			if reset == nil || reset.MailboxSeq != 0 || reset.ReadSeq != 0 || reset.AccountedSeq != 0 || !reset.AccountedAt.IsZero() || reset.Activated {
				t.Fatalf("the first position under restored identity %s is %+v, want zero cursors, no watermark and no activation before reading the retained mailbox", identity, reset)
			}
			accounted := false
			for _, p := range positionsWritten(t, x.tap.carried.all(), x.ctx) {
				if p.MailboxStreamID != identity {
					continue
				}
				if p.MailboxSeq != 0 || p.Activated || p.SourceStreamID != "" || p.SourceSeq != 0 {
					t.Fatalf("preactivation position under restored identity %s is %+v, want mailbox_seq 0, no activation and no source pair", identity, p)
				}
				if kept && p.ReadSeq == 40 && p.Outcome != native.OutcomeAccounted {
					t.Fatalf("retained marker's position %+v, want outcome accounted", p)
				}
				if p.ReadSeq == wantTail && p.AccountedSeq == wantTail && !p.AccountedAt.IsZero() && p.Outcome == native.OutcomeAccounted {
					accounted = true
				}
			}
			if !accounted {
				t.Fatalf("no accounted position under restored identity %s reached read_seq and accounted_seq %d with mailbox_seq 0", identity, wantTail)
			}
			marker := storeRestoreMarker(t, x.liveRig, x.pair.Seq)
			if marker != 5001 {
				t.Fatalf("rebuilt marker %d, want 5001", marker)
			}
			x.awaitAnswered(t, s, registeredAt{pair: x.pair}, "activation at the rebuilt marker without new mail", func(v nativeclient.ContextView) bool {
				return v.Held == identity && v.Activated && v.MailboxSeq == marker && !v.Reading
			})
			if point, known := x.activation(s); !known || point != marker {
				t.Fatalf("activation (%d,%t), want the rebuilt marker %d", point, known, marker)
			}
			if got := x.h.agentShown(); len(got) != 0 {
				t.Fatalf("the quiet restore showed ordinary mail %v", got)
			}
			for _, c := range x.h.calls.all() {
				if c.copy != nil {
					t.Fatalf("the quiet restore delivered copy %+v", c.copy)
				}
			}
			if gaps := x.h.gaps(); !slices.ContainsFunc(gaps, func(g nativeclient.Gap) bool {
				return g.Kind == native.GapKindStreamReplaced && g.MailboxStreamID == identity
			}) {
				t.Fatalf("the restored identity produced gaps %+v, want stream_replaced under %s", gaps, identity)
			}
		})
	}
}
