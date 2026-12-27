package nativeclient_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// busyRole is a role rig whose host has session message 4 open, so a return to its context waits.
func busyRole(t *testing.T) (*roleRig, nativeclient.Deliver, []nativeclient.Effect) {
	t.Helper()
	r := newRoleRig(t, 10)
	r.holdReads = true
	effects := r.connect()
	return r, one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3))), effects
}

// comeBack gives the role up at a change of scope and returns to its context, which waits for the
// host's open session message.
func (r *roleRig) comeBack() {
	r.t.Helper()
	accessChange(r.rig, r.ctx, accessPerson(r.sibling))
	none[nativeclient.ResumeContext](r.t, accessChange(r.rig, r.sibling, accessPerson(r.ctx)))
}

// startAgain ends the open session message, so the context starts again, and leaves that start
// unconfirmed.
func (r *roleRig) startAgain(busy nativeclient.Deliver) *native.NativePosition {
	r.t.Helper()
	w := one[nativeclient.WritePosition](r.t, r.host(busy.Ticket, nativeclient.HostApplied))
	one[nativeclient.ResumeContext](r.t, r.written(w.Write))
	return &w.Position
}

func TestARoleHeldAgainAsksItsOwnRead(t *testing.T) {
	t.Parallel()
	r, _, effects := busyRole(t)
	old := one[nativeclient.SendRoleCatchup](t, effects)
	r.comeBack()
	r.items = []stored{roleCopy(11, 10)}
	fresh := one[nativeclient.SendRoleCatchup](t, r.claim(1, 7, 10))
	wantCounts(t, r.answerRead(old, 0, 10, nil), nativeclient.CountStaleAnswer)
	r.holdReads = false
	r.run([]nativeclient.Effect{fresh})
	r.wantShown("copy 11")
}

func TestAReturnAsksItsRoleReadAgain(t *testing.T) {
	t.Parallel()
	r, busy, _ := busyRole(t)
	r.comeBack()
	earlier := one[nativeclient.SendRoleCatchup](t, r.claim(1, 7, 10))
	again := one[nativeclient.SendRoleCatchup](t, accessResume(r.rig, r.startAgain(busy), 30))
	wantCounts(t, r.answerRead(earlier, 0, 10, nil), nativeclient.CountStaleAnswer)
	r.items, r.holdReads = []stored{roleCopy(11, 10)}, false
	r.run([]nativeclient.Effect{again})
	r.wantShown("copy 11")
}

func TestARoleHeldAgainAfterAReplacedStreamReportsItAndReads(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]uint64{{1, 7}, {2, 1}} {
		for _, checked := range []string{"before the hold", "after the hold"} {
			t.Run(map[bool]string{true: "the same pair", false: "a newer pair"}[pair[0] == 1]+", the tail check "+checked, func(t *testing.T) {
				t.Parallel()
				r, _, _ := busyRole(t)
				replaced := func() []nativeclient.Effect {
					_, id := r.reconnect()
					r.stream = streamB
					return r.tailOK(id, streamB, 12)
				}
				r.comeBack()
				var effects []nativeclient.Effect
				if checked == "before the hold" {
					none[nativeclient.ReportGap](t, replaced())
					effects = r.claim(pair[0], pair[1], 10)
				} else {
					r.claim(pair[0], pair[1], 10)
					effects = r.run(replaced())
				}
				if g := one[nativeclient.ReportGap](t, effects).Gap; g.Kind != native.GapKindStreamReplaced || g.MailboxSubject != r.subject || g.MailboxStreamID != streamB {
					t.Fatalf("report %+v, want the role mailbox's replaced stream", g)
				}
				if read := one[nativeclient.SendRoleCatchup](t, effects); read.Request.Position != 10 {
					t.Fatalf("role read %+v, want the mailbox from 10", read.Request)
				}
			})
		}
	}
}

