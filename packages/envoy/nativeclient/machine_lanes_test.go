package nativeclient_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// Copy 4 is with the host when a heartbeat tail check's challenge over a missing head asks the host
// whether the context is new. The host answers Handle wait, and the copy's retry fires while the
// question is still with the host, so the question holds the lane. Once the host answers the
// question, new or known, no host call of the context is outstanding, and the copy goes to the host
// again, at once or under a retry armed then: Host.Handle says "the same copy comes again after
// Periods.Retry". Catches: a retry that only its own timer resumes, so a busy lane when it fires
// stalls the context's delivery for good.
func TestAHandleRetryHeldByAQuestionGoesOnceTheQuestionIsAnswered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		isNew bool
	}{{"new", true}, {"known", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			hostTimer := func(effects []nativeclient.Effect) (time.Time, bool) {
				for _, a := range all[nativeclient.Arm](effects) {
					if a.Timer.Kind == nativeclient.TimerHost && a.Timer.Context == r.ctx && a.Timer.Mailbox == "" {
						return a.At, true
					}
				}
				return time.Time{}, false
			}

			delivered := all[nativeclient.Deliver](r.live(r.liveCopy(4, 3)))
			if len(delivered) != 1 || delivered[0].Copy.MailboxSeq != 4 {
				t.Fatalf("precondition: live copy 4 gave the host %+v, want copy 4 once", delivered)
			}
			first := delivered[0]

			r.now = r.now.Add(nativeclient.DefaultHeartbeat)
			effects := r.fire(nativeclient.TimerHeartbeat, r.now)
			tails := all[nativeclient.SendTail](effects)
			if len(tails) != 1 {
				t.Fatalf("precondition: the heartbeat sent %d tail checks, want one: %s", len(tails), show(effects))
			}
			effects = r.challengeTail(r.ctx, tails[0].Request.RequestID, bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, r.now))
			asks := all[nativeclient.AskContextIsNew](effects)
			if len(asks) != 1 {
				t.Fatalf("precondition: the tail check's challenge over a missing head asked the host %d questions while copy 4's Handle ran, want one: %s", len(asks), show(effects))
			}
			ask := asks[0]

			effects = r.host(first.Ticket, nativeclient.HostWait)
			at, armed := hostTimer(effects)
			if !armed || !r.view().HostWaiting {
				t.Fatalf("precondition: Handle wait for copy 4 armed no retry (armed=%t) or left the context not waiting (HostWaiting=%t): %s", armed, r.view().HostWaiting, show(effects))
			}
			effects = r.fire(nativeclient.TimerHost, at)
			if early := all[nativeclient.Deliver](effects); len(early) != 0 {
				t.Fatalf("precondition: copy 4's retry went to the host while the question over a missing head (ticket %d) was still with it, so no pending question holds the retry: %s", ask.Ticket, show(effects))
			}

			r.now = r.now.Add(5 * time.Second)
			answered := r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: r.ctx, Ticket: ask.Ticket, New: tc.isNew})
			for _, c := range all[nativeclient.Count](answered) {
				if c.Reason == nativeclient.CountStaleAnswer {
					t.Fatalf("precondition: the machine took the question's answer as stale: %s", show(answered))
				}
			}
			if tc.isNew && len(all[nativeclient.SendRegistration](answered)) != 1 {
				t.Fatalf("precondition: the answer new sent no registration acknowledging the binding, so the machine did not take it: %s", show(answered))
			}
			given := all[nativeclient.Deliver](answered)
			var retried []nativeclient.Effect
			if at, ok := hostTimer(answered); len(given) == 0 && ok {
				retried = r.fire(nativeclient.TimerHost, at)
				given = all[nativeclient.Deliver](retried)
			}
			if len(given) == 0 {
				t.Fatalf("the host answered the question over a missing head %s, so no host call of the context is outstanding, but copy 4, which the host answered Handle wait for while that question ran, did not go to the host again, and no retry of it is armed (HostWaiting=%t); effects of the answer: %s; effects of a retry it armed: %s",
					tc.name, r.view().HostWaiting, show(answered), show(retried))
			}
			if again := given[0]; len(given) != 1 || again.Copy.MailboxSeq != 4 || again.Ticket == first.Ticket {
				t.Fatalf("after the question's answer the host was given %d copies, first %+v under ticket %d, want copy 4 once under a ticket other than %d", len(given), again.Copy, again.Ticket, first.Ticket)
			}
		})
	}
}

// The old context O releases its role mailbox while O's Handle of copy 15 still runs; the scope
// change's new context N holds that mailbox again and waits for O's Handle. N's tail check, sent
// before EndSession and answered after it, names a new mailbox identity, so N's mailbox owes a
// stream_replaced gap. When O's Handle returns, every retirement has its final answer and no host
// call made before the end is outstanding, so the end closes, and no host call starts after
// EndSession. Catches: a released mailbox's answer that resumes the contexts holding it past the
// end's check, so a role host call the end's gate drops holds the end for ever.
func TestAReleasedRoleHandleReturningDuringTheEndLetsTheEndClose(t *testing.T) {
	t.Parallel()
	r, delivery := releasedHandle(t)
	o, n := r.ctx, r.sibling

	r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	reg := one[nativeclient.SendRegistration](t, effects)
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{RequestID: one[nativeclient.SendTail](t, effects).Request.RequestID, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)}}})
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: n, RequestID: reg.Request.RequestID, Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg.Request, 8, 3, r.now), MailboxStreamID: streamA}})
	retireO := one[nativeclient.SendRetirement](t, effects)
	r.step(nativeclient.PositionWritten{Now: r.now, Context: n, Write: one[nativeclient.WritePosition](t, effects).Write})
	none[nativeclient.Close](t, r.retirementAnswer(retireO, nil))
	none[nativeclient.SendRoleCatchup](t, r.step(nativeclient.RoleHeld{Now: r.now, Context: n, Role: heldAgain()}))
	tail := one[nativeclient.SendTail](t, r.step(nativeclient.Subscribed{Now: r.now, Context: n})).Request.RequestID

	retireN := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
	if retireN.Context != n {
		t.Fatalf("precondition: the end retired %s, want only N (%s), since O retired before the end", retireN.Context, n)
	}
	after := r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{RequestID: tail, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 3, TailAt: r.now, Registration: r.registrationOf(n)}}})
	after = append(after, r.retirementAnswer(retireN, nil)...)
	none[nativeclient.Close](t, after)
	// A machine that resumes the released mailbox's holders past the end's check loops inside this
	// step, so the step runs on its own goroutine and the test's bounded wait names it.
	stepped := make(chan []nativeclient.Effect, 1)
	go func() { stepped <- r.host(delivery.Ticket, nativeclient.HostApplied) }()
	answered := testwait.Receive(t, "the step of O's host answer, which closes the end", stepped)
	after = append(after, answered...)
	if calls := len(all[nativeclient.Deliver](after)) + len(all[nativeclient.ReportGap](after)); calls > 0 {
		t.Errorf("a host call went after EndSession: %s", show(after))
	}
	if len(all[nativeclient.Close](answered)) == 0 {
		t.Fatalf("O's released Handle returned during the end, with every retirement answered and no host call made before the end outstanding, but the session did not close; effects of O's host answer: %s", show(answered))
	}
	wantEnd(t, answered)
}

// A copy or gap the host answered wait for, of the context or of a role mailbox, whose retry falls
// due during the session's end goes to the host no more and holds no lane: the end closes once its
// retirement has its answer. Catches: a host-call start that marks the call outstanding before the
// end's gate drops it, so the end waits for a call that never went.
func TestARetryTheEndsGateStopsHoldsNoLane(t *testing.T) {
	t.Parallel()
	t.Run("context", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		at := r.armedAt(r.host(d.Ticket, nativeclient.HostWait), nativeclient.TimerHost)
		retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		none[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, at))
		wantEnd(t, r.retirementAnswer(retire, nil))
	})
	t.Run("role mailbox", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		r.connect()
		r.holdReads = true
		d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(15, 10))))
		var at time.Time
		for _, a := range all[nativeclient.Arm](r.host(d.Ticket, nativeclient.HostWait)) {
			if a.Timer.Kind == nativeclient.TimerHost && a.Timer.Mailbox == r.subject {
				at = a.At
			}
		}
		if at.IsZero() {
			t.Fatal("precondition: Handle wait for role copy 15 armed no retry")
		}
		retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		r.now = at
		none[nativeclient.Deliver](t, r.step(nativeclient.TimerFired{Now: at, Timer: nativeclient.Timer{Kind: nativeclient.TimerHost, Context: r.ctx, Mailbox: r.subject}}))
		wantEnd(t, r.retirementAnswer(retire, nil))
	})
}

// A suspension ends the follows and unfollows in progress as the session's end does: the unfollow
// a Handle made is told ErrEnding, so that Handle returns and the suspended session closes, and
// each attempt in flight, a change's or a registration's, goes with a DropChange naming it, so the
// driver sends none of its later bodies. Catches: a suspension that ends only the catch-up attempt,
// so a Handle waiting on its own unfollow keeps the session open for ever and a late part answer
// publishes the change's next body.
func TestASuspensionEndsTheChangesAndRegistrationInFlight(t *testing.T) {
	t.Parallel()
	t.Run("a Handle's unfollow", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		unfollow := one[nativeclient.SendUnfollow](t, r.step(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{originTopic}, HandleTicket: d.Ticket}))
		effects := r.step(nativeclient.Suspend{Now: r.now})
		if drop := one[nativeclient.DropChange](t, effects); drop != (nativeclient.DropChange{Context: r.ctx, Verb: listenerwire.CatchupVerbUnfollow, RequestID: unfollow.Request.RequestID}) {
			t.Fatalf("drop %+v, want the unfollow's attempt %s", drop, unfollow.Request.RequestID)
		}
		if ended := one[nativeclient.TopicsChanged](t, effects); ended.Ticket != 1 || !errors.Is(ended.Err, nativeclient.ErrEnding) {
			t.Fatalf("the unfollow ended as %+v, want ticket 1 with ErrEnding", ended)
		}
		none[nativeclient.Close](t, effects)
		effects = r.host(d.Ticket, nativeclient.HostApplied)
		none[nativeclient.Close](t, effects)
		effects = r.written(one[nativeclient.WritePosition](t, effects).Write)
		none[nativeclient.EndReport](t, effects)
		if c := one[nativeclient.Close](t, effects); c != (nativeclient.Close{}) {
			t.Fatalf("close %+v, want the session's", c)
		}
	})
	t.Run("a registration", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		reg := one[nativeclient.SendRegistration](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx}))
		effects := r.step(nativeclient.Suspend{Now: r.now})
		if drop := one[nativeclient.DropChange](t, effects); drop != (nativeclient.DropChange{Context: r.ctx, Verb: listenerwire.CatchupVerbRegister, RequestID: reg.Request.RequestID}) {
			t.Fatalf("drop %+v, want the registration's attempt %s", drop, reg.Request.RequestID)
		}
		one[nativeclient.Close](t, effects)
	})
}

// An attempt that loses its answer goes again at once under its change id, which takes its place
// in the driver, so its staged bodies go on from the one whose answer was lost: a follow, a
// registration and a retirement, with no DropChange. A follow whose next attempt a challenge holds
// back stays the driver's request, which the service can still answer, so it goes with a
// DropChange, and the session's end then drops nothing more. Catches: an attempt the machine
// forgets while the driver still holds its request, so a late part answer publishes the change's
// next body, also after the change or the session ended; and a retry that drops the attempt it
// replaces, so a staged change sends every part again after one lost answer.
func TestALostAnswerIsDroppedOnlyWhileNoRetryTakesItsPlace(t *testing.T) {
	t.Parallel()
	t.Run("a follow while challenged", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		effects := r.follow(r.ctx, 1, extraTopic)
		follow := one[nativeclient.SendFollow](t, effects)
		lost := r.armedAt(effects, nativeclient.TimerChange)
		tail := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 5, 0))).Request.RequestID
		one[nativeclient.ReportGap](t, r.tailChallengedAs(r.ctx, tail, refusalOf(listenerwire.CatchupRefusalUnknown)))
		timedOut := r.fire(nativeclient.TimerChange, lost)
		none[nativeclient.SendFollow](t, timedOut)
		if drop := one[nativeclient.DropChange](t, timedOut); drop != (nativeclient.DropChange{Context: r.ctx, Verb: listenerwire.CatchupVerbFollow, RequestID: follow.Request.RequestID}) {
			t.Fatalf("drop %+v, want the follow's attempt %s, whose answer was lost while no retry could go", drop, follow.Request.RequestID)
		}
		ended := r.step(nativeclient.EndSession{Now: r.now})
		none[nativeclient.DropChange](t, ended)
		if changed := one[nativeclient.TopicsChanged](t, ended); !errors.Is(changed.Err, nativeclient.ErrEnding) {
			t.Fatalf("the follow ended as %+v, want ErrEnding", changed)
		}
	})
	sameChange := func(t *testing.T, what string, effects []nativeclient.Effect, firstChange, firstID, change, id string) {
		t.Helper()
		none[nativeclient.DropChange](t, effects)
		if change != firstChange || id == firstID {
			t.Fatalf("the %s went again under change %s and request %s, want change %s under a request id other than %s", what, change, id, firstChange, firstID)
		}
	}
	t.Run("a follow", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		effects := r.follow(r.ctx, 1, extraTopic)
		first := one[nativeclient.SendFollow](t, effects).Request
		effects = r.fire(nativeclient.TimerChange, r.armedAt(effects, nativeclient.TimerChange))
		again := one[nativeclient.SendFollow](t, effects).Request
		sameChange(t, "follow", effects, first.Change, first.RequestID, again.Change, again.RequestID)
	})
	t.Run("a registration", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
		first := one[nativeclient.SendRegistration](t, effects).Request
		effects = r.fire(nativeclient.TimerRegistration, r.armedAt(effects, nativeclient.TimerRegistration))
		again := one[nativeclient.SendRegistration](t, effects).Request
		sameChange(t, "registration", effects, first.Change, first.RequestID, again.Change, again.RequestID)
	})
	t.Run("a retirement", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		effects := r.step(nativeclient.EndSession{Now: r.now})
		first := one[nativeclient.SendRetirement](t, effects).Request
		effects = r.fire(nativeclient.TimerRetirement, r.armedAt(effects, nativeclient.TimerRetirement))
		again := one[nativeclient.SendRetirement](t, effects).Request
		sameChange(t, "retirement", effects, first.Change, first.RequestID, again.Change, again.RequestID)
	})
}

