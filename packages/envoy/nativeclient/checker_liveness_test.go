package nativeclient_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func recordFailures(r *rig) func() []string {
	var got []string
	r.inv.fail = func(format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) }
	return func() []string { return got }
}

func wantFailure(t *testing.T, failures []string, want string) {
	t.Helper()
	if !slices.ContainsFunc(failures, func(f string) bool { return strings.Contains(f, want) }) {
		t.Fatalf("the checker recorded %q, want a failure that says %q", failures, want)
	}
}

// In the two-recovery case, the Machine checker takes a report during the Handle only under the key
// of the recovery outstanding: the first challenge's until its report succeeds, then none, then the
// later challenge's. Catches: a checker that takes the key of any challenge the context took, so a
// report under the first recovery's key during the second passes.
func TestTheInvariantCheckerTakesOnlyTheOutstandingRecoverysReport(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	deliver, report := handleUnfollowRefused(t, r)
	first := report.Gap.RecordKey
	if got := r.inv.recoveries[r.ctx]; got != first || !r.inv.recoveryReport(r.ctx, deliver.Ticket, &report.Gap) {
		t.Fatalf("during the first recovery the checker's key is %q, want %q, which its report carries", got, first)
	}
	reg := one[nativeclient.SendRegistration](t, r.host(report.Ticket, nativeclient.HostApplied))
	if key, ok := r.inv.recoveries[r.ctx]; ok {
		t.Fatalf("the first report's success left the recovery of %q outstanding", key)
	}
	again := one[nativeclient.SendUnfollow](t, r.registered(r.ctx, reg, 9))
	tail := one[nativeclient.SendTail](t, r.unfollowAnswer(again, refusalOf(listenerwire.CatchupRefusalUnknown)))
	second := one[nativeclient.ReportGap](t, r.challengeTail(r.ctx, tail.Request.RequestID, r.laterChallenge()))
	stale := second.Gap
	stale.RecordKey = first
	if r.inv.recoveryReport(r.ctx, deliver.Ticket, &stale) {
		t.Fatalf("during the second recovery the checker takes a report under the first recovery's key %s", first)
	}
	if !r.inv.recoveryReport(r.ctx, deliver.Ticket, &second.Gap) {
		t.Fatalf("during the second recovery the checker refuses its own report under %s", second.Gap.RecordKey)
	}
}

// In the two-recovery case on the session rig, the fake host takes a report during the Handle only
// under the key of the recovery outstanding, as the rig tracks it from what the session's machine
// took: the first report under the first challenge's key, the second under the later one's, and a
// report under the first key during the second recovery is an overlap. Catches: a rig that offers
// every challenge the wire carried, so the first recovery's key passes during the second.
func TestTheFakeHostTakesOnlyTheOutstandingRecoverysReportInTheSessionRig(t *testing.T) {
	t.Parallel()
	handled := make(chan error, 1)
	var mu sync.Mutex
	var keys [][]string
	var probes []string
	r := startPreparedSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), nil, func(r *sessionRig) {
		r.host.handle = func(ctx context.Context, _ nativeclient.Copy) (nativeclient.HostOutcome, error) {
			err := r.host.withUnfollowRecovery(r.mailbox, func() error { return r.s.UnfollowInEachContext(ctx, originTopic) })
			handled <- err
			return nativeclient.HostApplied, err
		}
		r.host.report = func(ctx context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
			mu.Lock()
			defer mu.Unlock()
			keys = append(keys, r.challengeKeys(g.Context))
			if len(keys) == 2 {
				probes = probeReport(ctx, r, keys[0])
			}
			return nativeclient.HostApplied, nil
		}
	})
	r.connect(3)
	r.readDone()
	r.frame(r.liveCopyFor(4, 3))
	tails := func() int {
		return len(slices.DeleteFunc(r.published.all(), func(p published) bool { return p.msg.Subject != verbSubject(t, listenerwire.CatchupVerbTail, r.ctx) }))
	}
	firstBinding := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, t0)
	laterBinding := firstBinding
	laterBinding.Revision = 9
	for i, b := range []native.ContextBinding{firstBinding, laterBinding} {
		sent := tails()
		r.answerTopic(r.requestOf(listenerwire.CatchupVerbUnfollow, i+1), listenerwire.CatchupVerbUnfollow, refusalOf(listenerwire.CatchupRefusalUnknown))
		tail := r.requestOf(listenerwire.CatchupVerbTail, sent+1)
		answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: r.tailRequest(tail), Challenge: b}}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
		reg := r.requestOf(listenerwire.CatchupVerbRegister, i+1)
		answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	}
	r.answerTopic(r.requestOf(listenerwire.CatchupVerbUnfollow, 3), listenerwire.CatchupVerbUnfollow, nil)
	if err := testwait.Receive(t, "the unfollow after its two recoveries", handled); err != nil {
		t.Fatalf("UnfollowInEachContext: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := [][]string{{recordKeyOf(t, firstBinding)}, {recordKeyOf(t, laterBinding)}}
	if len(probes) == 0 {
		t.Fatalf("a report under the first recovery's key %s during the second recovery passed the fake host", want[0][0])
	}
	if !slices.EqualFunc(keys, want, slices.Equal[[]string]) {
		t.Fatalf("the rig offered the keys %q at the two reports, want %q: the recovery outstanding's alone", keys, want)
	}
}

func probeReport(ctx context.Context, r *sessionRig, keys []string) []string {
	probe := newFakeHost()
	probe.challengeKeys = r.challengeKeys
	probe.handle = func(c context.Context, _ nativeclient.Copy) (nativeclient.HostOutcome, error) {
		return nativeclient.HostApplied, probe.withUnfollowRecovery(r.mailbox, func() error {
			for _, key := range keys {
				if _, err := probe.ReportGap(c, nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: r.ctx, RecordKey: key}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	_, _ = probe.Handle(ctx, nativeclient.Copy{MailboxSubject: r.mailbox})
	probe.mu.Lock()
	defer probe.mu.Unlock()
	return slices.Clone(probe.violations)
}

// A challenge the machine refuses gives the Machine checker no recovery: one that answers a tail
// check sent before a registration result the context took, which the machine sends again, and one
// that answers a registration attempt its timeout's retry superseded, which the machine counts as
// stale. A report under either one's key beside the Handle is no recovery's report. Catches: a
// checker that takes every challenge an answer carries, so a report under a stale key passes beside
// the Handle.
func TestTheInvariantCheckerTakesOnlyTheChallengesTheMachineTakes(t *testing.T) {
	t.Parallel()
	for _, answered := range []string{"tail check", "registration"} {
		t.Run(answered, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			deliver, report := handleUnfollowRefused(t, r)
			effects := r.host(report.Ticket, nativeclient.HostApplied)
			reg := one[nativeclient.SendRegistration](t, effects)
			if answered == "tail check" {
				stale := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 5, 0))).Request.RequestID
				r.registered(r.ctx, reg, 9)
				one[nativeclient.SendTail](t, r.challengeTail(r.ctx, stale, r.laterChallenge()))
			} else {
				one[nativeclient.SendRegistration](t, r.fire(nativeclient.TimerRegistration, r.armedAt(effects, nativeclient.TimerRegistration)))
				if refused := r.challengeRegistration(r.ctx, reg.Request, r.laterChallenge(), time.Time{}); !hasCount(refused, nativeclient.CountStaleAnswer) {
					t.Fatalf("precondition: the superseded attempt's challenge was taken: %s", show(refused))
				}
			}
			gap := nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: r.ctx, RecordKey: recordKeyOf(t, r.laterChallenge())}
			if key, ok := r.inv.recoveries[r.ctx]; ok || r.inv.recoveryReport(r.ctx, deliver.Ticket, &gap) {
				t.Fatalf("the checker holds the recovery of %q and takes a report under the refused challenge's key %s beside the Handle", key, gap.RecordKey)
			}
		})
	}
}

