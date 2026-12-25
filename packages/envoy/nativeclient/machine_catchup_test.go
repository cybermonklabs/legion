package nativeclient_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// Rule 5, catch-up attempts: a catch-up frame is taken only for the pending attempt's request id
// and only when its Nats-Last-Sequence is the attempt's chain head. A break ends the attempt's
// frames, and a new attempt starts from the durable cursor under a new request id; the broken
// attempt's later frames and its answer change nothing. The bug it catches is a client that takes
// frames of an overlapping run or of an earlier request, so it hands the host a copy whose
// predecessor it never handled.
func TestACatchupFrameIsTakenOnlyForThePendingAttemptAndInItsChain(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	first := r.connect(3).Request.RequestID

	effects := r.live(r.catchCopy(fmt.Sprintf("%032x", 99), r.mailbox, 4, 3))
	wantCounts(t, effects, nativeclient.CountStaleFrame)
	none[nativeclient.Deliver](t, effects)

	effects = r.live(r.catchCopy(first, r.mailbox, 5, 4))
	wantCounts(t, effects, nativeclient.CountChainBreak)
	none[nativeclient.Deliver](t, effects)
	next := one[nativeclient.SendCatchup](t, effects)
	if next.Request.RequestID == first || next.Request.MailboxSeq == nil || *next.Request.MailboxSeq != 3 {
		t.Fatalf("catch-up %+v, want a new request id from the durable mailbox_seq 3", next.Request)
	}

	wantCounts(t, r.live(r.catchCopy(first, r.mailbox, 4, 3)), nativeclient.CountStaleFrame)
	wantCounts(t, r.readDone(first, 5, 5), nativeclient.CountStaleAnswer)

	second := next.Request.RequestID
	_, _ = r.handled(r.live(r.catchCopy(second, r.mailbox, 4, 3)))
	effects = r.live(r.catchCopy(second, r.mailbox, 6, 5))
	wantCounts(t, effects, nativeclient.CountChainBreak)
	third := one[nativeclient.SendCatchup](t, effects)
	if third.Request.MailboxSeq == nil || *third.Request.MailboxSeq != 4 {
		t.Fatalf("catch-up %+v, want the cursor the handled copy 4 reached", third.Request)
	}
}

// Rule 5, catch-up attempts: an attempt has one result, the first answer naming its request id. A
// done answer whose last frame is not the last frame the attempt accepted, or that ended at its
// bound, starts a new attempt from the cursor; a complete one ends the read. The bug it catches is
// a client that takes a late second answer, or that counts a read complete when its last frame
// was lost.
func TestACatchupAttemptTakesTheFirstAnswerOnly(t *testing.T) {
	t.Parallel()
	answer := func(r *rig, id string, tail, last uint64, boundEnded bool) []nativeclient.Effect {
		return r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
			RequestID: id,
			Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamA, TailSeq: tail, TailAt: r.now, LastFrameSeq: last, BoundEnded: boundEnded},
		}})
	}
	t.Run("a second answer", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		id := r.connect(3).Request.RequestID
		_, _ = r.handled(r.live(r.catchCopy(id, r.mailbox, 4, 3)))
		answer(r, id, 4, 4, false)
		if v := r.view(); v.Reading || v.ReadSeq != 4 {
			t.Fatalf("view %+v, want the read complete at 4", v)
		}
		effects := answer(r, id, 9, 9, false)
		wantCounts(t, effects, nativeclient.CountStaleAnswer)
		if v := r.view(); v.ReadSeq != 4 {
			t.Fatalf("view %+v, want the second answer to change nothing", v)
		}
	})
	t.Run("a lost last frame", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		id := r.connect(3).Request.RequestID
		_, _ = r.handled(r.live(r.catchCopy(id, r.mailbox, 4, 3)))
		next := one[nativeclient.SendCatchup](t, answer(r, id, 5, 5, false))
		if next.Request.RequestID == id || *next.Request.MailboxSeq != 4 {
			t.Fatalf("catch-up %+v, want a new attempt from mailbox_seq 4", next.Request)
		}
		if v := r.view(); !v.Reading || v.ReadSeq != 4 {
			t.Fatalf("view %+v, want the read still in progress at 4", v)
		}
	})
	t.Run("a read that ended at its bound", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		id := r.connect(3).Request.RequestID
		_, _ = r.handled(r.live(r.catchCopy(id, r.mailbox, 4, 3)))
		next := one[nativeclient.SendCatchup](t, answer(r, id, 9, 4, true))
		if next.Request.RequestID == id || *next.Request.MailboxSeq != 4 {
			t.Fatalf("catch-up %+v, want a new attempt from mailbox_seq 4", next.Request)
		}
	})
}

// Rule 5, catch-up attempts: an unavailable answer arms a retry at its retry_after_ms, and the
// next attempt goes then, under a new request id. The bug it catches is a client that retries at
// once, or under the same request id, which the service's duplicate window refuses.
func TestAnUnavailableCatchupIsAskedAgainAfterItsIntervalUnderANewRequestID(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	id := r.connect(3).Request.RequestID
	wait := uint64(2500)
	effects := r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: id,
		Refusal:   &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait},
	}})
	none[nativeclient.SendCatchup](t, effects)
	at := r.armedAt(effects, nativeclient.TimerCatchup)
	if !at.Equal(r.now.Add(2500 * time.Millisecond)) {
		t.Fatalf("retry armed at %s, want retry_after_ms from now", at)
	}
	if early := r.fire(nativeclient.TimerCatchup, at.Add(-time.Millisecond)); len(early) != 0 {
		t.Fatalf("a timer that fired before its time had effects: %s", show(early))
	}
	next := one[nativeclient.SendCatchup](t, r.fire(nativeclient.TimerCatchup, at))
	if next.Request.RequestID == id || *next.Request.MailboxSeq != 3 {
		t.Fatalf("catch-up %+v, want a new request id from mailbox_seq 3", next.Request)
	}
}

