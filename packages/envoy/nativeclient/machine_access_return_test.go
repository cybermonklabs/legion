package nativeclient_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func accessResume(r *rig, position *native.NativePosition, seq uint64) []nativeclient.Effect {
	r.t.Helper()
	none[nativeclient.SendRegistration](r.t, r.step(nativeclient.ContextResumed{Now: r.now, Context: r.ctx, Position: position}))
	return accessRegister(r, r.ctx, seq, streamA, 12)
}

func TestAccessReturnBeforeTheRetirementWentDropsIt(t *testing.T) {
	t.Parallel()
	for _, offline := range []bool{false, true} {
		t.Run(map[bool]string{false: "the middle context did not register", true: "the first context was not connected"}[offline], func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			a, b := r.ctx, r.sibling
			if offline {
				r.step(nativeclient.Disconnected{Now: r.now, Context: a})
				none[nativeclient.SendRetirement](t, accessMove(r, a, accessPerson(b), 20))
			} else {
				accessChange(r, a, accessPerson(b))
			}
			effects := accessChange(r, b, accessPerson(a))
			one[nativeclient.ResumeContext](t, effects)
			if !offline {
				effects = append(effects, r.step(nativeclient.Subscribed{Now: r.now, Context: b})...)
			}
			effects = append(effects, accessResume(r, activatedPosition(a, 9), 30)...)
			if retired := contextsOf(all[nativeclient.SendRetirement](effects)); !slices.Equal(retired, []string{b}) {
				t.Fatalf("retired %v, want B alone: the session is back in A", retired)
			}
			accessWant(t, accessDrain(r, r.live(r.catchCopy(accessRead(r, effects, a), r.mailbox, 12, 0))), a, 12)
		})
	}
}

func TestAccessReturnWaitsForTheEarlierRunsOpenCall(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostApplied, nativeclient.HostWait} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			r.settle()
			a, b := r.ctx, r.sibling
			d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
			accessChange(r, a, accessPerson(b))
			none[nativeclient.ResumeContext](t, accessChange(r, b, accessPerson(a)))
			effects := r.host(d.Ticket, outcome)
			position := activatedPosition(a, 9)
			want := []uint64{10, 12}
			if outcome == nativeclient.HostApplied {
				none[nativeclient.ResumeContext](t, effects)
				w := one[nativeclient.WritePosition](t, effects)
				position, want = &w.Position, []uint64{12}
				effects = r.written(w.Write)
			}
			one[nativeclient.ResumeContext](t, effects)
			wantCounts(t, r.host(d.Ticket, nativeclient.HostApplied), nativeclient.CountStaleAnswer)
			read := accessRead(r, accessResume(r, position, 30), a)
			accessWant(t, accessDrain(r, r.live(r.catchCopy(read, r.mailbox, 12, 0))), a, want...)
		})
	}
}

func TestAccessReturnRepeatsASentRetirementUntilItsFinalAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	r.settle()
	a, b := r.ctx, r.sibling
	first := one[nativeclient.SendRetirement](t, accessMove(r, a, accessPerson(b), 20))
	effects := accessChange(r, b, accessPerson(a))
	none[nativeclient.ResumeContext](t, effects)
	again := one[nativeclient.SendRetirement](t, r.fire(nativeclient.TimerRetirement, r.now.Add(nativeclient.DefaultCatchupAnswer)))
	if again.Context != a || again.Request.Change != first.Request.Change || again.Request.RequestID == first.Request.RequestID {
		t.Fatalf("the retirement went again as %+v, want change %s under a new request id", again, first.Request.Change)
	}
	effects = r.retirementAnswer(again, nil)
	one[nativeclient.ResumeContext](t, effects)
	none[nativeclient.Close](t, effects)
	r.step(nativeclient.ContextResumed{Now: r.now, Context: a, Position: activatedPosition(a, 9)})
	challenge := bindingOf(t, a, native.ContextChallengeRetired, digestOf([]byte("retired")), r.now)
	effects = r.challengeTail(a, r.subscribe(), challenge)
	gap := one[nativeclient.ReportGap](t, effects)
	if gap.Gap.Kind != nativeclient.GapContextRetired || gap.Gap.Context != a {
		t.Fatalf("report %+v, want one context_retired of A", gap.Gap)
	}
	effects = r.host(gap.Ticket, nativeclient.HostApplied)
	reg := one[nativeclient.SendRegistration](t, effects)
	if reg.Request.Acknowledges == nil {
		t.Fatalf("registration %+v, want one that acknowledges the retirement", reg.Request)
	}
	effects = r.registered(a, reg, 30)
	none[nativeclient.ReportGap](t, effects)
	if retire := one[nativeclient.SendRetirement](t, effects); retire.Context != b {
		t.Fatalf("retired %s, want B once A is registered again", retire.Context)
	}
}