// In the session rig, a challenge the session's machine refuses, one that answers a tail check sent
// before the registration result the machine took, gives the fake host no recovery key and does not
// date the context's challenge: a report under its key beside the Handle is an overlap. Catches: a
// rig that takes every challenge an answer carries, so a report under a refused challenge's key
// passes beside the Handle.
func TestTheFakeHostTakesNoReportUnderAChallengeTheMachineRefused(t *testing.T) {
	t.Parallel()
	r := startPreparedSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), nil, func(r *sessionRig) {
		r.host.handle = func(ctx context.Context, _ nativeclient.Copy) (nativeclient.HostOutcome, error) {
			return nativeclient.HostApplied, r.host.withUnfollowRecovery(r.mailbox, func() error { return r.s.UnfollowInEachContext(ctx, originTopic) })
		}
	})
	r.connect(3)
	r.readDone()
	r.frame(r.liveCopyFor(4, 3))
	r.answerTopic(r.requestOf(listenerwire.CatchupVerbUnfollow, 1), listenerwire.CatchupVerbUnfollow, refusalOf(listenerwire.CatchupRefusalUnknown))
	challenge := func(tail published, b native.ContextBinding) {
		answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: r.tailRequest(tail), Challenge: b}}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
	}
	first := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, t0)
	challenge(r.requestOf(listenerwire.CatchupVerbTail, 2), first)
	reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	r.frame(republished(t, copyHeader(t, r.mailbox, streamB, 5), r.mailbox, 5, 0, envelopeBody(t, 5)))
	stale := r.requestOf(listenerwire.CatchupVerbTail, 3)
	answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	later := first
	later.Revision = 9
	challenge(stale, later)
	r.requestOf(listenerwire.CatchupVerbTail, 4)
	if probes := probeReport(testwait.Context(t), r, []string{recordKeyOf(t, later)}); len(probes) == 0 {
		t.Fatalf("a report under the refused challenge's key %s passed the fake host beside the Handle", recordKeyOf(t, later))
	}
	r.mu.Lock()
	at := r.challengedAt[r.ctx]
	r.mu.Unlock()
	if sent := slices.IndexFunc(r.published.all(), func(p published) bool { return p.msg == stale.msg }); at > sent {
		t.Fatalf("the rig dates the context's challenge at publish %d, after the refused challenge's tail check at %d", at, sent)
	}
}