// Copy 4's Handle runs. A live frame of identity streamB starts a tail check whose answer names
// streamB, so the context owes a stream_replaced gap: a notice that waits behind the Handle. The
// Handle then makes the unfollow of originTopic, which catch-up refuses retired, and the recheck's
// tail check is challenged retired. The unfollow must complete, so the recovery's report goes to
// the host while that Handle runs, ahead of the queued notice. Catches: a recovery that waits for
// queued notices, which run only once the Handle returns, so the Handle waits on its unfollow and
// the unfollow on the Handle for ever.
func TestARefusedUnfollowInsideHandleReportsAheadOfAQueuedStreamReplaced(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()

	effects := r.live(r.liveCopy(4, 3))
	delivers := all[nativeclient.Deliver](effects)
	if len(delivers) != 1 {
		t.Fatalf("precondition: live copy 4 of a context settled at 3 gave %d Deliver, want one: %s", len(delivers), show(effects))
	}
	deliver := delivers[0]

	effects = r.live(r.liveCopyOf(streamB, 5, 0))
	tails := all[nativeclient.SendTail](effects)
	if len(tails) != 1 {
		t.Fatalf("precondition: a live frame of identity %s during copy 4's Handle sent %d tail checks, want one: %s", streamB, len(tails), show(effects))
	}
	effects = r.tailOK(tails[0].Request.RequestID, streamB, 5)
	if gaps := all[nativeclient.ReportGap](effects); len(gaps) != 0 {
		t.Fatalf("precondition: a gap went to the host while copy 4's Handle runs, want the stream_replaced gap queued behind it: %s", show(effects))
	}
	if v := r.view(); v.Held != streamB || v.MailboxStreamID != streamA {
		t.Fatalf("precondition: view %+v, want identity %s held over a position still bound to %s, so a stream_replaced gap is owed", v, streamB, streamA)
	}

	effects = r.step(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{originTopic}, HandleTicket: deliver.Ticket})
	unfollows := all[nativeclient.SendUnfollow](effects)
	if len(unfollows) != 1 {
		t.Fatalf("precondition: the unfollow copy 4's Handle made sent %d requests, want one: %s", len(unfollows), show(effects))
	}
	ref := refusalOf(listenerwire.CatchupRefusalRetired)
	effects = r.unfollowAnswer(unfollows[0], ref)
	if ended := all[nativeclient.TopicsChanged](effects); len(ended) != 0 {
		t.Fatalf("precondition: the unfollow refused retired ended at once (%+v), want it held for its recheck: %s", ended, show(effects))
	}
	rechecks := all[nativeclient.SendTail](effects)
	if len(rechecks) != 1 {
		t.Fatalf("precondition: the unfollow refused retired sent %d tail checks, want its one recheck: %s", len(rechecks), show(effects))
	}
	b := bindingOf(t, r.ctx, native.ContextChallengeRetired, lostState, r.now)
	b.Retirement.Seq = *ref.RetirementSeq
	key := recordKeyOf(t, b)
	effects = r.challengeTail(r.ctx, rechecks[0].Request.RequestID, b)

	reported := false
	for _, g := range all[nativeclient.ReportGap](effects) {
		if g.Gap.Kind == nativeclient.GapContextRetired && g.Gap.Context == r.ctx && g.Gap.RecordKey == key {
			reported = true
		}
	}
	if !reported {
		t.Fatalf("copy 4's Handle (ticket %d) is still outstanding and its unfollow was refused retired, and the recheck's challenge authorises the recovery's context_retired report to overlap that Handle, but no ReportGap keyed %s went; effects of the challenge: %s", deliver.Ticket, key, show(effects))
	}
}

// A context starts unactivated under streamB, the identity a restore made, at mailbox_seq 20, and
// its connect tail answer names restored_through 10. Its registration was captured under streamA,
// before the restore, so its connect read reads the merged view again from 0: the rebuild_complete
// marker at 12 and the sibling's copy at 13, at or below read_seq 20, pass again with no host call
// and no write. A registration marker of another pair in its read starts the pair check, whose
// answer takes that pair: read_seq 0, mailbox_seq 20 kept, and the merged view read again from 0.
// Rule 15: the reread "activates only at a marker stored above the kept `mailbox_seq`". So the kept
// rebuild_complete marker at 12 activates nothing, and the sibling's copy at 13 after it reaches
// the host. Catches: a reread that activates at the kept rebuild_complete marker at 12, so the
// copies after it are dropped as not in the view and lost.
func TestAPairChangeRereadActivatesOnlyAboveTheKeptMailboxSeq(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(20, 20)(cc)
		cc.Position.MailboxStreamID = streamB
	})
	through := uint64(10)
	read := oneAt[nativeclient.SendCatchup](t, "the connect read", r.tailRestored(r.subscribe(), streamB, 21, &through)).Request
	if read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamB {
		t.Fatalf("precondition: the connect read is %+v, want the merged view from read_seq 0 under %s", read, streamB)
	}
	for _, msg := range []message{
		serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 12, streamB, read.RequestID, 0, nil),
		serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, 13), r.siblingMailbox, 13, streamB, read.RequestID, 12, envelopeBody(t, 13)),
	} {
		effects := r.live(msg)
		none[nativeclient.Deliver](t, effects)
		none[nativeclient.WritePosition](t, effects)
		wantCounts(t, effects, nativeclient.CountNotInView)
	}

	pair := native.ContextRetirementPair{Seq: 6, Stream: registrationStream}
	effects := r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, 21, streamB, read.RequestID, 13, nil))
	if writes := all[nativeclient.WritePosition](effects); len(writes) != 0 {
		t.Fatalf("precondition: the marker of another pair wrote %+v before its pair check answered", writes)
	}
	tail := oneAt[nativeclient.SendTail](t, "the pair check of the marker of another pair", effects).Request.RequestID
	effects = r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 21, TailAt: r.now, Registration: tailRegistrationOf(pair, streamB, r.now)},
	}, RestoredThrough: &through})
	w := oneAt[nativeclient.WritePosition](t, "the pair change's write", effects)
	if p := w.Position; p.Outcome != native.OutcomeRegistered || p.RegistrationSeq != pair.Seq || p.ReadSeq != 0 || p.MailboxSeq != 20 || p.MailboxStreamID != streamB {
		t.Fatalf("precondition: the pair change wrote %+v, want registered at pair %d with read_seq 0 and mailbox_seq 20 kept under %s", p, pair.Seq, streamB)
	}
	reread := oneAt[nativeclient.SendCatchup](t, "the read after the pair change", r.written(w.Write)).Request
	if reread.ReadSeq == nil || *reread.ReadSeq != 0 || reread.MailboxStreamID != streamB {
		t.Fatalf("precondition: the read after the pair change is %+v, want the merged view from read_seq 0 under %s", reread, streamB)
	}
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Fatalf("precondition: the context knows its activation point %d before the reread passed any marker", point)
	}

	effects = r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 12, streamB, reread.RequestID, 0, nil))
	if n := len(all[nativeclient.Deliver](effects)) + len(all[nativeclient.ReportGap](effects)); n != 0 {
		t.Fatalf("precondition: the rebuild_complete marker at 12 made a host call: %s", show(effects))
	}
	if v := r.view(); v.ReadSeq != 12 || v.MailboxSeq != 20 {
		t.Fatalf("precondition: view %+v after the marker at 12, want it passed at read_seq 12 with mailbox_seq 20 kept", v)
	}
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Errorf("the reread from 0 activated the context at %d, the kept rebuild_complete marker at 12, at or below the kept mailbox_seq 20 (restored_through 10)", point)
	}
	marker := oneAt[nativeclient.WritePosition](t, "the write of the marker at 12", effects)
	r.written(marker.Write)

	effects = r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, 13), r.siblingMailbox, 13, streamB, reread.RequestID, 12, envelopeBody(t, 13)))
	delivered := all[nativeclient.Deliver](effects)
	if slices.Contains(counts(effects), nativeclient.CountNotInView) || len(delivered) != 1 || delivered[0].Copy.MailboxSubject != r.siblingMailbox || delivered[0].Copy.MailboxSeq != 13 {
		t.Fatalf("the sibling's copy at 13, after the kept rebuild_complete marker at 12 in the reread the pair change started, did not reach the host (counts %q); effects: %s", counts(effects), show(effects))
	}
}

// A context restarts unactivated under streamB, the identity a restore made, from the record that a
// pair change and part of its reread left: mailbox_seq 20 and read_seq 5, of registrationSeq's
// pair, captured under streamA before the restore. Its connect tail check names restored_through
// 10 for streamB, so its connect read starts from 0, below read_seq 5, and reads the restored
// prefix again. In it, the registration marker of another pair at 8, which the restore kept,
// starts the pair check, whose answer names that pair, captured under streamA too: the context
// takes it with read_seq 0 and mailbox_seq 20 kept, and reads the merged view again from 0. The
// kept marker of that pair at 8 lets the first rebuild_complete above restored_through be the
// point but for rule 15: the reread "activates only at a marker stored above the kept
// `mailbox_seq`". So the rebuild_complete marker at 12, above restored_through and at or below the
// kept 20, activates nothing, and the sibling's copy at 13 after it reaches the host. Catches: a
// floor that bounds only a registration marker, and a pair change that drops the floor, so the
// rebuild_complete marker at 12 activates the reread and the sibling's copy at 13 is dropped as not
// in the view.
func TestAPairChangeToARegistrationCapturedBeforeTheRestoreActivatesOnlyAboveTheKeptMailboxSeq(t *testing.T) {
	t.Parallel()
	const (
		kept    = 20
		cursor  = 5
		marker  = 8
		rebuild = 12
		sibling = 13
	)
	through := uint64(10)
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(kept, cursor)(cc)
		cc.Position.MailboxStreamID = streamB
	})
	read := oneAt[nativeclient.SendCatchup](t, "the connect read", r.tailRestored(r.subscribe(), streamB, kept, &through)).Request
	if read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamB {
		t.Fatalf("precondition: the connect read is %+v, want the merged view from read_seq 0 under %s", read, streamB)
	}
	if v := r.view(); v.ReadSeq != cursor {
		t.Fatalf("precondition: view %+v at the connect read, want read_seq %d kept", v, cursor)
	}

	pair := native.ContextRetirementPair{Seq: 6, Stream: registrationStream}
	check := oneAt[nativeclient.SendTail](t, "the pair check of the kept marker of another pair", r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, marker, streamB, read.RequestID, 0, nil))).Request.RequestID
	effects := r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: check,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: kept, TailAt: r.now, Registration: tailRegistrationOf(pair, streamA, r.now)},
	}, RestoredThrough: &through})
	w := oneAt[nativeclient.WritePosition](t, "the pair change's write", effects)
	if p := w.Position; p.Outcome != native.OutcomeRegistered || p.RegistrationSeq != pair.Seq || p.ReadSeq != 0 || p.MailboxSeq != kept || p.MailboxStreamID != streamB {
		t.Fatalf("precondition: the pair change wrote %+v, want registered at pair %d with read_seq 0 and mailbox_seq %d kept under %s", p, pair.Seq, kept, streamB)
	}
	reread := oneAt[nativeclient.SendCatchup](t, "the read after the pair change", r.written(w.Write)).Request
	if reread.ReadSeq == nil || *reread.ReadSeq != 0 || reread.MailboxStreamID != streamB {
		t.Fatalf("precondition: the read after the pair change is %+v, want the merged view from read_seq 0 under %s", reread, streamB)
	}

	r.accounted(r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, marker, streamB, reread.RequestID, 0, nil)))
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Fatalf("precondition: the new pair's marker at %d, at or below restored_through %d, activated the context at %d", marker, through, point)
	}

	effects = r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, rebuild, streamB, reread.RequestID, marker, nil))
	if v := r.view(); v.ReadSeq != rebuild || v.MailboxSeq != kept {
		t.Fatalf("precondition: view %+v after the marker at %d, want it passed at read_seq %d with mailbox_seq %d kept", v, rebuild, rebuild, kept)
	}
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Errorf("the reread after the pair change to %d/%s, captured under %s before the restore, activated the context at %d, the rebuild_complete marker at %d: it is above restored_through %d but at or below the kept mailbox_seq %d, a marker the context passed under its earlier registration, and the reread activates only at a marker stored above the kept mailbox_seq",
			pair.Seq, pair.Stream, streamA, point, rebuild, through, kept)
	}
	r.accounted(effects)

	effects = r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, sibling), r.siblingMailbox, sibling, streamB, reread.RequestID, rebuild, envelopeBody(t, sibling)))
	delivered := all[nativeclient.Deliver](effects)
	if slices.Contains(counts(effects), nativeclient.CountNotInView) || len(delivered) != 1 || delivered[0].Copy.MailboxSubject != r.siblingMailbox || delivered[0].Copy.MailboxSeq != sibling {
		t.Fatalf("the sibling's copy at %d, after the rebuild_complete marker at %d in the reread the pair change started, did not reach the host (counts %q); effects: %s", sibling, rebuild, counts(effects), show(effects))
	}
}

