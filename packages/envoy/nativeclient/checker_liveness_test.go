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
	r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil, func(r *sessionRig) {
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
	r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil, func(r *sessionRig) {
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
// no role read timer armed, a role read that the mailbox owes or wants with no page in flight and
// nothing that starts it, a reconnect's or a new identity's role read that ends at a full page,
// whatever the machine then says it owes, a page in flight with no deadline, a refused role copy
// whose refusal receipt is neither pending nor queued, an end owing its Close with nothing
// outstanding, and a change the end left in progress; each case holds no failure before the
// tampering that breaks it. Catches: a checker that asserts no liveness, which let stalls past
// every rig case, and one that sees no role read hold, no owed role read, no page in flight or no
// refused role copy, or that takes a role read's end from the machine, so a failed role read never
// asked again, a first role read that never went, copies past a full page or a refused copy whose
// receipt was never queued pass.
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
	for _, tc := range []struct {
		name         string
		owed, wanted bool
	}{
		{name: "an owed role read that never goes", owed: true},
		{name: "a wanted role read that never goes", wanted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			failures := recordFailures(r.rig)
			r.connect()
			r.inv.live()
			wantNoFailure(t, failures())
			nativeclient.StopRoleRead(r.m, r.ctx, tc.owed, tc.wanted)
			r.inv.live()
			wantFailure(t, failures(), "owes a role read that nothing starts")
		})
	}
	for _, tc := range []struct {
		name string
		owe  func(t *testing.T, r *roleRig) []nativeclient.Effect
	}{
		{"a reconnect's role read that ends at a full page", func(_ *testing.T, r *roleRig) []nativeclient.Effect {
			_, tail := r.reconnect()
			return r.tailed(tail, streamA)
		}},
		{"a new identity's role read that ends at a full page", func(t *testing.T, r *roleRig) []nativeclient.Effect {
			r.stream = streamB
			tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat))).Request.RequestID
			report := replacedReport(t, r.tailOK(tail, streamB, 160), r.subject)
			return r.host(report.Ticket, nativeclient.HostApplied)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			failures := recordFailures(r.rig)
			r.connect()
			r.items = copyChain(11, 160, 10)
			r.holdReads = true
			first := one[nativeclient.SendRoleCatchup](t, tc.owe(t, r))
			one[nativeclient.SendRoleCatchup](t, r.run(r.serve(first)))
			wantNoFailure(t, failures())
			nativeclient.StopRoleRead(r.m, r.ctx, false, false)
			delete(r.inv.armed, nativeclient.Timer{Kind: nativeclient.TimerRoleRead, Context: r.ctx, Mailbox: r.subject})
			r.inv.live()
			wantFailure(t, failures(), "owes a role read that nothing starts")
		})
	}
	t.Run("a role read's page with no deadline", func(t *testing.T) {
		t.Parallel()
		r := newRoleRig(t, 10)
		failures := recordFailures(r.rig)
		r.holdReads = true
		one[nativeclient.SendRoleCatchup](t, r.connect())
		wantNoFailure(t, failures())
		delete(r.inv.armed, nativeclient.Timer{Kind: nativeclient.TimerRoleRead, Context: r.ctx, Mailbox: r.subject})
		r.inv.live()
		wantFailure(t, failures(), "has a page of its role read in flight with no role read timer armed")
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

// The role rig answers each tail check and each read of the context's own mailbox at the last
// sequence the stream stores, role copies included: 15 for the stored copy the connection finds,
// and 20 once a live role frame of copy 20 came before the reconnect. The watermark, which moves
// once an hour, shows the tail the machine was answered. Catches: a rig that answers the context's
// own position 3 while the stream stores role copies above it, an answer no server gives.
func TestTheRoleRigAnswersATailAtItsLastStoredSequence(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.items = []stored{roleCopy(15, 10)}
	accounted := func(want uint64) {
		t.Helper()
		if v := r.view(); v.AccountedSeq != want {
			t.Fatalf("view %+v, want the watermark at the stream's last sequence %d", v, want)
		}
	}
	r.now = r.now.Add(2 * time.Hour)
	r.connect()
	accounted(15)
	r.run(r.live(r.liveRole(roleCopy(20, 15))))
	r.now = r.now.Add(2 * time.Hour)
	_, tail := r.reconnect()
	r.tailed(tail, streamA)
	accounted(20)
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

// The activation rule holds on every step, not only the one that activates the context: a restore
// bound or a floor at or above a point reached in an earlier step breaks it at the next check.
// Catches: a checker that looks only at the step that activates the context, so a replacement that
// keeps the activation passes.
func TestTheInvariantCheckerChecksAnActivationOnEveryStep(t *testing.T) {
	t.Parallel()
	for _, bound := range []string{"restored_through", "floor"} {
		t.Run(bound, func(t *testing.T) {
			t.Parallel()
			through := uint64(1)
			r, id := restoredRig(t, &through)
			failures := recordFailures(r)
			r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 1, 0, false)
			r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 2, 1, true)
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
// a timer for it, a queued one with none sent included: the receipt of 11, queued because the host
// answered while the connection was down, breaks the rule while the context is connected and
// nothing sends it. Catches: a checker that sees only a receipt already sent, so a queued receipt
// that never goes passes.
func TestTheInvariantCheckerFindsAQueuedRoleReceiptThatNeverGoes(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	failures := recordFailures(r.rig)
	r.connect()
	d := one[nativeclient.Deliver](t, r.live(r.liveRole(roleCopy(11, 10))))
	r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
	none[nativeclient.SendReceipt](t, r.host(d.Ticket, nativeclient.HostApplied))
	if v := r.roleView(); v.Pending != 0 || !slices.Equal(v.Queued, []uint64{11}) {
		t.Fatalf("precondition: role view %+v, want the receipt of 11 queued with none sent", v)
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

func TestTheInvariantCheckerFindsAStartWhoseRegistrationNeverComes(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	failures := recordFailures(r)
	out := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	r.tailOK(one[nativeclient.SendTail](t, out).Request.RequestID, streamA, 10)
	registration := one[nativeclient.SendRegistration](t, out).Request
	r.armedAt(r.step(nativeclient.RegistrationAnswer{Now: r.now, Context: r.ctx, RequestID: registration.RequestID, Refusal: &native.ContextRefusal{Change: registration.Change, Refused: native.ContextRefusalUnavailable}}), nativeclient.TimerRegistration)
	wantNoFailure(t, failures())
	delete(r.inv.armed, nativeclient.Timer{Kind: nativeclient.TimerRegistration, Context: r.ctx})
	r.inv.live()
	wantFailure(t, failures(), "nothing brings the saved source place")
}

func TestTheInvariantCheckerFindsAnOwnLossCheckThatNothingEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	failures := recordFailures(r)
	r.settle()
	marker := one[nativeclient.ReportGap](t, r.live(republished(t, amendedMarker(native.GapKindContextUnknown, r.ctx), r.mailbox, 4, 3, nil)))
	one[nativeclient.SendTail](t, r.host(marker.Ticket, nativeclient.HostApplied))
	wantNoFailure(t, failures())
	delete(r.inv.armed, nativeclient.Timer{Kind: nativeclient.TimerTail, Context: r.ctx})
	r.inv.live()
	wantFailure(t, failures(), "nothing ends that check")
}

func TestTheInvariantCheckerFindsAPutOffRoleReportWithNoRetryBeforeTheSavedPlace(t *testing.T) {
	t.Parallel()
	r, busy, _ := busyRole(t)
	failures := recordFailures(r.rig)
	r.comeBack()
	r.holdIn(r.ctx)
	report := r.wantCall(r.replacedIn(r.ctx, 16), r.ctx, native.GapKindStreamReplaced)
	r.armedAt(r.host(report.ticket, nativeclient.HostWait), nativeclient.TimerHost)
	loss := one[nativeclient.ReportGap](t, r.host(busy.Ticket, nativeclient.HostApplied))
	effects := r.host(loss.Ticket, nativeclient.HostApplied)
	one[nativeclient.ResumeContext](t, effects)
	position := all[nativeclient.WritePosition](effects)[0].Position
	r.untold(nativeclient.ContextResumed{Now: r.now, Context: r.ctx, Position: &position})
	wantNoFailure(t, failures())
	delete(r.inv.armed, nativeclient.Timer{Kind: nativeclient.TimerHost, Context: r.ctx, Mailbox: r.subject})
	r.inv.live()
	wantFailure(t, failures(), "with no retry armed and no host call outstanding on its lane")
}

func TestTheInvariantCheckerJudgesARetriedWriteAsItFirstWent(t *testing.T) {
	t.Parallel()
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "the same record", true: "another record"}[changed], func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			failures := recordFailures(r)
			r.settle()
			repeats := r.armedAt(r.live(r.liveCopy(3, 2)), nativeclient.TimerRepeats)
			r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			loss := one[nativeclient.ReportGap](t, r.tailOK(r.subscribe(), streamB, 4))
			w := one[nativeclient.WritePosition](t, r.fire(nativeclient.TimerRepeats, repeats))
			at := r.armedAt(r.step(nativeclient.PositionWriteFailed{Now: r.now, Context: r.ctx, Write: w.Write}), nativeclient.TimerWrite)
			r.host(loss.Ticket, nativeclient.HostApplied)
			if view := r.view(); view.Activated || view.MailboxStreamID != streamB {
				t.Fatalf("view %+v, want the new stream's before its activation", view)
			}
			r.now = at
			r.stepWriting(nativeclient.TimerFired{Now: at, Timer: nativeclient.Timer{Kind: nativeclient.TimerWrite, Context: r.ctx}}, func(p *native.NativePosition) { p.ReadSeq -= map[bool]uint64{true: 1}[changed] })
			if !changed {
				wantNoFailure(t, failures())
				return
			}
			wantFailure(t, failures(), fmt.Sprintf("sent write %d again with another record", w.Write))
		})
	}
}

// The activation rule takes its floor, its exemption and its restore boundary from the position
// before a step and the tail answers, not from the machine's position after the step: each case
// drives a real pair change that a machine fault breaks inside that step. A pair change that
// writes the kept mailbox_seq 20 and then zeroes it in memory lets the reread's marker of the new
// pair at 12, above restored_through 10 and one the context passed before the change, activate, at
// or below the floor 20 the change kept; a pair change that keeps the activation of the start's
// record is exempt no more, at or below the floor 3; and one that keeps an activation at 2 breaks
// the restored_through 5 a tail named for the context's own stream after it activated.
// Catches: a checker that takes the floor from the machine's position after the step, exempts the
// activation of a start's record after a pair change, or drops a boundary that comes after the
// activation.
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
		want: "activated at 3, at or below the floor 3",
		run: func(t *testing.T) (*rig, func()) {
			r := newRig(t, activatedAt(3))
			read := r.connect(3).Request
			answer := r.pairCheck(read.RequestID, streamA, 4, cursorOf(read))
			return r, func() { r.stepBroken(answer, func() { nativeclient.SetActivated(r.m, r.ctx, true) }) }
		},
	}, {
		name: "a pair change that keeps an activation a later restore bounds",
		want: "activated at 2, at or below restored_through 5",
		run: func(t *testing.T) (*rig, func()) {
			through := uint64(1)
			r, id := restoredRig(t, &through)
			r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 1, 0, false)
			r.restoredMarker(id, registrationMarkerHeader(streamB, registrationSeq), 2, 1, true)
			r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
			later := uint64(5)
			read := one[nativeclient.SendCatchup](t, r.tailRestored(r.subscribe(), streamB, 9, &later)).Request
			answer := r.pairCheck(read.RequestID, streamB, 3, cursorOf(read))
			answer.Answer.Result.Registration.Watermark.MailboxStreamID = streamA
			return r, func() { r.stepBroken(answer, func() { nativeclient.SetActivated(r.m, r.ctx, true) }) }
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

// A first write's found record gives the activation rule its floor and its exemption: an activated
// record of the position's pair breaks no rule. A record at mailbox_seq 20 that is not activated
// floors the point at 20, so a machine that is activated in the step that takes it breaks the rule,
// and so does one that keeps the activation of a record of another pair than the registration in
// force. Catches: a checker whose found-record floor is 0, or that exempts every found record.
func TestTheInvariantCheckerTakesTheFloorAndTheExemptionOfAFoundRecordFromIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		activated bool
		pair      uint64
		fault     bool
	}{
		{"an activated record of the position's pair", true, registrationSeq, false},
		{"a record not activated", false, registrationSeq, true},
		{"an activated record of another pair", true, 6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _, w := startedWithNoRecord(t)
			failures := recordFailures(r)
			found := *positionAt(r.ctx, 20, 20)
			found.MailboxStreamID, found.RegistrationSeq, found.Activated = streamB, tc.pair, tc.activated
			in := nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found}
			if !tc.fault {
				r.step(in)
				wantNoFailure(t, failures())
				return
			}
			r.stepBroken(in, func() { nativeclient.SetActivated(r.m, r.ctx, true) })
			wantFailure(t, failures(), "activated at 20, at or below the floor 20")
		})
	}
}