// The liveness rule finds each lane that cannot move: an item held with the host whose call never
// went, an item the host answered wait for with no retry armed, a role read held for its retry with
// no role read timer armed, a refused role copy whose refusal receipt is neither pending nor
// queued, an end owing its Close with nothing outstanding, and a change the end left in progress;
// each case holds no failure before the tampering that breaks it. Catches: a checker that asserts
// no liveness, which let stalls past every rig case, and one that sees no role read hold or no
// refused role copy, so a failed role read never asked again or a refused copy whose receipt was
// never queued passes.
func TestTheInvariantCheckerFindsALaneThatCannotMove(t *testing.T) {
	t.Parallel()
	t.Run("a held call that never went", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		failures := recordFailures(r)
		r.settle()
		one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		wantNoFailure(t, failures())
		r.inv.calls = nil
		r.inv.live()
		wantFailure(t, failures(), "no host call of that ticket went")
	})
	t.Run("a waiting item with no retry", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		failures := recordFailures(r)
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		r.host(d.Ticket, nativeclient.HostWait)
		wantNoFailure(t, failures())
		delete(r.inv.armed, nativeclient.Timer{Kind: nativeclient.TimerHost, Context: r.ctx})
		r.inv.live()
		wantFailure(t, failures(), "with no retry armed")
	})
	t.Run("a role read held with no retry", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		failures := recordFailures(r.rig)
		r.holdReads = true
		read := one[nativeclient.SendRoleCatchup](t, r.connect())
		r.armedAt(r.step(nativeclient.RequestFailed{Now: r.now, Context: r.ctx, Verb: listenerwire.CatchupVerbCatchup, RequestID: read.Request.Request}), nativeclient.TimerRoleRead)
		wantNoFailure(t, failures())
		delete(r.inv.armed, nativeclient.Timer{Kind: nativeclient.TimerRoleRead, Context: r.ctx, Mailbox: r.subject})
		r.inv.live()
		wantFailure(t, failures(), "holds its role read for its retry with no role read timer armed")
	})
	t.Run("a refused role copy with no receipt", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		failures := recordFailures(r.rig)
		r.connect()
		r.run(r.live(r.roleFamilyFrame(11, 10)))
		if v := r.roleView(); v.Pending != 11 {
			t.Fatalf("precondition: role view %+v, want the refusal receipt of 11 pending", v)
		}
		wantNoFailure(t, failures())
		nativeclient.DropRoleReceipts(r.m, r.ctx)
		r.inv.live()
		wantFailure(t, failures(), "holds a refused copy whose refusal receipt is neither pending nor queued")
	})
	t.Run("an end owing its close", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		failures := recordFailures(r)
		r.settle()
		one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
		none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
		wantNoFailure(t, failures())
		r.inv.calls = nil
		r.inv.live()
		wantFailure(t, failures(), "the session's end sent no Close")
	})
	t.Run("a change the end left", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		failures := recordFailures(r)
		r.settle()
		one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		r.step(nativeclient.EndSession{Now: r.now})
		wantNoFailure(t, failures())
		r.inv.changes[r.ctx] = map[uint64]bool{7: true}
		r.inv.live()
		wantFailure(t, failures(), "left changes")
	})
}

// The withheld rule compares a count the step ended with the WithheldCopies it emitted: a count of
// two withheld items ended with no WithheldCopies, or with one of a smaller count, breaks it, and
// one of that count keeps it. Catches: a checker that reads only the count left over, so a machine
// that resets the count without telling it passes.
func TestTheInvariantCheckerComparesAnEndedWithheldCountWithTheEffect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		told uint64
		fail bool
	}{{"none told", 0, true}, {"fewer told", 1, true}, {"the count told", 2, false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			failures := recordFailures(r)
			r.settle()
			before := r.inv.snapshot()
			b := before[r.ctx]
			b.request, b.withheld = "request-1", 2
			before[r.ctx] = b
			r.inv.after(before, map[string]uint64{r.ctx: tc.told})
			if got := len(failures()) > 0; got != tc.fail {
				t.Fatalf("the checker recorded %q for %d of 2 withheld items told, want a failure %t", failures(), tc.told, tc.fail)
			}
		})
	}
}

// The activation rule holds on every step, not only the one where the point becomes known: a
// restore bound or a floor at or above a point known since an earlier step breaks it at the next
// check. Catches: a checker that looks only at the step where the point becomes known, so a
// replacement that keeps a known point passes.
func TestTheInvariantCheckerChecksAKnownActivationPointOnEveryStep(t *testing.T) {
	t.Parallel()
	for _, bound := range []string{"restored_through", "floor"} {
		t.Run(bound, func(t *testing.T) {
			t.Parallel()
			through := uint64(1)
			r, id := restoredRig(t, &through)
			failures := recordFailures(r)
			r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 1, 0, false)
			r.restoredMarker(id, rebuildMarkerHeader(streamB), 2, 1, true)
			wantNoFailure(t, failures())
			if bound == "floor" {
				r.inv.floors[r.ctx] = 2
			} else {
				r.inv.bounds[r.ctx] = restoreBound{stream: streamB, through: 2}
			}
			r.inv.after(r.inv.snapshot(), nil)
			wantFailure(t, failures(), "activated at 2, at or below")
		})
	}
}

func wantNoFailure(t *testing.T, failures []string) {
	t.Helper()
	if len(failures) > 0 {
		t.Fatalf("the checker recorded %q before the case broke a rule", failures)
	}
}