// A context with no record subscribes; its registration answers under the identity the service
// captured, A, and the first write of the registered position goes. The connect tail check then
// names B, so the machine owes a stream_replaced gap to B. The first write conflicts: the record
// already stored is under B at mailbox_seq and read_seq 20, which the machine takes as the
// confirmed start. That record already holds B, so no replacement to B is owed: the host is shown
// no stream_replaced gap for B, and no position write goes below the confirmed 20, though the host
// answers before the tail check the reconcile sends does (plan line 118: never overwrite its
// position from zero). Catches: a reconcile that keeps the owed replacement, whose host answer
// restarts the view from 0 over the confirmed record.
func TestAFirstWriteThatFindsARecordOfTheReplacingIdentityKeepsItsConfirmedFloor(t *testing.T) {
	t.Parallel()
	const floor = 20
	below := func(effects []nativeclient.Effect) []nativeclient.WritePosition {
		var out []nativeclient.WritePosition
		for _, w := range all[nativeclient.WritePosition](effects) {
			if w.Position.MailboxSeq < floor || w.Position.ReadSeq < floor {
				out = append(out, w)
			}
		}
		return out
	}
	describe := func(ws []nativeclient.WritePosition) string {
		out := ""
		for _, w := range ws {
			out += fmt.Sprintf(" [write %d: mailbox_seq %d, read_seq %d under %s, outcome %v]", w.Write, w.Position.MailboxSeq, w.Position.ReadSeq, w.Position.MailboxStreamID, w.Position.Outcome)
		}
		return out
	}
	r := newRig(t, nil)

	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tails, regs := all[nativeclient.SendTail](effects), all[nativeclient.SendRegistration](effects)
	if len(tails) != 1 || len(regs) != 1 {
		t.Fatalf("precondition: a context with no record subscribed; want one tail check and one registration among: %s", show(effects))
	}
	reg := regs[0].Request
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, registrationSeq, 12, r.now), MailboxStreamID: streamA}})
	firsts := all[nativeclient.WritePosition](effects)
	if len(firsts) != 1 || firsts[0].Position.MailboxStreamID != streamA {
		t.Fatalf("precondition: the registration answered under %s; want one first write of the registered position under it among: %s", streamA, show(effects))
	}
	first := firsts[0]

	effects = r.tailOK(tails[0].Request.RequestID, streamB, 12)
	if v := r.view(); len(all[nativeclient.ReportGap](effects)) != 0 || len(all[nativeclient.WritePosition](effects)) != 0 || v.MailboxStreamID != streamA || v.Held != streamB {
		t.Fatalf("precondition: the connect tail check named %s while the first write under %s is in flight; want no host call and no write yet, the position still under %s and %s held; view %+v, effects: %s", streamB, streamA, streamA, streamB, v, show(effects))
	}

	found := *positionAt(r.ctx, floor, floor)
	found.MailboxStreamID = streamB
	reconciled := r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: first.Write, Position: found})
	if v := r.view(); v.MailboxStreamID != streamB || v.MailboxSeq != floor || v.ReadSeq != floor {
		t.Fatalf("precondition: the first write found the record under %s at (%d, %d); want it taken as the confirmed position; view %+v, effects: %s", streamB, floor, floor, v, show(reconciled))
	}

	var replaced []nativeclient.ReportGap
	for _, g := range all[nativeclient.ReportGap](reconciled) {
		if g.Gap.Kind == native.GapKindStreamReplaced && g.Gap.MailboxStreamID == streamB {
			replaced = append(replaced, g)
		}
	}
	low := below(reconciled)
	var answered []nativeclient.Effect
	if len(replaced) > 0 {
		answered = r.host(replaced[0].Ticket, nativeclient.HostApplied)
		low = append(low, below(answered)...)
	}
	if len(low) > 0 {
		t.Fatalf("the first write found the record under %s at mailbox_seq and read_seq %d and took it as the confirmed position, but the machine still owed the stream_replaced gap to %s: it showed the host %d such gap(s), and on the host's answer it wrote%s, below the confirmed floor %d; effects of PositionFound: %s; effects of the host's answer: %s",
			streamB, floor, streamB, len(replaced), describe(low), floor, show(reconciled), show(answered))
	}
	if len(replaced) > 0 {
		t.Fatalf("the first write found the record under %s at mailbox_seq and read_seq %d and took it as the confirmed position, but the host was still shown %d stream_replaced gap(s) to %s, the identity that confirmed record already holds; effects of PositionFound: %s; effects of the host's answer: %s",
			streamB, floor, len(replaced), streamB, show(reconciled), show(answered))
	}
}

// A context with no record subscribes; its registration answers under identity A with pair Q
// (registrationSeq), and the first write of the registered position goes. The connect tail check
// names B. The first write conflicts: the record already stored is under B at mailbox_seq and
// read_seq 20, of another pair P (registration_seq 3). The machine takes that record with the pair
// Q in force, so the position's pair is not the record's, and rule 15 applies: "a changed pair
// starts it again at 0", with no position carried across unrelated pairs (plan line 118). Before
// its merged view is read, a registered write of Q with read_seq 0 keeps mailbox_seq 20, and the
// read starts again from read_seq 0. Catches: a reconcile of another identity that copies Q into
// the position and keeps P's read cursor with no write, so the read under Q starts at 21 and skips
// the copies below it that Q's topics admit.
func TestAFirstWriteThatMeetsAnotherIdentityAndAnotherPairReadsItsMergedViewAgainFromZero(t *testing.T) {
	t.Parallel()
	const (
		floor     = 20
		storedSeq = 3
	)
	describe := func(ws []nativeclient.WritePosition) string {
		if len(ws) == 0 {
			return " none"
		}
		out := ""
		for _, w := range ws {
			out += fmt.Sprintf(" [write %d: outcome %v, pair (%d, %s), mailbox_seq %d, read_seq %d under %s]", w.Write, w.Position.Outcome, w.Position.RegistrationSeq, w.Position.RegistrationStream, w.Position.MailboxSeq, w.Position.ReadSeq, w.Position.MailboxStreamID)
		}
		return out
	}
	cursor := func(p *uint64) string {
		if p == nil {
			return "none"
		}
		return fmt.Sprint(*p)
	}
	r := newRig(t, nil)

	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tails, regs := all[nativeclient.SendTail](effects), all[nativeclient.SendRegistration](effects)
	if len(tails) != 1 || len(regs) != 1 {
		t.Fatalf("precondition: a context with no record subscribed; want one tail check and one registration among: %s", show(effects))
	}
	reg := regs[0].Request
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, registrationSeq, 12, r.now), MailboxStreamID: streamA}})
	firsts := all[nativeclient.WritePosition](effects)
	if len(firsts) != 1 || firsts[0].Position.MailboxStreamID != streamA || firsts[0].Position.Outcome != native.OutcomeRegistered || firsts[0].Position.RegistrationSeq != registrationSeq || firsts[0].Position.RegistrationStream != registrationStream {
		t.Fatalf("precondition: the registration answered under %s with pair (%d, %s); want one first write, registered, of that pair under %s among: %s", streamA, registrationSeq, registrationStream, streamA, show(effects))
	}
	first := firsts[0]

	effects = r.tailOK(tails[0].Request.RequestID, streamB, 12)
	if v := r.view(); len(all[nativeclient.WritePosition](effects)) != 0 || v.MailboxStreamID != streamA || v.Held != streamB {
		t.Fatalf("precondition: the connect tail check named %s while the first write under %s is in flight; want no write yet, the position still under %s and %s held; view %+v, effects: %s", streamB, streamA, streamA, streamB, v, show(effects))
	}

	found := *positionAt(r.ctx, floor, floor)
	found.MailboxStreamID = streamB
	found.RegistrationSeq = storedSeq
	reconciled := r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: first.Write, Position: found})
	if v := r.view(); v.MailboxStreamID != streamB || v.MailboxSeq != floor || v.RegistrationSeq != registrationSeq || v.RegistrationStream != registrationStream {
		t.Fatalf("precondition: the first write found the record under %s at mailbox_seq %d of pair (%d, %s); want it taken as the confirmed position under %s at mailbox_seq %d with the registration in force (%d, %s); view %+v, effects: %s",
			streamB, floor, storedSeq, registrationStream, streamB, floor, registrationSeq, registrationStream, v, show(reconciled))
	}
	checks := all[nativeclient.SendTail](reconciled)
	if len(checks) != 1 {
		t.Fatalf("precondition: the found record holds %s, not the registration's %s; want one identity tail check among: %s", streamB, streamA, show(reconciled))
	}

	seen := append([]nativeclient.Effect(nil), reconciled...)
	effects = r.tailOK(checks[0].Request.RequestID, streamB, floor)
	seen = append(seen, effects...)
	if v := r.view(); v.Held != streamB || v.MailboxStreamID != streamB {
		t.Fatalf("precondition: the identity tail check named %s, the found record's identity; want it held, with the position under it; view %+v, effects: %s", streamB, v, show(effects))
	}
	pending := all[nativeclient.WritePosition](seen)
	for n := 0; len(pending) > 0; n++ {
		if n == 8 {
			t.Fatalf("precondition: the position writes after PositionFound did not settle within 8 confirmations:%s", describe(all[nativeclient.WritePosition](seen)))
		}
		effects = r.written(pending[0].Write)
		seen = append(seen, effects...)
		pending = append(pending[1:], all[nativeclient.WritePosition](effects)...)
	}

	var before []nativeclient.WritePosition
	var read *nativeclient.SendCatchup
	for _, e := range seen {
		if s, ok := e.(nativeclient.SendCatchup); ok {
			read = &s
			break
		}
		if w, ok := e.(nativeclient.WritePosition); ok {
			before = append(before, w)
		}
	}
	v := r.view()
	if read == nil {
		t.Fatalf("the first write found the record under %s at read_seq %d of pair (%d, %s), and the position took the registration in force (%d, %s), a changed pair; but no catch-up read went once the identity tail check and every position write were answered (rule 15: the library reads its merged view again from 0); writes since PositionFound:%s; view %+v; effects: %s",
			streamB, floor, storedSeq, registrationStream, registrationSeq, registrationStream, describe(before), v, show(seen))
	}
	req := read.Request
	if req.MailboxSeq != nil || req.ReadSeq == nil || *req.ReadSeq != 0 || req.MailboxStreamID != streamB {
		t.Errorf("the first write found the record under %s at read_seq %d of pair (%d, %s), and the position took the registration in force (%d, %s), a changed pair; but the next catch-up read is mailbox_seq %s, read_seq %s under %q, though the found record's read cursor %d is of pair P, not the pair in force. Want the merged view under %s read again from read_seq 0 (rule 15 and v80: \"a changed pair starts it again at 0\"; plan line 118: no position carried across unrelated pairs); writes since PositionFound:%s; view %+v",
			streamB, floor, storedSeq, registrationStream, registrationSeq, registrationStream, cursor(req.MailboxSeq), cursor(req.ReadSeq), req.MailboxStreamID, floor, streamB, describe(before), v)
	}
	reset := false
	for _, w := range before {
		p := w.Position
		if p.Outcome == native.OutcomeRegistered && p.RegistrationSeq == registrationSeq && p.RegistrationStream == registrationStream && p.ReadSeq == 0 && p.MailboxStreamID == streamB && p.MailboxSeq == floor {
			reset = true
		}
	}
	if !reset {
		t.Errorf("the first write found the record under %s at read_seq %d of pair (%d, %s), and the position took the registration in force (%d, %s), a changed pair; but no registered write of (%d, %s) with read_seq 0 and the kept mailbox_seq %d under %s went before the read (rule 15: the library \"writes registered with that pair, that watermark and read_seq 0\" and keeps mailbox_seq); writes since PositionFound:%s; view %+v",
			streamB, floor, storedSeq, registrationStream, registrationSeq, registrationStream, registrationSeq, registrationStream, floor, streamB, describe(before), v)
	}
}

// An inherited read tells the host the withheld items it passed once, at its one end: when its
// page is done, and when a lost connection cuts it. Catches: an end of the inherited read that
// leaves its count untold, or tells it twice.
func TestAnInheritedReadTellsItsWithheldCountOnceAtItsEnd(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"done", "cut"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(10))
			req := inheritedOffer(r).Request.Request
			p := inheritedMailbox(t, r, "predecessor")
			none[nativeclient.WithheldCopies](t, r.live(inheritedWithheld(t, req, p, 20, 0)))
			none[nativeclient.WithheldCopies](t, r.live(r.catchCopy(req, p, 30, 20)))
			effects := inheritedResult(r, req, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, "")
			none[nativeclient.WithheldCopies](t, effects)
			d := one[nativeclient.Deliver](t, effects)
			if d.Copy.MailboxSeq != 30 {
				t.Fatalf("precondition: the host was given %+v, want the copy at 30 after the withheld item at 20", d.Copy)
			}
			switch end {
			case "done":
				effects = r.host(d.Ticket, nativeclient.HostApplied)
			case "cut":
				effects = r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			}
			if told := one[nativeclient.WithheldCopies](t, effects); told.Count != 1 {
				t.Fatalf("withheld %+v, want the inherited read's one", told)
			}
			if end == "cut" {
				none[nativeclient.WithheldCopies](t, r.host(d.Ticket, nativeclient.HostApplied))
			}
		})
	}
}

func inheritedWithheld(t *testing.T, request, mailbox string, seq, last uint64) message {
	t.Helper()
	h, err := native.BuildServiceFrame(native.ServiceFrame{Kind: native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: mailbox, Sequence: seq, StoredAt: storedAt(seq), Headers: copyHeader(t, mailbox, streamA, seq)},
		ReadStreamID: streamA, RequestID: request, LastSequence: last, Withheld: true})
	if err != nil {
		t.Fatal(err)
	}
	return message{header: h.Map()}
}

