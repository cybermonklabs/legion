package nativeclient_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// mailboxCall is a host call of the rig's role mailbox, what a copy or a gap kind.
type mailboxCall struct {
	context, what string
	ticket        uint64
}

// calls is the host calls of the role mailbox among effects, once the host has applied each session
// report among them.
func (r *roleRig) calls(effects []nativeclient.Effect) (out []mailboxCall) {
	r.t.Helper()
	for i := 0; i < len(effects); i++ {
		switch e := effects[i].(type) {
		case nativeclient.Deliver:
			if e.Copy.MailboxSubject == r.subject {
				out = append(out, mailboxCall{e.Context, fmt.Sprintf("copy %d", e.Copy.MailboxSeq), e.Ticket})
			}
		case nativeclient.ReportGap:
			if e.Gap.MailboxSubject == r.subject {
				out = append(out, mailboxCall{e.Context, e.Gap.Kind, e.Ticket})
			} else {
				effects = append(effects, r.hostOf(e.Context, e.Ticket, nativeclient.HostApplied)...)
			}
		}
	}
	return out
}

// wantCall requires effects to hold one host call of the role mailbox, what of context cid.
func (r *roleRig) wantCall(effects []nativeclient.Effect, cid, what string) mailboxCall {
	r.t.Helper()
	got := r.calls(effects)
	if len(got) != 1 || got[0].context != cid || got[0].what != what {
		r.t.Fatalf("host calls of the role mailbox %+v, want %s of context %s", got, what, cid)
	}
	return got[0]
}

func (r *roleRig) noCall(effects []nativeclient.Effect) {
	r.t.Helper()
	if got := r.calls(effects); len(got) != 0 {
		r.t.Fatalf("host calls of the role mailbox %+v, want none", got)
	}
}

func (r *roleRig) holdIn(cid string) []nativeclient.Effect {
	r.t.Helper()
	return r.step(nativeclient.RoleHeld{Now: r.now, Context: cid, Role: heldRole(1, 7, map[string]listenerwire.RoleClaimProject{
		roleProject: {HandledPosition: 10, ExpiryFloor: 10},
	})})
}

// replacedIn gives context cid a new connection whose tail check names streamB.
func (r *roleRig) replacedIn(cid string, tail uint64) []nativeclient.Effect {
	r.t.Helper()
	r.step(nativeclient.Disconnected{Now: r.now, Context: cid})
	ask := one[nativeclient.SendTail](r.t, r.step(nativeclient.Subscribed{Now: r.now, Context: cid}))
	return r.step(nativeclient.TailAnswer{Now: r.now, Context: cid, Answer: listenerwire.CatchupTailAnswer{
		RequestID: ask.Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: tail, TailAt: r.now, Registration: r.registrationOf(cid)},
	}})
}

// moveRole moves the session from context a to b, which holds the role too.
func (r *roleRig) moveRole(a, b string, seq uint64) {
	r.t.Helper()
	accessChange(r.rig, a, accessPerson(b))
	r.holdIn(b)
	accessRegister(r.rig, b, seq, streamA, 15)
}

func (r *roleRig) retryDue(cid string, at time.Time) []nativeclient.Effect {
	r.t.Helper()
	r.now = at
	return r.step(nativeclient.TimerFired{Now: at, Timer: nativeclient.Timer{Kind: nativeclient.TimerHost, Context: cid, Mailbox: r.subject}})
}

func TestARoleMailboxTakesOneHostCallOfAllContexts(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	a, b := r.ctx, r.sibling
	open := r.wantCall(r.live(r.liveRole(roleCopy(11, 10))), a, "copy 11")
	r.moveRole(a, b, 20)
	r.noCall(r.replacedIn(b, 16))
	back := accessChange(r.rig, b, accessPerson(a))
	one[nativeclient.ResumeContext](t, back)
	r.noCall(back)
	r.noCall(append(accessResume(r.rig, activatedPosition(a, 3), 30), r.holdIn(a)...))
	put := r.hostOf(a, open.ticket, nativeclient.HostWait)
	report := r.wantCall(put, b, native.GapKindStreamReplaced)
	r.noCall(r.retryDue(a, r.armedAt(put, nativeclient.TimerHost)))
	r.wantCall(r.hostOf(b, report.ticket, nativeclient.HostApplied), a, "copy 11")
}

func TestAReportWaitsForACallThatAClaimNoLongerNamed(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	open := r.wantCall(r.live(r.liveRole(roleCopy(11, 10))), r.ctx, "copy 11")
	r.claimProjects(1, 7, map[string]listenerwire.RoleClaimProject{"DOCS": {HandledPosition: 1, ExpiryFloor: 1}})
	r.holdIn(r.ctx)
	r.noCall(r.replacedIn(r.ctx, 16))
	r.wantCall(r.hostOf(r.ctx, open.ticket, nativeclient.HostApplied), r.ctx, native.GapKindStreamReplaced)
}