// A role mailbox whose context is connected and whose pair holds sends the receipt it owes or holds
// a timer for it, a queued one with none sent included: the refusal receipt of 12, left queued
// behind receipt 11 by a lost connection once 11 succeeded, breaks the rule while the context is
// connected and nothing sends it. Catches: a checker that sees only a receipt already sent, so a
// queued receipt that never goes passes.
func TestTheInvariantCheckerFindsAQueuedRoleReceiptThatNeverGoes(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	failures := recordFailures(r.rig)
	r.connect()
	s11 := r.wantReceipt(r.push(roleCopy(11, 10)), 11)
	r.run(r.live(r.roleFamilyFrame(12, 11)))
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	none[nativeclient.SendReceipt](t, r.answer(s11, success(11, 11)))
	if v := r.roleView(); v.Pending != 0 || !slices.Equal(v.Queued, []uint64{12}) {
		t.Fatalf("precondition: role view %+v, want the refusal receipt of 12 queued with none sent", v)
	}
	wantNoFailure(t, failures())
	r.inv.subscribed[r.ctx] = true
	r.inv.live()
	wantFailure(t, failures(), "owes a role receipt with no receipt or lease timer armed")
}

// A position write that failed waits for its retry with the write timer armed, at the session's
// end as before it: an end that waits for that write with no timer armed cannot move, though no
// write is in flight. Catches: a checker that counts a failed write as one in flight, so an end
// that never retries it, and never closes, passes.
func TestTheInvariantCheckerFindsAFailedWriteWithNoRetry(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	failures := recordFailures(r)
	r.settle()
	w := one[nativeclient.WritePosition](t, r.host(one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3))).Ticket, nativeclient.HostApplied))
	r.armedAt(r.step(nativeclient.PositionWriteFailed{Now: r.now, Context: r.ctx, Write: w.Write}), nativeclient.TimerWrite)
	retire := one[nativeclient.SendRetirement](t, r.step(nativeclient.EndSession{Now: r.now}))
	none[nativeclient.Close](t, r.retirementAnswer(retire, nil))
	wantNoFailure(t, failures())
	delete(r.inv.armed, nativeclient.Timer{Kind: nativeclient.TimerWrite, Context: r.ctx})
	r.inv.live()
	wantFailure(t, failures(), fmt.Sprintf("holds position writes [%d] for their retry with no write timer armed", w.Write))
}

// The activation rule takes its floor, its exemption and its restore boundary from the position
// before a step and the tail answers, not from the machine's position after the step: each case
// drives a real pair change that a machine fault breaks inside that step. A pair change that
// writes the kept mailbox_seq 20 and then zeroes it in memory lets the reread's marker of the new
// pair at 12, above restored_through 10 and one the context passed before the change, activate, at
// or below the floor 20 the change kept; a pair change that keeps the start's activation at 0 is
// exempt no more, at or below the floor 3; and one that keeps an activation at 2 breaks the
// restored_through 5 a tail named for the context's own stream after it activated.
// Catches: a checker that takes the floor from the machine's position after the step or from the
// machine's own floor, exempts point 0 of a context that started activated after a pair change, or
// drops a boundary that comes after the activation.
func TestTheInvariantCheckerDerivesTheActivationFloorFromThePosition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want string
		run  func(t *testing.T) (*rig, func())
	}{{
		name: "a pair change that loses the kept mailbox_seq",
		want: "activated at 12, at or below the floor 20",
		run: func(t *testing.T) (*rig, func()) {
			r := newRig(t, func(cc *nativeclient.ContextConfig) {
				withPosition(20, 20)(cc)
				cc.Position.MailboxStreamID = streamB
			})
			through := uint64(10)
			read := one[nativeclient.SendCatchup](t, r.tailRestored(r.subscribe(), streamB, 21, &through)).Request
			answer := r.pairCheck(read.RequestID, streamB, 21, cursorOf(read))
			answer.RestoredThrough = &through
			return r, func() {
				w := one[nativeclient.WritePosition](t, r.stepBroken(answer, func() { nativeclient.LoseMailboxSeq(r.m, r.ctx) }))
				reread := one[nativeclient.SendCatchup](t, r.written(w.Write)).Request.RequestID
				r.live(serviceFrame(t, registrationMarkerHeader(streamB, 6), r.mailbox, 12, streamB, reread, 0, nil))
			}
		},
	}, {
		name: "a pair change that keeps the start's activation",
		want: "activated at 0, at or below the floor 3",
		run: func(t *testing.T) (*rig, func()) {
			r := newRig(t, activatedAt(3))
			read := r.connect(3).Request
			answer := r.pairCheck(read.RequestID, streamA, 4, cursorOf(read))
			return r, func() { r.stepBroken(answer, func() { nativeclient.SetActivationPoint(r.m, r.ctx, 0) }) }
		},
	}, {
		name: "a pair change that keeps an activation a later restore bounds",
		want: "activated at 2, at or below restored_through 5",
		run: func(t *testing.T) (*rig, func()) {
			through := uint64(1)
			r, id := restoredRig(t, &through)
			r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 1, 0, false)
			r.restoredMarker(id, rebuildMarkerHeader(streamB), 2, 1, true)
			r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			later := uint64(5)
			read := one[nativeclient.SendCatchup](t, r.tailRestored(r.subscribe(), streamB, 9, &later)).Request
			answer := r.pairCheck(read.RequestID, streamB, 3, cursorOf(read))
			return r, func() { r.stepBroken(answer, func() { nativeclient.SetActivationPoint(r.m, r.ctx, 2) }) }
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, broken := tc.run(t)
			failures := recordFailures(r)
			broken()
			wantFailure(t, failures(), tc.want)
		})
	}
}

