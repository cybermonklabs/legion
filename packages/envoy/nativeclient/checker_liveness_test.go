package nativeclient_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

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
	if got := r.inv.recoveries[r.ctx].key; got != first || !r.inv.recoveryReport(r.ctx, deliver.Ticket, &report.Gap) {
		t.Fatalf("during the first recovery the checker's key is %q, want %q, which its report carries", got, first)
	}
	reg := one[nativeclient.SendRegistration](t, r.host(report.Ticket, nativeclient.HostApplied))
	if rc, ok := r.inv.recoveries[r.ctx]; ok {
		t.Fatalf("the first report's success left the recovery of %q outstanding", rc.key)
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
		answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Challenge: &native.ContextChallenge{Change: r.tailRequest(tail), Challenge: b}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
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

// The liveness rule finds each lane that cannot move: an item held with the host whose call never
// went, an item the host answered wait for with no retry armed, an end owing its Close with
// nothing outstanding, and a change the end left in progress; each case holds no failure before
// the tampering that breaks it. Catches: a checker that asserts no liveness, which let stalls
// past every rig case.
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