// A context that starts activated with no record learns restored_through 10 under its own
// identity: from its connect tail check, answered before its first write finds a record at
// mailbox_seq 0, which takes the start's activation, or only from the tail of a later pair check,
// once that activation is known. The pair change reads the merged view again from 0 with
// mailbox_seq 0 kept, and the new pair, captured under streamA before the restore, has its
// registration marker at 8, one the restore kept: it activates nothing, the sibling's copy at 9
// after it reaches the host, and a rebuild_complete marker above 10 activates the context.
// Catches: a found record's activation that drops the restore boundary the start knew, and an
// activated context that drops the boundary its pair check's tail names, so a kept marker
// activates the reread and the sibling's copy after it is dropped as not in the view.
func TestAStartActivatedBeforeItsFirstWriteKeepsItsRestoreBound(t *testing.T) {
	t.Parallel()
	for _, learned := range []string{"tail before position", "pair check"} {
		t.Run(learned, func(t *testing.T) {
			t.Parallel()
			r, tail, w := startedWithNoRecord(t, true)
			through := uint64(10)
			found := nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: r.foundRecord()}
			var effects []nativeclient.Effect
			switch learned {
			case "tail before position":
				none[nativeclient.SendCatchup](t, r.tailRestored(tail, streamB, 12, &through))
				effects = r.step(found)
			case "pair check":
				none[nativeclient.SendCatchup](t, r.step(found))
				effects = r.tailOK(tail, streamB, 12)
			}
			read := oneAt[nativeclient.SendCatchup](t, "the connect read", effects).Request.RequestID
			if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 0 {
				t.Fatalf("precondition: activation %d, %t; want the start's activation at 0", point, known)
			}

			pair := native.ContextRetirementPair{Seq: 6, Stream: registrationStream}
			pairCheck := oneAt[nativeclient.SendTail](t, "the pair check of the marker of another pair", r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, 8, streamB, read, 0, nil))).Request.RequestID
			answer := nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
				RequestID: pairCheck,
				Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 12, TailAt: r.now, Registration: tailRegistrationOf(pair, streamA, r.now)},
			}}
			if learned == "pair check" {
				answer.RestoredThrough = &through
			}
			effects = r.step(answer)
			reread := oneAt[nativeclient.SendCatchup](t, "the read after the pair change", r.written(oneAt[nativeclient.WritePosition](t, "the pair change's write", effects).Write)).Request
			if reread.ReadSeq == nil || *reread.ReadSeq != 0 {
				t.Fatalf("precondition: the read after the pair change is %+v, want the merged view from read_seq 0", reread)
			}

			effects = r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, 8, streamB, reread.RequestID, 0, nil))
			if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
				t.Fatalf("the new pair's registration marker at 8, at or below restored_through 10, activated the context at %d", point)
			}
			r.written(oneAt[nativeclient.WritePosition](t, "the write of the marker at 8", effects).Write)
			effects = r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, 9), r.siblingMailbox, 9, streamB, reread.RequestID, 8, envelopeBody(t, 9)))
			delivered := all[nativeclient.Deliver](effects)
			if slices.Contains(counts(effects), nativeclient.CountNotInView) || len(delivered) != 1 || delivered[0].Copy.MailboxSubject != r.siblingMailbox || delivered[0].Copy.MailboxSeq != 9 {
				t.Fatalf("the sibling's copy at 9, after the kept marker at 8 in the reread the pair change started, did not reach the host (counts %q); effects: %s", counts(effects), show(effects))
			}
			r.handled(effects)
			r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 11, streamB, reread.RequestID, 9, nil))
			if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 11 {
				t.Fatalf("activation %d, %t; want the rebuild_complete marker at 11, above restored_through 10", point, known)
			}
		})
	}
}

// A context that starts activated with no record has its registration answer under streamB, and
// the first write of the registered position goes. That write's PositionFound, a record at (0, 0)
// of the position's pair, comes before the answer of the connect tail check, which names
// restored_through 10: two separate answers that nothing orders. A registration marker of another
// pair then starts the pair check, whose answer takes that pair, captured under streamA before the
// restore, and the merged view is read again from 0 with mailbox_seq 0 kept. A kept marker
// activates no context, and a context that started activated keeps a known restore bound: the new
// pair's registration marker at 8, which the restore kept, activates nothing, the sibling's copy at
// 9 after it reaches the host, and the rebuild_complete marker at 11, above restored_through, is
// the activation point. The pair check's answer names no restored_through in one case and names it
// again in the other, as catch-up does on every tail of a restored identity. Catches: an activated
// context that drops the restored_through a tail names under its own identity, so after the pair
// change the kept marker activates the context and the sibling's copy is dropped as not in the
// view.
func TestAPositionFoundBeforeTheConnectTailKeepsTheRestoreBound(t *testing.T) {
	t.Parallel()
	for _, again := range []bool{false, true} {
		name := "the pair check names no restored_through"
		if again {
			name = "the pair check names restored_through again"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, tail, w := startedWithNoRecord(t, true)
			through := uint64(10)

			effects := r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: r.foundRecord()})
			if reads := all[nativeclient.SendCatchup](effects); len(reads) != 0 {
				t.Fatalf("precondition: the first write found the record before the connect tail check answered, and a read went before the context held an identity: %s", show(effects))
			}
			if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 0 {
				t.Fatalf("precondition: activation %d, %t after the first write found the record; want the start's activation at 0", point, known)
			}
			if v := r.view(); v.MailboxStreamID != streamB || v.MailboxSeq != 0 || v.ReadSeq != 0 || v.RegistrationSeq != registrationSeq {
				t.Fatalf("precondition: view %+v after the first write found the record; want (0, 0) of pair %d under %s", v, registrationSeq, streamB)
			}

			read := oneAt[nativeclient.SendCatchup](t, "the connect read after the connect tail check named restored_through 10", r.tailRestored(tail, streamB, 12, &through)).Request.RequestID
			if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 0 {
				t.Fatalf("precondition: activation %d, %t after the connect tail check; want the start's activation at 0 kept", point, known)
			}
			if v := r.view(); v.Held != streamB || v.MailboxStreamID != streamB {
				t.Fatalf("precondition: view %+v after the connect tail check; want %s held and the position under it", v, streamB)
			}

			pair := native.ContextRetirementPair{Seq: 6, Stream: registrationStream}
			check := oneAt[nativeclient.SendTail](t, "the pair check of the marker of another pair", r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, 8, streamB, read, 0, nil))).Request.RequestID
			answer := nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
				RequestID: check,
				Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 12, TailAt: r.now, Registration: tailRegistrationOf(pair, streamA, r.now)},
			}}
			if again {
				answer.RestoredThrough = &through
			}
			pw := oneAt[nativeclient.WritePosition](t, "the pair change's write", r.step(answer))
			if p := pw.Position; p.Outcome != native.OutcomeRegistered || p.RegistrationSeq != pair.Seq || p.ReadSeq != 0 || p.MailboxSeq != 0 || p.MailboxStreamID != streamB {
				t.Fatalf("precondition: the pair change wrote %+v; want registered at pair %d with read_seq 0 and mailbox_seq 0 kept under %s", p, pair.Seq, streamB)
			}
			reread := oneAt[nativeclient.SendCatchup](t, "the read after the pair change", r.written(pw.Write)).Request
			if reread.ReadSeq == nil || *reread.ReadSeq != 0 || reread.MailboxStreamID != streamB {
				t.Fatalf("precondition: the read after the pair change is %+v; want the merged view from read_seq 0 under %s", reread, streamB)
			}
			if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
				t.Fatalf("precondition: the context knows its activation point %d after the pair change, before the reread passed any marker", point)
			}

			effects = r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, 8, streamB, reread.RequestID, 0, nil))
			if n := len(all[nativeclient.Deliver](effects)) + len(all[nativeclient.ReportGap](effects)); n != 0 {
				t.Fatalf("precondition: the marker at 8 made a host call: %s", show(effects))
			}
			if v := r.view(); v.ReadSeq != 8 || v.MailboxSeq != 8 {
				t.Fatalf("precondition: view %+v after the marker at 8; want it passed at read_seq and mailbox_seq 8", v)
			}
			if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
				t.Errorf("restore boundary lost: the first write's PositionFound came before the connect tail check that named restored_through 10 for %s, and after the pair change the new pair's registration marker at 8, which the restore kept, activated the context at %d; a kept marker activates no context, so no point at or below restored_through 10 may be known", streamB, point)
			}
			r.written(oneAt[nativeclient.WritePosition](t, "the write of the marker at 8", effects).Write)

			effects = r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, 9), r.siblingMailbox, 9, streamB, reread.RequestID, 8, envelopeBody(t, 9)))
			if gaps := all[nativeclient.ReportGap](effects); len(gaps) == 1 && gaps[0].Gap.Kind == native.GapKindRetention {
				effects = r.host(gaps[0].Ticket, nativeclient.HostApplied)
			}
			delivered := all[nativeclient.Deliver](effects)
			if slices.Contains(counts(effects), nativeclient.CountNotInView) || len(delivered) != 1 || delivered[0].Copy.MailboxSubject != r.siblingMailbox || delivered[0].Copy.MailboxSeq != 9 {
				t.Fatalf("restore boundary lost: the sibling's copy at 9, below restored_through 10 in the reread the pair change started, did not reach the host (counts %q): with the PositionFound before the connect tail answer the context dropped restored_through 10, a kept marker activated it, and the copy was dropped as not in the view; effects: %s", counts(effects), show(effects))
			}
			r.written(oneAt[nativeclient.WritePosition](t, "the write of the sibling's copy at 9", r.host(delivered[0].Ticket, nativeclient.HostApplied)).Write)

			r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 11, streamB, reread.RequestID, 9, nil))
			if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 11 {
				t.Fatalf("activation %d, %t; want the rebuild_complete marker at 11, the first marker above restored_through 10", point, known)
			}
		})
	}
}

// O starts activated at mailbox_seq and read_seq 11 under streamB, the identity a restore made, and
// its connect tail check names restored_through 10 for streamB, as catch-up does on every tail of a
// restored identity. O's heartbeat tail check then meets a lost head; the host applies O's report,
// and Q, the registration that acknowledges the head, commits under streamB at a new pair.
// Admitting Q takes that pair: read_seq 0, mailbox_seq 11 kept, and the merged view read again
// from 0. Fan-out stores Q's marker after Q, so above restored_through, and a context's activation
// point is its registration marker in force when that marker is stored above restored_through. So
// the old rebuild_complete marker at 12, which the live republish missed, activates nothing, the
// sibling's copy at 13 reaches the host, and Q's marker at 14 is the activation point. Catches: a
// rebuild_complete marker above restored_through that activates a context whose registration
// marker in force is stored above it, so the sibling's copy after it is dropped as not in the view.
func TestAnOldRebuildCompleteBelowAFreshRegistrationsMarkerActivatesNothing(t *testing.T) {
	t.Parallel()
	const (
		kept    = 11
		rebuild = 12
		sibling = 13
		marker  = 14
		qSeq    = 9
	)
	through := uint64(10)
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		activatedAt(kept)(cc)
		cc.Position.MailboxStreamID = streamB
	})

	read := oneAt[nativeclient.SendCatchup](t, "the connect read", r.tailRestored(r.subscribe(), streamB, kept, &through)).Request
	if read.MailboxSeq == nil || *read.MailboxSeq != kept || read.ReadSeq != nil {
		t.Fatalf("precondition: the connect read is %+v; want O's own mailbox from mailbox_seq %d", read, kept)
	}
	effects := r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: read.RequestID,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamB, TailSeq: kept, TailAt: r.now, LastFrameSeq: kept},
	}})
	if v := r.view(); v.Reading || !v.Activated || v.Held != streamB || len(all[nativeclient.WritePosition](effects)) != 0 {
		t.Fatalf("precondition: view %+v after the connect read found nothing above %d; want O activated and idle under %s with no write: %s", v, kept, streamB, show(effects))
	}

	tail := oneAt[nativeclient.SendTail](t, "O's heartbeat tail check", r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))).Request.RequestID
	head := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now)
	report := oneAt[nativeclient.ReportGap](t, "O's report of the lost head", r.challengeTail(r.ctx, tail, head))
	if g := report.Gap; g.Kind != nativeclient.GapContextUnknown || g.RecordKey != recordKeyOf(t, head) {
		t.Fatalf("precondition: O's report is %+v; want context_unknown keyed by the lost head's challenge", g)
	}
	reg := oneAt[nativeclient.SendRegistration](t, "Q, the registration that acknowledges the lost head", r.host(report.Ticket, nativeclient.HostApplied)).Request

	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx,
		RequestID: reg.RequestID,
		Result:    &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, qSeq, kept, r.now), MailboxStreamID: streamB, AccountedSeq: kept, AccountedAt: r.now},
	})
	w := oneAt[nativeclient.WritePosition](t, "Q's registered write", effects)
	if p := w.Position; p.Outcome != native.OutcomeRegistered || p.RegistrationSeq != qSeq || p.RegistrationStream != registrationStream || p.ReadSeq != 0 || p.MailboxSeq != kept || p.MailboxStreamID != streamB {
		t.Fatalf("precondition: Q's admission wrote %+v; want registered at pair %d with read_seq 0 and mailbox_seq %d kept under %s", p, qSeq, kept, streamB)
	}
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Fatalf("precondition: O knows its activation point %d after Q's pair change, before the reread passed any marker", point)
	}
	reread := oneAt[nativeclient.SendCatchup](t, "the reread after Q's pair change", r.written(w.Write)).Request
	if reread.ReadSeq == nil || *reread.ReadSeq != 0 || reread.MailboxStreamID != streamB {
		t.Fatalf("precondition: the read after Q's pair change is %+v; want the merged view from read_seq 0 under %s", reread, streamB)
	}

	effects = r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, rebuild, streamB, reread.RequestID, 0, nil))
	if n := len(all[nativeclient.Deliver](effects)) + len(all[nativeclient.ReportGap](effects)); n != 0 {
		t.Fatalf("precondition: the rebuild_complete marker at %d made a host call: %s", rebuild, show(effects))
	}
	if v := r.view(); v.ReadSeq != rebuild || v.MailboxSeq != rebuild {
		t.Fatalf("precondition: view %+v after the marker at %d; want it passed at read_seq and mailbox_seq %d", v, rebuild, rebuild)
	}
	r.written(oneAt[nativeclient.WritePosition](t, "the write of the marker at 12", effects).Write)
	at12, known12 := nativeclient.ActivationPoint(r.m, r.ctx)

	effects = r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, sibling), r.siblingMailbox, sibling, streamB, reread.RequestID, rebuild, envelopeBody(t, sibling)))
	delivered := all[nativeclient.Deliver](effects)
	if slices.Contains(counts(effects), nativeclient.CountNotInView) || len(delivered) != 1 || delivered[0].Copy.MailboxSubject != r.siblingMailbox || delivered[0].Copy.MailboxSeq != sibling {
		t.Errorf("sibling copy lost: O's record under %s held restored_through %d from its connect tail after O activated; Q, admitted after O's lost head was reported, took pair %d with mailbox_seq %d kept, and in the reread from 0 the old rebuild_complete marker at %d left the activation point at %d (known %t), so the sibling's copy at %d did not reach the host (counts %q). The point is the registration marker in force when it is stored above restored_through, and Q's marker is stored after Q, above the boundary, so no rebuild_complete activates this reread; effects: %s",
			streamB, through, qSeq, kept, rebuild, at12, known12, sibling, counts(effects), show(effects))
	} else {
		r.written(oneAt[nativeclient.WritePosition](t, "the write of the sibling's copy at 13", r.host(delivered[0].Ticket, nativeclient.HostApplied)).Write)
	}

	r.live(serviceFrame(t, registrationMarkerHeader(streamB, qSeq), r.mailbox, marker, streamB, reread.RequestID, sibling, nil))
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != marker {
		t.Errorf("activation %d, %t after Q's registration marker at %d; want %d: Q's marker is stored above restored_through %d, so it is the activation point, and the old rebuild_complete marker at %d activates nothing",
			point, known, marker, marker, through, rebuild)
	}
}