// A first write's found record gives the activation rule its floor and its exemption from the
// record: each case breaks the step that takes the record with a machine fault that activates. A
// record of the context's identity and pair at mailbox_seq 20 floors the point at 20, so an
// activation at 12 breaks it; and a record of another identity, or of another pair than the
// registered position, ends the exemption of a context that started activated, so its activation
// at 0 breaks the floor 20. Catches: a checker whose found-record floor is 0, or that exempts every
// start, so a found record that keeps the start's activation passes.
func TestTheInvariantCheckerTakesTheFloorAndTheExemptionOfAFoundRecordFromIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		activated bool
		stream    string
		pair      uint64
		point     uint64
		want      string
	}{
		{"the context's identity and pair", false, streamB, registrationSeq, 12, "activated at 12, at or below the floor 20"},
		{"another identity", true, streamA, registrationSeq, 0, "activated at 0, at or below the floor 20"},
		{"another pair", true, streamB, 6, 0, "activated at 0, at or below the floor 20"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _, w := startedWithNoRecord(t, tc.activated)
			failures := recordFailures(r)
			found := *positionAt(r.ctx, 20, 20)
			found.MailboxStreamID, found.RegistrationSeq = tc.stream, tc.pair
			r.stepBroken(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found}, func() { nativeclient.SetActivationPoint(r.m, r.ctx, tc.point) })
			wantFailure(t, failures(), tc.want)
		})
	}
}

// The activation rule takes the point from the markers of the context's own mailbox that the
// checker has seen, whatever the machine assumes: under a registration captured under the
// restored identity, no rebuild_complete is the point, since fan-out stores that registration's
// marker above restored_through. The context restarts, not activated, under streamB with its
// registration captured under streamB, and its connect tail check names restored_through 10; a
// machine fault inside the step that passes the old rebuild_complete at 12 activates there, and
// that step fails, with the hook told of 12 taken and no point decided. Catches: a checker that
// bounds the point only by the floor and restored_through, so an old rebuild_complete that takes
// the place of a fresh registration's marker passes.
func TestTheInvariantCheckerFailsAnActivationAtARebuildCompleteUnderTheRestoredCapture(t *testing.T) {
	t.Parallel()
	through := uint64(10)
	r, read := restartedUnder(t, streamB, &through)
	failures, misses := recordMisses(r)
	r.restoredSibling(read, 11, 0)
	wantNoFailure(t, failures())
	rebuild := serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 12, streamB, read, 11, nil)
	r.stepBroken(nativeclient.LiveMessage{Now: r.now, Context: r.ctx, Header: rebuild.header, Data: rebuild.data}, func() { nativeclient.SetActivationPoint(r.m, r.ctx, 12) })
	if want := []activationMiss{{context: r.ctx, took: 12}}; !slices.Equal(misses(), want) {
		t.Fatalf("the activation at the rebuild_complete at 12 left the checker's misses %+v; want %+v", misses(), want)
	}
	wantFailure(t, failures(), "since its registration was captured under mbx-b, the restored identity")
}

// While no registration marker in force is seen above restored_through, the first
// rebuild_complete above it is the activation point, and an activation at a later one breaks the
// rule at once. The context restarts, not activated, under streamB with its registration captured
// under streamA, an identity before the restore, and its connect tail check names restored_through
// 10: the restore kept that registration's marker, at 5, and the rebuild_complete markers at 12 and
// 13 arrive while the write of 5 is in flight. A machine fault inside the step that confirms that
// write, in which the machine passes 12, activates at 13, and the hook is told of 13 taken and 12
// decided. Catches: a checker that takes any rebuild_complete above restored_through, not the first,
// so an activation that passes its point passes.
func TestTheInvariantCheckerFailsAnActivationPastTheFirstRebuildCompleteAboveRestoredThrough(t *testing.T) {
	t.Parallel()
	through := uint64(10)
	r, read := restartedUnder(t, streamA, &through)
	failures, misses := recordMisses(r)
	w := one[nativeclient.WritePosition](t, r.live(serviceFrame(t, registrationMarkerHeader(streamB, registrationSeq), r.mailbox, 5, streamB, read, 0, nil)))
	r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 12, streamB, read, 5, nil))
	r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 13, streamB, read, 12, nil))
	wantNoFailure(t, failures())
	r.stepBroken(nativeclient.PositionWritten{Now: r.now, Context: r.ctx, Write: w.Write}, func() { nativeclient.SetActivationPoint(r.m, r.ctx, 13) })
	if v := r.view(); v.MailboxSeq != 12 {
		t.Fatalf("precondition: view %+v after the write of 5 was confirmed; want the rebuild_complete at 12 passed", v)
	}
	if want := []activationMiss{{context: r.ctx, took: 13, want: 12}}; !slices.Equal(misses(), want) || len(failures()) == 0 {
		t.Fatalf("the activation at 13 left the checker's misses %+v and %d failures; want the misses %+v", misses(), len(failures()), want)
	}
}

// restartedUnder is a rig whose context restarts, not activated, at (0, 0) of positionAt's pair
// under streamB, whose connect tail check answers streamB at 14 with through as its
// restored_through (nil for none) and that pair captured under captured; it returns the rig and
// the merged read from 0 that follows.
func restartedUnder(t *testing.T, captured string, through *uint64) (*rig, string) {
	t.Helper()
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(0, 0)(cc)
		cc.Position.MailboxStreamID = streamB
	})
	read := one[nativeclient.SendCatchup](t, r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, RestoredThrough: through, Answer: listenerwire.CatchupTailAnswer{
		RequestID: r.subscribe(),
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 14, TailAt: r.now, Registration: tailRegistration(captured, r.now)},
	}})).Request
	if read.ReadSeq == nil || *read.ReadSeq != 0 {
		t.Fatalf("precondition: the connect read is %+v; want the merged view from read_seq 0", read)
	}
	return r, read.RequestID
}