// Each position write is checked against the record before it and the markers the checker has seen.
// A real step's write is changed on its way to the checker: the write that passes the marker of the
// pair in force without activated, or with a mailbox_seq below the one before it; the write that
// passes another marker with activated; and the write of a pair change with activated. Catches: a
// checker that reads activated from the machine alone, so a stored record that a restart would take
// wrongly passes, and one that takes any mailbox_seq.
func TestTheInvariantCheckerChecksTheActivatedAndTheMailboxSeqOfEachWrite(t *testing.T) {
	t.Parallel()
	marker := registrationMarkerHeader(streamB, registrationSeq)
	for _, tc := range []struct {
		name   string
		header map[string][]string
		change func(*native.NativePosition)
		want   string
	}{
		{"the write at the point leaves activated out", marker, func(p *native.NativePosition) { p.Activated = false }, "holds activated false at read_seq 14"},
		{"the write at the point lowers mailbox_seq", marker, func(p *native.NativePosition) { p.MailboxSeq = 4 }, "lowers mailbox_seq from 5 to 4"},
		{"a write short of the point holds activated", rebuildMarkerHeader(streamB), func(p *native.NativePosition) { p.Activated = true }, "holds activated true at read_seq 14"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			through := uint64(10)
			r := newRig(t, func(cc *nativeclient.ContextConfig) {
				withPosition(5, 0)(cc)
				cc.Position.MailboxStreamID = streamB
			})
			read := one[nativeclient.SendCatchup](t, r.tailRestored(r.subscribe(), streamB, 15, &through)).Request.RequestID
			r.inv.unresolved[r.ctx] = true
			failures := recordFailures(r)
			r.restoredMarker(read, marker, 5, 0, false)
			wantNoFailure(t, failures())
			r.stepWriting(r.restoredMarkerInput(read, tc.header, 14, 5), tc.change)
			wantFailure(t, failures(), tc.want)
		})
	}
	t.Run("an ordinary write names another registration and holds activated", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		failures := recordFailures(r)
		r.stepWriting(nativeclient.HostAnswer{Now: r.now, Context: r.ctx, Ticket: d.Ticket, Outcome: nativeclient.HostApplied}, func(p *native.NativePosition) { p.RegistrationSeq++ })
		wantFailure(t, failures(), "holds activated true at read_seq 4")
	})
	t.Run("the write of a pair change holds activated", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		read := r.connect(3).Request
		answer := r.pairCheck(read.RequestID, streamA, 4, cursorOf(read))
		failures := recordFailures(r)
		r.stepWriting(answer, func(p *native.NativePosition) { p.Activated = true })
		wantFailure(t, failures(), "holds activated true at read_seq 0")
	})
}