func TestAFollowOfAPendingReturnEndsOnlyWithItsCommit(t *testing.T) {
	t.Parallel()
	pending := func(t *testing.T) (*rig, nativeclient.Deliver) {
		t.Helper()
		r := newRig(t, activatedAt(9))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
		accessChange(r, r.ctx, accessPerson(r.sibling))
		accessChange(r, r.sibling, accessPerson(r.ctx))
		none[nativeclient.TopicsChanged](t, r.follow(r.ctx, 1, accessTopic))
		return r, d
	}
	ended := func(t *testing.T, effects []nativeclient.Effect, want error) {
		t.Helper()
		if got := one[nativeclient.TopicsChanged](t, effects); got.Ticket != 1 || got.Err != want {
			t.Fatalf("the follow ended %+v, want %v", got, want)
		}
	}
	t.Run("the context starts again", func(t *testing.T) {
		t.Parallel()
		r, d := pending(t)
		one[nativeclient.ResumeContext](t, r.host(d.Ticket, nativeclient.HostWait))
		effects := accessResume(r, activatedPosition(r.ctx, 9), 30)
		if reg := one[nativeclient.SendRegistration](t, effects); slices.Contains(reg.Request.Topics, accessTopic) {
			t.Fatalf("the registration names %v, with a follow nothing committed", reg.Request.Topics)
		}
		none[nativeclient.TopicsChanged](t, effects)
		ended(t, r.followAnswer(one[nativeclient.SendFollow](t, effects), nil), nil)
	})
	t.Run("the session moves on first", func(t *testing.T) {
		t.Parallel()
		r, _ := pending(t)
		ended(t, accessChange(r, r.ctx, accessPerson(contextID(t, "scope-third"))), nativeclient.ErrContextLeaving)
	})
	t.Run("the session ends first", func(t *testing.T) {
		t.Parallel()
		r, _ := pending(t)
		ended(t, r.step(nativeclient.EndSession{Now: r.now}), nativeclient.ErrEnding)
	})
	t.Run("the session is suspended first", func(t *testing.T) {
		t.Parallel()
		r, _ := pending(t)
		ended(t, r.step(nativeclient.Suspend{Now: r.now}), nativeclient.ErrEnding)
	})
	t.Run("the open Handle then drops the topic", func(t *testing.T) {
		t.Parallel()
		r, d := pending(t)
		effects := r.step(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 2, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{accessTopic}, HandleTicket: d.Ticket})
		if got := one[nativeclient.TopicsChanged](t, effects); got.Ticket != 2 || got.Err != nil {
			t.Fatalf("the Handle's own unfollow ended %+v, want it taken while its Handle is open", got)
		}
		one[nativeclient.ResumeContext](t, r.host(d.Ticket, nativeclient.HostWait))
		effects = r.followAnswer(one[nativeclient.SendFollow](t, accessResume(r, activatedPosition(r.ctx, 9), 30)), nil)
		ended(t, effects, nil)
		if drop := one[nativeclient.SendUnfollow](t, effects); !slices.Equal(drop.Request.Topics, []string{accessTopic}) {
			t.Fatalf("the unfollow names %v, want the topic the follow before it added", drop.Request.Topics)
		}
	})
}

func TestAccessReturnTakesTopicChangesBeforeItStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	r.settle()
	a, b := r.ctx, r.sibling
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
	accessChange(r, a, accessPerson(b))
	accessChange(r, b, accessContext(a, []string{"INFRA"}, []string{originTopic, accessTopic}))
	ended := one[nativeclient.TopicsChanged](t, r.step(nativeclient.ChangeTopics{Now: r.now, Context: a, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{accessTopic}, HandleTicket: d.Ticket}))
	if ended.Err != nil || ended.Ticket != 1 {
		t.Fatalf("the unfollow of the pending run ended %+v, want it taken while the earlier run's Handle is open", ended)
	}
	one[nativeclient.ResumeContext](t, r.host(d.Ticket, nativeclient.HostWait))
	reg := one[nativeclient.SendRegistration](t, accessResume(r, activatedPosition(a, 9), 30))
	if !slices.Equal(reg.Request.Topics, []string{originTopic}) {
		t.Fatalf("the registration names %v, want the topic removed", reg.Request.Topics)
	}
}

func TestAccessReturnEndsAnUnfollowOfAReturnedHandleOnlyWithItsCommit(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	r.settle()
	returned := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
	r.written(one[nativeclient.WritePosition](t, r.host(returned.Ticket, nativeclient.HostApplied)).Write)
	open := one[nativeclient.Deliver](t, r.live(r.liveCopy(11, 10)))
	accessChange(r, r.ctx, accessPerson(r.sibling))
	accessChange(r, r.sibling, accessContext(r.ctx, []string{"INFRA"}, []string{originTopic, accessTopic}))
	none[nativeclient.TopicsChanged](t, r.step(nativeclient.ChangeTopics{
		Now: r.now, Context: r.ctx, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{accessTopic}, HandleTicket: returned.Ticket,
	}))
	one[nativeclient.ResumeContext](t, r.host(open.Ticket, nativeclient.HostWait))
	one[nativeclient.SendUnfollow](t, accessResume(r, activatedPosition(r.ctx, 10), 30))
}