// recordMisses records the checker's failures, and the activations its hook is told it failed.
func recordMisses(r *rig) (failures func() []string, misses func() []activationMiss) {
	failures = recordFailures(r)
	var got []activationMiss
	r.inv.missed = func(m activationMiss) { got = append(got, m) }
	return failures, func() []activationMiss { return got }
}

// restoredMarkerInput is the live message of the catch-up frame of read id of the marker with
// header, stored at seq of the context's own mailbox under streamB and chained to last.
func (r *rig) restoredMarkerInput(id string, header map[string][]string, seq, last uint64) nativeclient.LiveMessage {
	msg := serviceFrame(r.t, header, r.mailbox, seq, streamB, id, last, nil)
	return nativeclient.LiveMessage{Now: r.now, Context: r.ctx, Header: msg.header, Data: msg.data}
}

// restoreFault is a machine fault a self-test of the activation rule breaks the step of the marker
// at at with, the misses it wants the hook told of in that step (each of the rig's context), and
// what the failure says.
type restoreFault struct {
	name  string
	at    uint64
	fault func(*rig)
	want  []activationMiss
	says  string
}

// marker passes the marker with header at seq of read id, chained to last, and requires the
// context activated after it or not; at f's step it breaks that step with f's fault instead,
// requires f's misses and failure, and says it did.
func (f restoreFault) marker(t *testing.T, r *rig, id string, header map[string][]string, seq, last uint64, activated bool, failures func() []string, misses func() []activationMiss) bool {
	t.Helper()
	if seq != f.at {
		r.restoredMarker(id, header, seq, last, activated)
		return false
	}
	r.stepBroken(r.restoredMarkerInput(id, header, seq, last), func() { f.fault(r) })
	want := slices.Clone(f.want)
	for i := range want {
		want[i].context = r.ctx
	}
	if !slices.Equal(misses(), want) {
		t.Fatalf("the fault at %d left the checker's misses %+v; want %+v", seq, misses(), want)
	}
	wantFailure(t, failures(), f.says)
	return true
}

// History X: the context restarts, not activated, at (0, 0) under streamB with its registration
// captured under streamA, before the restore, and its connect tail check names restored_through
// 10. The rig stores no marker of its pair at or below 10; then the sibling's copy at 11, the
// rebuild_complete at 12, the sibling's copy at 13 and the pair's marker at 14. A machine that
// activates at 14 breaks no rule. A machine fault that activates at the rebuild_complete fails in
// that step, with the hook told of 12 taken and no point decided; one that passes the marker at 14
// and takes no point fails in that step, with the hook told of 14 decided while the machine waits.
// Catches: a checker that takes the first rebuild_complete above restored_through under any
// capture before the restore, so X's copy at 13 is dropped unseen, and one that checks only a
// known point, so a context that reads past its point passes.
func TestTheInvariantCheckerTakesHistoryXsPointAtTheMarkerAboveTheRebuildComplete(t *testing.T) {
	t.Parallel()
	for _, f := range []restoreFault{
		{name: "a correct machine"},
		{name: "an activation at the rebuild_complete", at: 12, fault: func(r *rig) { nativeclient.SetActivationPoint(r.m, r.ctx, 12) },
			want: []activationMiss{{took: 12}}, says: "since the rig stored no marker of that pair at or below restored_through"},
		{name: "a read past the marker", at: 14, fault: func(r *rig) { nativeclient.ForgetActivationPoint(r.m, r.ctx) },
			want: []activationMiss{{want: 14, waiting: true}}, says: "knows no activation point at read_seq 14"},
	} {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			through := uint64(10)
			r, read := restartedUnder(t, streamA, &through)
			failures, misses := recordMisses(r)
			r.restoredSibling(read, 11, 0)
			if f.marker(t, r, read, rebuildMarkerHeader(streamB), 12, 11, false, failures, misses) {
				return
			}
			r.restoredSibling(read, 13, 12)
			if f.marker(t, r, read, registrationMarkerHeader(streamB, registrationSeq), 14, 13, true, failures, misses) {
				return
			}
			wantNoFailure(t, failures())
		})
	}
}

// History Y: the context restarts as in X, but the rig stores its pair's marker at 5, at or below
// restored_through 10, which the restore kept; then the sibling's copy at 11, the rebuild_complete
// at 12, the sibling's copy at 13 and the pair's marker stored again at 14. A machine that
// activates at 12 breaks no rule, the marker at 14 included. A machine fault that passes the
// rebuild_complete and takes no point fails in that step, with the hook told of 12 decided while
// the machine waits; one that moves its point to the marker at 14 fails in that step, with the hook
// told of 14 taken and 12 decided. Catches: a checker that takes the first marker of the pair above
// restored_through wherever it is stored, so Y's marker stored again fails a correct machine, and
// one that checks only a known point.
func TestTheInvariantCheckerTakesHistoryYsPointAtTheRebuildCompleteAboveTheKeptMarker(t *testing.T) {
	t.Parallel()
	for _, f := range []restoreFault{
		{name: "a correct machine"},
		{name: "a read past the rebuild_complete", at: 12, fault: func(r *rig) { nativeclient.ForgetActivationPoint(r.m, r.ctx) },
			want: []activationMiss{{want: 12, waiting: true}}, says: "knows no activation point at read_seq 12"},
		{name: "a point moved to the marker stored again", at: 14, fault: func(r *rig) { nativeclient.SetActivationPoint(r.m, r.ctx, 14) },
			want: []activationMiss{{took: 14, want: 12}}, says: "activated at 14"},
	} {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			through := uint64(10)
			r, read := restartedUnder(t, streamA, &through)
			failures, misses := recordMisses(r)
			r.restoredMarker(read, registrationMarkerHeader(streamB, registrationSeq), 5, 0, false)
			r.restoredSibling(read, 11, 5)
			if f.marker(t, r, read, rebuildMarkerHeader(streamB), 12, 11, true, failures, misses) {
				return
			}
			wantCounts(t, r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, 13), r.siblingMailbox, 13, streamB, read, 12, envelopeBody(t, 13))), nativeclient.CountNotInView)
			if f.marker(t, r, read, registrationMarkerHeader(streamB, registrationSeq), 14, 13, true, failures, misses) {
				return
			}
			wantNoFailure(t, failures())
		})
	}
}

