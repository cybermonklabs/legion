package nativeclient_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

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
	after := r.step(nativeclient.TailAnswer{Now: r.now, Context: n, Answer: listenerwire.CatchupTailAnswer{RequestID: tail, Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 3, TailAt: r.now, Registration: tailRegistration(streamB, r.now)}}})
	after = append(after, r.retirementAnswer(retireN, nil)...)
	none[nativeclient.Close](t, after)
	answered := r.host(delivery.Ticket, nativeclient.HostApplied)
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
// its connect tail answer names restored_through 10. A registration marker of another pair in its
// read starts the pair check, whose answer takes that pair: read_seq 0, mailbox_seq 20 kept, and
// the merged view read again from 0. Rule 15: the reread "activates only at a marker stored above
// the kept `mailbox_seq`". So the kept rebuild_complete marker at 12 activates nothing, and the
// sibling's copy at 13 after it reaches the host. Catches: a rebuild_complete marker above
// restored_through that activates before the floor is applied, so the copies after it are dropped
// as not in the view and lost.
func TestAPairChangeRereadActivatesOnlyAboveTheKeptMailboxSeq(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(20, 20)(cc)
		cc.Position.MailboxStreamID = streamB
	})
	through := uint64(10)
	read := oneAt[nativeclient.SendCatchup](t, "the connect read", r.tailRestored(r.subscribe(), streamB, 21, &through)).Request
	if read.ReadSeq == nil || *read.ReadSeq != 20 || read.MailboxStreamID != streamB {
		t.Fatalf("precondition: the connect read is %+v, want the merged view from read_seq 20 under %s", read, streamB)
	}

	pair := native.ContextRetirementPair{Seq: 6, Stream: registrationStream}
	effects := r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, 21, streamB, read.RequestID, 20, nil))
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

// A context that starts activated with no record learns restored_through 10 from its connect tail
// check, and its first write finds a record at mailbox_seq 0, which takes the start's activation.
// A later pair change reads the merged view again from 0 with mailbox_seq 0 kept, and the new
// pair's registration marker at 8 is one the restore kept: it activates nothing, and a
// rebuild_complete marker above 10 activates the context. Catches: a found record's activation
// that drops the restore boundary the start knew, so a kept marker activates the reread.
func TestAStartActivatedBeforeItsFirstWriteKeepsItsRestoreBound(t *testing.T) {
	t.Parallel()
	r, tail, w := startedWithNoRecord(t, true)
	through := uint64(10)
	none[nativeclient.SendCatchup](t, r.tailRestored(tail, streamB, 12, &through))
	read := one[nativeclient.SendCatchup](t, r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: r.foundRecord()})).Request.RequestID
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 0 {
		t.Fatalf("precondition: activation %d, %t; want the start's activation at 0", point, known)
	}

	pair := native.ContextRetirementPair{Seq: 6, Stream: registrationStream}
	pairCheck := oneAt[nativeclient.SendTail](t, "the pair check of the marker of another pair", r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, 8, streamB, read, 0, nil))).Request.RequestID
	effects := r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: pairCheck,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 12, TailAt: r.now, Registration: tailRegistrationOf(pair, streamB, r.now)},
	}})
	reread := oneAt[nativeclient.SendCatchup](t, "the read after the pair change", r.written(oneAt[nativeclient.WritePosition](t, "the pair change's write", effects).Write)).Request
	if reread.ReadSeq == nil || *reread.ReadSeq != 0 {
		t.Fatalf("precondition: the read after the pair change is %+v, want the merged view from read_seq 0", reread)
	}

	r.written(oneAt[nativeclient.WritePosition](t, "the write of the marker at 8", r.live(serviceFrame(t, registrationMarkerHeader(streamB, pair.Seq), r.mailbox, 8, streamB, reread.RequestID, 0, nil))).Write)
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); known {
		t.Fatalf("the new pair's registration marker at 8, at or below restored_through 10, activated the context at %d", point)
	}
	r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 11, streamB, reread.RequestID, 8, nil))
	if point, known := nativeclient.ActivationPoint(r.m, r.ctx); !known || point != 11 {
		t.Fatalf("activation %d, %t; want the rebuild_complete marker at 11, above restored_through 10", point, known)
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