// Rule 5, catch-up attempts: an attempt with no answer within Periods.CatchupAnswer (R) is lost,
// and a new attempt goes under a new request id; the lost attempt's late answer changes nothing.
// The bug it catches is a client that waits for ever on an answer whose reply mapping expired.
func TestACatchupAttemptWithNoAnswerWithinRIsLost(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3), func(cfg *nativeclient.Config) { cfg.Periods.CatchupAnswer = 10 * time.Minute })
	effects := r.tailOK(r.subscribe(), streamA, 3)
	first := one[nativeclient.SendCatchup](t, effects).Request.RequestID
	at := r.armedAt(effects, nativeclient.TimerCatchup)
	if !at.Equal(r.now.Add(10 * time.Minute)) {
		t.Fatalf("answer deadline armed at %s, want R from the request", at)
	}
	next := one[nativeclient.SendCatchup](t, r.fire(nativeclient.TimerCatchup, at))
	if next.Request.RequestID == first {
		t.Fatalf("catch-up %+v, want a new request id", next.Request)
	}
	wantCounts(t, r.readDone(first, 3, 3), nativeclient.CountStaleAnswer)
	none[nativeclient.SendCatchup](t, r.readDone(next.Request.RequestID, 3, 3))
}

// Rule 8, heartbeat: each Periods.Heartbeat a context that reads nothing checks its mailbox's tail,
// and a tail above its cursor starts a catch-up read, which repairs a republish that NATS lost.
// The bug it catches is a client that waits for the next live frame to learn of a copy whose
// republish was lost, which never comes when that copy was the last.
func TestTheHeartbeatTailCheckRepairsALostLastRepublish(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3), func(cfg *nativeclient.Config) { cfg.Periods.Heartbeat = 30 * time.Second })
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	beat := r.armedAt(effects, nativeclient.TimerHeartbeat)
	if !beat.Equal(r.now.Add(30 * time.Second)) {
		t.Fatalf("heartbeat armed at %s, want Periods.Heartbeat from the subscription", beat)
	}
	read := one[nativeclient.SendCatchup](t, r.tailOK(one[nativeclient.SendTail](t, effects).Request.RequestID, streamA, 3))
	r.readDone(read.Request.RequestID, 3, 3)

	effects = r.fire(nativeclient.TimerHeartbeat, beat)
	tail := one[nativeclient.SendTail](t, effects)
	if next := r.armedAt(effects, nativeclient.TimerHeartbeat); !next.Equal(beat.Add(30 * time.Second)) {
		t.Fatalf("next heartbeat armed at %s, want one period later", next)
	}
	// Copy 4 was stored and its republish lost: only the tail check learns of it.
	read = one[nativeclient.SendCatchup](t, r.tailOK(tail.Request.RequestID, streamA, 4))
	if d := one[nativeclient.Deliver](t, r.live(r.catchCopy(read.Request.RequestID, r.mailbox, 4, 3))); d.Copy.MailboxSeq != 4 {
		t.Fatalf("delivered %+v, want the copy whose republish was lost", d.Copy)
	}

	// A tail at the cursor needs no read.
	r2 := newRig(t, activatedAt(3), func(cfg *nativeclient.Config) { cfg.Periods.Heartbeat = 30 * time.Second })
	r2.settle()
	tail = one[nativeclient.SendTail](t, r2.fire(nativeclient.TimerHeartbeat, r2.now.Add(30*time.Second)))
	none[nativeclient.SendCatchup](t, r2.tailOK(tail.Request.RequestID, streamA, 3))
}

// Rule 8, heartbeat: a tail check that answers a challenge, retired or unknown, gives the host one
// report, the context_retired gap from the retirement record's pair or the context_unknown gap,
// naming its context and keyed by the challenge's record key, and only after the host's success
// registers the context again with the follows the host holds, acknowledging the challenge's
// binding; the new registration is written at once with outcome registered, read_seq 0 and its own
// watermark, keeping the earlier position's mailbox_seq and source pair, and the merged read
// follows. The bugs it catches are a client that loses its context's mail in silence after an
// absence retirement, one that registers before its host's report, one that keeps reading under
// the ended
// registration's cursor, and one that forgets the mailbox_seq and source_seq it reached.
func TestATailAnswerOfRetiredOrUnknownRegistersTheContextAgain(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{native.ContextChallengeRetired, native.ContextChallengeUnknown} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(30))
			r.settle()
			tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
			b := bindingOf(t, r.ctx, reason, lostState, r.now)
			effects := r.challengeTail(r.ctx, tail.Request.RequestID, b)
			none[nativeclient.SendRegistration](t, effects)
			g := one[nativeclient.ReportGap](t, effects)
			reported := nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: r.ctx, RecordKey: recordKeyOf(t, b), MailboxStreamID: streamA}
			if reason == native.ContextChallengeRetired {
				reported.Kind, reported.RetirementSeq, reported.RetirementStream = nativeclient.GapContextRetired, retiredAt.Seq, retiredAt.Stream
			}
			if !reflect.DeepEqual(g.Gap, reported) {
				t.Fatalf("gap %+v, want %+v", g.Gap, reported)
			}
			effects = r.host(g.Ticket, nativeclient.HostApplied)
			none[nativeclient.WritePosition](t, effects)
			reg := one[nativeclient.SendRegistration](t, effects)
			if reg.Request.Scope != "scope-o" || len(reg.Request.Topics) != 1 || reg.Request.Topics[0] != originTopic {
				t.Fatalf("registration %+v, want the context's scope and the host's follows", reg.Request)
			}
			if a := reg.Request.Acknowledges; a == nil || !reflect.DeepEqual(*a, b) {
				t.Fatalf("registration acknowledges %+v, want the challenge's binding %+v", a, b)
			}

			effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
				RequestID: reg.Request.RequestID,
				Result: &listenerwire.CatchupRegisterResult{
					Commit: commitOf(reg.Request, 12, 30, r.now), MailboxStreamID: streamA, AccountedSeq: 30, AccountedAt: r.now,
				},
			})
			w := one[nativeclient.WritePosition](t, effects)
			want := *activatedPosition(r.ctx, 30)
			want.RegistrationSeq, want.ReadSeq, want.AccountedAt, want.Outcome, want.Activated = 12, 0, r.now, native.OutcomeRegistered, false
			if w.Position != want {
				t.Fatalf("position %+v, want %+v: registration 12 with read_seq 0, its watermark, the mailbox_seq and source pair kept, and outcome registered", w.Position, want)
			}
			read := one[nativeclient.SendCatchup](t, r.written(w.Write))
			if read.Request.ReadSeq == nil || *read.Request.ReadSeq != 0 {
				t.Fatalf("catch-up %+v, want the merged view from read_seq 0", read.Request)
			}
		})
	}
}