func TestAnEarlierContextsReportWaitsForALaterOnesOpenCall(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	a, b := r.ctx, r.sibling
	one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	r.moveRole(a, b, 20)
	open := r.wantCall(r.replacedIn(b, 16), b, native.GapKindStreamReplaced)
	none[nativeclient.ResumeContext](t, accessChange(r.rig, b, accessPerson(a)))
	r.noCall(r.holdIn(a))
	r.noCall(r.replacedIn(a, 17))
	r.noCall(accessChange(r.rig, a, accessPerson(b)))
	r.wantCall(r.hostOf(b, open.ticket, nativeclient.HostApplied), a, native.GapKindStreamReplaced)
}

func TestAReportAndAReceiptOfTwoContextsDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	a, b := r.ctx, r.sibling
	one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	first := r.wantCall(r.live(r.liveRole(roleCopy(11, 10))), a, "copy 11")
	receipt := one[nativeclient.SendReceipt](t, r.hostOf(a, first.ticket, nativeclient.HostApplied))
	second := r.wantCall(r.live(r.liveRole(roleCopy(12, 11))), a, "copy 12")
	none[nativeclient.SendReceipt](t, r.hostOf(a, second.ticket, nativeclient.HostApplied))
	r.moveRole(a, b, 20)
	report := r.wantCall(r.replacedIn(b, 16), b, native.GapKindStreamReplaced)
	none[nativeclient.ResumeContext](t, accessChange(r.rig, b, accessPerson(a)))
	none[nativeclient.SendRoleCatchup](t, r.holdIn(a))
	last := r.wantReceipt(r.answer(receipt, success(11, 11)), 12)
	none[nativeclient.SendRoleCatchup](t, r.answer(last, success(12, 12)))
	if read := one[nativeclient.SendRoleCatchup](t, r.hostOf(b, report.ticket, nativeclient.HostApplied)); read.Context != a || read.Request.Position != 12 {
		t.Fatalf("role read %+v, want context %s's from 12", read, a)
	}
}

// Each of three contexts owes the role's report, and each answer wait comes after the other
// contexts' retry times.
func TestAPutOffReportHoldsBackNoOtherContexts(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	contexts := []string{r.ctx, r.sibling, contextID(t, "scope-third")}
	open := r.wantCall(r.live(r.liveRole(roleCopy(11, 10))), r.ctx, "copy 11")
	for i, cid := range contexts {
		if i > 0 {
			r.moveRole(contexts[i-1], cid, uint64(20+i))
		}
		r.noCall(r.replacedIn(cid, uint64(16+i)))
	}
	turns := map[string]int{}
	for range 3 * len(contexts) {
		r.now = r.now.Add(2 * nativeclient.DefaultRetry)
		for _, cid := range contexts {
			if at, armed := r.inv.armed[nativeclient.Timer{Kind: nativeclient.TimerHost, Context: cid, Mailbox: r.subject}]; armed && !at.After(r.now) {
				r.noCall(r.retryDue(cid, r.now))
			}
		}
		calls := r.calls(r.hostOf(open.context, open.ticket, nativeclient.HostWait))
		if len(calls) != 1 {
			t.Fatalf("host calls of the role mailbox %+v once the host answered %+v, want one", calls, open)
		}
		open = calls[0]
		turns[open.context]++
	}
	for _, cid := range contexts {
		if turns[cid] != 3 {
			t.Errorf("the contexts' turns %v, want 3 each", turns)
		}
	}
}

func TestOnlyRoleMessagesWaitForTheSavedPlace(t *testing.T) {
	t.Parallel()
	for _, replaced := range []bool{true, false} {
		t.Run(map[bool]string{true: "the stream was replaced", false: "a read names a gap"}[replaced], func(t *testing.T) {
			t.Parallel()
			r, busy, _ := busyRole(t)
			a := r.ctx
			r.comeBack()
			r.holdIn(a)
			tell := one[nativeclient.TellSavedSource](t, r.untold(nativeclient.ContextResumed{Now: r.now, Context: a, Position: r.startAgain(busy)}))
			check := one[nativeclient.SendTail](t, r.untold(nativeclient.Subscribed{Now: r.now, Context: a}))
			r.stream = map[bool]string{true: streamB, false: streamA}[replaced]
			effects := r.tailOK(check.Request.RequestID, r.stream, 12)
			if replaced {
				r.wantCall(effects, a, native.GapKindStreamReplaced)
				return
			}
			r.items, r.readGaps = []stored{roleCopy(25, 20)}, []native.FrameGap{rangeGap(10, 20)}
			gap := r.wantCall(r.serve(one[nativeclient.SendRoleCatchup](t, effects)), a, native.GapKindRetention)
			r.noCall(r.host(gap.ticket, nativeclient.HostApplied))
			r.wantCall(r.step(nativeclient.SavedSourceTold{Now: r.now, Context: a, Ticket: tell.Ticket}), a, "copy 25")
		})
	}
}