// The checker fails a registration marker that a rig stored under a restored identity at or below
// restored_through, of a registration captured under that identity: one committed after the
// restore, whose marker fan-out stores above restored_through. The context restarts under streamB
// with its registration captured under streamB and restored_through 10, and that registration's
// marker at 5 fails, with the hook told of the context, streamB, the pair, 5 and 10. Catches: a
// checker that takes a kept marker of a registration committed after the restore, so a case can
// rest on a marker fan-out never stores.
func TestTheInvariantCheckerFailsAMarkerOfARestoredCaptureStoredAtOrBelowRestoredThrough(t *testing.T) {
	t.Parallel()
	through := uint64(10)
	r, read := restartedUnder(t, streamB, &through)
	failures := recordFailures(r)
	var faults []boundFault
	r.inv.belowBound = func(f boundFault) { faults = append(faults, f) }
	r.live(serviceFrame(t, registrationMarkerHeader(streamB, registrationSeq), r.mailbox, 5, streamB, read, 0, nil))
	want := []boundFault{{context: r.ctx, identity: streamB, pair: native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}, marker: 5, through: 10}}
	if !slices.Equal(faults, want) || len(failures()) == 0 {
		t.Fatalf("the marker at 5 left the checker's bound faults %+v and %d failures; want the faults %+v", faults, len(failures()), want)
	}
}

// The checker fails two captured triples for one registration among the rig's inputs: catch-up
// fixes a registration's triple (mailbox_stream_id, seq, at) at its commit, and a retry, an equal
// registration and every tail answer return that triple. A context with no record has its connect
// tail check answer positionAt's registration captured under streamB at tail 12 and the rig's now,
// with no failure, and then that registration's commit answer with a triple that differs in one
// field alone: the identity streamA, the tail 13, or a time a second later; each time the hook is
// told of the context, the pair and both triples. Catches: a checker that takes each input's triple
// on its own, so a case whose tail answer names another capture than the commit passes, and one
// that compares the identity alone, so a case can rest on two triples of one identity.
func TestTheInvariantCheckerFailsTwoCapturedIdentitiesForOneRegistration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field  string
		differ func(*listenerwire.CatchupHeadWatermark)
	}{
		{"mailbox_stream_id", func(w *listenerwire.CatchupHeadWatermark) { w.MailboxStreamID = streamA }},
		{"seq", func(w *listenerwire.CatchupHeadWatermark) { w.Seq++ }},
		{"at", func(w *listenerwire.CatchupHeadWatermark) { w.At = w.At.Add(time.Second) }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, nil)
			failures := recordFailures(r)
			var faults []tripleFault
			r.inv.retripled = func(f tripleFault) { faults = append(faults, f) }
			effects := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
			tail := one[nativeclient.SendTail](t, effects).Request.RequestID
			reg := one[nativeclient.SendRegistration](t, effects).Request
			captured := tailRegistration(streamB, r.now)
			captured.Watermark.Seq = 12
			r.step(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
				RequestID: tail,
				Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamB, TailSeq: 12, TailAt: r.now, Registration: captured},
			}})
			wantNoFailure(t, failures())
			other := captured.Watermark
			tc.differ(&other)
			r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: reg.RequestID,
				Result: &listenerwire.CatchupRegisterResult{Commit: commitOf(reg, registrationSeq, other.Seq, other.At), MailboxStreamID: other.MailboxStreamID}})
			want := []tripleFault{{context: r.ctx, captured: captured.Watermark, other: other, pair: native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}}}
			if !slices.Equal(faults, want) || len(failures()) == 0 {
				t.Fatalf("the commit captured as %+v left the checker's triple faults %+v and %d failures; want the faults %+v", other, faults, len(failures()), want)
			}
		})
	}
}

// The checker fails a registered context whose activation holds the capture of another pair than
// its position's, where the activation rule's capture lookup would read differently with and
// without its pair check. A context activated at 3 settles at positionAt's pair, captured under
// streamA, with no failure; a machine fault then gives its activation the capture of pair 9, and
// the next check fails, naming the context, the capture and both pairs. Catches: a checker without
// the rule, so a machine that keeps a registration's capture once its position holds another pair
// passes.
func TestTheInvariantCheckerFailsACaptureOfAnotherPairThanThePositions(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	failures := recordFailures(r)
	r.settle()
	wantNoFailure(t, failures())
	other := native.ContextRetirementPair{Seq: 9, Stream: registrationStream}
	nativeclient.SetActivationCapture(r.m, r.ctx, streamA, other)
	r.inv.after(r.inv.snapshot(), nil)
	wantFailure(t, failures(), fmt.Sprintf("registered context %s holds the capture %s of pair %d/%s, not of its position's pair %d/%s", r.ctx, streamA, other.Seq, other.Stream, registrationSeq, registrationStream))
}