// Rule 8, heartbeat: after a read that handled or excluded every copy up to its captured tail,
// and after a tail check that found nothing above the cursor, the watermark moves to that tail at
// the time the service's answer names, never the driver's Now, at most once an hour. A move that
// handles nothing is written at once with outcome accounted: a read's end with read_seq at its
// tail, the watermark if it moved and the source pair kept; a tail check with the watermark it
// moved; and a tail check inside the watermark's hour, which moves nothing, writes nothing. The
// bugs it catches are a client that stamps the watermark with the host's clock, which a skewed host
// turns into a retention gap missed or one reported for nothing; one that holds those moves until
// the next copy's write, so a context whose mail stops leaves an old watermark in the bucket and
// its next start reports a retention gap for mail it accounted for; one that writes them as
// handled, a receipt for no copy; and one that writes a tail check that moved nothing.
func TestTheWatermarkMovesToTheServiceTimeOfACompleteRead(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	tail := func(seq uint64, serviceAt time.Time) []nativeclient.Effect {
		tailReq := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
		return r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
			RequestID: tailReq.Request.RequestID,
			Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: seq, TailAt: serviceAt, Registration: r.registrationOf(r.ctx)},
		}})
	}
	read := func(seq uint64, serviceAt time.Time) []nativeclient.Effect {
		catchup := one[nativeclient.SendCatchup](t, tail(seq, serviceAt))
		return r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
			RequestID: catchup.Request.RequestID,
			Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamA, TailSeq: seq, TailAt: serviceAt, LastFrameSeq: cursorOf(catchup.Request)},
		}})
	}
	serviceAt := t0.Add(90 * time.Minute)
	r.now = t0.Add(5 * time.Hour)
	w, _ := r.accounted(read(6, serviceAt))
	want := *activatedPosition(r.ctx, 3)
	want.ReadSeq, want.AccountedSeq, want.AccountedAt, want.Outcome = 6, 6, serviceAt, native.OutcomeAccounted
	if w.Position != want {
		t.Fatalf("the read's end wrote %+v, want %+v: read_seq and the watermark at its tail 6, at the service's time, the source pair kept", w.Position, want)
	}
	w, _ = r.accounted(read(8, serviceAt.Add(30*time.Minute)))
	want.ReadSeq = 8
	if w.Position != want {
		t.Fatalf("the second read's end wrote %+v, want %+v: read_seq at its tail 8 and the watermark unmoved within its hour", w.Position, want)
	}
	w, _ = r.handled(r.live(r.liveCopy(9, 3)))
	want = *activatedPosition(r.ctx, 9)
	want.AccountedSeq, want.AccountedAt = 6, serviceAt
	if w.Position != want {
		t.Fatalf("copy 9's write %+v, want %+v: the watermark the first read moved, with outcome handled", w.Position, want)
	}

	later := serviceAt.Add(2 * time.Hour)
	effects := tail(9, later)
	none[nativeclient.SendCatchup](t, effects)
	w, _ = r.accounted(effects)
	want.AccountedSeq, want.AccountedAt, want.Outcome = 9, later, native.OutcomeAccounted
	if w.Position != want {
		t.Fatalf("the tail check wrote %+v, want %+v: the watermark at 9 at the tail check's service time, nothing else moved", w.Position, want)
	}
	effects = tail(9, later.Add(30*time.Minute))
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.WritePosition](t, effects)
	if v := r.view(); v.AccountedSeq != 9 || !v.AccountedAt.Equal(later) {
		t.Fatalf("view %+v, want the watermark unmoved within its hour", v)
	}
}