// stepWriting steps in on r and gives the checker the one position write of the step as change
// leaves it.
func (r *rig) stepWriting(in nativeclient.Input, change func(*native.NativePosition)) {
	r.t.Helper()
	r.record(in)
	before := r.inv.snapshot()
	effects := stepTold(r.m, in)
	one[nativeclient.WritePosition](r.t, effects)
	for i, e := range effects {
		if w, ok := e.(nativeclient.WritePosition); ok {
			change(&w.Position)
			effects[i] = w
		}
	}
	r.inv.observe(in, effects, before)
}

// An activated context that passes a marker of its own pair keeps its view, and a start whose tail
// answer names another pair than its record's goes on at the record's pair: the checker fails each
// at the step that does it. Catches: a checker that takes either machine for a correct one, so a
// sibling's copy that the context passed over is lost unseen.
func TestTheInvariantCheckerFindsAViewThatIsNotReadAgain(t *testing.T) {
	t.Parallel()
	t.Run("a marker of the context's own pair", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		failures := recordFailures(r)
		before := r.inv.snapshot()
		marker, ok := markerIn(nativeclient.LiveMessage{Context: r.ctx, Header: r.pairMarker("", 4, 3, registrationSeq, sourceStream).header})
		if !ok {
			t.Fatal("precondition: the marker's frame does not decode")
		}
		r.inv.given[r.ctx] = append(r.inv.given[r.ctx], marker)
		passed := r.view()
		passed.ReadSeq, passed.MailboxSeq = 4, 4
		r.inv.view(r.ctx, before[r.ctx], true, passed)
		wantFailure(t, failures(), "passed the marker of its own pair")
	})
	t.Run("a start whose registration moved", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		failures := recordFailures(r)
		tail := r.subscribe()
		before := r.inv.snapshot()
		r.inv.take(nativeclient.TailAnswer{Now: r.now, Context: r.ctx, Answer: listenerwire.CatchupTailAnswer{
			RequestID: tail,
			Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 3, TailAt: r.now, Registration: tailRegistrationOf(native.ContextRetirementPair{Seq: 6, Stream: registrationStream}, streamA, t0)},
		}}, before)
		r.inv.view(r.ctx, before[r.ctx], true, r.view())
		wantFailure(t, failures(), "but it goes on at pair 5/")
	})
}