// The checker fails a PositionFound the Session cannot send: the Session sends one only for a
// write of a context whose start read no record, until a write of that context is confirmed or
// meets a record. A context that started from a record, one whose first write was confirmed and
// one whose first write met a record each take a PositionFound of another pair, and the hook is
// told of the context, the write and why. The first context's tail checks name another
// registration than its position's, so it holds no capture of its position's pair: the input on
// which a reconcile that takes that capture as the identity of the position's watermark voids the
// watermark. Catches: a checker that takes every PositionFound, so a case can rest on a found
// record the Session never hands the machine.
func TestTheInvariantCheckerFailsAPositionFoundTheSessionCannotSend(t *testing.T) {
	t.Parallel()
	t.Run("started from a record", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.registrations[r.ctx] = tailRegistrationOf(native.ContextRetirementPair{Seq: 9, Stream: registrationStream}, streamA, t0)
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
		found := *positionAt(r.ctx, 3, 3)
		found.RegistrationSeq = 4
		wantUnsent(t, r, nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found}, "its start read a record")
	})
	t.Run("after a confirmed write", func(t *testing.T) {
		t.Parallel()
		r, _, w := startedWithNoRecord(t, false)
		r.written(w.Write)
		found := r.foundRecord()
		found.RegistrationSeq = 4
		wantUnsent(t, r, nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found}, fmt.Sprintf("its write %d was confirmed", w.Write))
	})
	t.Run("after a write that met a record", func(t *testing.T) {
		t.Parallel()
		r, _, w := startedWithNoRecord(t, false)
		found := r.foundRecord()
		found.RegistrationSeq = 4
		again := one[nativeclient.WritePosition](t, r.step(nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found}))
		wantUnsent(t, r, nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: again.Write, Position: found}, fmt.Sprintf("its write %d met a record", w.Write))
	})
}

// wantUnsent steps in on r and requires the checker to fail it as a PositionFound the Session does
// not send, for why, with a message that names the context, the write and why.
func wantUnsent(t *testing.T, r *rig, in nativeclient.PositionFound, why string) {
	t.Helper()
	failures := recordFailures(r)
	var faults []foundFault
	r.inv.unsent = func(f foundFault) { faults = append(faults, f) }
	r.step(in)
	if want := []foundFault{{context: in.Context, why: why, write: in.Write}}; !slices.Equal(faults, want) {
		t.Fatalf("the PositionFound of write %d left the checker's faults %+v, want %+v", in.Write, faults, want)
	}
	wantFailure(t, failures(), fmt.Sprintf("impossible rig input: context %s takes the PositionFound of write %d, but %s,", in.Context, in.Write, why))
}

func (r *rig) stepBroken(in nativeclient.Input, fault func()) []nativeclient.Effect {
	r.t.Helper()
	r.record(in)
	before := r.inv.snapshot()
	effects := r.m.Step(in)
	fault()
	r.inv.observe(in, effects, before)
	return effects
}

func (r *rig) pairCheck(id, stream string, seq, last uint64) nativeclient.TailAnswer {
	r.t.Helper()
	tail := one[nativeclient.SendTail](r.t, r.live(serviceFrame(r.t, registrationMarkerHeader(stream, 6), r.mailbox, seq, stream, id, last, nil))).Request.RequestID
	return nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: stream, TailSeq: seq, TailAt: r.now, Registration: tailRegistrationOf(native.ContextRetirementPair{Seq: 6, Stream: registrationStream}, stream, r.now)},
	}}
}

// A context a scope change stops keeps no receipt answered input_claimed: it counts such a receipt
// as refused and drops it, so that it can hand the mailbox over. Receipt 11, answered input_claimed
// and sent again, is in flight when the scope change stops its context, which breaks no rule; a
// machine that then keeps it as answered input_claimed breaks the rule. Catches: a checker that
// sees no claimed receipt in a context a scope change stops, so a machine that never hands such a
// mailbox over passes.
func TestTheInvariantCheckerFindsAClaimedReceiptInAContextAScopeChangeStops(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	failures := recordFailures(r.rig)
	r.items = []stored{roleCopy(11, 10)}
	s11 := r.wantReceipt(r.connect(), 11)
	r.wantReceipt(r.fireRole(nativeclient.TimerReceipt, r.armedAt(r.answer(s11, refused(11, native.ReceiptRefusalInputClaimed)), nativeclient.TimerReceipt)), 11)
	r.step(nativeclient.ChangeScope{Now: r.now, From: r.ctx, To: nativeclient.ContextConfig{
		ID: r.sibling, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic},
	}})
	if v := r.roleView(); v.Pending != 11 {
		t.Fatalf("precondition: role view %+v, want receipt 11 pending in the context the scope change stops", v)
	}
	wantNoFailure(t, failures())
	nativeclient.ClaimRoleReceipts(r.m, r.ctx)
	r.inv.live()
	wantFailure(t, failures(), "keeps a receipt answered input_claimed in a context a scope change stops")
}