// A context with no record learns restored_through 10 for streamB from its connect tail check, and
// its registration then commits under streamB with the stream's tail at 12: fan-out stores the
// registration's marker after that, above restored_through, so that marker is the activation
// point. In the merged view read from 0, the rebuild_complete marker at 3, which the restore kept,
// activates nothing and says nothing of where the registration's marker is; the sibling's copies at
// 11 and 13 reach the host on both sides of the rebuild_complete marker at 12, which activates
// nothing, and the registration's marker at 14 activates the context. Catches: a kept marker other
// than the registration's own taken as proof that the restore kept the registration's marker, so
// the rebuild_complete marker at 12 activates and the sibling's copy at 13 is dropped as not in
// the view.
func TestAKeptRebuildCompleteLeavesAFreshRegistrationsMarkerTheActivationPoint(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tail := oneAt[nativeclient.SendTail](t, "the connect tail check", effects).Request.RequestID
	reg := oneAt[nativeclient.SendRegistration](t, "the registration", effects).Request
	through := uint64(10)
	none[nativeclient.SendCatchup](t, r.tailRestored(tail, streamB, 12, &through))
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, registrationSeq, 12, r.now), MailboxStreamID: streamB}})
	read := oneAt[nativeclient.SendCatchup](t, "the read after the registration's write", r.written(oneAt[nativeclient.WritePosition](t, "the registration's write", effects).Write)).Request.RequestID
	r.restoredMarker(read, rebuildMarkerHeader(streamB), 3, 0, false)
	r.restoredSibling(read, 11, 3)
	r.restoredMarker(read, rebuildMarkerHeader(streamB), 12, 11, false)
	r.restoredSibling(read, 13, 12)
	r.restoredMarker(read, registrationMarkerHeader(streamB, registrationSeq), 14, 13, true)
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 14 {
		t.Fatalf("activation %d, %t; want the registration's marker at 14, stored above restored_through 10", point, known)
	}
}

// A session restarts after Q's registered write is durable and before its reread: the context
// starts unactivated from (streamB, Q's pair, mailbox_seq 11, read_seq 0), where streamB is the
// identity a restore made. Its connect tail check names restored_through 10 for streamB and Q's
// triple, captured under streamB, so Q committed after the restore and fan-out stored Q's marker
// above restored_through: that marker is the activation point. In the read from 0, the old
// rebuild_complete marker at 12 activates nothing, the sibling's copy at 13 reaches the host, and
// Q's marker at 14 activates the context. Catches: an activation that learns where a fresh
// registration's marker is only from a commit answer of this run, so after the restart the
// rebuild_complete marker at 12 activates and the sibling's copy at 13 is dropped as not in the
// view.
func TestARestartBeforeTheRereadLeavesAFreshRegistrationsMarkerTheActivationPoint(t *testing.T) {
	t.Parallel()
	q := native.ContextRetirementPair{Seq: 9, Stream: registrationStream}
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(11, 0)(cc)
		cc.Position.MailboxStreamID, cc.Position.RegistrationSeq = streamB, q.Seq
	})
	r.registrations[r.ctx] = tailRegistrationOf(q, streamB, r.now)
	through := uint64(10)
	read := oneAt[nativeclient.SendCatchup](t, "the connect read", r.tailRestored(r.subscribe(), streamB, 14, &through)).Request.RequestID
	r.restoredMarker(read, rebuildMarkerHeader(streamB), 12, 0, false)
	r.restoredSibling(read, 13, 12)
	r.restoredMarker(read, registrationMarkerHeader(streamB, q.Seq), 14, 13, true)
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 14 {
		t.Fatalf("activation %d, %t; want Q's marker at 14, stored above restored_through 10", point, known)
	}
}

// A context starts unactivated under streamB, the identity a restore made, at (0, 0) of pair P,
// while catch-up holds Q in force: Q committed under streamB and its registered write was lost. Its
// connect tail check names restored_through 10 for streamB. A kept registration marker of another
// pair at 5 starts the pair check, whose answer names Q captured under streamB, so the context
// takes Q and reads its merged view again from 0. Q committed after the restore, so its marker is
// stored above restored_through and is the activation point: the kept marker at 5, checked again,
// activates nothing, nor does the rebuild_complete marker at 12, the sibling's copy at 13 reaches
// the host, and Q's marker at 14 activates the context. Catches: a pair check that takes Q without
// the triple its answer names, so the rebuild_complete marker at 12 activates and the sibling's
// copy at 13 is dropped as not in the view.
func TestAPairCheckThatTakesAFreshRegistrationLeavesItsMarkerTheActivationPoint(t *testing.T) {
	t.Parallel()
	q := native.ContextRetirementPair{Seq: 9, Stream: registrationStream}
	r := restoredStart(t)
	kept := func(read string) message {
		return serviceFrame(t, registrationMarkerHeader(streamB, 6), r.mailbox, 5, streamB, read, 0, nil)
	}
	r.registrations[r.ctx] = tailRegistrationOf(q, streamB, r.now)
	through := uint64(10)
	read := oneAt[nativeclient.SendCatchup](t, "the connect read", r.tailRestored(r.subscribe(), streamB, 14, &through)).Request.RequestID
	w := oneAt[nativeclient.WritePosition](t, "Q's registered write", r.inForce(r.live(kept(read)), q, 0, time.Time{}))
	reread := oneAt[nativeclient.SendCatchup](t, "the reread under Q", r.written(w.Write)).Request.RequestID
	r.accounted(r.inForce(r.live(kept(reread)), q, 0, time.Time{}))
	r.restoredMarker(reread, rebuildMarkerHeader(streamB), 12, 5, false)
	r.restoredSibling(reread, 13, 12)
	r.restoredMarker(reread, registrationMarkerHeader(streamB, q.Seq), 14, 13, true)
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 14 {
		t.Fatalf("activation %d, %t; want Q's marker at 14, stored above restored_through 10", point, known)
	}
}

// A context starts unactivated under streamB, the identity a restore made, at the position (0, 0)
// of registrationSeq's pair, captured under streamA before the restore, and its connect tail check
// names restored_through 10. Its merged read passes the registration marker in force at 5, which
// the restore kept and so activates nothing, and the sibling's copy at 11, and ends there. Its
// heartbeat tail check then meets a lost head; the host applies the context's report, and catch-up
// refuses the registration that acknowledges the head registration_moved, since the registration
// in force is registered at the same pair and commits nothing, so fan-out stores no new
// registration marker. The tail check the refusal sends at once names that registration in force,
// under its change id and its triple, and the context takes it as its registration. That triple's
// identity, streamA, is not the one the context holds, so a tail check names streamB and
// restored_through 10 again before the read. The registration marker in force is still the one at
// 5, at or below restored_through, so the activation point is the first rebuild_complete marker
// above restored_through: the rebuild_complete marker at 12 in the read the admission starts
// activates the context, and the context's own copy at 13 after it reaches the host. Catches: an
// admission that owes a fresh registration marker above the restore boundary for a registration
// whose pair is unchanged, so no rebuild_complete marker activates the context and it waits for a
// marker fan-out never writes; and one that takes registration_moved as a wait.
func TestASamePairRegistrationAfterARestoreLeavesTheFirstRebuildCompleteTheActivationPoint(t *testing.T) {
	t.Parallel()
	const (
		kept    = 5
		sibling = 11
		rebuild = 12
		own     = 13
	)
	through := uint64(10)
	r := restoredStart(t)

	read := oneAt[nativeclient.SendCatchup](t, "the connect read", r.tailRestored(r.subscribe(), streamB, sibling, &through)).Request
	if read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxSeq != nil || read.MailboxStreamID != streamB {
		t.Fatalf("precondition: the connect read is %+v; want the merged view from read_seq 0 under %s", read, streamB)
	}
	r.restoredMarker(read.RequestID, registrationMarkerHeader(streamB, registrationSeq), kept, 0, false)
	r.restoredSibling(read.RequestID, sibling, kept)
	effects := r.step(nativeclient.CatchupAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: read.RequestID,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamB, TailSeq: sibling, TailAt: r.now, LastFrameSeq: sibling},
	}})
	if v := r.view(); v.Reading || v.Activated || v.ReadSeq != sibling || v.MailboxSeq != kept {
		t.Fatalf("precondition: view %+v after the connect read ended at %d; want no read, not activated, read_seq %d and mailbox_seq %d: %s", v, sibling, sibling, kept, show(effects))
	}
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Fatalf("precondition: the context knows its activation point %d after the connect read; the kept marker at %d is at or below restored_through %d", point, kept, through)
	}

	tail := oneAt[nativeclient.SendTail](t, "the heartbeat tail check", r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))).Request.RequestID
	head := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now)
	effects = r.challengeTail(r.ctx, tail, head)
	if regs := all[nativeclient.SendRegistration](effects); len(regs) != 0 {
		t.Fatalf("precondition: the context registered before the host took its report of the lost head: %s", show(effects))
	}
	report := oneAt[nativeclient.ReportGap](t, "the report of the lost head", effects)
	if g := report.Gap; g.Kind != nativeclient.GapContextUnknown || g.RecordKey != recordKeyOf(t, head) {
		t.Fatalf("precondition: the report is %+v; want context_unknown keyed by the lost head's challenge", g)
	}
	reg := oneAt[nativeclient.SendRegistration](t, "the registration that acknowledges the lost head", r.host(report.Ticket, nativeclient.HostApplied)).Request
	if reg.Acknowledges == nil {
		t.Fatalf("precondition: registration %+v; want the one that acknowledges the lost head", reg)
	}

	moved := oneAt[nativeclient.SendTail](t, "the tail check registration_moved sends", r.movedRegistration(r.ctx, reg)).Request.RequestID
	effects = r.tailRestored(moved, streamB, sibling, &through)
	if ws := all[nativeclient.WritePosition](effects); len(ws) != 0 {
		t.Fatalf("precondition: the registration in force at the same pair that the tail check named wrote %+v; want no write: %s", ws, show(effects))
	}
	if v := r.view(); !v.Registered || v.Activated || v.RegistrationSeq != registrationSeq || v.RegistrationStream != registrationStream || v.ReadSeq != sibling || v.MailboxSeq != kept || v.MailboxStreamID != streamB {
		t.Fatalf("precondition: view %+v after the tail check named the registration in force at pair (%d, %s); want it registered, not activated, the pair kept with read_seq %d and mailbox_seq %d under %s", v, registrationSeq, registrationStream, sibling, kept, streamB)
	}
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Fatalf("precondition: the context knows its activation point %d after the same-pair registration, before its read passed any marker above restored_through %d", point, through)
	}
	check := oneAt[nativeclient.SendTail](t, "the tail check of the registration's identity", effects).Request.RequestID
	reread := oneAt[nativeclient.SendCatchup](t, "the read the admission starts", r.tailRestored(check, streamB, sibling, &through)).Request
	if reread.ReadSeq == nil || *reread.ReadSeq != sibling || reread.MailboxSeq != nil || reread.MailboxStreamID != streamB {
		t.Fatalf("precondition: the read after the admission is %+v; want the merged view from read_seq %d under %s", reread, sibling, streamB)
	}

	effects = r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, rebuild, streamB, reread.RequestID, sibling, nil))
	if n := len(all[nativeclient.Deliver](effects)) + len(all[nativeclient.ReportGap](effects)); n != 0 {
		t.Fatalf("precondition: the rebuild_complete marker at %d made a host call: %s", rebuild, show(effects))
	}
	if v := r.view(); v.ReadSeq != rebuild || v.MailboxSeq != rebuild {
		t.Fatalf("precondition: view %+v after the marker at %d; want it passed at read_seq and mailbox_seq %d", v, rebuild, rebuild)
	}
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != rebuild || !r.view().Activated {
		t.Fatalf("activation %d, %t (view activated %t) after the rebuild_complete marker at %d; want %d. The registration marker in force, of pair (%d, %s), is the one at %d, which the restore kept at or below restored_through %d, and the registration answered with that same pair committed nothing, so fan-out stored no marker of it above the boundary: the first rebuild_complete marker above restored_through is the activation point",
			point, known, r.view().Activated, rebuild, rebuild, registrationSeq, registrationStream, kept, through)
	}
	r.written(oneAt[nativeclient.WritePosition](t, "the write of the rebuild_complete marker at 12", effects).Write)

	effects = r.live(serviceFrame(t, copyHeader(t, r.mailbox, streamB, own), r.mailbox, own, streamB, reread.RequestID, rebuild, envelopeBody(t, own)))
	d := oneAt[nativeclient.Deliver](t, "the context's own copy at 13 after the activation point", effects)
	if d.Copy.MailboxSubject != r.mailbox || d.Copy.MailboxSeq != own {
		t.Fatalf("delivered %+v; want the context's own copy at %d", d.Copy, own)
	}
	w := oneAt[nativeclient.WritePosition](t, "the write of the copy at 13", r.host(d.Ticket, nativeclient.HostApplied))
	if p := w.Position; p.Outcome != native.OutcomeHandled || p.MailboxSeq != own || p.ReadSeq != own {
		t.Fatalf("the copy at %d wrote %+v; want outcome handled at read_seq and mailbox_seq %d", own, p, own)
	}
	r.written(w.Write)
}