// restartedUnder is a rig whose context restarts, not activated, at (0, 0) of positionAt's pair
// under streamB, whose connect tail check answers streamB at 15 with through as its
// restored_through (nil for none); it returns the rig and the merged read from 0 that follows.
func restartedUnder(t *testing.T, through *uint64) (*rig, string) {
	t.Helper()
	r := newRig(t, func(cc *nativeclient.ContextConfig) {
		withPosition(0, 0)(cc)
		cc.Position.MailboxStreamID = streamB
	})
	read := one[nativeclient.SendCatchup](t, r.tailRestored(r.subscribe(), streamB, 15, through)).Request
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

type restoreFault struct {
	name  string
	at    uint64
	fault func(*nativeclient.ContextView)
	want  []activationMiss
	says  string
}

func (f restoreFault) marker(t *testing.T, r *rig, id string, header map[string][]string, seq, last uint64, activated bool, failures func() []string, misses func() []activationMiss) bool {
	t.Helper()
	if seq != f.at {
		r.restoredMarker(id, header, seq, last, activated)
		return false
	}
	before := r.inv.snapshot()
	r.step(r.restoredMarkerInput(id, header, seq, last))
	view := r.view()
	f.fault(&view)
	r.inv.view(r.ctx, before[r.ctx], true, view)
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

// A late marker, restore case 3b: the context restarts, not activated, under streamB with
// restored_through 10. The rig stores the marker of an earlier pair at 11, above restored_through,
// which the pair check passes, then the rebuild_complete at 12, the sibling's copy at 13 and the
// marker of the pair in force at 14. A machine that activates at 14 breaks no rule. A machine fault
// that activates at the rebuild_complete fails in that step, with the hook told of 12 taken and no
// point decided; one that passes the marker at 14 and does not activate fails in that step, with the
// hook told of 14 decided while the machine waits. Catches: a checker that takes the first
// rebuild_complete above restored_through with no marker of the pair in force before it, so the
// copy at 13 is dropped unseen, and one that checks only an activated context.
func TestTheInvariantCheckerTakesALateMarkerOfThePairInForceAsThePoint(t *testing.T) {
	t.Parallel()
	for _, f := range []restoreFault{
		{name: "a correct machine"},
		{name: "an activation at the rebuild_complete", at: 12, fault: func(v *nativeclient.ContextView) { v.Activated, v.MailboxSeq = true, 12 },
			want: []activationMiss{{took: 12}}, says: "activated at 12, but the markers seen under mbx-b decide no point yet"},
		{name: "a read past the marker", at: 14, fault: func(v *nativeclient.ContextView) { v.Activated = false },
			want: []activationMiss{{want: 14, waiting: true}}, says: "is not activated at read_seq 14"},
	} {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			through := uint64(10)
			r, read := restartedUnder(t, &through)
			failures, misses := recordMisses(r)
			earlier := r.live(serviceFrame(t, registrationMarkerHeader(streamB, earlierPair), r.mailbox, 11, streamB, read, 0, nil))
			r.accounted(r.inForce(earlier, native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}, 0, time.Time{}))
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

// The marker the rebuild stores again, restore case 1: the context restarts as above, and the rig
// stores the marker of the pair in force at 5, which the restore kept, the sibling's copy at 11, the
// same marker stored again at 12, the rebuild_complete at 13 and the sibling's copy at 14. A machine
// that activates at 12 breaks no rule. A machine fault that activates at the kept marker fails in
// that step, with the hook told of 5 taken and no point decided; one that passes the marker at 12 and
// does not activate fails in that step, with the hook told of 12 decided while the machine waits.
// Catches: a checker that takes a marker at or below restored_through as the point, and one that
// checks only an activated context.
func TestTheInvariantCheckerTakesTheMarkerTheRebuildStoresAgainAsThePoint(t *testing.T) {
	t.Parallel()
	for _, f := range []restoreFault{
		{name: "a correct machine"},
		{name: "an activation at the kept marker", at: 5, fault: func(v *nativeclient.ContextView) { v.Activated, v.MailboxSeq = true, 5 },
			want: []activationMiss{{took: 5}}, says: "activated at 5, but the markers seen under mbx-b decide no point yet"},
		{name: "a read past the marker", at: 12, fault: func(v *nativeclient.ContextView) { v.Activated = false },
			want: []activationMiss{{want: 12, waiting: true}}, says: "is not activated at read_seq 12"},
	} {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			through := uint64(10)
			r, read := restartedUnder(t, &through)
			failures, misses := recordMisses(r)
			if f.marker(t, r, read, registrationMarkerHeader(streamB, registrationSeq), 5, 0, false, failures, misses) {
				return
			}
			r.restoredSibling(read, 11, 5)
			if f.marker(t, r, read, registrationMarkerHeader(streamB, registrationSeq), 12, 11, true, failures, misses) {
				return
			}
			r.restoredMarker(read, rebuildMarkerHeader(streamB), 13, 12, true)
			wantCounts(t, r.live(serviceFrame(t, copyHeader(t, r.siblingMailbox, streamB, 14), r.siblingMailbox, 14, streamB, read, 13, envelopeBody(t, 14))), nativeclient.CountNotInView)
			wantNoFailure(t, failures())
		})
	}
}

func TestTheInvariantCheckerFailsAMarkerOfARestoredCaptureStoredAtOrBelowRestoredThrough(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, captured      string
		marker              uint64
		unresolved, invalid bool
	}{
		{"captured after the restore", streamB, 5, false, true},
		{"at restored_through", streamB, 10, false, true},
		{"above restored_through", streamB, 11, false, false},
		{"captured before the restore", streamA, 5, false, false},
		{"unresolved at the restore boundary", streamB, 5, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, func(cc *nativeclient.ContextConfig) {
				withPosition(0, 0)(cc)
				cc.Position.MailboxStreamID = streamB
			})
			r.registrations[r.ctx] = tailRegistration(tc.captured, r.now)
			failures := recordFailures(r)
			var faults []boundFault
			r.inv.belowBound = func(f boundFault) { faults = append(faults, f) }
			r.inv.unresolved[r.ctx] = tc.unresolved
			through := uint64(10)
			read := one[nativeclient.SendCatchup](t, r.tailRestored(r.subscribe(), streamB, 15, &through)).Request.RequestID
			wantNoFailure(t, failures())
			r.live(serviceFrame(t, registrationMarkerHeader(streamB, registrationSeq), r.mailbox, tc.marker, streamB, read, 0, nil))
			var want []boundFault
			if tc.invalid {
				want = []boundFault{{context: r.ctx, identity: streamB, pair: native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}, marker: tc.marker, through: 10}}
			}
			if !slices.Equal(faults, want) || len(failures()) != len(want) {
				t.Fatalf("the marker at %d captured under %s left bound faults %+v and failures %q; want faults %+v and %d failures", tc.marker, tc.captured, faults, failures(), want, len(want))
			}
			if tc.invalid {
				wantFailure(t, failures(), fmt.Sprintf("is stored at %d, at or below its restored_through 10", tc.marker))
			}
		})
	}
}