func TestAccessReturnThatMovesOnAgainStillRetiresTheEarlierRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(9))
	r.settle()
	a, b, c := r.ctx, r.sibling, contextID(t, "scope-third")
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(10, 9)))
	r.live(r.liveCopy(11, 10))
	accessChange(r, a, accessPerson(b))
	accessChange(r, b, accessPerson(a))
	effects := accessMove(r, a, accessPerson(c), 21)
	none[nativeclient.SendRetirement](t, effects)
	effects = r.host(d.Ticket, nativeclient.HostWait)
	none[nativeclient.ResumeContext](t, effects)
	if retire := one[nativeclient.SendRetirement](t, effects); retire.Context != a {
		t.Fatalf("retired %s, want A", retire.Context)
	}
	accessWant(t, accessDrain(r, accessLater(r, c, accessRead(r, effects, c), 12)), c, 10, 11, 12)
}

func TestAccessReturnKeepsTheDeadlineOfAnEarlierRunsReceipt(t *testing.T) {
	t.Parallel()
	held := heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {HandledPosition: 10, ExpiryFloor: 10}})
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostApplied, nativeclient.HostUnopened} {
		for _, again := range []string{"before the deadline", "before the deadline and a third change", "after the deadline", "after a third change"} {
			t.Run(string(outcome)+", held again "+again, func(t *testing.T) {
				t.Parallel()
				r := newRoleRig(t, 10)
				r.connect()
				r.holdReads = true
				a, b := r.ctx, r.sibling
				d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
				receipt := one[nativeclient.SendReceipt](t, r.host(d.Ticket, outcome))
				start := r.now
				accessChange(r.rig, a, accessPerson(b))
				effects := accessChange(r.rig, b, accessPerson(a))
				one[nativeclient.ResumeContext](t, effects)
				accessResume(r.rig, activatedPosition(a, 3), 30)
				hold := func() []nativeclient.Effect {
					return r.step(nativeclient.RoleHeld{Now: r.now, Context: a, Role: held})
				}
				if strings.HasPrefix(again, "before") {
					none[nativeclient.Deliver](t, hold())
				}
				last := a
				if strings.HasSuffix(again, "third change") {
					r.now = r.now.Add(nativeclient.DefaultHeartbeat)
					last = contextID(t, "scope-third")
					accessChange(r.rig, a, accessPerson(last))
				}
				deadline := start.Add(2 * nativeclient.DefaultHeartbeat)
				timer := nativeclient.Timer{Kind: nativeclient.TimerHandover, Context: a, Mailbox: d.Copy.MailboxSubject}
				none[nativeclient.SendRoleCatchup](t, r.step(nativeclient.TimerFired{Now: deadline.Add(-time.Nanosecond), Timer: timer}))
				r.now = deadline
				effects = r.step(nativeclient.TimerFired{Now: deadline, Timer: timer})
				if last != a || again == "after the deadline" {
					effects = append(effects, r.step(nativeclient.RoleHeld{Now: r.now, Context: last, Role: held})...)
				}
				if last != a {
					effects = append(effects, accessRegister(r.rig, last, 31, streamA, 12)...)
				}
				if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != last || read.Request.Position != 10 {
					t.Fatalf("role read %+v, want %s's from the handled position 10", read, last)
				}
				wantCounts(t, r.answer(receipt, success(11, 11)), nativeclient.CountStaleAnswer)
			})
		}
	}
}

func TestAccessReturnKeepsARoleMailboxExclusive(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	a, b := r.ctx, r.sibling
	d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
	accessChange(r.rig, a, accessPerson(b))
	effects := accessChange(r.rig, b, accessPerson(a))
	one[nativeclient.ResumeContext](t, effects)
	accessResume(r.rig, activatedPosition(a, 3), 30)
	effects = r.step(nativeclient.RoleHeld{Now: r.now, Context: a, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{
		roleProject: {HandledPosition: 10, ExpiryFloor: 10},
	})})
	none[nativeclient.SendRoleCatchup](t, effects)
	none[nativeclient.Deliver](t, effects)
	effects = r.host(d.Ticket, nativeclient.HostApplied)
	r.wantReceipt(effects, 11)
	if read := one[nativeclient.SendRoleCatchup](t, effects); read.Context != a || read.Request.Position != 11 {
		t.Fatalf("role read %+v, want A's past the copy its earlier run handled", read)
	}
}