func TestAPutOffRoleMessageWaitsForTheSavedPlace(t *testing.T) {
	t.Parallel()
	r, busy, effects := busyRole(t)
	a := r.ctx
	r.answerRead(one[nativeclient.SendRoleCatchup](t, effects), 0, 10, nil)
	open := r.wantCall(r.live(r.liveRole(roleCopy(11, 10))), a, "copy 11")
	r.comeBack()
	r.holdIn(a)
	at := r.armedAt(r.hostOf(a, open.ticket, nativeclient.HostWait), nativeclient.TimerHost)
	tell := one[nativeclient.TellSavedSource](t, r.untold(nativeclient.ContextResumed{Now: r.now, Context: a, Position: r.startAgain(busy)}))
	r.noCall(r.retryDue(a, at))
	r.wantCall(r.step(nativeclient.SavedSourceTold{Now: r.now, Context: a, Ticket: tell.Ticket}), a, "copy 11")
}

func TestARolesLossReportWaitsForTheContextsOwnLossCheck(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.holdReads = true
	open := r.wantCall(r.live(r.liveRole(roleCopy(11, 10))), r.ctx, "copy 11")
	replaced := one[nativeclient.ReportGap](t, r.replacedIn(r.ctx, 4))
	read := one[nativeclient.SendCatchup](t, r.run(r.host(replaced.Ticket, nativeclient.HostApplied)))
	loss := amendedMarker(native.GapKindContextUnknown, r.ctx)
	loss[native.HeaderMailboxStreamID] = []string{streamB}
	marker := one[nativeclient.ReportGap](t, r.live(serviceFrame(t, loss, r.mailbox, 1, streamB, read.Request.RequestID, 0, nil)))
	check := one[nativeclient.SendTail](t, r.host(marker.Ticket, nativeclient.HostApplied))
	r.noCall(r.host(open.ticket, nativeclient.HostApplied))
	r.wantCall(r.tailOK(check.Request.RequestID, streamB, 4), r.ctx, native.GapKindStreamReplaced)
}

// The registration of a context that started again is not answered when the context meets its own
// loss marker, and the host puts off the session's report that the check's answer brings.
func TestASessionReportHoldsUpNoRoleAfterTheOwnLossCheck(t *testing.T) {
	t.Parallel()
	r, busy, _ := busyRole(t)
	r.comeBack()
	r.holdIn(r.ctx)
	r.step(nativeclient.ContextResumed{Now: r.now, Context: r.ctx, Position: r.startAgain(busy)})
	start := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	one[nativeclient.SendRegistration](t, start)
	r.tailOK(one[nativeclient.SendTail](t, start).Request.RequestID, streamA, 12)
	marker := one[nativeclient.ReportGap](t, r.live(republished(t, amendedMarker(native.GapKindContextUnknown, r.ctx), r.mailbox, 5, 4, nil)))
	told := r.host(marker.Ticket, nativeclient.HostApplied)
	r.written(one[nativeclient.WritePosition](t, told).Write)
	var session, role []nativeclient.ReportGap
	for _, g := range all[nativeclient.ReportGap](r.tailOK(one[nativeclient.SendTail](t, told).Request.RequestID, streamB, 13)) {
		if g.Gap.MailboxSubject == r.subject {
			role = append(role, g)
		} else {
			session = append(session, g)
		}
	}
	if len(session) != 1 || len(role) != 1 {
		t.Fatalf("%d session and %d role reports of the new stream, want one each", len(session), len(role))
	}
	r.host(session[0].Ticket, nativeclient.HostWait)
	one[nativeclient.SendRoleCatchup](t, r.host(role[0].Ticket, nativeclient.HostApplied))
}

// Catch-up can have given a registration's answer before the loss that the context then meets, so
// only the answer to the check's own tail request ends the check.
func TestAnOlderRegistrationAnswerDoesNotEndTheOwnLossCheck(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "with the check's request in flight", true: "after a lost connection"}[lost], func(t *testing.T) {
			t.Parallel()
			r, busy, _ := busyRole(t)
			r.comeBack()
			r.holdIn(r.ctx)
			r.step(nativeclient.ContextResumed{Now: r.now, Context: r.ctx, Position: r.startAgain(busy)})
			start := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
			registration := one[nativeclient.SendRegistration](t, start)
			r.answerRead(one[nativeclient.SendRoleCatchup](t, r.tailOK(one[nativeclient.SendTail](t, start).Request.RequestID, streamA, 12)), 0, 10, nil)
			open := r.wantCall(r.live(r.liveRole(roleCopy(11, 10))), r.ctx, "copy 11")
			retry := r.armedAt(r.host(open.ticket, nativeclient.HostWait), nativeclient.TimerHost)
			marker := one[nativeclient.ReportGap](t, r.live(republished(t, amendedMarker(native.GapKindContextUnknown, r.ctx), r.mailbox, 5, 4, nil)))
			told := r.host(marker.Ticket, nativeclient.HostApplied)
			check := one[nativeclient.SendTail](t, told).Request.RequestID
			r.registered(r.ctx, registration, 30)
			if lost {
				r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			}
			r.noCall(r.written(one[nativeclient.WritePosition](t, told).Write))
			if v := r.view(); !v.Registered {
				t.Fatalf("view %+v, want the registration taken", v)
			}
			r.noCall(r.retryDue(r.ctx, retry))
			if lost {
				check = one[nativeclient.SendTail](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})).Request.RequestID
			}
			r.wantCall(r.tailOK(check, streamA, 12), r.ctx, "copy 11")
		})
	}
}