// A context activated under streamA at registrationSeq's pair, captured under streamA, meets a lost
// head on its heartbeat tail check, the host applies its report, and the registration that
// acknowledges the head goes. An operator's replay of copy 2 is with the host when catch-up refuses
// that registration registration_moved, the registration in force being registered at the same
// pair; the tail check the refusal sends at once names that registration, under its own change id
// and triple, which the context takes as its registration, so the admission waits. A live frame of
// streamB then starts a tail check, which names streamB, a restore's identity with restored_through
// 10, so a stream_replaced gap is owed behind the waiting admission. Once the host returns the
// replay, the registration is admitted while the context holds streamB and its position is still
// under streamA, the triple's identity, so no tail check follows it. The host then applies the
// stream_replaced gap and the context reads streamB from 0: the kept registration marker at 5
// activates nothing, the sibling's copy at 11 reaches the host, and the rebuild_complete marker at
// 12 is the activation point, since the registration in force was captured under streamA, before
// the restore. Catches: an equal-pair admission that takes the identity the context holds as the
// registration's capture, so no rebuild_complete marker activates the replaced view; and one that
// takes registration_moved as a wait.
func TestASamePairRegistrationAdmittedBeforeItsStreamIsReplacedLeavesTheFirstRebuildCompleteTheActivationPoint(t *testing.T) {
	t.Parallel()
	through := uint64(10)
	r := newRig(t, activatedAt(3))
	r.settle()

	tail := oneAt[nativeclient.SendTail](t, "the heartbeat tail check", r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))).Request.RequestID
	head := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now)
	report := oneAt[nativeclient.ReportGap](t, "the report of the lost head", r.challengeTail(r.ctx, tail, head))
	reg := oneAt[nativeclient.SendRegistration](t, "the registration that acknowledges the lost head", r.host(report.Ticket, nativeclient.HostApplied)).Request

	replay := oneAt[nativeclient.Deliver](t, "the operator's replay of copy 2", r.live(replayFrame(t, copyHeader(t, r.mailbox, streamA, 2), r.mailbox, 2, 1, "operator-1", envelopeBody(t, 2))))
	moved := oneAt[nativeclient.SendTail](t, "the tail check registration_moved sends", r.movedRegistration(r.ctx, reg)).Request.RequestID
	none[nativeclient.SendTail](t, r.tailOK(moved, streamA, 3))
	if v := r.view(); v.Registered {
		t.Fatalf("precondition: the registration in force the tail check named was admitted while the replay was with the host: %+v", v)
	}

	check := oneAt[nativeclient.SendTail](t, "the tail check a frame of streamB starts", r.live(r.liveCopyOf(streamB, 20, 19))).Request.RequestID
	none[nativeclient.ReportGap](t, r.tailRestored(check, streamB, 20, &through))
	effects := r.host(replay.Ticket, nativeclient.HostApplied)
	none[nativeclient.SendTail](t, effects)
	if v := r.view(); !v.Registered || v.Held != streamB || v.MailboxStreamID != streamA {
		t.Fatalf("precondition: view %+v once the host returned the replay; want the registration admitted with %s held and the position still under %s", v, streamB, streamA)
	}
	_, effects = r.handled(effects)
	read := oneAt[nativeclient.SendCatchup](t, "the read of streamB after the stream_replaced gap", effects).Request
	if read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamB {
		t.Fatalf("precondition: the read after the stream_replaced gap is %+v; want the merged view from read_seq 0 under %s", read, streamB)
	}
	r.readThroughTheRestore(read.RequestID, registrationSeq)
}

// A context that starts activated with no record registers; the registration answers under
// streamA, and the first write of the registered position goes. The connect tail check then names
// streamB with restored_through 10: a restore replaced the identity the position holds, so the
// machine owes the stream_replaced path to streamB. The first write conflicts: the stored record is
// under streamB at (0, 0) of the same pair, and the machine takes it in place of that replacement.
// That record is of another identity than the position held, so it goes through the identity tail
// check and the restore rules, not through the start's activation at 0: markers at or below
// restored_through cannot activate, and the activation point is the registration marker in force
// above restored_through, or else the first rebuild_complete marker above it. So the read after
// the identity tail check is the merged view from read_seq 0 under streamB, the kept registration
// marker at 5 activates nothing, the sibling's copy at 11 reaches the host and the rebuild_complete
// marker at 12 is the activation point. Catches: a found record of another identity that takes the
// start's activation at 0, so the context reads its own mailbox alone from mailbox_seq 0 and the
// sibling's copy never reaches the host.
func TestAStartActivatedContextWhoseFirstWriteFindsTheReplacingIdentityKeepsItsRestoreBound(t *testing.T) {
	t.Parallel()
	through := uint64(10)
	cursor := func(p *uint64) string {
		if p == nil {
			return "none"
		}
		return fmt.Sprint(*p)
	}
	r := newRig(t, func(cc *nativeclient.ContextConfig) { cc.Activated = true })

	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	tails, regs := all[nativeclient.SendTail](effects), all[nativeclient.SendRegistration](effects)
	if len(tails) != 1 || len(regs) != 1 {
		t.Fatalf("precondition: a context that starts activated with no record subscribed; want one tail check and one registration among: %s", show(effects))
	}
	reg := regs[0].Request
	effects = r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
		Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, registrationSeq, 12, r.now), MailboxStreamID: streamA}})
	firsts := all[nativeclient.WritePosition](effects)
	if len(firsts) != 1 || firsts[0].Position.MailboxStreamID != streamA || firsts[0].Position.RegistrationSeq != registrationSeq || firsts[0].Position.RegistrationStream != registrationStream {
		t.Fatalf("precondition: the registration answered under %s with pair (%d, %s); want one first write of that pair under %s among: %s", streamA, registrationSeq, registrationStream, streamA, show(effects))
	}

	effects = r.tailRestored(tails[0].Request.RequestID, streamB, 12, &through)
	if v := r.view(); len(all[nativeclient.ReportGap](effects)) != 0 || len(all[nativeclient.SendCatchup](effects)) != 0 || v.MailboxStreamID != streamA || v.Held != streamB {
		t.Fatalf("precondition: the connect tail check named %s with restored_through %d while the first write under %s is in flight; want no host call and no read yet, the position still under %s and %s held; view %+v, effects: %s", streamB, through, streamA, streamA, streamB, v, show(effects))
	}

	effects = r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: firsts[0].Write, Position: r.foundRecord()})
	checks := all[nativeclient.SendTail](effects)
	if v := r.view(); len(checks) != 1 || len(all[nativeclient.ReportGap](effects)) != 0 || len(all[nativeclient.SendCatchup](effects)) != 0 || v.MailboxStreamID != streamB || v.MailboxSeq != 0 || v.ReadSeq != 0 || v.RegistrationSeq != registrationSeq {
		t.Fatalf("precondition: the first write found the record under %s at (0, 0) of pair %d; want it taken as the confirmed position, one identity tail check, no stream_replaced gap and no read yet; view %+v, effects: %s", streamB, registrationSeq, v, show(effects))
	}

	effects = r.tailRestored(checks[0].Request.RequestID, streamB, 12, &through)
	reads := all[nativeclient.SendCatchup](effects)
	if v := r.view(); len(reads) != 1 || v.Held != streamB || v.MailboxStreamID != streamB {
		t.Fatalf("precondition: the identity tail check named %s, the found record's identity, with restored_through %d; want it held, the position under it and one read; view %+v, effects: %s", streamB, through, v, show(effects))
	}
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known || r.view().Activated {
		t.Errorf("restore boundary lost: the connect tail check named %s with restored_through %d in place of the registration's %s, and the first write then found the record under %s; after the identity tail check the activation point %d is known (%t) and the view is activated %t. The record is of another identity than the position held, so the start's activation at 0 does not hold for it: markers at or below restored_through cannot activate, and the activation is the marker in force above it, or else the first rebuild_complete above it",
			streamB, through, streamA, streamB, point, known, r.view().Activated)
	}
	req := reads[0].Request
	if req.MailboxSeq != nil || req.ReadSeq == nil || *req.ReadSeq != 0 || req.MailboxStreamID != streamB {
		t.Errorf("the read after the identity tail check is mailbox_seq %s, read_seq %s under %q; want the merged view from read_seq 0 under %s, since the context is short of its activation point, and a read of its own mailbox alone never brings the sibling's copy that the restored view owes it",
			cursor(req.MailboxSeq), cursor(req.ReadSeq), req.MailboxStreamID, streamB)
	}

	r.readThroughTheRestore(req.RequestID, registrationSeq)
}

// O's heartbeat tail check meets a missing head, the host answers known, and O reports
// context_unknown. While that report is with the host, the scope moves from O to N, and N's
// registration comes into force. The host then applies O's report. From there catch-up answers as
// it would over O's unchanged head, which stays missing until a registration of O that
// acknowledges it commits: O's retirement is refused unknown, a tail check answers the same unknown
// challenge, an acknowledging registration commits, and after that a retirement succeeds. Rule 7:
// when the session's own retirement is refused unknown, the library runs the tail check and, on its
// challenge, follows rules 4 to 6 and then sends the retirement again, so that the context ends
// retired. Catches: a recovery that takes the challenge the host answered during the move as done,
// so nothing sends the acknowledged registration, O's retirement waits for ever and O never
// closes.
func TestAScopeRetirementAfterAReportAppliedDuringTheMoveEndsRetired(t *testing.T) {
	t.Parallel()
	const fires = 8
	r := newRig(t, activatedAt(3))
	o, n := r.ctx, r.sibling
	r.settle()

	beat, ok := r.inv.armed[nativeclient.Timer{Kind: nativeclient.TimerHeartbeat, Context: o}]
	if !ok {
		t.Fatalf("precondition: O has no heartbeat timer armed after its connect read")
	}
	tail := oneAt[nativeclient.SendTail](t, "O's heartbeat tail check", r.fire(nativeclient.TimerHeartbeat, beat))
	head := bindingOf(t, o, native.ContextChallengeUnknown, emptyState, r.now)
	effects := r.challengeTail(o, tail.Request.RequestID, head)
	if regs, gaps := all[nativeclient.SendRegistration](effects), all[nativeclient.ReportGap](effects); len(regs) != 0 || len(gaps) != 0 {
		t.Fatalf("precondition: the missing head's challenge sent a registration or a report before the host's answer: %s", show(effects))
	}
	ask := oneAt[nativeclient.AskContextIsNew](t, "the question over O's missing head", effects)

	effects = r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: o, Ticket: ask.Ticket})
	report := oneAt[nativeclient.ReportGap](t, "O's report after the host answered known", effects)
	if g := report.Gap; report.Context != o || g.Kind != nativeclient.GapContextUnknown || g.Context != o || g.RecordKey != recordKeyOf(t, head) {
		t.Fatalf("precondition: O's report is %+v, want context_unknown of O keyed by the missing head's challenge", report)
	}

	effects = r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{
		ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic},
	}})
	if _, held := r.m.View(n); !held || len(all[nativeclient.SendRetirement](effects)) != 0 {
		t.Fatalf("precondition: the scope change to N was not taken, or retired O at once: %s", show(effects))
	}
	effects = r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	reg := oneAt[nativeclient.SendRegistration](t, "N's registration", effects)
	if reg.Context != n {
		t.Fatalf("precondition: registration %+v, want N's", reg)
	}
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{
		RequestID: oneAt[nativeclient.SendTail](t, "N's connect tail check", effects).Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
	}})
	effects = r.registered(n, reg, 8)
	if rets := all[nativeclient.SendRetirement](effects); len(rets) != 0 {
		t.Fatalf("precondition: O retired while its report was still with the host: %s", show(effects))
	}
	w := oneAt[nativeclient.WritePosition](t, "N's registration write", effects)
	if w.Context != n {
		t.Fatalf("precondition: write %+v, want N's registration write", w)
	}
	r.step(nativeclient.PositionWritten{Now: r.now, Context: n, Write: w.Write})

	fireNext := func() (nativeclient.Timer, bool, []nativeclient.Effect) {
		t.Helper()
		var next nativeclient.Timer
		var at time.Time
		found := false
		for tm, when := range r.inv.armed {
			if tm.Context != o || tm.Mailbox != "" {
				continue
			}
			if !found || when.Before(at) || when.Equal(at) && tm.Kind < next.Kind {
				next, at, found = tm, when, true
			}
		}
		if !found {
			return next, false, nil
		}
		if at.After(r.now) {
			r.now = at
		}
		return next, true, r.step(nativeclient.TimerFired{Now: r.now, Timer: next})
	}
	var retired, closed, committed bool
	var fired int
	var trace []string
	pending := r.host(report.Ticket, nativeclient.HostApplied)
	for i := 0; i < 200 && !closed; i++ {
		if len(pending) == 0 {
			if fired == fires {
				break
			}
			timer, armed, out := fireNext()
			if !armed {
				trace = append(trace, "no timer of O armed")
				break
			}
			fired++
			trace = append(trace, fmt.Sprintf("%s timer fired at +%s", timer.Kind, r.now.Sub(t0)))
			pending = out
			continue
		}
		e := pending[0]
		pending = pending[1:]
		var out []nativeclient.Effect
		switch e := e.(type) {
		case nativeclient.Close:
			if e.Context == o {
				closed = true
				trace = append(trace, "O closed")
			}
		case nativeclient.SendRetirement:
			if e.Context != o {
				continue
			}
			if committed {
				retired = true
				trace = append(trace, "retirement: retired")
				out = r.retirementAnswer(e, nil)
			} else {
				trace = append(trace, "retirement: refused unknown")
				out = r.retirementAnswer(e, refusalOf(listenerwire.CatchupRefusalUnknown))
			}
		case nativeclient.SendTail:
			if e.Context != o {
				continue
			}
			if committed {
				trace = append(trace, "tail check: registered")
				out = r.tailOK(e.Request.RequestID, streamA, 3)
			} else {
				r.now = r.now.Add(time.Second)
				trace = append(trace, "tail check: unknown challenge over the missing head")
				out = r.challengeTail(o, e.Request.RequestID, bindingOf(t, o, native.ContextChallengeUnknown, emptyState, r.now))
			}
		case nativeclient.SendRegistration:
			if e.Context != o {
				continue
			}
			if ack := e.Request.Acknowledges; ack != nil && sameBindingState(*ack, head) {
				committed = true
				trace = append(trace, "registration acknowledging the missing head: registered")
				out = r.registered(o, e, 9)
			} else {
				r.now = r.now.Add(time.Second)
				trace = append(trace, "registration acknowledging no missing head: unknown challenge")
				out = r.challengeRegistration(o, e.Request, bindingOf(t, o, native.ContextChallengeUnknown, emptyState, r.now), time.Time{})
			}
		case nativeclient.ReportGap:
			if e.Context != o {
				continue
			}
			trace = append(trace, "report: applied")
			out = r.host(e.Ticket, nativeclient.HostApplied)
		case nativeclient.AskContextIsNew:
			if e.Context != o {
				continue
			}
			trace = append(trace, "question: known")
			out = r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: o, Ticket: e.Ticket})
		case nativeclient.WritePosition:
			if e.Context != o {
				continue
			}
			trace = append(trace, "position write: durable")
			out = r.written(e.Write)
		}
		pending = append(pending, out...)
	}
	if !retired && !closed {
		view, _ := r.m.View(o)
		t.Errorf("rule 7: O's retirement never completed: no retirement succeeded and O did not close after %d of O's timers fired with nothing else owed. When the session's own retirement is refused unknown, the library runs the tail check and, on its challenge, follows rules 4 to 6 (rule 5: after the host's success, the registration that acknowledges the binding) and then sends the retirement again, so that the context ends retired; here the host applied O's report during the move, and after the refusal and the recheck's challenge of the same missing head O sent nothing, so O stays open for ever. Catch-up's answers in order: %s. O's view at the end: %+v",
			fired, strings.Join(trace, "; "), view)
	}
}