// Rule 8, heartbeat: a read whose end moves nothing, its captured tail at read_seq and the
// watermark inside its hour, writes nothing, and the next copy goes to the host at once. The bug it
// catches is a client that writes an accounted record after every read, one that moves nothing
// and holds the next copy back until the bucket confirms it.
func TestAReadWhoseEndMovesNothingWritesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	id := r.connect(3).Request.RequestID
	_, _ = r.handled(r.live(r.catchCopy(id, r.mailbox, 4, 3)))
	r.now = t0.Add(30 * time.Minute)
	none[nativeclient.WritePosition](t, r.readDone(id, 4, 4))
	if v := r.view(); v.Reading || v.ReadSeq != 4 || v.AccountedSeq != 3 || !v.AccountedAt.Equal(t0) {
		t.Fatalf("view %+v, want the read ended at read_seq 4 with the watermark unmoved within its hour", v)
	}
	if d := one[nativeclient.Deliver](t, r.live(r.liveCopy(5, 4))); d.Copy.MailboxSeq != 5 {
		t.Fatalf("delivered %+v, want live copy 5 at once", d.Copy)
	}
}

// Rule 8, heartbeat: a context that read a sibling's copy at 150 in the merged read that activated
// it at its own marker at 100 reads its own mailbox alone from then on, whose newest item is that
// marker. It gets no mail for 80 hours, in which each heartbeat's tail check names tail_seq 100, or,
// in the second run, a reconnect starts an own-mailbox read that ends at 100. accounted_seq
// stays 150, accounted_at follows the service's time at most once an hour, and no read reports a
// retention gap. Catches: a client that drops the service's time with a tail below its
// accounted_seq, whose watermark ages past the retention period, so that every heartbeat of a
// session that lost nothing reports a loss.
func TestAQuietContextsWatermarkTimeMovesWhereItsOwnMailboxEndsBelowASiblingsCopy(t *testing.T) {
	t.Parallel()
	const marker, sibling, quiet = 100, 150, 80 * time.Hour
	for _, tc := range []struct {
		name string
		read bool
	}{{"a tail check that starts no read", false}, {"a read after each reconnect", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, withPosition(90, 90))
			r.now = t0.Add(2 * time.Hour)
			id := r.connect(sibling).Request.RequestID
			r.accounted(r.live(serviceFrame(t, registrationMarkerHeader(streamA, registrationSeq), r.mailbox, marker, streamA, id, 90, nil)))
			none[nativeclient.Deliver](t, r.live(r.catchCopy(id, r.siblingMailbox, sibling, marker)))
			w, _ := r.accounted(r.readDone(id, sibling, sibling))
			want := w.Position
			if !want.Activated || want.MailboxSeq != marker || want.AccountedSeq != sibling || !want.AccountedAt.Equal(r.now) {
				t.Fatalf("the merged read's end wrote %+v, want the context activated with mailbox_seq %d and its watermark at the read's tail %d", want, marker, sibling)
			}
			for end := r.now.Add(quiet); r.now.Before(end); {
				var effects []nativeclient.Effect
				if tc.read {
					r.now = r.now.Add(nativeclient.DefaultHeartbeat)
					r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
					read := r.connect(marker)
					effects = r.readDone(read.Request.RequestID, marker, cursorOf(read.Request))
				} else {
					tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
					effects = r.tailOK(tail.Request.RequestID, streamA, marker)
				}
				if v := r.view(); v.GapDue {
					t.Fatalf("after %s with no mail the context's read reports a retention gap: %+v", r.now.Sub(t0), v)
				}
				none[nativeclient.SendCatchup](t, effects)
				if r.now.Before(want.AccountedAt.Add(time.Hour)) {
					none[nativeclient.WritePosition](t, effects)
					continue
				}
				want.AccountedAt = r.now
				if w, _ := r.accounted(effects); w.Position != want {
					t.Fatalf("the heartbeat wrote %+v, want %+v: the watermark's time moved, and nothing else", w.Position, want)
				}
			}
		})
	}
}

// Rule 8, heartbeat: a duplicate behind the position raises repeats, and the write that makes it
// durable is the record last written with the new count: that record's sequences, watermark and
// outcome, here the accounted write of a read's end, never outcome repeat. The bugs it catches are
// a client whose duplicate moves the position or writes it as a repeat, a copy's receipt the host
// never gave, and one whose repeats write drops the outcome of the record it repeats.
func TestARepeatsWriteKeepsTheWatermarkLastWritten(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(5))
	r.settle()
	serviceAt := t0.Add(2 * time.Hour)
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, serviceAt))
	read := one[nativeclient.SendCatchup](t, r.tailOK(tail.Request.RequestID, streamA, 8))
	last, _ := r.accounted(r.readDone(read.Request.RequestID, 8, cursorOf(read.Request)))
	want := *activatedPosition(r.ctx, 5)
	want.ReadSeq, want.AccountedSeq, want.AccountedAt, want.Outcome = 8, 8, serviceAt, native.OutcomeAccounted
	if last.Position != want {
		t.Fatalf("the read's end wrote %+v, want %+v: read_seq and the watermark at its tail", last.Position, want)
	}

	effects := r.live(r.liveCopy(4, 3))
	wantCounts(t, effects, nativeclient.CountDuplicate)
	none[nativeclient.WritePosition](t, effects)
	w := one[nativeclient.WritePosition](t, r.fire(nativeclient.TimerRepeats, r.now.Add(time.Second)))
	want.Repeats = 1
	if w.Position != want {
		t.Fatalf("repeats write %+v, want %+v: the record last written with repeats 1, its sequences, watermark and outcome accounted kept", w.Position, want)
	}
}