func TestARoleHeldAgainGivesARefusedCopyOnce(t *testing.T) {
	t.Parallel()
	r, _, effects := busyRole(t)
	r.answerRead(one[nativeclient.SendRoleCatchup](t, effects), 0, 10, nil)
	d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
	receipt := one[nativeclient.SendReceipt](t, r.host(d.Ticket, nativeclient.HostUnopened))
	r.comeBack()
	r.items, r.holdReads = []stored{roleCopy(11, 10), roleCopy(12, 11)}, false
	none[nativeclient.Deliver](t, r.claim(1, 7, 10))
	r.answer(receipt, success(11, 11))
	r.wantShown("copy 12")
}

func TestARoleHeldAgainReadsPastARecordedGap(t *testing.T) {
	t.Parallel()
	r, _, effects := busyRole(t)
	r.items, r.readGaps = []stored{roleCopy(25, 20)}, []native.FrameGap{rangeGap(10, 20)}
	gap := one[nativeclient.ReportGap](t, r.serve(one[nativeclient.SendRoleCatchup](t, effects)))
	d := one[nativeclient.Deliver](t, r.host(gap.Ticket, nativeclient.HostApplied))
	r.comeBack()
	r.host(d.Ticket, nativeclient.HostWait)
	if read := one[nativeclient.SendRoleCatchup](t, r.claim(1, 7, 10)); read.Request.Position != 20 {
		t.Fatalf("role read %+v, want the mailbox past the gap the host recorded", read.Request)
	}
}

func TestARoleHeldAgainWaitsOutAnUnavailableAnswer(t *testing.T) {
	t.Parallel()
	const newer, lost, returned = "a newer pair", "the same pair after a lost connection", "the same pair once the return is done"
	for _, how := range []string{"the same pair", newer, lost, returned} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			r, busy, effects := busyRole(t)
			at := r.armedAt(r.unavailable(one[nativeclient.SendRoleCatchup](t, effects), 3500), nativeclient.TimerRoleRead)
			switch how {
			case lost:
				accessChange(r.rig, r.ctx, accessPerson(r.sibling))
				_, id := r.reconnect()
				r.tailOK(id, streamA, 12)
				none[nativeclient.ResumeContext](t, accessChange(r.rig, r.sibling, accessPerson(r.ctx)))
			case returned:
				r.comeBack()
				accessResume(r.rig, r.startAgain(busy), 30)
			default:
				r.comeBack()
			}
			if how == newer {
				one[nativeclient.SendRoleCatchup](t, r.claim(2, 1, 10))
				return
			}
			none[nativeclient.SendRoleCatchup](t, r.claim(1, 7, 10))
			none[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at.Add(-time.Nanosecond)))
			one[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at))
		})
	}
}

func TestAReturnReadsTheLeaseForAReceiptOfItsEarlierRun(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"with no answer", "answered retry, its timer due before the start is confirmed", "answered retry while the start is not confirmed"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			r, busy, effects := busyRole(t)
			r.answerRead(one[nativeclient.SendRoleCatchup](t, effects), 0, 10, nil)
			d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
			r.comeBack()
			r.claim(1, 7, 10)
			receipt := one[nativeclient.SendReceipt](t, r.host(d.Ticket, nativeclient.HostApplied))
			var at time.Time
			if state == "answered retry, its timer due before the start is confirmed" {
				at = r.armedAt(r.answer(receipt, retry(11, 2000)), nativeclient.TimerReceipt)
			}
			position := r.startAgain(busy)
			if state == "answered retry while the start is not confirmed" {
				wantCounts(t, r.answer(receipt, retry(11, 2000)), nativeclient.CountStaleAnswer)
			}
			if !at.IsZero() {
				r.now = at
			}
			lease := one[nativeclient.ReadLease](t, accessResume(r.rig, position, 30))
			again := one[nativeclient.SendReceipt](t, r.lease(lease, session, 1, 7))
			if !again.Request.Equal(receipt.Request) || again.Attempt == receipt.Attempt {
				t.Fatalf("receipt %+v (attempt %d), want the receipt of 11 as a new attempt", again.Request, again.Attempt)
			}
			if r.answer(again, success(11, 11)); r.roleView().Committed != 11 {
				t.Fatalf("role view %+v, want 11 committed", r.roleView())
			}
		})
	}
}