// The old context O of a scope change is in a challenge the host answers with success during the
// move: a question over a missing head answered new, or the report a refused unfollow's recovery
// gave while the Handle that made the unfollow ran; or O's registration that acknowledges a
// challenge is in flight when the move begins, and its answer is lost during it. No registration
// goes for a context a scope change stops, so the registration that acknowledges the challenge
// waits, and the lost attempt's timeout keeps that attempt with no timer. O's retirement then goes
// and is refused over the unchanged head, and the recheck's tail check meets the same challenge.
// Rule 7: the library "then sends the pending change again, the session's own retirement
// included", so O sends the registration that acknowledges the challenge, under the kept attempt's
// change id where there is one, with no second report or question, and once that registration is
// in force sends its retirement again, whose result closes O. Catches: a recovery that takes a
// challenge the host already answered as done, and a kept attempt with no timer taken for one in
// flight, so O's retirement waits for ever and O never closes.
func TestAScopeRetirementOverAChallengeAnsweredDuringTheMoveRegistersAgainAndRetires(t *testing.T) {
	t.Parallel()
	scope := func(r *rig) {
		r.t.Helper()
		r.step(nativeclient.ChangeScope{Now: r.now, From: r.ctx, To: nativeclient.ContextConfig{ID: r.sibling, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
	}
	registerN := func(r *rig) []nativeclient.Effect {
		r.t.Helper()
		effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.sibling})
		reg := oneAt[nativeclient.SendRegistration](r.t, "N's registration", effects)
		r.step(nativeclient.TailAnswer{Now: r.now, Context: r.sibling, Answer: listenerwire.CatchupTailAnswer{
			RequestID: oneAt[nativeclient.SendTail](r.t, "N's connect tail check", effects).Request.RequestID,
			Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
		}})
		return r.registered(r.sibling, reg, 8)
	}
	heartbeat := func(r *rig) string {
		r.t.Helper()
		r.now = r.now.Add(nativeclient.DefaultHeartbeat)
		return oneAt[nativeclient.SendTail](r.t, "O's heartbeat tail check", r.fire(nativeclient.TimerHeartbeat, r.now)).Request.RequestID
	}
	recovers := func(t *testing.T, r *rig, retire nativeclient.SendRetirement, ref *listenerwire.CatchupRefusal, b native.ContextBinding, kept string) {
		t.Helper()
		o := r.ctx
		if retire.Context != o {
			t.Fatalf("precondition: the retirement went for %s, want O (%s)", retire.Context, o)
		}
		effects := r.retirementAnswer(retire, ref)
		none[nativeclient.SendRegistration](t, effects)
		recheck := oneAt[nativeclient.SendTail](t, "the tail check of O's refused retirement", effects).Request.RequestID
		same := b
		same.At = r.now.UTC()
		effects = r.challengeTail(o, recheck, same)
		regs := all[nativeclient.SendRegistration](effects)
		if len(regs) != 1 || regs[0].Context != o || regs[0].Request.Acknowledges == nil || recordKeyOf(t, *regs[0].Request.Acknowledges) != recordKeyOf(t, b) || (kept != "" && regs[0].Request.Change != kept) || len(all[nativeclient.ReportGap](effects))+len(all[nativeclient.AskContextIsNew](effects)) != 0 {
			t.Fatalf("O's retirement was refused %s and its recheck met again the challenge the host answered during the move, but O sent registrations %+v; want one of O acknowledging that challenge (record key %s) under change %q (any when empty), with no report and no question; effects: %s", ref.Code, regs, recordKeyOf(t, b), kept, show(effects))
		}
		effects = r.registered(o, regs[0], 9)
		w := oneAt[nativeclient.WritePosition](t, "O's registration's write", effects)
		again := oneAt[nativeclient.SendRetirement](t, "O's retirement once its registration is in force", effects)
		if again.Context != o || again.Request.Change != retire.Request.Change || again.Request.RequestID == retire.Request.RequestID {
			t.Fatalf("the retirement went again as %+v, want O's under change %s and a new request id", again, retire.Request.Change)
		}
		none[nativeclient.Close](t, r.retirementAnswer(again, nil))
		if c := one[nativeclient.Close](t, r.step(nativeclient.PositionWritten{Now: r.now, Context: o, Write: w.Write})); c.Context != o {
			t.Fatalf("closed %+v, want O's connection once its retirement's result is in and its registration's write is durable", c)
		}
	}

	t.Run("a question answered new", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		tail := heartbeat(r)
		b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, r.now)
		ask := oneAt[nativeclient.AskContextIsNew](t, "the question over O's missing head", r.challengeTail(r.ctx, tail, b))
		scope(r)
		none[nativeclient.SendRetirement](t, registerN(r))
		effects := r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: r.ctx, Ticket: ask.Ticket, New: true})
		none[nativeclient.SendRegistration](t, effects)
		recovers(t, r, oneAt[nativeclient.SendRetirement](t, "O's retirement", effects), refusalOf(listenerwire.CatchupRefusalUnknown), b, "")
	})
	t.Run("an overlap report", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		d := oneAt[nativeclient.Deliver](t, "copy 4", r.live(r.liveCopy(4, 3)))
		unfollow := oneAt[nativeclient.SendUnfollow](t, "the Handle's unfollow", r.step(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{originTopic}, HandleTicket: d.Ticket}))
		ref := refusalOf(listenerwire.CatchupRefusalRetired)
		recheck := oneAt[nativeclient.SendTail](t, "the recheck of the refused unfollow", r.unfollowAnswer(unfollow, ref)).Request.RequestID
		b := bindingOf(t, r.ctx, native.ContextChallengeRetired, lostState, r.now)
		b.Retirement.Seq = *ref.RetirementSeq
		report := oneAt[nativeclient.ReportGap](t, "the report beside the Handle", r.challengeTail(r.ctx, recheck, b))
		scope(r)
		none[nativeclient.SendRetirement](t, registerN(r))
		effects := r.host(report.Ticket, nativeclient.HostApplied)
		none[nativeclient.SendRegistration](t, effects)
		none[nativeclient.SendRetirement](t, effects)
		effects = r.written(oneAt[nativeclient.WritePosition](t, "the write of copy 4", r.host(d.Ticket, nativeclient.HostApplied)).Write)
		none[nativeclient.SendRegistration](t, effects)
		recovers(t, r, oneAt[nativeclient.SendRetirement](t, "O's retirement", effects), ref, b, "")
	})
	t.Run("an acknowledged registration whose answer is lost", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		tail := heartbeat(r)
		b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.now)
		report := oneAt[nativeclient.ReportGap](t, "O's report", r.challengeTail(r.ctx, tail, b))
		effects := r.host(report.Ticket, nativeclient.HostApplied)
		lost := oneAt[nativeclient.SendRegistration](t, "O's acknowledged registration", effects)
		at := r.armedAt(effects, nativeclient.TimerRegistration)
		scope(r)
		effects = r.fire(nativeclient.TimerRegistration, at)
		none[nativeclient.SendRegistration](t, effects)
		none[nativeclient.DropChange](t, effects)
		recovers(t, r, oneAt[nativeclient.SendRetirement](t, "O's retirement", registerN(r)), refusalOf(listenerwire.CatchupRefusalUnknown), b, lost.Request.Change)
	})
}

// Copy 4's Handle runs when a heartbeat tail check meets a missing head, and the host answers the
// question new, so the registration that acknowledges the challenge goes. Its result comes while
// the Handle still runs, and waits behind it to be admitted, with the challenge standing until
// then. That context is no scope change's old context, so it sends no second registration: only a
// retirement's recovery sends again the registration a challenge's answer let go. Once the Handle
// returns and its write is durable, the result is admitted. Catches: a recovery that sends the
// acknowledged registration again whenever none is in flight, so a result that waits behind the
// host draws a second registration under a new change id.
func TestARegistrationResultWaitingBehindAHandleDrawsNoSecondRegistration(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	d := oneAt[nativeclient.Deliver](t, "copy 4", r.live(r.liveCopy(4, 3)))
	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	tail := oneAt[nativeclient.SendTail](t, "the heartbeat tail check", r.fire(nativeclient.TimerHeartbeat, r.now)).Request.RequestID
	ask := oneAt[nativeclient.AskContextIsNew](t, "the question over the missing head", r.challengeTail(r.ctx, tail, bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, r.now)))
	reg := oneAt[nativeclient.SendRegistration](t, "the registration after the answer new", r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: r.ctx, Ticket: ask.Ticket, New: true}))
	effects := r.registered(r.ctx, reg, 9)
	if regs := all[nativeclient.SendRegistration](effects); len(regs) != 0 {
		t.Fatalf("the acknowledged registration's result came while copy 4's Handle ran, and the context sent %d more registrations %+v, want none while that result waits to be admitted; effects: %s", len(regs), regs, show(effects))
	}
	effects = r.written(oneAt[nativeclient.WritePosition](t, "the write of copy 4", r.host(d.Ticket, nativeclient.HostApplied)).Write)
	none[nativeclient.SendRegistration](t, effects)
	if w := oneAt[nativeclient.WritePosition](t, "the write of the admitted registration", effects); w.Position.Outcome != native.OutcomeRegistered || w.Position.RegistrationSeq != 9 {
		t.Fatalf("write %+v, want the registration at 9 admitted once the Handle returned", w.Position)
	}
}

// O's heartbeat tail check meets a missing head, the host is asked whether O is new, and while the
// question is with the host the scope moves from O to N. The host answers new, O's retirement is
// refused unknown, the recheck meets the same challenge, and O's registration that acknowledges it
// comes into force: O writes it and sends its retirement again. That retirement is refused unknown
// too while the registration's write is still in flight, and the recheck meets a missing head
// again. The question over it goes at once, the host answers new, and O sends the registration
// that acknowledges the new challenge. Its result comes while the first write is still in flight,
// so it waits to be admitted until that write is durable. On registered the library acts as for a
// registered context, and the registration is one change whose every retry carries its change id;
// the retirement then goes again. So O sends no other registration: once the write is durable, the
// result is admitted and written, the retirement goes again under its change, and O closes.
// Catches: a leaving context's recovery that sends the acknowledged registration again whenever
// none is in flight, so a result that waits behind a position write draws a second registration of
// O under a new change id, still in flight when O retires and closes.
func TestALeavingContextsRegistrationResultWaitingBehindAWriteDrawsNoSecondRegistration(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	o, n := r.ctx, r.sibling
	r.settle()

	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	tail := oneAt[nativeclient.SendTail](t, "O's heartbeat tail check", r.fire(nativeclient.TimerHeartbeat, r.now)).Request.RequestID
	b := bindingOf(t, o, native.ContextChallengeUnknown, emptyState, r.now)
	ask := oneAt[nativeclient.AskContextIsNew](t, "the question over O's missing head", r.challengeTail(o, tail, b))

	r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
	if _, held := r.m.View(n); !held {
		t.Fatalf("precondition: the scope change from O to N was not taken")
	}
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	regN := oneAt[nativeclient.SendRegistration](t, "N's registration", effects)
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{
		RequestID: oneAt[nativeclient.SendTail](t, "N's connect tail check", effects).Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
	}})
	if effects = r.registered(n, regN, 8); len(all[nativeclient.SendRetirement](effects)) != 0 {
		t.Fatalf("precondition: O retired while its question was with the host: %s", show(effects))
	}

	effects = r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: o, Ticket: ask.Ticket, New: true})
	retire := oneAt[nativeclient.SendRetirement](t, "O's retirement", effects)
	if retire.Context != o || len(all[nativeclient.SendRegistration](effects)) != 0 {
		t.Fatalf("precondition: want O's retirement and no registration once the host answered new: %s", show(effects))
	}
	recheck := oneAt[nativeclient.SendTail](t, "the tail check of O's refused retirement", r.retirementAnswer(retire, refusalOf(listenerwire.CatchupRefusalUnknown))).Request.RequestID
	same := b
	same.At = r.now.UTC()
	first := oneAt[nativeclient.SendRegistration](t, "O's registration acknowledging the challenge", r.challengeTail(o, recheck, same))
	if first.Context != o || first.Request.Acknowledges == nil {
		t.Fatalf("precondition: registration %+v, want O's acknowledging the missing head", first)
	}
	effects = r.registered(o, first, 9)
	w1 := oneAt[nativeclient.WritePosition](t, "O's registration's write", effects)
	again := oneAt[nativeclient.SendRetirement](t, "O's retirement once its registration is in force", effects)
	if w1.Context != o || w1.Position.Outcome != native.OutcomeRegistered || again.Context != o {
		t.Fatalf("precondition: want O's registration write and O's retirement again: %s", show(effects))
	}

	effects = r.retirementAnswer(again, refusalOf(listenerwire.CatchupRefusalUnknown))
	if len(all[nativeclient.SendRegistration](effects)) != 0 {
		t.Fatalf("precondition: O registered before the recheck of its retirement refused again answered: %s", show(effects))
	}
	recheck = oneAt[nativeclient.SendTail](t, "the tail check of O's retirement refused again", effects).Request.RequestID
	b2 := bindingOf(t, o, native.ContextChallengeUnknown, emptyState, r.now)
	ask = oneAt[nativeclient.AskContextIsNew](t, "the question over O's missing head while its registration's write is in flight", r.challengeTail(o, recheck, b2))
	effects = r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: o, Ticket: ask.Ticket, New: true})
	second := oneAt[nativeclient.SendRegistration](t, "O's registration acknowledging the second challenge", effects)
	if second.Context != o || second.Request.Acknowledges == nil || second.Request.Change == first.Request.Change {
		t.Fatalf("precondition: registration %+v, want O's acknowledging the second challenge under a new change id", second)
	}

	effects = r.registered(o, second, 10)
	if regs := all[nativeclient.SendRegistration](effects); len(regs) != 0 {
		t.Fatalf("O's registration acknowledging the challenge (change %s) was answered registered while O's earlier registration write %d was in flight, and O sent %d more registrations %+v; want none: on registered the library acts as for a registered context, every retry of a registration carries its change id, and after it the retirement goes again, so the result waits for the write and is then admitted; effects: %s",
			second.Request.Change, w1.Write, len(regs), regs, show(effects))
	}

	effects = r.written(w1.Write)
	if regs := all[nativeclient.SendRegistration](effects); len(regs) != 0 {
		t.Fatalf("O's earlier registration write is durable, and O sent registrations %+v; want none, its waiting result admitted; effects: %s", regs, show(effects))
	}
	ws, rets := all[nativeclient.WritePosition](effects), all[nativeclient.SendRetirement](effects)
	if len(ws) != 1 || ws[0].Context != o || ws[0].Position.Outcome != native.OutcomeRegistered || ws[0].Position.RegistrationSeq != 10 || len(rets) != 1 || rets[0].Context != o || rets[0].Request.Change != retire.Request.Change {
		t.Fatalf("O's earlier registration write is durable; want the waiting result admitted, written as registered at 10, and O's retirement again under change %s; effects: %s", retire.Request.Change, show(effects))
	}
	if closes := all[nativeclient.Close](r.retirementAnswer(rets[0], nil)); len(closes) != 0 {
		t.Fatalf("O closed %+v while its registration's write was in flight", closes)
	}
	if closes := all[nativeclient.Close](r.step(nativeclient.PositionWritten{Now: r.now, Context: o, Write: ws[0].Write})); len(closes) != 1 || closes[0].Context != o {
		t.Fatalf("closed %+v, want O's connection once its retirement's result is in and its registration's write is durable", closes)
	}
}