// Rule 8, heartbeat: a watermark a tail check moves while a handled copy's write waits behind a
// write in flight joins that queued write, which carries both: the record of the copy keeps
// outcome handled, with the watermark beside it, and no second, accounted write follows. The bug
// it catches is a client whose accounted move overwrites the outcome of the write it joins, so the
// copy's receipt is stored as accounted and fan-out never counts it.
func TestAWatermarkMovedWhileACopysWriteWaitsIsWrittenWithOutcomeHandled(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	// A duplicate's repeats write goes while copy 4 is with the host, so the copy's write waits
	// behind it.
	wantCounts(t, r.live(r.liveCopy(3, 2)), nativeclient.CountDuplicate)
	repeats := one[nativeclient.WritePosition](t, r.fire(nativeclient.TimerRepeats, r.now.Add(time.Second)))
	none[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))

	serviceAt := t0.Add(2 * time.Hour)
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
	effects := r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail.Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 4, TailAt: serviceAt, Registration: r.registrationOf(r.ctx)},
	}})
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.WritePosition](t, effects)

	w := one[nativeclient.WritePosition](t, r.written(repeats.Write))
	want := *activatedPosition(r.ctx, 4)
	want.AccountedAt, want.Repeats = serviceAt, 1
	if w.Position != want {
		t.Fatalf("copy 4's write %+v, want %+v: the copy handled, with the watermark the tail check moved", w.Position, want)
	}
	none[nativeclient.WritePosition](t, r.written(w.Write))
}

// A lost position requires a registration before any read. No live copy permits a read or a receipt
// before the new registration's position is durable. The new registration starts a merged read from
// read_seq 0 and waits for its activation point.
func TestAMissingPositionRegistersBeforeReading(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	if v := r.view(); v.Registered || v.Activated {
		t.Fatalf("with no position the context starts %+v, want neither registered nor activated", v)
	}
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	reg := one[nativeclient.SendRegistration](t, effects).Request
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.Deliver](t, effects)
	effects = r.tailOK(one[nativeclient.SendTail](t, effects).Request.RequestID, streamA, 3)
	none[nativeclient.SendCatchup](t, effects)
	effects = r.live(r.liveCopy(3, 0))
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.WritePosition](t, effects)

	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
		RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{
			Commit: commitOf(reg, 9, 3, r.now), MailboxStreamID: streamA, AccountedSeq: 2, AccountedAt: r.now,
		},
	})
	none[nativeclient.SendCatchup](t, effects)
	none[nativeclient.Deliver](t, effects)
	w := one[nativeclient.WritePosition](t, effects)
	want := native.NativePosition{
		MailboxStreamID: streamA, MailboxSubject: r.mailbox, RegistrationSeq: 9, RegistrationStream: registrationStream,
		AccountedSeq: 2, AccountedAt: r.now, Outcome: native.OutcomeRegistered,
	}
	if w.Position != want {
		t.Fatalf("the first write is %+v, want the new registration %+v", w.Position, want)
	}
	if _, err := native.EncodeNativePosition(w.Position); err != nil {
		t.Fatalf("the registration's position cannot be stored: %v", err)
	}
	read := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request
	if read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxSeq != nil || read.MailboxStreamID != streamA {
		t.Fatalf("the first read is %+v, want a merged read from read_seq 0 under %s", read, streamA)
	}
	if v := r.view(); !v.Registered || v.Activated {
		t.Fatalf("after registering the context is %+v, want registered but awaiting its new activation point", v)
	}
}

// Rule 9, registration: a registration is one change, whose change id its first attempt draws and
// every retry carries, each attempt under a request id of its own: the retry after a
// transfer_pending answer, which waits for its interval with no gap, no delivery and no read
// meanwhile, after an unavailable answer, after no answer within R, after a send the driver could
// not make, and after a reconnect. An answer to an earlier attempt is stale, and the latest
// attempt's answer puts the registration in force. A read refused unknown leads to the tail check,
// and the registration that its challenge asks for, after the host's report, is another change,
// with a change id of its own. The bugs it catches are a client that reports a gap or reads under a
// registration the service has not admitted, one that draws a new change id for a retry, which the
// service stores as a second registration, and one that sends a retry under an earlier attempt's
// request id.
func TestARegistrationKeepsItsChangeIDAcrossEveryRetry(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tail := one[nativeclient.SendTail](t, effects).Request.RequestID
	first := one[nativeclient.SendRegistration](t, effects).Request
	if first.Change != drawnChange(1) {
		t.Fatalf("registration %+v, want the change id NewChangeID drew, %s", first, drawnChange(1))
	}
	r.tailOK(tail, streamA, 4)
	none[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	sent := []listenerwire.CatchupRegisterRequest{first}
	// retried requires effects to send the registration again: the same change under a request id
	// no earlier attempt had.
	retried := func(after string, effects []nativeclient.Effect) listenerwire.CatchupRegisterRequest {
		t.Helper()
		req := one[nativeclient.SendRegistration](t, effects).Request
		for _, earlier := range sent {
			if req.Change != first.Change || req.RequestID == earlier.RequestID {
				t.Fatalf("after %s the registration went as %+v, want change %s again under a new request id; earlier attempts %+v", after, req, first.Change, sent)
			}
		}
		sent = append(sent, req)
		return req
	}
	refused := func(req listenerwire.CatchupRegisterRequest, code listenerwire.CatchupRefusalCode, wait uint64) []nativeclient.Effect {
		t.Helper()
		return r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
			RequestID: req.RequestID, Refusal: &native.ContextRefusal{Change: req.Change, Refused: string(code), RetryAfterMs: wait},
		})
	}

	effects = refused(first, listenerwire.CatchupRefusalTransferPending, 5000)
	none[nativeclient.ReportGap](t, effects)
	none[nativeclient.Deliver](t, effects)
	none[nativeclient.SendCatchup](t, effects)
	at := r.armedAt(effects, nativeclient.TimerRegistration)
	if !at.Equal(r.now.Add(5 * time.Second)) {
		t.Fatalf("registration retry armed at %s, want its interval from now", at)
	}
	effects = r.fire(nativeclient.TimerRegistration, at)
	req := retried("a transfer_pending answer", effects)
	effects = refused(req, listenerwire.CatchupRefusalUnavailable, 1000)
	effects = r.fire(nativeclient.TimerRegistration, r.armedAt(effects, nativeclient.TimerRegistration))
	req = retried("an unavailable answer", effects)
	effects = r.fire(nativeclient.TimerRegistration, r.armedAt(effects, nativeclient.TimerRegistration))
	req = retried("no answer within R", effects)
	effects = r.step(nativeclient.RequestFailed{Now: r.now, Context: r.ctx, Verb: listenerwire.CatchupVerbRegister, RequestID: req.RequestID})
	retried("a send that failed", r.fire(nativeclient.TimerRegistration, r.armedAt(effects, nativeclient.TimerRegistration)))
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	reconnect := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	req = retried("a reconnect", reconnect)

	stale := &listenerwire.CatchupRegisterResult{Commit: commitOf(first, 9, 4, r.now), MailboxStreamID: streamA}
	wantCounts(t, r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
		RequestID: first.RequestID, Result: stale,
	}), nativeclient.CountStaleAnswer)
	r.tailOK(one[nativeclient.SendTail](t, reconnect).Request.RequestID, streamA, 4)
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
		RequestID: req.RequestID, Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(req, 9, 4, r.now), MailboxStreamID: streamA},
	})
	read := one[nativeclient.SendCatchup](t, r.written(one[nativeclient.WritePosition](t, effects).Write))
	effects = r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: read.Request.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown},
	}})
	none[nativeclient.SendRegistration](t, effects)
	none[nativeclient.ReportGap](t, effects)
	effects = r.gone(r.ctx, one[nativeclient.SendTail](t, effects).Request.RequestID, listenerwire.CatchupRefusalUnknown)
	none[nativeclient.SendRegistration](t, effects)
	gap := one[nativeclient.ReportGap](t, effects)
	if again := one[nativeclient.SendRegistration](t, r.host(gap.Ticket, nativeclient.HostApplied)).Request; again.Change != drawnChange(2) || again.Acknowledges == nil {
		t.Fatalf("the registration after the challenge's report went as %+v, want a new change acknowledging it with the next change id drawn, %s", again, drawnChange(2))
	}
}