// The checker fails a rebuild_complete that a rig stores above restored_through with no
// registration marker of the context above restored_through before it, an input fan-out never
// makes: its rebuild stores the marker of the registration in force at the restore boundary before
// each rebuild_complete. The context restarts as above with restored_through 10, and the rig stores
// the pair's marker at 5, which the restore kept, and the rebuild_complete at 12: the hook is told of
// the context, streamB, 12 and 10. Where the rig says the registration in force at the boundary
// never resolved, the same rebuild_complete fails nothing. Catches: a checker that takes any
// rebuild_complete, so a case can rest on one that fan-out never stores alone, and one that refuses
// the rebuild_complete of a registration that never resolved.
func TestTheInvariantCheckerFailsARebuildCompleteWithNoMarkerBeforeIt(t *testing.T) {
	t.Parallel()
	for _, unresolved := range []bool{false, true} {
		t.Run(fmt.Sprintf("unresolved=%t", unresolved), func(t *testing.T) {
			t.Parallel()
			through := uint64(10)
			r, read := restartedUnder(t, &through)
			failures := recordFailures(r)
			var faults []rebuildFault
			r.inv.unmarked = func(f rebuildFault) { faults = append(faults, f) }
			r.inv.unresolved[r.ctx] = unresolved
			r.restoredMarker(read, registrationMarkerHeader(streamB, registrationSeq), 5, 0, false)
			r.live(serviceFrame(t, rebuildMarkerHeader(streamB), r.mailbox, 12, streamB, read, 5, nil))
			var want []rebuildFault
			if !unresolved {
				want = []rebuildFault{{context: r.ctx, identity: streamB, rebuild: 12, through: 10}}
			}
			if !slices.Equal(faults, want) || (len(failures()) == 0) == !unresolved {
				t.Fatalf("the rebuild_complete at 12 left the checker's faults %+v and failures %q; want the faults %+v", faults, failures(), want)
			}
		})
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

// The checker fails a PositionFound the Session cannot send: the Session sends one only for a
// write of a context whose start read no record, until a write of that context is confirmed or
// meets a record. A context that started from a record, one whose first write was confirmed and
// one whose first write met a record each take a PositionFound of another pair, and the hook is
// told of the context, the write and why. Catches: a checker that takes every PositionFound, so a
// case can rest on a found record the Session never hands the machine.
func TestTheInvariantCheckerFailsAPositionFoundTheSessionCannotSend(t *testing.T) {
	t.Parallel()
	t.Run("started from a record", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		w := one[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostApplied))
		found := *positionAt(r.ctx, 3, 3)
		found.RegistrationSeq = 4
		wantUnsent(t, r, nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found}, "its start read a record")
	})
	t.Run("after a confirmed write", func(t *testing.T) {
		t.Parallel()
		r, _, w := startedWithNoRecord(t)
		r.written(w.Write)
		found := r.foundRecord()
		found.RegistrationSeq = 4
		wantUnsent(t, r, nativeclient.PositionFound{Now: r.now, Context: r.ctx, Write: w.Write, Position: found}, fmt.Sprintf("its write %d was confirmed", w.Write))
	})
	t.Run("after a write that met a record", func(t *testing.T) {
		t.Parallel()
		r, _, w := startedWithNoRecord(t)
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
	effects := stepTold(r.m, in)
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

// A start with no saved position learns the source place it starts from by its first position write,
// and its messages wait for that place. Catches: a checker that accepts any start whose host was
// told nothing yet, so one that nothing will ever tell passes.
func TestTheInvariantCheckerFindsAStartThatNeverLearnsItsSavedPlace(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	failures := recordFailures(r)
	out := r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx})
	r.tailOK(one[nativeclient.SendTail](t, out).Request.RequestID, streamA, 10)
	r.registered(r.ctx, one[nativeclient.SendRegistration](t, out), registrationSeq)
	wantNoFailure(t, failures())
	clear(r.inv.writes[r.ctx])
	r.inv.live()
	wantFailure(t, failures(), "nothing brings the saved source place")
}