// O's heartbeat tail check meets a missing head, the host is asked whether O is new, and while the
// question is with the host the scope moves from O to N. The host answers new, O's retirement is
// refused unknown, and the recheck meets the same challenge, so O sends the registration that
// acknowledges it. While that attempt is out, a live copy of O's own mailbox comes on O's
// subscription, as fan-out stores copies in O's mailbox until O's retirement commits. A
// registration's attempt goes again only after its answer, its refusal or its timer, so O sends no
// second registration then; the attempt's answer is then taken, O writes it and its retirement goes
// again under its change. Catches: a leaving context's recovery that sends the acknowledged
// registration again on any input while its attempt is out, under a new request id, so the answer
// of the attempt out is counted stale.
func TestALeavingContextSendsNoSecondRegistrationWhileItsAttemptIsOut(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	o, n := r.ctx, r.sibling
	r.settle()

	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	tail := oneAt[nativeclient.SendTail](t, "O's heartbeat tail check", r.fire(nativeclient.TimerHeartbeat, r.now)).Request.RequestID
	b := bindingOf(t, o, native.ContextChallengeUnknown, emptyState, r.now)
	ask := oneAt[nativeclient.AskContextIsNew](t, "the question over O's missing head", r.challengeTail(o, tail, b))

	r.step(nativeclient.ChangeScope{Now: r.now, From: o, To: nativeclient.ContextConfig{ID: n, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
	if _, held := r.m.View(n); !held {
		t.Fatalf("precondition: the scope change from O to N was not taken")
	}
	effects := r.step(nativeclient.Subscribed{Now: r.now, Context: n})
	regN := oneAt[nativeclient.SendRegistration](t, "N's registration", effects)
	r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{
		RequestID: oneAt[nativeclient.SendTail](t, "N's connect tail check", effects).Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamA, r.now)},
	}})
	if effects = r.registered(n, regN, 8); len(all[nativeclient.SendRetirement](effects)) != 0 {
		t.Fatalf("precondition: O retired while its question was with the host: %s", show(effects))
	}

	retire := oneAt[nativeclient.SendRetirement](t, "O's retirement", r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: o, Ticket: ask.Ticket, New: true}))
	recheck := oneAt[nativeclient.SendTail](t, "the tail check of O's refused retirement", r.retirementAnswer(retire, refusalOf(listenerwire.CatchupRefusalUnknown))).Request.RequestID
	same := b
	same.At = r.now.UTC()
	effects = r.challengeTail(o, recheck, same)
	reg := oneAt[nativeclient.SendRegistration](t, "O's registration acknowledging the challenge", effects)
	if reg.Context != o || reg.Request.Acknowledges == nil {
		t.Fatalf("precondition: registration %+v, want O's acknowledging the missing head", reg)
	}
	r.armedAt(effects, nativeclient.TimerRegistration)

	effects = r.live(r.liveCopy(4, 3))
	if regs := all[nativeclient.SendRegistration](effects); len(regs) != 0 {
		t.Fatalf("O's registration acknowledging the challenge (request %s, change %s) is out with its timer armed, and a live copy of O's mailbox made O send %d more registrations %+v; want none until that attempt is answered, refused or timed out; effects: %s",
			reg.Request.RequestID, reg.Request.Change, len(regs), regs, show(effects))
	}

	effects = r.registered(o, reg, 9)
	w := oneAt[nativeclient.WritePosition](t, "O's registration's write", effects)
	again := oneAt[nativeclient.SendRetirement](t, "O's retirement once its registration is in force", effects)
	if w.Context != o || w.Position.Outcome != native.OutcomeRegistered || w.Position.RegistrationSeq != 9 || again.Context != o || again.Request.Change != retire.Request.Change {
		t.Fatalf("the answer of O's registration %s took write %+v and retirement %+v; want O's registration at 9 written as registered and O's retirement again under change %s", reg.Request.RequestID, w, again, retire.Request.Change)
	}
}

// The session's end and its suspension close only once the repeats a duplicate raised are
// durable: the write its timer arms is one the end lets finish. Catches: an end that closes while
// that write is still armed, so the repeats are lost.
func TestTheEndWaitsForAnArmedRepeatsWrite(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"end", "suspension"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			effects := r.live(r.liveCopy(3, 2))
			wantCounts(t, effects, nativeclient.CountDuplicate)
			at := r.armedAt(effects, nativeclient.TimerRepeats)
			switch how {
			case "end":
				retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
				none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
			case "suspension":
				none[nativeclient.Close](t, r.step(nativeclient.Suspend{Now: r.now}))
			}
			effects = r.fire(nativeclient.TimerRepeats, at)
			none[nativeclient.Close](t, effects)
			w := one[nativeclient.WritePosition](t, effects)
			if w.Position.Repeats != 1 || w.Position.ReadSeq != 3 {
				t.Fatalf("write %+v, want the record at 3 with the duplicate's one repeat", w.Position)
			}
			one[nativeclient.Close](t, r.written(w.Write))
		})
	}
}

// A follow's attempt loses its answer and its retry goes at once under the same change id, taking
// the lost attempt's place in the driver: the timeout drops nothing. When the change then ends, by
// the session's end or by a scope change, one DropChange names the retry, the change's one current
// attempt, and none names the lost one, whose request the retry already replaced. Catches: an
// ended change that drops no attempt, or drops the lost one in place of the retry, so the driver
// keeps a live request under an attempt the machine no longer has.
func TestAnEndedChangeDropsTheRetryThatTookItsLostAttemptsPlace(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"end", "scope change"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			effects := r.follow(r.ctx, 1, extraTopic)
			lost := one[nativeclient.SendFollow](t, effects).Request
			effects = r.fire(nativeclient.TimerChange, r.armedAt(effects, nativeclient.TimerChange))
			none[nativeclient.DropChange](t, effects)
			retry := one[nativeclient.SendFollow](t, effects).Request
			if retry.Change != lost.Change || retry.RequestID == lost.RequestID {
				t.Fatalf("precondition: the retry went as %+v, want change %s under a request id other than %s", retry, lost.Change, lost.RequestID)
			}
			switch end {
			case "end":
				effects = r.step(nativeclient.EndSession{Now: r.now})
			case "scope change":
				effects = r.step(nativeclient.ChangeScope{Now: r.now, From: r.ctx, To: nativeclient.ContextConfig{ID: r.sibling, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
			}
			if drop := one[nativeclient.DropChange](t, effects); drop != (nativeclient.DropChange{Context: r.ctx, Verb: listenerwire.CatchupVerbFollow, RequestID: retry.RequestID}) {
				t.Fatalf("the %s dropped %+v, want the retry's attempt %s and not the lost attempt %s", end, drop, retry.RequestID, lost.RequestID)
			}
		})
	}
}

// A role copy the host answered wait for goes to the host again from the Step tail once its retry
// is due, under a new ticket, and not before. Catches: a role mailbox whose retry nothing resumes,
// so the copy never comes again against Host.Handle's "the same copy comes again after
// Periods.Retry", and one that gives the copy again before its retry is due.
func TestARoleCopyTheHostAnsweredWaitForGoesAgainOnceItsRetryIsDue(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	first := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(15, 10))))
	timer := nativeclient.Timer{Kind: nativeclient.TimerHost, Context: r.ctx, Mailbox: r.subject}
	var at time.Time
	for _, a := range all[nativeclient.Arm](r.host(first.Ticket, nativeclient.HostWait)) {
		if a.Timer == timer {
			at = a.At
		}
	}
	if at.IsZero() {
		t.Fatal("precondition: Handle wait for role copy 15 armed no retry")
	}
	none[nativeclient.Deliver](t, r.step(nativeclient.TimerFired{Now: at.Add(-time.Millisecond), Timer: timer}))
	r.now = at
	again := one[nativeclient.Deliver](t, r.step(nativeclient.TimerFired{Now: at, Timer: timer}))
	if again.Copy.MailboxSubject != r.subject || again.Copy.MailboxSeq != 15 || again.Ticket == first.Ticket {
		t.Fatalf("the retry gave the host %s %d under ticket %d, want role copy 15 under a ticket other than %d", again.Copy.MailboxSubject, again.Copy.MailboxSeq, again.Ticket, first.Ticket)
	}
}

// A question over a missing head is with the host when a second challenge, over the creation
// record, replaces the one that asked it: the second question waits until the host answers the
// first, then goes under a ticket of its own. Catches: a recovery that asks while an earlier
// recovery's question is still with the host.
func TestAQuestionWaitsForAnEarlierQuestionStillWithTheHost(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	r.now = r.now.Add(nativeclient.DefaultHeartbeat)
	tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now)).Request.RequestID
	first := one[nativeclient.AskContextIsNew](t, r.challengeTail(r.ctx, tail, bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, r.now)))
	again := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 5, 0))).Request.RequestID
	none[nativeclient.AskContextIsNew](t, r.challengeTail(r.ctx, again, bindingOf(t, r.ctx, native.ContextChallengeUnknown, creationState, r.now)))
	second := one[nativeclient.AskContextIsNew](t, r.step(nativeclient.ContextIsNewAnswer{Now: r.now, Context: r.ctx, Ticket: first.Ticket}))
	if second.Ticket == first.Ticket {
		t.Fatalf("the second challenge's question went under the first one's ticket %d", first.Ticket)
	}
}

// Copy 4's Handle makes an unfollow that catch-up refuses retired and then answers wait, so that
// Handle no longer runs when the recheck's challenge comes. The recovery's report does not go as
// an overlap of that Handle: it waits until the copy has gone again, been handled and written, and
// then goes. Catches: a recovery that takes a Handle answered wait for one still running, and gives
// its report beside the copy that waits for its retry.
func TestARecoveryReportDoesNotOverlapAHandleThatAnsweredWait(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	unfollow := one[nativeclient.SendUnfollow](t, r.step(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{originTopic}, HandleTicket: d.Ticket}))
	ref := refusalOf(listenerwire.CatchupRefusalRetired)
	recheck := one[nativeclient.SendTail](t, r.unfollowAnswer(unfollow, ref)).Request.RequestID
	at := r.armedAt(r.host(d.Ticket, nativeclient.HostWait), nativeclient.TimerHost)
	b := bindingOf(t, r.ctx, native.ContextChallengeRetired, lostState, r.now)
	b.Retirement.Seq = *ref.RetirementSeq
	none[nativeclient.ReportGap](t, r.challengeTail(r.ctx, recheck, b))
	again := one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, at))
	if again.Copy.MailboxSeq != 4 || again.Ticket == d.Ticket {
		t.Fatalf("the retry gave the host copy %d under ticket %d, want copy 4 under a ticket other than %d", again.Copy.MailboxSeq, again.Ticket, d.Ticket)
	}
	effects := r.host(again.Ticket, nativeclient.HostApplied)
	none[nativeclient.ReportGap](t, effects)
	report := one[nativeclient.ReportGap](t, r.written(one[nativeclient.WritePosition](t, effects).Write))
	if key := recordKeyOf(t, b); report.Gap.Kind != nativeclient.GapContextRetired || report.Gap.RecordKey != key {
		t.Fatalf("report %+v, want context_retired keyed %s", report.Gap, key)
	}
}

// An inherited read's copy 20 is with the host when the connection is lost. The reconnect's tail
// answer offers predecessor mail again, and once the host answers copy 20 the next inherited read
// goes from the progress it made, so copy 30, which the lost connection took, is read again.
// Catches: a lost connection that leaves the inherited read in progress, so the copy's answer ends
// that read as done and nothing reads copy 30 again.
func TestALostConnectionEndsTheInheritedReadSoTheReconnectReadsTheRestAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(10))
	req := inheritedOffer(r).Request.Request
	p := inheritedMailbox(t, r, "predecessor")
	r.live(r.catchCopy(req, p, 20, 0))
	r.live(r.catchCopy(req, p, 30, 20))
	d := one[nativeclient.Deliver](t, inheritedResult(r, req, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 30}}, ""))
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	tail := one[nativeclient.SendTail](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})).Request.RequestID
	none[nativeclient.SendInherited](t, r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 10, TailAt: r.now, PredecessorMail: true, Registration: tailRegistration(streamA, r.now)},
	}}))
	next := one[nativeclient.SendInherited](t, r.host(d.Ticket, nativeclient.HostApplied)).Request
	if next.Request == req || !slices.Contains(next.Progress, native.PredecessorSeq{Session: "predecessor", LastSeq: 20}) {
		t.Fatalf("the inherited read after the reconnect is %+v, want a new request reporting predecessor's progress at 20", next)
	}
}

func oneAt[T nativeclient.Effect](t *testing.T, step string, effects []nativeclient.Effect) T {
	t.Helper()
	found := all[T](effects)
	if len(found) != 1 {
		var zero T
		t.Fatalf("precondition: %s: want one %T, got %d among %s", step, zero, len(found), show(effects))
	}
	return found[0]
}