// Rule 9, registration: a change whose change id the random source cannot draw sends nothing; the
// failure is counted and the change draws again after Periods.Retry, a registration and a
// retirement alike. The bug it catches is a client that sends a change under no change id, which
// the service refuses, or that keeps a failed draw for every retry of the change.
func TestAChangeWhoseIDIsNotDrawnDrawsAgainAfterRetry(t *testing.T) {
	t.Parallel()
	draws := 0
	r := newRig(t, nil, func(cfg *nativeclient.Config) {
		cfg.NewChangeID = func() (string, error) {
			if draws++; draws%2 == 1 {
				return "", errors.New("the source is spent")
			}
			return drawnChange(draws), nil
		}
	})
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	none[nativeclient.SendRegistration](t, effects)
	wantCounts(t, effects, nativeclient.CountChangeIDFailed)
	at := r.armedAt(effects, nativeclient.TimerRegistration)
	if !at.Equal(r.now.Add(nativeclient.DefaultRetry)) {
		t.Fatalf("the registration's next draw armed at %s, want Periods.Retry from now", at)
	}
	if reg := one[nativeclient.SendRegistration](t, r.fire(nativeclient.TimerRegistration, at)).Request; reg.Change != drawnChange(2) {
		t.Fatalf("registration %+v, want the change id the second draw drew, %s", reg, drawnChange(2))
	}

	effects = r.step(nativeclient.EndSession{Now: r.now})
	none[nativeclient.SendRetirement](t, effects)
	wantCounts(t, effects, nativeclient.CountChangeIDFailed)
	if at = r.armedAt(effects, nativeclient.TimerRetirement); !at.Equal(r.now.Add(nativeclient.DefaultRetry)) {
		t.Fatalf("the retirement's next draw armed at %s, want Periods.Retry from now", at)
	}
	if retire := one[nativeclient.SendRetirement](t, r.fire(nativeclient.TimerRetirement, at)).Request; retire.Change != drawnChange(4) {
		t.Fatalf("retirement %+v, want the change id the fourth draw drew, %s", retire, drawnChange(4))
	}
}

// Rule 9, registration: a registration in force is its registration_seq under its
// registration_stream, as its commit answer names them. A new one, a registration_seq of its own or
// the same registration_seq under another registration_stream, sets both, starts read_seq at 0 and
// is written at once with outcome registered and the first watermark its answer returns, none of
// the position's: the watermark is bound to mailbox_stream_id, registration_seq and
// registration_stream. A retry of the same registration, both the same, keeps read_seq and the
// position's watermark and writes nothing. The bugs it catches are a client that keeps an earlier
// registration's cursor for a registration whose topic set admits copies below it, one that takes
// a registration whose record landed under another identity of ENVOY_NOTIFICATIONS for a retry of
// the one at the same sequence and keeps its cursor and watermark, one that rereads its whole view
// on a retry, and one that writes a retry as a new registration.
func TestANewRegistrationStartsReadSeqAtZeroAndARetryOfTheSameKeepsIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		registration uint64
		stream       string
		new          bool
	}{
		"the same registration":                          {registrationSeq, registrationStream, false},
		"a new registration":                             {6, registrationStream, true},
		"the same registration_seq under another stream": {registrationSeq, restoredStream, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(40))
			r.settle()
			tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
			effects := r.challengeTail(r.ctx, tail.Request.RequestID, bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now))
			none[nativeclient.SendRegistration](t, effects)
			reg := one[nativeclient.SendRegistration](t, r.host(one[nativeclient.ReportGap](t, effects).Ticket, nativeclient.HostApplied)).Request
			commit := commitOf(reg, tc.registration, 40, r.now)
			commit.RegistrationStream = tc.stream
			if !tc.new {
				commit.Watermark = r.registrationOf(r.ctx).Watermark.ContextWatermark
			}
			accountedAt := r.now.Add(-30 * time.Second)
			effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
				RequestID: reg.RequestID,
				Result:    &listenerwire.CatchupRegisterResult{Commit: commit, MailboxStreamID: streamA, AccountedSeq: 35, AccountedAt: accountedAt},
			})
			// The position the context held: registration 5 of registrationStream, read_seq 40 and
			// the watermark 40 at t0.
			want := *activatedPosition(r.ctx, 40)
			if tc.new {
				want.RegistrationSeq, want.RegistrationStream, want.ReadSeq = tc.registration, tc.stream, 0
				want.AccountedSeq, want.AccountedAt, want.Outcome, want.Activated = 35, accountedAt, native.OutcomeRegistered, false
				if w := one[nativeclient.WritePosition](t, effects); w.Position != want {
					t.Fatalf("position %+v, want %+v: the new registration with read_seq 0 and its answer's watermark, the mailbox_seq and source pair kept, outcome registered", w.Position, want)
				}
			} else {
				none[nativeclient.WritePosition](t, effects)
			}
			if v := r.view(); v.RegistrationSeq != want.RegistrationSeq || v.RegistrationStream != want.RegistrationStream || v.ReadSeq != want.ReadSeq ||
				v.AccountedSeq != want.AccountedSeq || !v.AccountedAt.Equal(want.AccountedAt) || !v.Reading {
				t.Fatalf("view %+v, want registration %d of %s with read_seq %d, the watermark %d at %s and a read",
					v, want.RegistrationSeq, want.RegistrationStream, want.ReadSeq, want.AccountedSeq, want.AccountedAt)
			}
		})
	}
}

// Rule 9, registration: a context with no position writes its position from its registration
// on: the registration is written at once with outcome registered, mailbox_seq and read_seq 0, no
// source (the empty pair), the registration_seq and registration_stream its commit answer names
// and the void watermark its answer gives, and its read waits for that write. A void watermark
// makes the first read report a retention gap before any copy, and the read's end is written at
// once with outcome accounted: read_seq and the first watermark at the read's tail, at the
// service's time, with the source pair of the last copy handled kept. Every write carries the
// registration's registration_stream. The bugs it catches are a client that holds no position
// record until its first copy, one that writes a position with no registration_stream, which no
// reader of the bucket takes, one that hands the host the first copies of a view whose earlier mail
// may have expired unread, with no gap before them, and one that leaves its first watermark
// unwritten until a copy comes.
func TestARegistrationWithNoWatermarkMakesTheFirstReadReportARetentionGapFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	reg := one[nativeclient.SendRegistration](t, effects).Request
	r.tailOK(one[nativeclient.SendTail](t, effects).Request.RequestID, streamA, 25)
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
		RequestID: reg.RequestID,
		Result:    &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, 9, 20, r.now), MailboxStreamID: streamA},
	})
	none[nativeclient.SendCatchup](t, effects)
	w := one[nativeclient.WritePosition](t, effects)
	want := native.NativePosition{MailboxStreamID: streamA, MailboxSubject: r.mailbox, RegistrationSeq: 9, RegistrationStream: registrationStream, Outcome: native.OutcomeRegistered}
	if w.Position != want {
		t.Fatalf("position %+v, want %+v: registration 9 from mailbox_seq and read_seq 0, with no source and no watermark", w.Position, want)
	}
	read := one[nativeclient.SendCatchup](t, r.written(w.Write))
	if v := r.view(); !v.GapDue || !v.AccountedAt.IsZero() {
		t.Fatalf("view %+v, want a void watermark and the read's retention gap due", v)
	}
	id := read.Request.RequestID

	frame := r.catchCopy(id, r.siblingMailbox, 21, 0)
	frame.header[native.HeaderGapKind] = []string{native.GapKindRetention}
	frame.header[native.HeaderGapFirstSeq] = []string{native.FormatSequence(21)}
	effects = r.live(frame)
	none[nativeclient.Deliver](t, effects)
	g := one[nativeclient.ReportGap](t, effects)
	if g.Gap.Kind != native.GapKindRetention || g.Gap.FirstSeq != 21 {
		t.Fatalf("gap %+v, want a retention gap from the first copy 21", g.Gap)
	}
	effects = r.host(g.Ticket, nativeclient.HostApplied)
	none[nativeclient.WritePosition](t, effects)
	d := one[nativeclient.Deliver](t, effects)
	_, _ = r.handled([]nativeclient.Effect{d})

	r.now = r.now.Add(time.Minute)
	accountedAt := r.now
	effects = r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: id,
		Result: &listenerwire.CatchupFramesResult{
			MailboxStreamID: streamA, TailSeq: 25, TailAt: r.now, LastFrameSeq: 21,
			Gap: &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: 21},
		},
	}})
	none[nativeclient.ReportGap](t, effects)
	if v := r.view(); v.Reading || v.AccountedSeq != 25 || !v.AccountedAt.Equal(accountedAt) {
		t.Fatalf("view %+v, want the read ended and the first watermark at its tail", v)
	}
	w, _ = r.accounted(effects)
	want = native.NativePosition{
		MailboxStreamID: streamA, MailboxSubject: r.mailbox, RegistrationSeq: 9, RegistrationStream: registrationStream, ReadSeq: 25,
		SourceStreamID: sourceStream, SourceSeq: 21, AccountedSeq: 25, AccountedAt: accountedAt, Outcome: native.OutcomeAccounted,
	}
	if w.Position != want {
		t.Fatalf("the read's end wrote %+v, want %+v: read_seq and the first watermark at its tail 25, copy 21's source pair kept", w.Position, want)
	}

	// The context's own copy 26 starts the next merged read, which hands it to the host.
	read = one[nativeclient.SendCatchup](t, r.live(r.liveCopy(26, 0)))
	w, _ = r.handled(r.live(r.catchCopy(read.Request.RequestID, r.mailbox, 26, 25)))
	want = native.NativePosition{
		MailboxStreamID: streamA, MailboxSubject: r.mailbox, MailboxSeq: 26, RegistrationSeq: 9, RegistrationStream: registrationStream, ReadSeq: 26,
		SourceStreamID: sourceStream, SourceSeq: 26, AccountedSeq: 25, AccountedAt: accountedAt, Outcome: native.OutcomeHandled,
	}
	if w.Position != want {
		t.Fatalf("position %+v, want %+v: copy 26 handled, with the first watermark the read's end set", w.Position, want)
	}
}

// The tail check that goes with a context's first registration can read the context's head before
// the registration's record lands, and its challenge can come after the registration's own answer
// has put it in force. That challenge decides nothing of the registration in force: the context
// asks the tail again under a new request id, reports no gap and registers nothing new, and the new
// check's answer starts the merged read, which hands the host its copy. The bug it catches is a
// client that takes the earlier challenge for a context gone since, which shows the host a
// context_unknown gap and registers the context again.
func TestAnUnknownAnswerToATailCheckSentBeforeTheRegistrationIsAskedAgain(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalUnknown, listenerwire.CatchupRefusalRetired} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, nil)
			effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
			reg := one[nativeclient.SendRegistration](t, effects).Request
			early := one[nativeclient.SendTail](t, effects).Request.RequestID
			effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
				RequestID: reg.RequestID,
				Result: &listenerwire.CatchupRegisterResult{
					Commit: commitOf(reg, 9, 3, r.now), MailboxStreamID: streamA, AccountedSeq: 2, AccountedAt: r.now,
				},
			})
			none[nativeclient.SendCatchup](t, r.written(one[nativeclient.WritePosition](t, effects).Write))

			effects = r.gone(r.ctx, early, code)
			none[nativeclient.ReportGap](t, effects)
			none[nativeclient.SendRegistration](t, effects)
			again := one[nativeclient.SendTail](t, effects).Request.RequestID
			if again == early {
				t.Fatalf("the tail check went again under request %s, the earlier check's", early)
			}
			if v := r.view(); !v.Registered {
				t.Fatalf("view %+v, want the registration still in force", v)
			}
			read := one[nativeclient.SendCatchup](t, r.tailOK(again, streamA, 3)).Request
			if read.ReadSeq == nil || *read.ReadSeq != 0 {
				t.Fatalf("the read is %+v, want the merged read from read_seq 0", read)
			}
			if w, _ := r.handled(r.live(r.catchCopy(read.RequestID, r.mailbox, 3, 0))); w.Position.ReadSeq != 3 || w.Position.RegistrationSeq != 9 {
				t.Fatalf("the copy's write is %+v, want read_seq 3 under registration 9", w.Position)
			}
		})
	}

	t.Run("a challenge of the resent check still reports the gap", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
		reg := one[nativeclient.SendRegistration](t, effects).Request
		early := one[nativeclient.SendTail](t, effects).Request.RequestID
		effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
			RequestID: reg.RequestID,
			Result:    &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, 9, 3, r.now), MailboxStreamID: streamA},
		})
		r.written(one[nativeclient.WritePosition](t, effects).Write)
		again := one[nativeclient.SendTail](t, r.gone(r.ctx, early, listenerwire.CatchupRefusalUnknown)).Request.RequestID
		effects = r.gone(r.ctx, again, listenerwire.CatchupRefusalUnknown)
		none[nativeclient.SendRegistration](t, effects)
		g := one[nativeclient.ReportGap](t, effects)
		if g.Gap.Kind != nativeclient.GapContextUnknown || g.Gap.MailboxStreamID != streamA {
			t.Fatalf("gap %+v, want context_unknown under %s", g.Gap, streamA)
		}
		acknowledging(t, one[nativeclient.SendRegistration](t, r.host(g.Ticket, nativeclient.HostApplied)), reg.Change)
	})

	// At the session's end no check goes again, so such an answer is taken as it stands: the
	// context is no longer registered, and nothing but retirements goes out.
	t.Run("at the session's end the answer is taken as it stands", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
		reg := one[nativeclient.SendRegistration](t, effects).Request
		early := one[nativeclient.SendTail](t, effects).Request.RequestID
		effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
			RequestID: reg.RequestID,
			Result:    &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, 9, 3, r.now), MailboxStreamID: streamA},
		})
		r.written(one[nativeclient.WritePosition](t, effects).Write)
		one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		effects = r.gone(r.ctx, early, listenerwire.CatchupRefusalUnknown)
		none[nativeclient.SendTail](t, effects)
		none[nativeclient.SendRegistration](t, effects)
		none[nativeclient.ReportGap](t, effects)
		if v := r.view(); v.Registered {
			t.Fatalf("view %+v, want the context unregistered by the unknown answer taken at the end", v)
		}
	})
}
