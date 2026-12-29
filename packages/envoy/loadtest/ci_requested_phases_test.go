package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (e *crEvidence) giveUp(n int, request uint64, at time.Time) {
	e.listenerLog(at, "checks verify gave up; the head is not announced until Dispatch answers a later episode",
		"owner", crOwner, "repo", crRepo, "number", strconv.Itoa(n), "sha", crHeadSHA(n), "request", request)
}

func (e *crEvidence) rewrite(n int, episode uint64, at time.Time) uint64 {
	rev := e.next()
	e.kv = append(e.kv, crKVEntry{Rev: rev, T: at, Op: "put", Kind: crKeyVerify, Key: "verify." + crFixtureKey(n), Generation: episode})
	return rev
}

func (e *crEvidence) record(n int, at time.Time) {
	e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: at, Op: "put", Kind: crKeyRecord, Key: crFixtureKey(n), Rec: &crRecordSummary{Checks: 1, Suites: 1}})
}

func (e *crEvidence) coldGap() {
	k := e.run.Cold.SignalAt
	e.record(crColdArrivalBase+1, k.Add(19*time.Minute))
	gap := e.next()
	e.record(crColdArrivalBase+1, k.Add(21*time.Minute))
	e.run.KVObserver.Gaps = append(e.run.KVObserver.Gaps, crGap{From: gap, To: gap, At: k.Add(21 * time.Minute)})
}

func (e *crEvidence) lateColdExit(t *testing.T) {
	exited := e.run.Cold.SignalAt.Add(12 * time.Second)
	e.run.Cold.ExitedAt, e.run.Cold.ExitWithinBound = exited, false
	e.process(t, crDispatchB).Exited = exited
	started := exited.Add(40 * time.Millisecond)
	e.run.Replacement.Started = started
	e.process(t, crDispatchC).Started = started
	e.run.NoDispatch = crInterval{From: exited, Until: started}
}

func (e *crEvidence) missWarmCatchUp(stream string) {
	for i := range e.warmObservers {
		o := &e.warmObservers[i]
		if o.Stream != stream {
			continue
		}
		o.CaughtUp, o.Missed = false, true
		if stream != crKVStream {
			continue
		}
		for _, row := range e.kv {
			if !row.T.After(e.run.WarmEnd) {
				o.TargetSeq = max(o.TargetSeq, row.Rev)
			}
		}
		o.WrittenSeq = o.TargetSeq - 1
	}
}

func (e *crEvidence) preflight() {
	e.run.Preflight, e.run.Options.Preflight = true, true
	e.run.Timing = crScenarioTiming(e.run.Options.Drain, e.run.Options.Inputs.InjectedFailureWindow, true)
	e.run.MeasuredEnd = e.run.T0.Add(e.run.Timing.WarmTraffic)
	e.run.Kill.Scheduled = e.run.Kill.SignalAt.Add(-250 * time.Millisecond)
	e.run.Cold.Scheduled = e.run.Retained.Add(e.run.Timing.ColdSignal)
	e.run.ColdTrafficEnd = e.run.Cold.SignalAt.Add(e.run.Timing.ColdTraffic)
	for i := range e.coldPrepared {
		a := &e.coldPrepared[i]
		shift := e.run.Retained.Add(time.Duration(i) * e.run.Timing.ColdPreparationStep).Sub(a.Scheduled)
		a.Scheduled, a.Started, a.Finished = a.Scheduled.Add(shift), a.Started.Add(shift), a.Finished.Add(shift)
		for j := range e.webhooks {
			if w := &e.webhooks[j]; w.SHA == a.SHA {
				w.T, w.Done = w.T.Add(shift), w.Done.Add(shift)
			}
		}
		for j := range e.history {
			if h := &e.history[j]; h.SHA == a.SHA {
				h.T = h.T.Add(shift)
			}
		}
	}
}

func crProbeEvidence() *crEvidence {
	t0 := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	const dispatchBin = "/fixture/bin/envoy-dispatch"
	timing := crScenarioTiming(31*time.Minute, 90*time.Minute, false)
	e := &crEvidence{dispatch: map[string][]string{}}
	e.run = crRunRecord{
		Version: crEvidenceVersion, Mode: "probe", Probe: true, Timing: timing, Started: t0.Add(-5 * time.Minute), Ended: t0.Add(2 * time.Minute),
		Options:    crOptions{Mode: "probe", Probe: true, Drain: 31 * time.Minute, Binaries: crBinaries{Dispatch: dispatchBin, Listener: "/fixture/bin/envoy-listener"}},
		Resources:  map[string]string{"gomaxprocs": "2"},
		Schema:     crSchemaRecord{MigratedAt: t0.Add(-3 * time.Minute), Applied: 300, Newest: 20261201000000},
		KVIdentity: crFixtureStream, ObserverAttached: t0.Add(-2 * time.Minute),
		T0: t0, MeasuredEnd: t0.Add(timing.WarmTraffic), Kill: crKillRecord{Scheduled: t0.Add(timing.Kill)},
		ObservationEnd: t0.Add(time.Minute), Completed: true,
		KVObserver:           crObserverRecord{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", CaughtUp: true},
		NotificationObserver: crObserverRecord{Stream: "notifications", Filter: crSettlementSubjects(), CaughtUp: true},
		Processes: []crProcessRecord{
			{Name: "listener", PID: 92, Binary: "/fixture/bin/envoy-listener", Started: t0.Add(-2 * time.Minute)},
			{Name: crDispatchA, PID: 101, Binary: dispatchBin, Started: t0.Add(2 * time.Millisecond)},
			{Name: crDispatchB, PID: 102, Binary: dispatchBin, Started: t0.Add(4 * time.Millisecond)},
		},
	}
	e.listenerLog(t0.Add(-2*time.Minute), crListenerGuardOn, "verify_via_dispatch", true)
	for _, name := range []string{crDispatchA, crDispatchB} {
		e.dispatchLog(name, t0.Add(time.Second), crVerifyWatchWarmUp, "bucket", "envoy_ci_state", "outcome", "completed")
	}
	n, sha := crWarmArrivalBase, crHeadSHA(crWarmArrivalBase)
	e.history = append(e.history, crHeadEvent{T: t0, Event: "registered", Kind: string(crKindSettled), Number: n, SHA: sha, Runs: 1, Suites: 1})
	e.webhooks = append(e.webhooks, crWebhookLine{T: t0.Add(time.Millisecond), Done: t0.Add(10 * time.Millisecond), Delivery: "ci-requested-" + sha + "-0", SHA: sha, Event: "check_run", Status: 200})
	request := e.next()
	e.kv = append(e.kv, crKVEntry{Rev: request, T: t0.Add(5 * time.Second), Op: "put", Kind: crKeyVerify, Key: "verify." + crFixtureKey(n), Generation: 1})
	e.answer(n, request, t0.Add(20*time.Second))
	return e
}

func crEntryOf(t *testing.T, phase *crJudgment, kind string, n int) crCensusEntry {
	t.Helper()
	if phase == nil {
		t.Fatalf("no phase judgment holds the %s entry of head %d", kind, n)
	}
	for _, e := range phase.Entries {
		if e.Kind == kind && e.Head == crFixtureKey(n) {
			return e
		}
	}
	t.Fatalf("the %s census has no %s entry of head %d; it holds %+v", phase.Phase, kind, n, phase.Entries)
	return crCensusEntry{}
}

func crRequirePhase(t *testing.T, phase *crJudgment, verdict string) {
	t.Helper()
	if phase == nil || phase.Verdict != verdict {
		t.Fatalf("phase judgment %+v, want verdict %s", phase, verdict)
	}
}

func crMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCIRequestedAValidRecordQualifiesWithIndependentLeaseIdentities(t *testing.T) {
	t.Parallel()
	for mode, verdict := range map[string]string{"baseline": "BASELINE_REPRODUCED", "fixed": "FIXED_PASS"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := crValidEvidence(mode)
			for i := range e.passes {
				if e.passes[i].Process == crDispatchA {
					e.passes[i].Process = crDispatchB
				}
			}
			j := e.judge(t)
			crRequireVerdict(t, j, verdict)
			if j.Kill.Name != crDispatchA {
				t.Fatalf("the hour-one kill went to %s; the fixture's verify owner is %s", j.Kill.Name, crDispatchA)
			}
			want := []string{crDispatchB, crDispatchB, crDispatchB, crDispatchC, crDispatchC}
			for i, c := range j.Background {
				if i >= len(want) || !c.Qualified || c.Holder != want[i] || c.Pass == nil || c.Pass.Process != want[i] {
					t.Errorf("sample %d (%s) holder %s qualified %t pass %+v; want the reconcile owner %s from the pass log", i, c.Case, c.Holder, c.Qualified, c.Pass, want[min(i, len(want)-1)])
				}
			}
		})
	}
}

func TestCIRequestedTheFrozenWarmCensusIsNeverImprovedAfterW(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name    string
		n       int
		kind    string
		outcome string
		stands  bool
		plant   func(e *crEvidence, n int)
	}{
		{"a request written at 116 and unanswered through 126 and W, answered by the replacement", 1_000_020, crKeyVerify, "unanswered", true, func(e *crEvidence, n int) {
			request := e.request(n, e.run.T0.Add(116*time.Minute))
			e.answer(n, request, e.run.Cold.SignalAt.Add(30*time.Second))
		}},
		{"a read request written in the warm drain fails under the original end-of-run predicate", 1_000_021, crKeyRead, "open_at_end", false, func(e *crEvidence, n int) {
			e.sent(n, crKindWithheld, e.run.MeasuredEnd.Add(-time.Minute), &e.arrivals)
			e.readAnswered(n, e.run.WarmEnd.Add(-2*time.Minute), e.run.WarmEnd.Add(time.Minute), crDispatchB)
		}},
		{"a warm open_at_end answered after W", 1_000_022, crKeyVerify, "open_at_end", false, func(e *crEvidence, n int) {
			request := e.request(n, e.run.WarmEnd.Add(-4*time.Minute))
			e.answer(n, request, e.run.WarmEnd.Add(time.Minute))
		}},
		{"a warm episode superseded only after W", 1_000_023, crKeyVerify, "open_at_end", false, func(e *crEvidence, n int) {
			e.request(n, e.run.WarmEnd.Add(-5*time.Minute))
			next := e.rewrite(n, 2, e.run.WarmEnd.Add(time.Minute))
			e.answerEpisode(n, next, 2, e.run.WarmEnd.Add(2*time.Minute))
		}},
		{"a stale answer before W and the current one only after W", 1_000_024, crKeyVerify, "open_at_end", false, func(e *crEvidence, n int) {
			first := e.request(n, e.run.WarmEnd.Add(-6*time.Minute))
			current := e.rewrite(n, 1, e.run.WarmEnd.Add(-5*time.Minute))
			e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: e.run.WarmEnd.Add(-4 * time.Minute), Op: "put", Kind: crKeyRecord, Key: crFixtureKey(n),
				Rec: &crRecordSummary{VerifiedRev: first, VerifiedStream: crFixtureStream, ClaimGeneration: 1, Checks: 1, Suites: 1, AllSuccessful: true}})
			e.answer(n, current, e.run.WarmEnd.Add(time.Minute))
		}},
		{"a stale answer appearing only after W", 1_000_051, crKeyVerify, "open_at_end", false, func(e *crEvidence, n int) {
			first := e.request(n, e.run.WarmEnd.Add(-6*time.Minute))
			current := e.rewrite(n, 1, e.run.WarmEnd.Add(-5*time.Minute))
			e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: e.run.WarmEnd.Add(time.Minute), Op: "put", Kind: crKeyRecord, Key: crFixtureKey(n),
				Rec: &crRecordSummary{VerifiedRev: first, VerifiedStream: crFixtureStream, ClaimGeneration: 1, Checks: 1, Suites: 1, AllSuccessful: true}})
			e.answer(n, current, e.run.WarmEnd.Add(2*time.Minute))
		}},
	}
	e := crValidEvidence("fixed")
	for _, row := range rows {
		row.plant(e, row.n)
	}
	j := e.judge(t)
	crRequireVerdict(t, j, "FIXED_FAIL")
	crRequirePhase(t, j.Warm, "FAIL")
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			entry := crEntryOf(t, j.Warm, row.kind, row.n)
			if entry.Outcome != row.outcome || !entry.Final || entry.Stands != row.stands || !entry.AnsweredAt.IsZero() {
				t.Errorf("frozen warm entry %+v; want outcome %s, final, stands %t, no answer: evidence after W never improves it", entry, row.outcome, row.stands)
			}
			for _, cold := range j.Cold.Entries {
				if cold.Head == crFixtureKey(row.n) && !cold.Written.After(j.WarmEnd) {
					t.Errorf("the appended census rejudged the warm request: %+v", cold)
				}
			}
		})
	}
}

func TestCIRequestedAGapAmongWarmSequencesRecordedAfterWMakesTheWarmPhaseInvalid(t *testing.T) {
	t.Parallel()
	const n = 1_000_025
	e := crSmallEvidence("fixed")
	at := e.run.T0.Add(40 * time.Minute)
	e.request(n, at)
	dropped := e.next()
	e.record(n, at.Add(90*time.Second))
	e.run.KVObserver.Gaps = []crGap{{From: dropped, To: dropped, At: e.run.WarmEnd.Add(5 * time.Second)}}
	j := e.judge(t)
	crRequireVerdict(t, j, "INVALID", "warm phase INVALID: observer "+crKVStream+" recorded gaps")
	crRequirePhase(t, j.Warm, "INVALID")
	entry := crEntryOf(t, j.Warm, crKeyVerify, n)
	if len(entry.Excluded) == 0 || entry.Final || entry.Stands || j.Warm.FinalFailures != 0 {
		t.Errorf("warm entry %+v with %d final warm failures; a gap among the warm sequences must exclude it, never make it a frozen failure", entry, j.Warm.FinalFailures)
	}
}

func TestCIRequestedAMissedWarmCatchUp(t *testing.T) {
	t.Parallel()
	const open, old = 1_000_026, 1_000_027
	for _, row := range []struct {
		name    string
		old     bool
		verdict string
	}{
		{"leaves an open_at_end at W not final", false, "INVALID"},
		{"keeps final a failure whose ten minutes the KV observer wrote with no gap", true, "FIXED_FAIL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			evidence := crValidEvidence
			if row.old {
				evidence = crSmallEvidence
			}
			e := evidence("fixed")
			e.request(open, e.run.WarmEnd.Add(-3*time.Minute))
			if row.old {
				e.request(old, e.run.T0.Add(100*time.Minute))
			}
			e.missWarmCatchUp("notifications")
			j := e.judge(t)
			crRequireVerdict(t, j, row.verdict, "did not write every message its filter")
			if entry := crEntryOf(t, j.Warm, crKeyVerify, open); entry.Outcome != "open_at_end" || entry.Final {
				t.Errorf("open_at_end entry %+v; after a missed catch-up it is not final", entry)
			}
			if row.old {
				if entry := crEntryOf(t, j.Warm, crKeyVerify, old); !entry.Stands || !entry.Final {
					t.Errorf("entry %+v unanswered through its gap-free ten minutes; it must stand", entry)
				}
			}
		})
	}
}

func TestCIRequestedTheAppendedCensusIsCutAtO(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		n     int
		kind  string
		plant func(e *crEvidence, n int)
	}{
		{"a read request written before O and deleted just after it", crColdArrivalBase + 15, crKeyRead, func(e *crEvidence, n int) {
			o := e.run.ObservationEnd
			e.sent(n, crKindWithheld, e.run.ColdTrafficEnd.Add(-time.Minute), &e.coldArrivals)
			e.readAnswered(n, o.Add(-2*time.Minute), o.Add(time.Minute), crDispatchC)
		}},
		{"a verify request written before O whose answer and settlement come just after it", crColdArrivalBase + 17, crKeyVerify, func(e *crEvidence, n int) {
			o := e.run.ObservationEnd
			e.answer(n, e.request(n, o.Add(-3*time.Minute)), o.Add(time.Minute))
		}},
	}
	e := crValidEvidence("fixed")
	for _, row := range rows {
		row.plant(e, row.n)
	}
	j := e.judge(t)
	crRequireVerdict(t, j, "FIXED_FAIL", "open_at_end")
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if entry := crEntryOf(t, j.Cold, row.kind, row.n); entry.Outcome != "open_at_end" || !entry.Final || entry.Stands {
				t.Errorf("appended entry %+v; evidence after O never answers it, so it is open_at_end at O, final but not standing", entry)
			}
		})
	}
}

func TestCIRequestedAnObserverErrorAfterWStaysOutOfTheWarmView(t *testing.T) {
	t.Parallel()
	const n = 1_000_045
	e := crValidEvidence("fixed")
	e.request(n, e.run.WarmEnd.Add(-3*time.Minute))
	e.run.NotificationObserver.Errors = []crFaultRecord{{At: e.run.WarmEnd.Add(time.Second), Error: "consume: planted after W"}}
	j := e.judge(t)
	crRequireVerdict(t, j, "FIXED_FAIL", "cold phase INVALID: observer notifications recorded gaps=0")
	crRequirePhase(t, j.Warm, "FAIL")
	if entry := crEntryOf(t, j.Warm, crKeyVerify, n); entry.Outcome != "open_at_end" || !entry.Final {
		t.Errorf("warm entry %+v; an observer error after W leaves its open_at_end failure at W final", entry)
	}
}

func TestCIRequestedTheColdVerdictJudgesUnexpectedExitsAndFaultsUpToO(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 20
	exit := func(at time.Duration) func(t *testing.T, e *crEvidence) {
		return func(t *testing.T, e *crEvidence) {
			replacement := e.process(t, crDispatchC)
			replacement.Exited, replacement.Exit, replacement.Unexpected = e.run.ObservationEnd.Add(at), "exit status 2", true
		}
	}
	fault := func(at time.Duration) func(t *testing.T, e *crEvidence) {
		return func(_ *testing.T, e *crEvidence) {
			e.run.Errors = append(e.run.Errors, crFaultRecord{At: e.run.ObservationEnd.Add(at), Error: "lease poller: 40 reads in a row failed"})
		}
	}
	for _, row := range []struct {
		name    string
		plant   func(t *testing.T, e *crEvidence)
		verdict string
		reason  string
	}{
		{"an exit just after O stays out of the cold verdict", exit(time.Second), "FIXED_FAIL", ""},
		{"an exit before O makes the arm INVALID", exit(-time.Minute), "INVALID", "cold phase INVALID: early child exit: " + crDispatchC},
		{"a fault detected just after O stays out of the arm", fault(time.Second), "FIXED_FAIL", ""},
		{"a fault detected at O makes the arm INVALID", fault(0), "INVALID", "lease poller: 40 reads in a row failed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crValidEvidence("fixed")
			e.request(n, e.run.ObservationEnd.Add(-2*time.Minute))
			row.plant(t, e)
			j := e.judge(t)
			valid := row.reason == ""
			if valid {
				crRequireVerdict(t, j, row.verdict)
				if len(j.Invalid) != 0 || len(j.Warm.Invalid) != 0 || len(j.Cold.Invalid) != 0 {
					t.Errorf("arm reasons %q, warm reasons %q, cold reasons %q; an exit or fault after O is no evidence of the appended phase, so the arm stays valid", j.Invalid, j.Warm.Invalid, j.Cold.Invalid)
				}
			} else {
				crRequireVerdict(t, j, row.verdict, row.reason)
			}
			if entry := crEntryOf(t, j.Cold, crKeyVerify, n); entry.Outcome != "open_at_end" || entry.Final != valid || entry.Stands {
				t.Errorf("appended entry %+v; an open_at_end at O is final only in a valid arm (valid %t)", entry, valid)
			}
		})
	}
}

func TestCIRequestedAFailedKVTargetReadCutsAtTheObserversWrittenPosition(t *testing.T) {
	t.Parallel()
	const old, open = 1_000_046, 1_000_047
	e := crSmallEvidence("fixed")
	e.request(old, e.run.T0.Add(100*time.Minute))
	e.request(open, e.run.WarmEnd.Add(-3*time.Minute))
	for i := range e.warmObservers {
		if o := &e.warmObservers[i]; o.Stream == crKVStream {
			o.Error, o.Missed, o.CaughtUp = "read the target: planted", true, false
		}
	}
	j := e.judge(t)
	crRequireVerdict(t, j, "FIXED_FAIL", "warm phase FAIL: observer "+crKVStream+" did not read its target")
	if entry := crEntryOf(t, j.Warm, crKeyVerify, old); !entry.Stands || !entry.Final {
		t.Errorf("warm entry %+v; a failure whose ten minutes the KV observer wrote with no gap stands after a failed target read", entry)
	}
	if entry := crEntryOf(t, j.Warm, crKeyVerify, open); entry.Final || len(entry.Excluded) == 0 {
		t.Errorf("warm entry %+v; a request whose ten minutes reach past the KV observer's written position is not judged", entry)
	}
}

func TestCIRequestedACatchUpPastItsThirtySecondsIsMissed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		late    func(e *crEvidence)
		verdict string
		reason  string
	}{
		{"a KV target its writer had not reached by W + 30 s", func(e *crEvidence) { e.missWarmCatchUp(crKVStream) },
			"INVALID", "warm phase INVALID: observer " + crKVStream + " did not write every message"},
		{"a notification target its writer had not reached by O + 30 s", func(e *crEvidence) {
			e.coldObservers[1].CaughtUp, e.coldObservers[1].Missed = false, true
		}, "INVALID", "cold phase INVALID: observer notifications did not write every message"},
		{"an arm that reached O with no catch-up recorded there", func(e *crEvidence) { e.coldObservers = nil },
			"INVALID", "cold phase INVALID: no cold catch-up was recorded at O"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crEvidenceFor("fixed", row.verdict)
			row.late(e)
			j := e.judge(t)
			if row.reason == "" {
				crRequireVerdict(t, j, row.verdict)
				return
			}
			crRequireVerdict(t, j, row.verdict, row.reason)
		})
	}
}

func TestCIRequestedAWarmFailureAtWStaysFinalThroughALaterHarnessFault(t *testing.T) {
	t.Parallel()
	const n = 1_000_028
	for _, row := range []struct {
		name      string
		fault     func(t *testing.T, e *crEvidence)
		reason    string
		coldFinal bool
	}{
		{"a late replacement start", func(t *testing.T, e *crEvidence) {
			late := e.run.Cold.ExitedAt.Add(6 * time.Second)
			e.run.Replacement.Started, e.run.Replacement.StartedWithinBound, e.run.NoDispatch.Until = late, false, late
			e.process(t, crDispatchC).Started = late
		}, "past 5s", true},
		{"an observer gap after W", func(t *testing.T, e *crEvidence) { e.coldGap() }, "gaps=1", true},
		{"a Job end before O", func(t *testing.T, e *crEvidence) {
			end := e.run.Cold.SignalAt.Add(3 * time.Minute)
			e.endBefore(end)
			e.run.Errors = append(e.run.Errors, crFaultRecord{At: end, Error: "context canceled"})
			e.passes = slices.DeleteFunc(e.passes, func(p crReconcilePass) bool { return p.T.After(end) })
			e.process(t, crDispatchC).Exited = end
		}, "the appended phase was truncated", true},
		{"a later gap and a harness GitHub error on the same head", func(t *testing.T, e *crEvidence) {
			e.coldGap()
			at := e.run.WarmEnd.Add(20 * time.Minute)
			e.calls = append(e.calls, crGitHubRequest{T: at, Done: at.Add(time.Second), Method: "GET", Route: crRouteCheckRuns, Status: 422,
				Auth: "token", SHA: crHeadSHA(n), Number: n, Note: "unknown head"})
		}, "returned an unexpected 422", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crValidEvidence("fixed")
			written := e.run.WarmEnd.Add(-3 * time.Minute)
			request := e.request(n, written)
			e.giveUp(n, request, e.run.WarmEnd.Add(7*time.Minute))
			row.fault(t, e)
			j := e.judge(t)
			crRequireVerdict(t, j, "FIXED_FAIL", row.reason)
			if entry := crEntryOf(t, j.Warm, crKeyVerify, n); entry.Outcome != "open_at_end" || !entry.Final {
				t.Errorf("frozen warm entry %+v; its open_at_end failure at W stays final", entry)
			}
			entry := crEntryOf(t, j.Cold, "give_up", n)
			if !entry.Fails || !entry.Written.Equal(written) || entry.Final != row.coldFinal || entry.Stands != row.coldFinal {
				t.Errorf("appended give-up entry %+v; the post-W give-up of the W-3 episode is judged there, final %t", entry, row.coldFinal)
			}
		})
	}
}

func TestCIRequestedWithNoMatchingRunRecordTheRetainedWarmCensusGivesTheModeAndInputs(t *testing.T) {
	t.Parallel()
	const n = 1_000_069
	for _, row := range []struct {
		name     string
		evidence func() *crEvidence
		verdict  string
		reason   string
	}{
		{"a scored run keeps its frozen open_at_end failure", func() *crEvidence { return crValidEvidence("fixed") }, "FIXED_FAIL", "no seal holds a run record that matches it"},
		{"a preflight is never a scored failure", func() *crEvidence { return crPreflightEvidence("fixed") }, "PREFLIGHT_INVALID", "a preflight record proves the machinery only"},
		{"a run whose own inputs depart from v28's is INVALID", func() *crEvidence {
			e := crValidEvidence("fixed")
			e.run.Options.Inputs.OpenHeads, e.run.Options.Inputs.StampedHeads = 1746, 1052
			return e
		}, "INVALID", "-open-heads is 1746, not Verification v28's 1747"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := row.evidence()
			e.answer(n, e.request(n, e.run.WarmEnd.Add(-4*time.Minute)), e.run.WarmEnd.Add(time.Minute))
			dir := e.sealed(t)
			if err := os.Remove(filepath.Join(dir, crFileRecord)); err != nil {
				t.Fatal(err)
			}
			j := crJudged(t, dir)
			crRequireVerdict(t, j, row.verdict, row.reason)
			if entry := crEntryOf(t, j.Warm, crKeyVerify, n); entry.Outcome != "open_at_end" || !entry.Final {
				t.Errorf("frozen warm entry %+v; the retained census holds it as a final open_at_end failure", entry)
			}
		})
	}
}

func TestCIRequestedPrefixOnlyAndFullArmEvidenceGiveIdenticalWarmOutcomes(t *testing.T) {
	t.Parallel()
	e := crValidEvidence("fixed")
	late := e.run.T0.Add(30 * time.Minute)
	e.answer(1_000_029, e.request(1_000_029, late), late.Add(11*time.Minute))
	e.answer(1_000_030, e.request(1_000_030, e.run.WarmEnd.Add(-4*time.Minute)), e.run.WarmEnd.Add(time.Minute))
	e.leases = append(e.leases, crLeaseSample{Error: "planted with no time"})
	dir := e.sealed(t)
	full, err := crJudgeRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
	if err != nil {
		t.Fatal(err)
	}
	prefix := view.Warm
	if full.Warm == nil || !bytes.Equal(crMarshal(t, full.Warm), crMarshal(t, prefix)) || !bytes.Equal(crMarshal(t, crCensusOf(full.Warm)), crMarshal(t, crCensusOf(prefix))) {
		t.Fatalf("the full arm's warm judgment differs from the prefix-only one:\nfull   %s\nprefix %s", crMarshal(t, full.Warm), crMarshal(t, prefix))
	}
	if prefix.Verdict != "FAIL" || prefix.FinalFailures != 2 {
		t.Errorf("prefix-only warm verdict %s with %d final failures, want FAIL with the late answer and the open_at_end at W", prefix.Verdict, prefix.FinalFailures)
	}
	unsealed := t.TempDir()
	if err := os.CopyFS(unsealed, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{crWarmDir, crWarmArchive, crWarmDigest} {
		if err := os.RemoveAll(filepath.Join(unsealed, name)); err != nil {
			t.Fatal(err)
		}
	}
	memory, err := crJudgeRun(unsealed)
	if err != nil {
		t.Fatal(err)
	}
	outcomes := func(entries []crCensusEntry) []crCensusEntry {
		out := slices.Clone(entries)
		for i := range out {
			out[i].Final, out[i].Contribution = false, ""
		}
		return out
	}
	if !bytes.Equal(crMarshal(t, outcomes(memory.Warm.Entries)), crMarshal(t, outcomes(prefix.Entries))) {
		t.Errorf("warm outcomes the full arm's evidence gives in memory differ from the prefix's:\nmemory %+v\nprefix %+v", memory.Warm.Entries, prefix.Entries)
	}
	if len(memory.Warm.Invalid) == 0 || !slices.Equal(memory.Warm.Invalid[1:], prefix.Invalid) {
		t.Errorf("the warm cut in memory differs from the archive's: in memory %q, in the archive %q", memory.Warm.Invalid, prefix.Invalid)
	}
}

func TestCIRequestedTheBaseNegativeControlSpansBothPhases(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 9
	for _, row := range []struct {
		name          string
		fault         func(t *testing.T, e *crEvidence)
		verdict, warm string
		reason        string
	}{
		{"a valid base with warm non-reproduction and a qualifying cold verify failure reproduces", func(*testing.T, *crEvidence) {}, "BASELINE_REPRODUCED", "NOT_REPRODUCED", ""},
		{"an INVALID base never reproduces", func(t *testing.T, e *crEvidence) { e.lateColdExit(t) }, "INVALID", "NOT_REPRODUCED", "the cold exit was confirmed 12s"},
		{"a base whose warm catch-up missed is not the control", func(t *testing.T, e *crEvidence) { e.missWarmCatchUp(crKVStream) }, "INVALID", "INVALID", "did not write every message its filter"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crAnsweredEvidence("baseline")
			at := e.run.Cold.SignalAt.Add(5 * time.Minute)
			e.answer(n, e.request(n, at), at.Add(11*time.Minute))
			row.fault(t, e)
			j := e.judge(t)
			if row.reason == "" {
				crRequireVerdict(t, j, row.verdict)
			} else {
				crRequireVerdict(t, j, row.verdict, row.reason)
			}
			crRequirePhase(t, j.Warm, row.warm)
			if entry := crEntryOf(t, j.Cold, crKeyVerify, n); !entry.Qualifies {
				t.Errorf("cold entry %+v; a verify request answered 11 minutes after its write qualifies", entry)
			}
		})
	}
}

func TestCIRequestedAJobThatEndsAfterFReadsTheFrozenWarmVerdict(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		plant   func(e *crEvidence)
		verdict string
		warm    string
	}{
		{"with a frozen warm failure", func(e *crEvidence) {
			late := e.run.T0.Add(30 * time.Minute)
			e.answer(1_000_031, e.request(1_000_031, late), late.Add(11*time.Minute))
		}, "FIXED_FAIL", "FAIL"},
		{"with a passing warm census", func(*crEvidence) {}, "INVALID", "PASS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			evidence := crValidEvidence
			if row.warm == "FAIL" {
				evidence = crSmallEvidence
			}
			e := evidence("fixed")
			row.plant(e)
			e.endBefore(e.run.Retained.Add(5 * time.Minute))
			dir := e.sealed(t)
			view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
			if err != nil {
				t.Fatal(err)
			}
			frozen := view.Warm
			kept := crPartialUpload(t, dir)
			for _, name := range []string{crWarmArchive, crWarmDigest} {
				raw, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(kept, name), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			j, err := crJudgeRun(kept)
			if err != nil {
				t.Fatal(err)
			}
			crRequireVerdict(t, j, row.verdict, "no O seal")
			crRequirePhase(t, j.Warm, row.warm)
			crRequirePhase(t, j.Cold, "INVALID")
			if !bytes.Equal(crMarshal(t, j.Warm), crMarshal(t, frozen)) {
				t.Errorf("the warm verdict read from the retained copy differs from the frozen one:\nread   %s\nfrozen %s", crMarshal(t, j.Warm), crMarshal(t, frozen))
			}
		})
	}
}

func TestCIRequestedTheWarmVerdictIsReadFromTheRetainedArchive(t *testing.T) {
	t.Parallel()
	failing := func() *crEvidence {
		e := crSmallEvidence("fixed")
		late := e.run.T0.Add(30 * time.Minute)
		e.answer(1_000_032, e.request(1_000_032, late), late.Add(11*time.Minute))
		return e
	}
	t.Run("the manifest names each file's cutoff, observer target, size, digest and the W seal's prefix it was cut from", func(t *testing.T) {
		t.Parallel()
		e := failing()
		dir := e.sealed(t)
		w, _ := crSealOf(t, dir, crSealKindWarm)
		retain, _ := crSealOf(t, dir, crSealKindRetain)
		var manifest []crManifestFile
		if err := readJSONFile(filepath.Join(dir, crWarmDir, "manifest.json"), &manifest); err != nil {
			t.Fatal(err)
		}
		sealed := 0
		for _, m := range manifest {
			raw, err := os.ReadFile(filepath.Join(dir, crWarmDir, m.File))
			if err != nil || int64(len(raw)) != m.Size || sha256Hex(raw) != m.SHA256 || !m.Cutoff.Equal(e.run.WarmEnd) {
				t.Errorf("manifest entry %+v does not describe warm/%s (%d bytes, read error %v)", m, m.File, len(raw), err)
			}
			if m.File == crFileKV && m.ObserverTarget != w.Observers[0].TargetSeq {
				t.Errorf("kv.jsonl names observer target %d, want the KV target %d fixed at W", m.ObserverTarget, w.Observers[0].TargetSeq)
			}
			if m.Sealed != nil {
				sealed++
				if *m.Sealed != w.source(m.File) {
					t.Errorf("warm/%s names the prefix %+v, not the W seal's %+v", m.File, *m.Sealed, w.source(m.File))
				}
			}
		}
		before := 0
		for _, src := range crSources {
			if !src.cold {
				before++
			}
		}
		if len(manifest) < 14 || sealed != before {
			t.Errorf("the manifest names %d files, %d of them cut from the W seal; want every cut evidence file, run.json, summary.json and census.json, and the %d sources before W", len(manifest), sealed, before)
		}
		archive, err := os.ReadFile(filepath.Join(dir, crWarmArchive))
		if err != nil {
			t.Fatal(err)
		}
		digest, err := os.ReadFile(filepath.Join(dir, crWarmDigest))
		if err != nil || sha256Hex(archive) != retain.Archive || string(digest) != retain.Archive+"  "+crWarmArchive+"\n" || retain.Number != w.Number+1 {
			t.Errorf("archive sha256 %s, seal %d before the copy records %s, digest file %q (%v); want that seal right after the W seal %d", sha256Hex(archive), retain.Number, retain.Archive, digest, err, w.Number)
		}
	})
	t.Run("a later tick cannot add evidence outside the copied W prefixes", func(t *testing.T) {
		t.Parallel()
		const copied, delayed = 1_000_107, 1_000_108
		e := crSmallEvidence("fixed")
		w := e.run.WarmEnd
		e.request(copied, w.Add(-12*time.Minute))
		e.duringCut = func(t *testing.T, dir string) {
			e.rewrite(delayed, 1, w.Add(-12*time.Minute))
			crAppendLine(t, filepath.Join(dir, crFileKV), string(crMarshal(t, e.kv[len(e.kv)-1])))
			sealer, err := newCrSealer(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			at := w.Add(time.Second)
			if _, err := crSealAt(sealer, crSealKindTick, at, e.tick(dir, at), ""); err != nil {
				t.Fatal(err)
			}
		}
		dir := e.sealed(t)
		view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
		if err != nil {
			t.Fatal(err)
		}
		if entry := crEntryOf(t, view.Warm, crKeyVerify, copied); !entry.Stands || !entry.Final || !entry.AnsweredAt.IsZero() {
			t.Errorf("the copied unanswered request lost its frozen failure: %+v", entry)
		}
		if slices.ContainsFunc(view.Warm.Entries, func(entry crCensusEntry) bool { return entry.Head == crFixtureKey(delayed) }) {
			t.Error("the archived census includes a request written only in the later tick's prefix")
		}
		var manifest []crManifestFile
		if err := readJSONFile(filepath.Join(dir, crWarmDir, "manifest.json"), &manifest); err != nil {
			t.Fatal(err)
		}
		warm, _ := crSealOf(t, dir, crSealKindWarm)
		for _, entry := range manifest {
			if entry.File != crFileKV {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, crWarmDir, crFileKV))
			if err != nil {
				t.Fatal(err)
			}
			if entry.Sealed == nil || *entry.Sealed != warm.source(crFileKV) ||
				int64(len(raw)) != entry.Size || sha256Hex(raw) != entry.SHA256 ||
				bytes.Contains(raw, []byte(crFixtureKey(delayed))) {
				t.Error("the archive's KV manifest or bytes do not match the passed W prefix")
			}
		}
	})
	t.Run("an archive cut from other bytes than the W seal holds makes the warm phase INVALID", func(t *testing.T) {
		t.Parallel()
		e := failing()
		dir := e.sealed(t)
		crAppendLine(t, filepath.Join(dir, crFileLease), string(crMarshal(t, crLeaseSample{T: e.run.WarmEnd.Add(-time.Second), Holder: crDispatchB, Holders: 1})))
		sealer, err := newCrSealer(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := crSealAt(sealer, crSealKindWarm, e.run.WarmEnd, e.catchUp(dir, e.warmObservers, e.run.WarmEnd), ""); err != nil {
			t.Fatal(err)
		}
		j, err := crJudgeRun(dir)
		if err != nil {
			t.Fatal(err)
		}
		crRequireVerdict(t, j, "FIXED_FAIL", "of "+crFileLease+" with sha256", "so it decides nothing", "warm phase FAIL: no retained warm census matches")
		if j.Warm.FinalFailures != 1 || j.Warm.StandingFailures != 1 {
			t.Errorf("warm phase %s with reasons %q and %d final, %d standing failures; want it judged from the seals, keeping its failure that stands", j.Warm.Verdict, j.Warm.Invalid, j.Warm.FinalFailures, j.Warm.StandingFailures)
		}
	})
	t.Run("a changed warm summary on the pod's disk changes nothing", func(t *testing.T) {
		t.Parallel()
		e := failing()
		dir := e.sealed(t)
		var summary crJudgment
		path := filepath.Join(dir, crWarmDir, "summary.json")
		if err := readJSONFile(path, &summary); err != nil {
			t.Fatal(err)
		}
		summary.Verdict, summary.FinalFailures = "PASS", 0
		if err := crWriteJSON(path, summary); err != nil {
			t.Fatal(err)
		}
		j, err := crJudgeRun(dir)
		if err != nil {
			t.Fatal(err)
		}
		crRequireVerdict(t, j, "FIXED_FAIL")
		crRequirePhase(t, j.Warm, "FAIL")
	})
	t.Run("an archive that is not the recorded one is refused", func(t *testing.T) {
		t.Parallel()
		e := failing()
		dir := e.sealed(t)
		path := filepath.Join(dir, crWarmArchive)
		archive, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		archive[len(archive)-1] ^= 1
		if err := os.WriteFile(path, archive, 0o600); err != nil {
			t.Fatal(err)
		}
		j, err := crJudgeRun(dir)
		if err != nil {
			t.Fatal(err)
		}
		crRequireVerdict(t, j, "FIXED_FAIL", "the retained warm census is not the frozen one")
	})
	t.Run("a retain command that failed leaves the arm INVALID and still reports the warm judgment", func(t *testing.T) {
		t.Parallel()
		e := crValidEvidence("fixed")
		e.run.WarmCensus.Retain.Exit, e.run.WarmCensus.Retain.Error, e.run.Retained = 1, "exit status 1", time.Time{}
		j := e.judge(t)
		crRequireVerdict(t, j, "INVALID", "the warm census was not retained outside the pod")
		crRequirePhase(t, j.Warm, "PASS")
	})
}

func TestCIRequestedRejectsEachPlantedFault(t *testing.T) {
	t.Parallel()
	survivorPasses := func(e *crEvidence, change func(i int, p *crReconcilePass)) {
		for i := range e.passes {
			if e.passes[i].Process == crDispatchB && e.passes[i].T.Before(e.run.Cold.SignalAt) {
				change(i, &e.passes[i])
			}
		}
	}
	targetError := func(status int, injected bool) func(*testing.T, *crEvidence) {
		return func(_ *testing.T, e *crEvidence) {
			at := e.run.T0.Add(21*time.Minute + 500*time.Millisecond)
			e.calls = append(e.calls, crGitHubRequest{T: at, Done: at.Add(700 * time.Millisecond), Method: "GET", Route: crRouteCheckRuns, Status: status,
				Injected: injected, Auth: "token", SHA: crHeadSHA(1_000_002), Number: 1_000_002, Note: "planted"})
		}
	}
	for _, row := range []struct {
		name    string
		mode    string
		change  func(*testing.T, *crEvidence)
		verdict string
		reasons []string
	}{
		{"selecting a verify owner's unrelated reconcile pass", "baseline", func(_ *testing.T, e *crEvidence) {
			survivorPasses(e, func(_ int, p *crReconcilePass) { p.HeadsHeld = 0 })
		}, "INVALID", []string{"post-kill reconcile pass", "survivor's last completed reconcile pass before the cold signal (" + crDispatchB}},
		{"replacing the last pre-cold pass with an older positive pass", "baseline", func(_ *testing.T, e *crEvidence) {
			last := -1
			survivorPasses(e, func(i int, _ *crReconcilePass) { last = i })
			e.passes[last].HeadsHeld = 0
		}, "INVALID", []string{"survivor's last completed reconcile pass before the cold signal", "no older pass substitutes"}},
		{"reusing an original process as the replacement", "baseline", func(_ *testing.T, e *crEvidence) {
			e.run.Replacement.Name, e.run.Replacement.PID = crDispatchB, 102
		}, "INVALID", []string{"reuses an original process identity"}},
		{"a missing cold event", "baseline", func(_ *testing.T, e *crEvidence) {
			e.run.Cold = crColdRecord{Scheduled: e.run.Cold.Scheduled}
		}, "INVALID", []string{"missing cold signal or its process identity"}},
		{"resetting a pending request's write time at the cold signal", "fixed", func(_ *testing.T, e *crEvidence) {
			const n = crColdArrivalBase + 10
			k := e.run.Cold.SignalAt
			e.request(n, k.Add(-6*time.Minute))
			e.answer(n, e.rewrite(n, 1, k.Add(3*time.Minute)), k.Add(5*time.Minute))
		}, "FIXED_FAIL", []string{"final failures", "late_answer"}},
		{"a window missing one request kind", "fixed", func(_ *testing.T, e *crEvidence) {
			sha := crHeadSHA(crColdPreparationBase)
			e.kv = slices.DeleteFunc(e.kv, func(x crKVEntry) bool { return crHeadSHAFromKey(x.Key) == sha })
			e.calls = slices.DeleteFunc(e.calls, func(c crGitHubRequest) bool { return c.SHA == sha })
			e.dispatch[crDispatchC] = slices.DeleteFunc(e.dispatch[crDispatchC], func(l string) bool { return strings.Contains(l, sha) })
			e.read(crColdPreparationBase, e.run.Cold.SignalAt.Add(11*time.Minute), crDispatchC)
		}, "INVALID", []string{"window 10m-after-cold has verify=1 read=0"}},
		{"a request unanswered at the end", "fixed", func(_ *testing.T, e *crEvidence) {
			e.request(crColdArrivalBase+11, e.run.ObservationEnd.Add(-5*time.Minute))
		}, "FIXED_FAIL", []string{"open_at_end"}},
		{"an observer gap", "fixed", func(_ *testing.T, e *crEvidence) { e.coldGap() }, "INVALID", []string{"gaps=1"}},
		{"a base whose survivor never takes ci-verify", "baseline", func(_ *testing.T, e *crEvidence) {
			e.run.Kill.Takeover = crLeaseSample{}
			e.leases = slices.DeleteFunc(e.leases, func(l crLeaseSample) bool { return l.Holder == crDispatchB })
		}, "INVALID", []string{"did not demonstrably take ci-verify"}},
		{"a base whose ci-verify holder after the kill is not the survivor", "baseline", func(_ *testing.T, e *crEvidence) {
			e.run.Kill.Takeover.Holder = crDispatchC
		}, "INVALID", []string{"did not demonstrably take ci-verify"}},
		{"an exit confirmed after 10 s at minute 60", "fixed", func(t *testing.T, e *crEvidence) {
			exited := e.run.Kill.SignalAt.Add(12 * time.Second)
			e.run.Kill.ExitedAt, e.run.Kill.ExitWithinBound = exited, false
			e.process(t, crDispatchA).Exited = exited
		}, "INVALID", []string{"the hour-one exit was confirmed 12s after its signal"}},
		{"an exit confirmed after 10 s at the cold signal", "fixed", func(t *testing.T, e *crEvidence) { e.lateColdExit(t) }, "INVALID",
			[]string{"the cold exit was confirmed 12s after its signal"}},
		{"an injected GitHub error on a listener request target", "fixed", targetError(502, true), "INVALID",
			[]string{"is not the planned 502", "requests are not judged"}},
		{"an unplanned GitHub error on a listener request target", "fixed", targetError(500, false), "INVALID",
			[]string{"returned an unexpected 500", "requests are not judged"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crEvidenceFor(row.mode, row.verdict)
			row.change(t, e)
			j := e.judge(t)
			crRequireVerdict(t, j, row.verdict, row.reasons...)
			for _, c := range j.Background {
				if strings.HasPrefix(c.Case, "survivor's last") && (c.Holder != crDispatchB || c.Pass != nil && c.Pass.Process != crDispatchB) {
					t.Errorf("the survivor's sample was taken from %s (pass %+v), not from the survivor's own pass log", c.Holder, c.Pass)
				}
			}
		})
	}
}

func TestCIRequestedAScoredVerdictNeedsVerificationV28sNumbers(t *testing.T) {
	t.Parallel()
	inputs := func(change func(in *crInputs)) func() *crEvidence {
		return func() *crEvidence {
			e := crSmallEvidence("fixed")
			change(&e.run.Options.Inputs)
			e.run.Timing = crScenarioTiming(e.run.Options.Drain, e.run.Options.Inputs.InjectedFailureWindow, false)
			return e
		}
	}
	coldHalfHourOf := func(change func(e *crEvidence)) func() *crEvidence {
		return func() *crEvidence {
			e := crFilledEvidence("fixed", 3615, 3615, 1807)
			change(e)
			return e
		}
	}
	for _, row := range []struct {
		name     string
		evidence func() *crEvidence
		verdict  string
		reason   string
	}{
		{"exactly 3,615 heads in each warm hour and 1,808 in the appended half-hour qualify", func() *crEvidence { return crFilledEvidence("fixed", 3615, 3615, 1808) }, "FIXED_PASS", ""},
		{"3,614 heads in the first hour", func() *crEvidence { return crFilledEvidence("fixed", 3614, 3615, 1808) }, "INVALID",
			"measured hour 1 had 3614 distinct actual verify-request heads, below Verification v28's 3615"},
		{"3,614 heads in the second hour", func() *crEvidence { return crFilledEvidence("fixed", 3615, 3614, 1808) }, "INVALID",
			"measured hour 2 had 3614 distinct actual verify-request heads, below Verification v28's 3615"},
		{"1,807 heads in the appended half-hour", coldHalfHourOf(func(*crEvidence) {}), "INVALID",
			"the appended half-hour had 1807 distinct new verify-request heads, below Verification v28's 1808"},
		{"a warm head's new request in the appended half-hour does not count", coldHalfHourOf(func(e *crEvidence) {
			at := e.run.Cold.SignalAt.Add(4 * time.Minute)
			e.answerEpisode(1_000_001, e.rewrite(1_000_001, 2, at), 2, at.Add(2*time.Second))
		}), "INVALID", "the appended half-hour had 1807 distinct new verify-request heads"},
		{"an appended preparation head's verify request does not count", coldHalfHourOf(func(e *crEvidence) {
			n, at := crColdPreparationBase+1, e.run.Cold.SignalAt.Add(12*time.Minute)
			request := e.next()
			e.kv = append(e.kv, crKVEntry{Rev: request, T: at, Op: "put", Kind: crKeyVerify, Key: "verify." + crFixtureKey(n), Generation: 1})
			e.answer(n, request, at.Add(2*time.Second))
		}), "INVALID", "the appended half-hour had 1807 distinct new verify-request heads"},
		{"8 appended preparation heads", func() *crEvidence {
			e := crValidEvidence("fixed")
			e.coldPrepared = e.coldPrepared[:8]
			return e
		}, "INVALID", "the appended preparation sent 8 heads, not 9"},
		{"-prepared-heads 8", inputs(func(in *crInputs) { in.PreparedHeads = 8 }), "INVALID", "-prepared-heads is 8, not Verification v28's 9"},
		{"-min-distinct-verify-heads-per-hour 3614", inputs(func(in *crInputs) { in.MinimumDistinctVerifyPerHour = 3614 }), "INVALID",
			"-min-distinct-verify-heads-per-hour is 3614, not Verification v28's 3615"},
		{"-verify-heads-per-hour 3779", inputs(func(in *crInputs) { in.VerifyHeadsPerHour = 3779 }), "INVALID", "-verify-heads-per-hour is 3779, not Verification v28's 3780"},
		{"-injected-failure-window 89m", inputs(func(in *crInputs) { in.InjectedFailureWindow = 89 * time.Minute }), "INVALID",
			"-injected-failure-window is 1h29m0s, not Verification v28's 1h30m0s"},
		{"1,746 seeded open heads", inputs(func(in *crInputs) { in.OpenHeads, in.StampedHeads = 1746, 1052 }), "INVALID", "-open-heads is 1746, not Verification v28's 1747"},
		{"-drain 30m", func() *crEvidence {
			e := crSmallEvidence("fixed")
			e.run.Options.Drain = 30 * time.Minute
			e.run.Timing = crScenarioTiming(e.run.Options.Drain, e.run.Options.Inputs.InjectedFailureWindow, false)
			return e
		}, "INVALID", "-drain is 30m0s, under Verification v28's 31m0s"},
		{"-min-distinct-verify-heads-per-hour 1 with a failure that stands", func() *crEvidence {
			e := inputs(func(in *crInputs) { in.MinimumDistinctVerifyPerHour = 1 })()
			late := e.run.T0.Add(30 * time.Minute)
			e.answer(1_000_053, e.request(1_000_053, late), late.Add(11*time.Minute))
			return e
		}, "INVALID", "-min-distinct-verify-heads-per-hour is 1, not Verification v28's 3615"},
		{"-max-arrival-lateness 2m with a withheld completion 80 s after its last webhook's answer", func() *crEvidence {
			e := crValidEvidence("fixed")
			e.run.Options.MaxArrivalLateness = 2 * time.Minute
			for i := range e.history {
				if h := &e.history[i]; h.SHA == crHeadSHA(crColdPreparationBase) && h.Event == "completed" {
					h.T = h.T.Add(20 * time.Second)
				}
			}
			return e
		}, "INVALID", "-max-arrival-lateness is 2m0s, not 10s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			j := row.evidence().judge(t)
			if row.reason != "" {
				crRequireVerdict(t, j, row.verdict, row.reason)
				return
			}
			crRequireVerdict(t, j, row.verdict)
			if len(j.Hours) != 2 || j.Hours[0].VerifyDistinctHeads != 3615 || j.Hours[1].VerifyDistinctHeads != 3615 || j.ColdHeads == nil || j.ColdHeads.DistinctNewVerifyHeads != 1808 {
				t.Errorf("achieved hours %+v and appended half-hour %+v; want exactly 3,615, 3,615 and 1,808", j.Hours, j.ColdHeads)
			}
		})
	}
}

func TestCIRequestedHeadRunsJudgeRequestsOnTheirFirstTenMinutes(t *testing.T) {
	t.Parallel()
	noTakeover := func(e *crEvidence) {
		e.run.Kill.Takeover = crLeaseSample{}
		e.leases = slices.DeleteFunc(e.leases, func(l crLeaseSample) bool { return l.Holder == crDispatchB })
	}
	slow := func(e *crEvidence) { e.run.Replacement.Ready = e.run.Cold.SignalAt.Add(12 * time.Minute) }
	for _, row := range []struct {
		name    string
		mode    string
		plant   func(e *crEvidence)
		verdict string
		stands  []int
	}{
		{"the survivor never acquires ci-verify and every request is answered", "fixed", noTakeover, "FIXED_PASS", nil},
		{"the survivor never acquires ci-verify and a request waits", "fixed", func(e *crEvidence) {
			noTakeover(e)
			e.request(1_000_043, e.run.Kill.SignalAt.Add(2*time.Minute))
		}, "FIXED_FAIL", []int{1_000_043}},
		{"the replacement is slow to serve and every request is answered", "fixed", slow, "FIXED_PASS", nil},
		{"the replacement is slow to serve and a request waits past ten minutes", "fixed", func(e *crEvidence) {
			slow(e)
			at := e.run.Cold.SignalAt.Add(150 * time.Second)
			e.answer(crColdArrivalBase+13, e.request(crColdArrivalBase+13, at), at.Add(11*time.Minute))
		}, "FIXED_FAIL", []int{crColdArrivalBase + 13}},
		{"each phase keeps its original end-of-run failures at its end", "fixed", func(e *crEvidence) {
			e.answer(1_000_044, e.request(1_000_044, e.run.WarmEnd.Add(-2*time.Minute)), e.run.WarmEnd.Add(time.Minute))
			e.request(crColdArrivalBase+14, e.run.ObservationEnd.Add(-2*time.Minute))
		}, "FIXED_FAIL", nil},
		{"a base whose survivor acquires ci-verify after ten minutes supplies no control", "baseline", func(e *crEvidence) {
			e.run.Kill.Takeover.T = e.run.Kill.SignalAt.Add(11 * time.Minute)
		}, "INVALID", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			evidence := crValidEvidence
			if len(row.stands) > 0 {
				evidence = crSmallEvidence
			}
			e := evidence(row.mode)
			row.plant(e)
			j := e.judge(t)
			crRequireVerdict(t, j, row.verdict)
			if row.mode == "fixed" && slices.ContainsFunc(j.Reasons, func(r string) bool { return strings.Contains(r, "take ci-verify") }) {
				t.Errorf("a head run made the survivor's lease acquisition a validity condition: %q", j.Reasons)
			}
			for _, n := range row.stands {
				phase := j.Warm
				if n >= crColdArrivalBase {
					phase = j.Cold
				}
				if entry := crEntryOf(t, phase, crKeyVerify, n); !entry.Stands || !entry.Final {
					t.Errorf("entry %+v; a request not answered within its first ten minutes stands", entry)
				}
			}
			if row.name == "each phase keeps its original end-of-run failures at its end" {
				for _, entry := range []crCensusEntry{crEntryOf(t, j.Warm, crKeyVerify, 1_000_044), crEntryOf(t, j.Cold, crKeyVerify, crColdArrivalBase+14)} {
					if entry.Outcome != "open_at_end" || !entry.Final || entry.Stands {
						t.Errorf("entry %+v; an open_at_end at its phase's end fails there, final but not standing", entry)
					}
				}
			}
		})
	}
}

func TestCIRequestedRetryStateSamplesDecideValidityOnlyForBaseAndInheritingPairHeads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		mode    string
		inherit bool
		verdict string
	}{
		{"an own-head run reports them", "fixed", false, "FIXED_PASS"},
		{"a pair head run that inherits the control's conditions requires them", "fixed", true, "INVALID"},
		{"a base run requires them", "baseline", false, "INVALID"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crEvidenceFor(row.mode, row.verdict)
			e.run.InheritsRetryState, e.run.Options.InheritRetryState = row.inherit, row.inherit
			for i := range e.passes {
				if e.passes[i].Process == crDispatchC {
					e.passes[i].HeadsHeld = 0
				}
			}
			j := e.judge(t)
			if row.verdict == "INVALID" {
				crRequireVerdict(t, j, row.verdict, "retry-state sample missing: the replacement reconcile pass")
			} else {
				crRequireVerdict(t, j, row.verdict)
			}
			var first, positive *crBackgroundCase
			for i, c := range j.Background {
				switch {
				case strings.HasPrefix(c.Case, "replacement's first"):
					first = &j.Background[i]
				case strings.HasPrefix(c.Case, "replacement reconcile pass"):
					positive = &j.Background[i]
				}
			}
			if first == nil || first.Pass == nil || first.Pass.HeadsHeld != 0 || first.Holder != crDispatchC {
				t.Errorf("replacement's first pass posted as %+v; it is posted whatever its counts", first)
			}
			if positive == nil || positive.Qualified || positive.Required != (row.mode == "baseline" || row.inherit) {
				t.Errorf("positive replacement sample %+v; required only for a base or an inheriting pair head", positive)
			}
		})
	}
}

func TestCIRequestedASameGenerationRewriteAfterWIsItsOwnAppendedRequest(t *testing.T) {
	t.Parallel()
	const n = 1_000_050
	e := crValidEvidence("fixed")
	w := e.run.WarmEnd
	e.request(n, w.Add(-5*time.Minute))
	e.answer(n, e.rewrite(n, 1, w.Add(2*time.Minute)), w.Add(3*time.Minute))
	j := e.judge(t)
	crRequireVerdict(t, j, "FIXED_FAIL")
	if warm := crEntryOf(t, j.Warm, crKeyVerify, n); warm.Outcome != "open_at_end" || !warm.Written.Equal(w.Add(-5*time.Minute)) || !warm.Final {
		t.Errorf("frozen warm entry %+v; the request written at W-5 stays open_at_end at W", warm)
	}
	if cold := crEntryOf(t, j.Cold, crKeyVerify, n); cold.Outcome != "settled" || !cold.Written.Equal(w.Add(2*time.Minute)) {
		t.Errorf("appended entry %+v; the rewrite at W+2 is judged in the appended census from its own write", cold)
	}
}

func TestCIRequestedAnOwnHeadRunNeedsNoCompletedReconcilePass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		inherit bool
		verdict string
		reason  string
	}{
		{"an own-head run reports the passes it has, none", false, "FIXED_PASS", ""},
		{"a pair head run that inherits the control's conditions requires one", true, "INVALID", "no actual reconcile pass evidence"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crEvidenceFor("fixed", row.verdict)
			e.run.InheritsRetryState, e.run.Options.InheritRetryState = row.inherit, row.inherit
			e.passes = nil
			j := e.judge(t)
			if row.reason == "" {
				crRequireVerdict(t, j, row.verdict)
				return
			}
			crRequireVerdict(t, j, row.verdict, row.reason)
		})
	}
}

func TestCIRequestedReplacementSamplesComeFromItsRecordedLifetime(t *testing.T) {
	t.Parallel()
	replacementPasses := func(e *crEvidence, change func(i int, p *crReconcilePass)) {
		i := 0
		for j := range e.passes {
			if e.passes[j].Process == crDispatchC {
				change(i, &e.passes[j])
				i++
			}
		}
	}
	const missing = "retry-state sample missing: the replacement reconcile pass with held and waiting heads"
	for _, row := range []struct {
		name    string
		change  func(t *testing.T, e *crEvidence)
		verdict string
		reason  string
	}{
		{"a pass logged under its name that started before it is not its pass", func(_ *testing.T, e *crEvidence) {
			replacementPasses(e, func(_ int, p *crReconcilePass) { p.HeadsHeld = 0 })
			e.passes = append(e.passes, crReconcilePass{T: e.run.Cold.SignalAt.Add(2 * time.Minute), Duration: 5 * time.Minute, Process: crDispatchC,
				HeadsUnread: 5, Heads: 5, HeadsFailed: 1, HeadsWaiting: 2, HeadsHeld: 3})
		}, "INVALID", missing},
		{"its first pass is its earliest, not its last", func(_ *testing.T, e *crEvidence) {
			replacementPasses(e, func(i int, p *crReconcilePass) {
				if i == 0 {
					p.HeadsUnread = 7
				}
			})
		}, "BASELINE_REPRODUCED", ""},
		{"a later held, waiting pass with only verify requests inside it is no sample", func(t *testing.T, e *crEvidence) {
			replacementPasses(e, func(i int, p *crReconcilePass) {
				if i == 0 {
					p.HeadsHeld = 0
				}
			})
			const n = crColdArrivalBase + 22
			at := e.run.Cold.SignalAt.Add(7 * time.Minute)
			e.answer(n, e.request(n, at), at.Add(2*time.Second))
			replacementPasses(e, func(i int, p *crReconcilePass) {
				if i != 1 {
					return
				}
				verify, read := 0, 0
				for _, x := range e.kv {
					if x.Op != "put" || x.T.Before(p.T.Add(-p.Duration)) || x.T.After(p.T) {
						continue
					}
					switch x.Kind {
					case crKeyVerify:
						verify++
					case crKeyRead:
						read++
					}
				}
				if p.HeadsHeld == 0 || p.HeadsWaiting == 0 || verify == 0 || read != 0 {
					t.Fatalf("the replacement's second pass %+v holds %d verify and %d read requests; the row needs a held, waiting pass with verify requests and no read", *p, verify, read)
				}
			})
		}, "INVALID", missing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crEvidenceFor("baseline", row.verdict)
			row.change(t, e)
			j := e.judge(t)
			if row.reason == "" {
				crRequireVerdict(t, j, row.verdict)
			} else {
				crRequireVerdict(t, j, row.verdict, row.reason)
			}
			earliest := e.run.Cold.SignalAt.Add(5*time.Minute + 4*time.Second)
			for _, c := range j.Background {
				if strings.HasPrefix(c.Case, "replacement's first") && (c.Pass == nil || !c.Pass.T.Equal(earliest)) {
					t.Errorf("the replacement's first pass is %+v; want its earliest pass in its own lifetime, logged at %s", c.Pass, earliest)
				}
			}
		})
	}
}

func TestCIRequestedOriginalSamplesComeFromTheirProcessesRecordedLifetimes(t *testing.T) {
	t.Parallel()
	positive := func(process string, at time.Time, duration time.Duration) crReconcilePass {
		return crReconcilePass{T: at, Duration: duration, Process: process, HeadsUnread: 5, Heads: 5, HeadsFailed: 1, HeadsWaiting: 2, HeadsHeld: 3}
	}
	unheld := func(e *crEvidence, process string, from, before time.Time) {
		for i := range e.passes {
			if p := &e.passes[i]; p.Process == process && !p.T.Add(-p.Duration).Before(from) && p.T.Add(-p.Duration).Before(before) {
				p.HeadsHeld = 0
			}
		}
	}
	for _, row := range []struct {
		name   string
		plant  func(e *crEvidence)
		reason string
	}{
		{"a first-hour pass logged under the killed process after its exit", func(e *crEvidence) {
			kill := e.run.Kill.SignalAt
			unheld(e, crDispatchA, e.run.T0.Add(10*time.Minute), kill)
			e.passes = append(e.passes, positive(crDispatchA, kill.Add(9*time.Minute), 9*time.Minute+time.Second))
		}, "retry-state sample missing: the first-hour reconcile pass"},
		{"a post-kill pass logged under the killed process after its exit", func(e *crEvidence) {
			kill := e.run.Kill.SignalAt
			unheld(e, crDispatchB, kill, kill.Add(10*time.Minute))
			e.passes = append(e.passes, positive(crDispatchA, kill.Add(9*time.Minute), 8*time.Minute))
		}, "retry-state sample missing: the post-kill reconcile pass"},
		{"a last pre-cold pass outside the survivor's lifetime, with an older positive pass before it", func(e *crEvidence) {
			k := e.run.Cold.SignalAt
			e.passes = append(e.passes, positive(crDispatchB, k.Add(-time.Second), k.Add(-time.Second).Sub(e.run.T0)))
		}, "retry-state sample missing: the survivor's last completed reconcile pass before the cold signal"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crEvidenceFor("baseline", "INVALID")
			row.plant(e)
			crRequireVerdict(t, e.judge(t), "INVALID", row.reason)
		})
	}
}

func TestCIRequestedARequestWhoseTenMinutesMeetAMissedHarnessBoundIsNotJudged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		n      int
		cold   bool
		plant  func(t *testing.T, e *crEvidence) time.Time
		reason string
	}{
		{"the hour-one exit bound", 1_000_052, false, func(t *testing.T, e *crEvidence) time.Time {
			exited := e.run.Kill.SignalAt.Add(12 * time.Second)
			e.run.Kill.ExitedAt, e.run.Kill.ExitWithinBound = exited, false
			e.process(t, crDispatchA).Exited = exited
			return e.run.Kill.SignalAt.Add(-2 * time.Minute)
		}, "the hour-one exit was confirmed 12s after its signal"},
		{"the replacement's start bound", crColdArrivalBase + 16, true, func(t *testing.T, e *crEvidence) time.Time {
			late := e.run.Cold.ExitedAt.Add(6 * time.Second)
			e.run.Replacement.Started, e.run.Replacement.StartedWithinBound, e.run.NoDispatch.Until = late, false, late
			e.process(t, crDispatchC).Started = late
			return e.run.Cold.SignalAt.Add(-time.Minute)
		}, "past 5s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			written := row.plant(t, e)
			e.answer(row.n, e.request(row.n, written), written.Add(12*time.Minute))
			j := e.judge(t)
			crRequireVerdict(t, j, "INVALID", row.reason, "requests are not judged")
			phase := j.Warm
			if row.cold {
				phase = j.Cold
			}
			if entry := crEntryOf(t, phase, crKeyVerify, row.n); len(entry.Excluded) == 0 || entry.Final || entry.Stands {
				t.Errorf("entry %+v; a request whose ten minutes meet a missed harness bound is not judged", entry)
			}
		})
	}
}

func TestCIRequestedJudgeRefusesVersion1Evidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		change    func(e *crEvidence)
		version1  string
		v1Reasons []string
	}{
		{"a version 1 baseline that reproduced", func(*crEvidence) {}, "BASELINE_REPRODUCED", nil},
		{"a version 1 baseline the verify owner logged no pass in", func(e *crEvidence) {
			for i := range e.passes {
				if e.passes[i].Process == crDispatchA {
					e.passes[i].Process = crDispatchB
				}
			}
		}, "INVALID", []string{"baseline background coverage missing for the first lease holder"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crEvidenceFor("baseline", row.version1)
			row.change(e)
			dir := filepath.Join(e.sealed(t), crWarmDir)
			var run crRunRecord
			if err := readJSONFile(filepath.Join(dir, "run.json"), &run); err != nil {
				t.Fatal(err)
			}
			run.Version, run.View = 1, ""
			if err := crWriteJSON(filepath.Join(dir, "run.json"), run); err != nil {
				t.Fatal(err)
			}
			j, err := crJudgeRun(dir)
			if err != nil {
				t.Fatal(err)
			}
			crRequireVerdict(t, j, "INVALID", append([]string{"no cold event and no replacement evidence"}, row.v1Reasons...)...)
			if j.Version1Verdict != row.version1 {
				t.Errorf("version 1 verdict %q, want %q reported beside the refusal", j.Version1Verdict, row.version1)
			}
		})
	}
}

func TestCIRequestedPreflightIsNeverAPassOrANegativeControl(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		mode    string
		change  func(t *testing.T, e *crEvidence)
		verdict string
		reason  string
	}{
		{"a preflight whose machinery holds", "fixed", func(*testing.T, *crEvidence) {}, "PREFLIGHT_OK_NOT_A_PROOF", ""},
		{"a preflight base with a qualifying verify failure", "baseline", func(*testing.T, *crEvidence) {}, "PREFLIGHT_OK_NOT_A_PROOF", ""},
		{"a preflight with workload inputs of its own", "fixed", func(_ *testing.T, e *crEvidence) {
			e.run.Options.Inputs.VerifyHeadsPerHour, e.run.Options.Inputs.MinimumDistinctVerifyPerHour = 120, 60
		}, "PREFLIGHT_OK_NOT_A_PROOF", ""},
		{"a preflight with a late cold exit", "fixed", func(t *testing.T, e *crEvidence) { e.lateColdExit(t) }, "PREFLIGHT_INVALID", "the cold exit was confirmed 12s"},
		{"a scored record on the preflight's offsets", "fixed", func(_ *testing.T, e *crEvidence) {
			e.run.Preflight, e.run.Options.Preflight = false, false
		}, "INVALID", "is not the scenario's"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crPreflightEvidence(row.mode)
			row.change(t, e)
			j := e.judge(t)
			if row.reason == "" {
				crRequireVerdict(t, j, row.verdict)
			} else {
				crRequireVerdict(t, j, row.verdict, row.reason)
			}
		})
	}
}

func TestCIRequestedTheJudgeNeverPassesAWarmViewAOneFaultRecordAPreflightOrAProbe(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		evidence func() *crEvidence
		warm     bool
		verdict  string
		reason   string
	}{
		{"a fixed run's warm view that passes", func() *crEvidence { return crValidEvidence("fixed") }, true, crWarmViewVerdict, ""},
		{"a base's warm view that reproduces", func() *crEvidence { return crValidEvidence("baseline") }, true, crWarmViewVerdict, ""},
		{"a preflight's warm view", func() *crEvidence { return crPreflightEvidence("fixed") }, true, crWarmViewVerdict, ""},
		{"a preflight whose machinery holds", func() *crEvidence { return crPreflightEvidence("fixed") }, false, "PREFLIGHT_OK_NOT_A_PROOF", ""},
		{"a one-fault record", func() *crEvidence {
			e := crValidEvidence("fixed")
			e.run.Cold = crColdRecord{Scheduled: e.run.Cold.Scheduled}
			return e
		}, false, "INVALID", "missing cold signal or its process identity"},
		{"a probe whose machinery holds", crProbeEvidence, false, "PROBE_OK_NOT_A_SCENARIO_PASS", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := row.evidence()
			dir := e.write(t)
			if !e.run.Probe {
				e.seal(t, dir)
			}
			if row.warm {
				dir = filepath.Join(dir, crWarmDir)
			}
			frozen, err := os.ReadFile(filepath.Join(dir, "summary.json"))
			if row.warm && err != nil {
				t.Fatal(err)
			}
			if err := runCIRequestedJudge([]string{"-out", dir}); err == nil {
				t.Errorf("ci-requested-judge -out %s exited 0", dir)
			}
			j, err := crJudgeRun(dir)
			if err != nil {
				t.Fatal(err)
			}
			if j.Verdict != row.verdict || j.OK {
				t.Errorf("verdict %s (ok %t), want %s, which never qualifies", j.Verdict, j.OK, row.verdict)
			}
			if row.reason != "" && !slices.ContainsFunc(j.Reasons, func(reason string) bool { return strings.Contains(reason, row.reason) }) {
				t.Errorf("no reason holds %q; reasons: %q", row.reason, j.Reasons)
			}
			if !row.warm {
				return
			}
			if j.Warm == nil || j.Warm.Verdict == "" {
				t.Errorf("a warm view's result %+v reports no warm phase verdict", j)
			}
			if after, err := os.ReadFile(filepath.Join(dir, "summary.json")); err != nil || !bytes.Equal(after, frozen) {
				t.Errorf("the judge rewrote the warm view's frozen summary.json (%v)", err)
			}
		})
	}
}

func TestCIRequestedPreflightOffsetsAreTheScenarioOnesShortened(t *testing.T) {
	t.Parallel()
	got := crScenarioTiming(31*time.Minute, 90*time.Minute, true)
	want := crTiming{Scale: crPreflightScale, PrepareFirst: 27 * time.Second, PrepareLast: 3 * time.Second, WarmTraffic: 6 * time.Minute, Kill: 3 * time.Minute,
		InjectedFailures: 270 * time.Second, Drain: 93 * time.Second, ColdPreparationStep: 3 * time.Second, ColdSignal: 27 * time.Second, ColdTraffic: 90 * time.Second}
	if got != want {
		t.Errorf("preflight offsets %+v, want %+v", got, want)
	}
	scored := crScenarioTiming(31*time.Minute, 90*time.Minute, false)
	if scored.Scale != 1 || scored.WarmTraffic != 2*time.Hour || scored.Kill != time.Hour || scored.ColdSignal != 9*time.Minute || scored.ColdTraffic != 30*time.Minute || scored.Drain != 31*time.Minute {
		t.Errorf("scored offsets %+v are not the 120-minute warm traffic, minute-60 kill, F + 9 minute cold signal and 30-minute cold traffic", scored)
	}
}

func TestCIRequestedRunFlagsForTheTwoFaultScenario(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dispatch", "listener", "nats-server", "postgres", "initdb"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	commit := strings.Repeat("ab", 20)
	options := func(name string, change func(o *crOptions)) crOptions {
		fs := flag.NewFlagSet(name, flag.ContinueOnError)
		var o crOptions
		o.Inputs.register(fs)
		if err := fs.Parse(nil); err != nil {
			t.Fatal(err)
		}
		o.Mode, o.Scratch, o.StackRoot, o.Out = "fixed", root, root, filepath.Join(root, "out-"+strings.ReplaceAll(name, " ", "-"))
		o.Binaries = crBinaries{Dispatch: filepath.Join(bin, "dispatch"), Listener: filepath.Join(bin, "listener"), NATS: filepath.Join(bin, "nats-server"), PGBin: bin}
		o.DispatchCommit, o.ListenerCommit, o.BaseCommit = commit, commit, commit
		o.Drain, o.WebhookConcurrency, o.MaxArrivalLateness = 31*time.Minute, 8, 10*time.Second
		o.RetainCommand = crFixtureRetain
		change(&o)
		return o
	}
	for _, row := range []struct {
		name    string
		change  func(o *crOptions)
		refusal string
	}{
		{"a preflight needs no latency input", func(o *crOptions) { o.Preflight = true }, ""},
		{"a scored run needs a latency input", func(*crOptions) {}, "-latency-input is required"},
		{"a preflight needs a retain command", func(o *crOptions) { o.Preflight, o.RetainCommand = true, "" }, "-retain-command is required"},
		{"a scored run needs a retain command", func(o *crOptions) { o.RetainCommand = "" }, "-retain-command is required"},
		{"a probe needs neither", func(o *crOptions) { o.Probe, o.Mode, o.RetainCommand = true, "", "" }, ""},
		{"a probe is no preflight", func(o *crOptions) { o.Probe, o.Preflight, o.Mode = true, true, "" }, "-probe and -preflight"},
		{"a baseline does not inherit retry-state conditions", func(o *crOptions) { o.Mode, o.InheritRetryState = "baseline", true }, "-inherit-retry-state"},
		{"a scored run refuses inputs other than v28's", func(o *crOptions) { o.Inputs.PreparedHeads, o.Inputs.MinimumDistinctVerifyPerHour = 1, 1 },
			"-prepared-heads is 1, not Verification v28's 9"},
		{"a preflight keeps its own workload inputs", func(o *crOptions) {
			o.Preflight, o.Inputs.PreparedHeads, o.Inputs.MinimumDistinctVerifyPerHour, o.Inputs.VerifyHeadsPerHour = true, 1, 1, 60
		}, ""},
		{"a scored run refuses a withheld head's run finished other than a minute after its last webhook", func(o *crOptions) { o.Inputs.WithheldCompleteAfter = 2 * time.Minute },
			"-withheld-complete-after is 2m0s, not Verification v28's 1m0s"},
		{"a scored run refuses no empty seeded head", func(o *crOptions) { o.Inputs.EmptySeededHeads = 0 }, "-empty-seeded-heads is 0"},
		{"a scored run refuses no failing seeded head", func(o *crOptions) { o.Inputs.FailingSeededHeads = 0 }, "-failing-seeded-heads is 0"},
		{"a scored run refuses no empty pushed head", func(o *crOptions) { o.Inputs.EmptyPushedPerHour = 0 }, "-empty-pushed-heads-per-hour is 0"},
		{"a scored run refuses no failing pushed head", func(o *crOptions) { o.Inputs.FailingPushedPerHour = 0 }, "-failing-pushed-heads-per-hour is 0"},
		{"a scored run takes cohorts of other positive sizes", func(o *crOptions) {
			o.Inputs.EmptySeededHeads, o.Inputs.FailingSeededHeads, o.Inputs.EmptyPushedPerHour, o.Inputs.FailingPushedPerHour = 1, 40, 0.5, 30
		}, "-latency-input is required"},
		{"a preflight keeps its own withheld-run delay and cohorts", func(o *crOptions) {
			o.Preflight, o.Inputs.WithheldCompleteAfter = true, 2*time.Minute
			o.Inputs.EmptySeededHeads, o.Inputs.FailingSeededHeads, o.Inputs.EmptyPushedPerHour, o.Inputs.FailingPushedPerHour = 0, 0, 0, 0
		}, ""},
		{"a scored run refuses a -max-arrival-lateness other than 10 s", func(o *crOptions) { o.MaxArrivalLateness = 2 * time.Minute },
			"-max-arrival-lateness is 2m0s, not 10s"},
		{"a preflight keeps its own -max-arrival-lateness", func(o *crOptions) { o.Preflight, o.MaxArrivalLateness = true, 2*time.Minute }, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			o := options(row.name, row.change)
			err := o.check()
			if row.refusal == "" && err != nil || row.refusal != "" && (err == nil || !strings.Contains(err.Error(), row.refusal)) {
				t.Errorf("check() = %v, want refusal %q", err, row.refusal)
			}
		})
	}
}

func TestCIRequestedRetainRunsTheCommandOnceWithTheArchive(t *testing.T) {
	t.Parallel()
	dir, store := t.TempDir(), t.TempDir()
	archive := filepath.Join(dir, crWarmArchive)
	if err := os.WriteFile(archive, []byte("frozen warm census"), 0o600); err != nil {
		t.Fatal(err)
	}
	name := crRetainedName(sha256Hex([]byte("frozen warm census")))
	r := crRetain(context.Background(), `cp "$1" "`+store+`/$2" && echo "stored $2" && echo once >>"`+store+`/calls"`, archive, name, time.Minute)
	if !r.retained() || r.Exit != 0 || r.Name != name || !slices.Equal(r.Output, []string{"stored " + name}) || r.Ended.Before(r.Started) {
		t.Fatalf("retain record %+v; want exit 0, the digest-named copy and its output line", r)
	}
	copied, err := os.ReadFile(filepath.Join(store, name))
	if err != nil || string(copied) != "frozen warm census" {
		t.Fatalf("the copy outside holds %q (%v)", copied, err)
	}
	if calls, err := os.ReadFile(filepath.Join(store, "calls")); err != nil || string(calls) != "once\n" {
		t.Errorf("the command ran %q times (%v), want once", calls, err)
	}
	refused := crRetain(context.Background(), `echo "store refused $2" >&2; exit 3`, archive, name, time.Minute)
	if refused.retained() || refused.Exit != 3 || !slices.Equal(refused.Output, []string{"store refused " + name}) {
		t.Errorf("retain record %+v; a non-zero exit retains nothing and keeps its output", refused)
	}
}

func TestCIRequestedACopyThatFailsOrHangsStopsTheRunBeforeTheAppendedPhase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, command, why string
	}{
		{"a copy that fails", `echo "store refused $2" >&2; exit 3`, "exit status 3"},
		{"a copy that hangs past its deadline", `sleep 60`, "did not return within 500ms"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			archive := filepath.Join(t.TempDir(), crWarmArchive)
			if err := os.WriteFile(archive, []byte("frozen warm census"), 0o600); err != nil {
				t.Fatal(err)
			}
			var record crRunRecord
			appended := false
			began := time.Now()
			err := crAfterRetention(context.Background(), &record, func(ctx context.Context) crRetainRecord {
				return crRetain(ctx, row.command, archive, crRetainedName(sha256Hex([]byte("frozen warm census"))), 500*time.Millisecond)
			}, func(time.Time) error {
				appended = true
				return nil
			})
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("the copy took %s; its deadline is 500ms", took)
			}
			if appended {
				t.Fatal("the appended phase began, with its first preparation webhook and the cold signal, after a copy that did not retain the warm census")
			}
			if err == nil || !strings.Contains(err.Error(), "the run stops before the appended preparation and the cold signal") || !record.Retained.IsZero() || !strings.Contains(record.WarmCensus.Retain.Error, row.why) {
				t.Errorf("error %v, retained %s, retain record %+v; the run stops and its record says why (%s)", err, record.Retained, record.WarmCensus.Retain, row.why)
			}
		})
	}
}

func crAppendCutLine(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"rev":`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCIRequestedAnArchiveThatIsNotTheRecordedOneDecidesNothing(t *testing.T) {
	t.Parallel()
	dir := crSmallEvidence("fixed").sealed(t)
	failing := crSmallEvidence("fixed")
	late := failing.run.T0.Add(30 * time.Minute)
	failing.answer(1_000_049, failing.request(1_000_049, late), late.Add(11*time.Minute))
	other, err := os.ReadFile(filepath.Join(failing.sealed(t), crWarmArchive))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, crWarmArchive), other, 0o600); err != nil {
		t.Fatal(err)
	}
	j, err := crJudgeRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	crRequireVerdict(t, j, "INVALID", "the retained warm census is not the frozen one, so it decides nothing")
	crRequirePhase(t, j.Warm, "INVALID")
	if j.FinalFailures != 0 || j.Warm.FinalFailures != 0 {
		t.Errorf("%d final failures (%d warm); a readable archive whose sha256 is not the recorded one never counts its failures", j.FinalFailures, j.Warm.FinalFailures)
	}
}

func TestCIRequestedTheColdTrafficStartsAtTheColdSignal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rows, err := crCreateJSONL(filepath.Join(dir, crFileRecord))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rows.close() })
	supervisor, err := newCrSupervisor(dir, rows)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { supervisor.stop() })
	survivor, err := supervisor.start(crDispatchB, "/bin/sleep", nil, false, "60")
	if err != nil {
		t.Fatal(err)
	}
	var record crRunRecord
	var steps []string
	var k time.Time
	var saved []crRunRecord
	err = crColdSignal(context.Background(), crLeaseSample{T: time.Now().UTC()}, survivor, &record, func(at time.Time) {
		k = at
		steps = append(steps, "cold traffic")
	}, func() {
		steps = append(steps, "save")
		saved = append(saved, record)
	}, func() (*crChild, error) {
		steps = append(steps, "replacement")
		return supervisor.start(crDispatchC, "/bin/sleep", nil, false, "60")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(steps, []string{"cold traffic", "replacement", "save"}) || k.IsZero() || !k.Equal(record.Cold.SignalAt) {
		t.Errorf("steps %q with the cold traffic starting at %s and the signal at %s; the cold traffic starts at K, then the replacement starts, and no record write comes before it", steps, k, record.Cold.SignalAt)
	}
	if len(saved) != 1 || saved[0].Cold.SignalAt.IsZero() || saved[0].Cold.ExitedAt.IsZero() || saved[0].Replacement.Started.IsZero() {
		t.Errorf("saved records %+v; want one, saved after the replacement started, holding the signal, the confirmed exit and the replacement", saved)
	}
}

func TestCIRequestedAStalledExitRowDelaysNeitherTheConfirmedExitNorTheReplacement(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rows, entered, release := crStalledWriter(t, filepath.Join(dir, crFileRecord), `"exit":"signal: killed"`)
	t.Cleanup(func() { _ = rows.close() })
	supervisor, err := newCrSupervisor(dir, rows)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { supervisor.stop() })
	t.Cleanup(release)
	survivor, err := supervisor.start(crDispatchB, "/bin/sleep", nil, false, "60")
	if err != nil {
		t.Fatal(err)
	}
	stalled := make(chan struct{})
	var record crRunRecord
	save := func() {
		snapshot := record
		rows.write(func(at time.Time) any { return crRecordRow{T: at, Record: &snapshot} })
	}
	if err := crColdSignal(context.Background(), crLeaseSample{T: time.Now().UTC()}, survivor, &record, func(time.Time) {}, save, func() (*crChild, error) {
		testwait.Receive(t, "the survivor's exit row to stall", entered)
		close(stalled)
		clock := &crTestClock{}
		stamped := make(chan time.Time, 1)
		rows.now = func() time.Time {
			if at := clock.now(); !at.IsZero() {
				return at
			}
			at := time.Now().UTC()
			stamped <- at
			return at
		}
		var replacement *crChild
		var startErr error
		started := make(chan struct{})
		go func() {
			defer close(started)
			replacement, startErr = supervisor.start(crDispatchC, "/bin/sleep", nil, false, "60")
		}()
		t.Cleanup(func() {
			release()
			testwait.ReceiveInCleanup(t, "the replacement's start to finish", started)
		})
		at := testwait.Receive(t, "the replacement's start event to be stamped while the exit row is stalled", stamped)
		clock.set(at.Add(crStartBound + time.Second))
		release()
		testwait.Receive(t, "the replacement's start row to finish", started)
		return replacement, startErr
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stalled:
	default:
		t.Fatal("the survivor's exit row never stalled, so the run tests nothing")
	}
	if r := record.Replacement; !record.Cold.ExitWithinBound || !r.StartedWithinBound || r.Started.Sub(record.Cold.ExitedAt) > crStartBound {
		t.Errorf("exit confirmed %s after the signal and replacement started %s after the exit (within bounds %t, %t); a stalled exit row must delay neither", record.Cold.ExitedAt.Sub(record.Cold.SignalAt), r.Started.Sub(record.Cold.ExitedAt), record.Cold.ExitWithinBound, r.StartedWithinBound)
	}
	var exited, started time.Time
	for _, r := range crRowsIn[crRecordRow](t, filepath.Join(dir, crFileRecord)) {
		switch {
		case r.Process == nil:
		case r.Process.Name == crDispatchB && !r.Process.Exited.IsZero():
			exited = r.Process.Exited
		case r.Process.Name == crDispatchC:
			started = r.Process.Started
		}
	}
	if !exited.Equal(record.Cold.ExitedAt) || !started.Equal(record.Replacement.Started) {
		t.Errorf("record.jsonl holds the exit at %s and the replacement's start at %s; want the confirmed %s and %s", exited, started, record.Cold.ExitedAt, record.Replacement.Started)
	}
	e := crValidEvidence("fixed")
	k := e.run.Cold.SignalAt
	shift := func(at time.Time) time.Time { return k.Add(at.Sub(record.Cold.SignalAt)) }
	ready := e.run.Replacement.Ready.Sub(e.run.Replacement.Started)
	e.run.Cold.ExitedAt, e.run.Cold.ExitWithinBound = shift(record.Cold.ExitedAt), record.Cold.ExitWithinBound
	e.run.Replacement.Started, e.run.Replacement.StartedWithinBound = shift(record.Replacement.Started), record.Replacement.StartedWithinBound
	e.run.Replacement.Ready = e.run.Replacement.Started.Add(ready)
	e.run.NoDispatch = crInterval{From: shift(record.NoDispatch.From), Until: shift(record.NoDispatch.Until)}
	e.process(t, crDispatchB).Exited = shift(exited)
	e.process(t, crDispatchC).Started = shift(started)
	crRequireVerdict(t, e.judge(t), "FIXED_PASS")
}

func TestCIRequestedAnAppendedPreparationHeadIsFirstSentInItsSlotBeforeK(t *testing.T) {
	t.Parallel()
	const head = crColdPreparationBase + 8
	sha := crHeadSHA(head)
	for _, row := range []struct {
		name    string
		late    func(e *crEvidence, slot time.Time) time.Duration
		verdict string
	}{
		{"its first webhook goes in its slot", func(*crEvidence, time.Time) time.Duration { return 2 * time.Millisecond }, "FIXED_PASS"},
		{"a registration stall sends its first webhook 2 s after K", func(e *crEvidence, slot time.Time) time.Duration {
			return e.run.Cold.SignalAt.Add(2 * time.Second).Sub(slot)
		}, "INVALID"},
		{"a registration stall sends its first webhook 11 s after its slot, before K", func(*crEvidence, time.Time) time.Duration { return 11 * time.Second }, "INVALID"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crValidEvidence("fixed")
			i := slices.IndexFunc(e.coldPrepared, func(a crArrival) bool { return a.Number == head })
			slot := e.coldPrepared[i].Scheduled
			sent := slot.Add(row.late(e, slot))
			e.coldPrepared[i].Started, e.coldPrepared[i].Finished = sent, sent.Add(30*time.Millisecond)
			for j := range e.webhooks {
				if w := &e.webhooks[j]; w.SHA == sha {
					w.T, w.Done = sent, sent.Add(10*time.Millisecond)
				}
			}
			for j := range e.history {
				if h := &e.history[j]; h.SHA == sha && h.Event == "completed" {
					h.T = sent.Add(10*time.Millisecond + e.run.Options.Inputs.WithheldCompleteAfter)
				}
			}
			j := e.judge(t)
			if row.verdict == "FIXED_PASS" {
				crRequireVerdict(t, j, row.verdict)
				return
			}
			crRequireVerdict(t, j, row.verdict, "appended preparation head "+strconv.Itoa(head)+" sent its first webhook at")
		})
	}
}

func TestCIRequestedAStalledExitRowAtTheHourOneKillKeepsAWarmFailureFinal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rows, entered, release := crStalledWriter(t, filepath.Join(dir, crFileRecord), `"exit":"signal: killed"`)
	t.Cleanup(func() { _ = rows.close() })
	supervisor, err := newCrSupervisor(dir, rows)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { supervisor.stop() })
	t.Cleanup(release)
	holder, err := supervisor.start(crDispatchA, "/bin/sleep", nil, false, "60")
	if err != nil {
		t.Fatal(err)
	}
	signalAt, err := crSignal(holder)
	if err != nil {
		t.Fatal(err)
	}
	exitedAt, err := crConfirmExit(context.Background(), holder)
	if err != nil {
		t.Fatalf("the hour-one exit was not confirmed while its row's write stalled: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the exit row never stalled, so the run tests nothing")
	}
	const n = 1_000_090
	for _, row := range []struct {
		name      string
		confirmed bool
	}{
		{"the harness's confirmed exit", true},
		{"no confirmed exit, as after a confirmation that timed out, with the exit row sealed", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			kill := e.run.Kill.SignalAt
			exited := kill.Add(exitedAt.Sub(signalAt))
			e.process(t, crDispatchA).Exited = exited
			e.run.Kill.ExitedAt, e.run.Kill.ExitWithinBound = exited, exited.Sub(kill) <= crExitBound
			if !row.confirmed {
				e.run.Kill.ExitedAt, e.run.Kill.ExitWithinBound = time.Time{}, false
			}
			e.request(n, kill.Add(15*time.Second-crAnswerBound))
			j := e.judge(t)
			crRequireVerdict(t, j, "FIXED_FAIL")
			if entry := crEntryOf(t, j.Warm, crKeyVerify, n); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
				t.Errorf("warm entry %+v; unanswered 15 s after a kill whose sealed exit came %s after its signal, it stands", entry, exited.Sub(kill))
			}
		})
	}
}

func TestCIRequestedAnExitRowWhoseWriteFailsAfterOIsTimedAtTheExit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, crFileRecord)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	marker := []byte(`"exit":"signal: killed"`)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	rows := newCrJSONL(path, f, crStallOn{w: &crFailingFile{w: f, fail: func(line []byte) bool { return bytes.Contains(line, marker) }}, row: marker, entered: entered, release: release})
	t.Cleanup(func() { _ = rows.close() })
	supervisor, err := newCrSupervisor(dir, rows)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { supervisor.stop() })
	t.Cleanup(free)
	replacement, err := supervisor.start(crDispatchC, "/bin/sleep", nil, false, "60")
	if err != nil {
		t.Fatal(err)
	}
	if err := replacement.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the replacement's exit row never reached its write, so the run tests nothing")
	}
	replacement.mu.Lock()
	exited := replacement.record.Exited
	replacement.mu.Unlock()
	rows.now = func() time.Time { return exited.Add(1500 * time.Millisecond) }
	free()
	select {
	case <-supervisor.failed:
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor reported no fault for the replacement's early exit")
	}
	failed := rows.fault().At
	if rows.failure() == nil || !failed.Equal(exited) {
		t.Errorf("the writer's failure %v is timed %s, %s after the exit at %s; a write that fails while its row is open fails at that row's stamp", rows.failure(), failed, failed.Sub(exited), exited)
	}
	e := crValidEvidence("fixed")
	e.failed[crFileRecord] = e.run.ObservationEnd.Add(-time.Second).Add(failed.Sub(exited))
	crRequireVerdict(t, e.judge(t), "INVALID", "source "+crFileRecord+" holds its rows only up to its writer's failure")
}

func TestCIRequestedALostSaveAfterTheColdSignalStillShowsALateReplacement(t *testing.T) {
	t.Parallel()
	const due, later = crColdArrivalBase + 60, crColdArrivalBase + 61
	e := crValidEvidence("fixed")
	k := e.run.Cold.SignalAt
	exited, started := k.Add(15*time.Millisecond), k.Add(8*time.Second)
	e.process(t, crDispatchB).Exited = exited
	e.process(t, crDispatchC).Started = started
	e.run.Cold.ExitedAt = exited
	e.run.Replacement.Started, e.run.Replacement.StartedWithinBound, e.run.NoDispatch = started, false, crInterval{From: exited, Until: started}
	e.request(due, k.Add(6*time.Second-crAnswerBound))
	e.record(later, k.Add(40*time.Second))
	e.endBefore(k.Add(-30 * time.Second))
	e.final, e.lostSave = k.Add(42*time.Second), true
	dir := e.sealed(t)
	final, _ := crSealOf(t, dir, crSealKindFinal)
	run := crReadSealed(dir, &final, nil, nil).run
	sealed := func(name string, at func(p crProcessRecord) time.Time, want time.Time) bool {
		return slices.ContainsFunc(run.Processes, func(p crProcessRecord) bool { return p.Name == name && at(p).Equal(want) })
	}
	if run.Cold.Name != "" || !run.Cold.SignalAt.IsZero() || !run.Replacement.Started.IsZero() ||
		!sealed(crDispatchB, func(p crProcessRecord) time.Time { return p.Exited }, exited) || !sealed(crDispatchC, func(p crProcessRecord) time.Time { return p.Started }, started) {
		t.Fatalf("the final seal holds cold %+v, replacement %+v and processes %+v; want the record before K, as when the save after K is lost, beside both sealed process rows", run.Cold, run.Replacement, run.Processes)
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "INVALID", "no O seal")
	if entry := crEntryOf(t, j.Cold, crKeyVerify, due); entry.Final || !slices.ContainsFunc(entry.Excluded, func(why string) bool {
		return strings.Contains(why, "the replacement started 7.985s after the cold exit, past 5s")
	}) {
		t.Errorf("cold entry %+v; the replacement's sealed start, 7.985 s after the survivor's sealed exit, is a missed harness bound inside its ten minutes, so it is not judged", entry)
	}
}

func crLostColdStartEvidence(t *testing.T) (*crEvidence, time.Time) {
	t.Helper()
	e := crSmallEvidence("fixed")
	k := e.run.Cold.SignalAt
	exited, started := k.Add(15*time.Millisecond), k.Add(8*time.Second)
	e.process(t, crDispatchB).Exited = exited
	e.process(t, crDispatchC).Started = started
	e.run.Cold.ExitedAt = exited
	e.run.Replacement.Started, e.run.Replacement.StartedWithinBound = started, false
	e.run.NoDispatch = crInterval{From: exited, Until: started}
	e.endBefore(k.Add(-30 * time.Second))
	e.final, e.lostSave = k.Add(42*time.Second), true
	return e, k
}

func TestCIRequestedALostColdSaveRequiresAnExactCausalProcessPair(t *testing.T) {
	t.Parallel()
	survivorExit := func(change func(*crRecordRow)) func([]crRecordRow) []crRecordRow {
		return func(rows []crRecordRow) []crRecordRow {
			for i := range rows {
				if p := rows[i].Process; p != nil && p.Name == crDispatchB && !p.Exited.IsZero() {
					change(&rows[i])
				}
			}
			return rows
		}
	}
	replacementStart := func(change func(*crRecordRow)) func([]crRecordRow) []crRecordRow {
		return func(rows []crRecordRow) []crRecordRow {
			for i := range rows {
				if p := rows[i].Process; p != nil && p.Name == crDispatchC && p.Exited.IsZero() {
					change(&rows[i])
				}
			}
			return rows
		}
	}
	for _, row := range []struct {
		name     string
		prepare  func(*crEvidence)
		change   func([]crRecordRow) []crRecordRow
		excluded bool
		ordinary string
		overlap  bool
		damaged  bool
	}{
		{name: "the verified original survivor and fresh C start", excluded: true},
		{name: "the same witness in overlapping seals", excluded: true, overlap: true},
		{name: "identical repeated event rows", excluded: true, change: func(rows []crRecordRow) []crRecordRow {
			for _, r := range slices.Clone(rows) {
				if p := r.Process; p != nil && (p.Name == crDispatchB && !p.Exited.IsZero() || p.Name == crDispatchC && p.Exited.IsZero()) {
					rows = append(rows, r)
				}
			}
			return rows
		}},
		{name: "the expected survivor exit text is not a witness constraint", excluded: true, change: survivorExit(func(r *crRecordRow) { r.Process.Exit = "exit status 0" })},
		{name: "the survivor exit has another PID", change: survivorExit(func(r *crRecordRow) { r.Process.PID = 104 })},
		{name: "the survivor exit has another binary", change: survivorExit(func(r *crRecordRow) { r.Process.Binary = "/fixture/bin/other-dispatch" })},
		{name: "the survivor exit has another start lifetime", change: survivorExit(func(r *crRecordRow) { r.Process.Started = r.Process.Started.Add(time.Millisecond) })},
		{name: "the survivor exit is unexpected", change: survivorExit(func(r *crRecordRow) { r.Process.Unexpected = true })},
		{name: "the survivor exit is not its event stamp", change: survivorExit(func(r *crRecordRow) { r.T = r.T.Add(time.Millisecond) })},
		{name: "the survivor exit equals its start", change: survivorExit(func(r *crRecordRow) { r.Process.Started = r.Process.Exited })},
		{name: "the survivor exit precedes W", change: survivorExit(func(r *crRecordRow) {
			r.Process.Exited = r.Process.Started.Add(time.Hour)
			r.T = r.Process.Exited
		}), ordinary: "no replacement started after the cold exit"},
		{name: "the hour-one kill names another PID", prepare: func(e *crEvidence) { e.run.Kill.PID = 104 }},
		{name: "the hour-one holder does not name the killed original", prepare: func(e *crEvidence) { e.run.Kill.Sample.Holder = crDispatchB }},
		{name: "the hour-one signal was not SIGKILL", prepare: func(e *crEvidence) { e.run.Kill.Signal = "SIGTERM" }},
		{name: "the hour-one killed original cannot be the survivor", change: survivorExit(func(r *crRecordRow) {
			r.Process.Name, r.Process.PID = crDispatchA, 101
			r.Process.Started = r.Process.Started.Add(-2 * time.Millisecond)
		})},
		{name: "C has another binary", change: replacementStart(func(r *crRecordRow) { r.Process.Binary = "/fixture/bin/other-dispatch" })},
		{name: "C has no positive PID", change: replacementStart(func(r *crRecordRow) { r.Process.PID = 0 })},
		{name: "C has a negative PID", change: replacementStart(func(r *crRecordRow) { r.Process.PID = -1 })},
		{name: "C reuses the survivor PID", change: replacementStart(func(r *crRecordRow) { r.Process.PID = 102 })},
		{name: "C reuses the killed original PID", change: replacementStart(func(r *crRecordRow) { r.Process.PID = 101 })},
		{name: "C has another name", change: replacementStart(func(r *crRecordRow) { r.Process.Name = "other-dispatch" })},
		{name: "C start is not its event stamp", change: replacementStart(func(r *crRecordRow) { r.T = r.T.Add(time.Millisecond) })},
		{name: "C starts before the survivor exit", change: replacementStart(func(r *crRecordRow) {
			r.T, r.Process.Started = r.T.Add(-8*time.Second), r.Process.Started.Add(-8*time.Second)
		})},
		{name: "C starts before W", change: replacementStart(func(r *crRecordRow) {
			r.T, r.Process.Started = r.T.Add(-time.Hour), r.Process.Started.Add(-time.Hour)
		})},
		{name: "C starts within the five-second bound", change: replacementStart(func(r *crRecordRow) {
			r.T, r.Process.Started = r.T.Add(-4*time.Second), r.Process.Started.Add(-4*time.Second)
		})},
		{name: "C exit repeats Started without a start event", change: replacementStart(func(r *crRecordRow) {
			r.Process.Exited = r.Process.Started.Add(time.Second)
			r.T, r.Process.Exit = r.Process.Exited, "exit status 0"
		})},
		{name: "an expected original cleanup exit without C", change: func(rows []crRecordRow) []crRecordRow {
			return slices.DeleteFunc(rows, func(r crRecordRow) bool { return r.Process != nil && r.Process.Name == crDispatchC })
		}},
		{name: "distinct conflicting C starts", change: func(rows []crRecordRow) []crRecordRow {
			for _, r := range rows {
				if p := r.Process; p != nil && p.Name == crDispatchC && p.Exited.IsZero() {
					other := *p
					other.PID, other.Started = 104, other.Started.Add(time.Millisecond)
					return append(rows, crRecordRow{T: other.Started, Process: &other})
				}
			}
			return rows
		}},
		{name: "the same C PID has conflicting lifetimes", change: func(rows []crRecordRow) []crRecordRow {
			for _, r := range rows {
				if p := r.Process; p != nil && p.Name == crDispatchC && p.Exited.IsZero() {
					other := *p
					other.Started = other.Started.Add(time.Millisecond)
					return append(rows, crRecordRow{T: other.Started, Process: &other})
				}
			}
			return rows
		}},
		{name: "distinct conflicting survivor exits", change: func(rows []crRecordRow) []crRecordRow {
			for _, r := range rows {
				if p := r.Process; p != nil && p.Name == crDispatchB && !p.Exited.IsZero() {
					other := *p
					other.Exited = other.Exited.Add(time.Millisecond)
					return append(rows, crRecordRow{T: other.Exited, Process: &other})
				}
			}
			return rows
		}},
		{name: "a damaged record prefix supplies no witness", damaged: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const due = crColdArrivalBase + 96
			e, k := crLostColdStartEvidence(t)
			e.request(due, k.Add(6*time.Second-crAnswerBound))
			if row.prepare != nil {
				row.prepare(e)
			}
			if row.change != nil {
				e.beforeFinal = func(t *testing.T, dir string) {
					producer, _ := crSealOf(t, dir, crSealKindTick)
					path := filepath.Join(dir, crFileRecord)
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					prefix := raw[:producer.source(crFileRecord).Bytes]
					var rows []crRecordRow
					for _, line := range bytes.Split(bytes.TrimSuffix(raw[len(prefix):], []byte("\n")), []byte("\n")) {
						var r crRecordRow
						if err := json.Unmarshal(line, &r); err != nil {
							t.Fatal(err)
						}
						rows = append(rows, r)
					}
					for _, r := range row.change(rows) {
						prefix = append(prefix, crMarshal(t, r)...)
						prefix = append(prefix, '\n')
					}
					if err := os.WriteFile(path, prefix, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			dir := e.sealed(t)
			producer, _ := crSealOf(t, dir, crSealKindTick)
			final, _ := crSealOf(t, dir, crSealKindFinal)
			if row.damaged {
				crFlipAt(t, filepath.Join(dir, crFileRecord), producer.source(crFileRecord).Bytes+2)
			}
			if row.overlap {
				later, err := crSealFinal(dir, final.At.Add(time.Second))
				if err != nil {
					t.Fatal(err)
				}
				old, next := final.source(crFileRecord), later.source(crFileRecord)
				if old.Bytes != next.Bytes || old.Lines != next.Lines || old.SHA256 != next.SHA256 {
					t.Fatal("the overlapping captures must hold exactly the same process record prefix")
				}
			}
			seals, problems := crReadSeals(dir)
			if len(problems) != 0 {
				t.Fatal(problems)
			}
			r := newCrSealReader(dir, seals)
			if _, ok := crWitnessRows(r, &final, time.Time{}, crFileRecord, crRecordKept); ok == row.damaged {
				t.Fatalf("final process prefix verification = %t, want damaged = %t", ok, row.damaged)
			}
			if got := r.actualK(seals, time.Time{}); !got.IsZero() {
				t.Fatalf("actual K %s; the cold save and zero-offset cold arrival are absent", got)
			}
			if !r.evidence(&producer).holds(crOfKind(crKeyVerify)) {
				t.Fatal("the exact-row mutation must leave the positive producer census prefix intact")
			}
			j := crJudged(t, dir)
			crRequireVerdict(t, j, "INVALID", "no O seal", "missing cold signal")
			if !j.Cold.End.Equal(producer.At) {
				t.Errorf("cold horizon %s, want unchanged positive producer stamp %s", j.Cold.End, producer.At)
			}
			entry := crEntryOf(t, j.Cold, crKeyVerify, due)
			if got := crExcludedBy(entry, "the replacement started 7.985s after the cold exit, past 5s"); got != row.excluded {
				t.Errorf("cold entry %+v; want causal replacement-start exclusion %t", entry, row.excluded)
			}
			if !row.excluded {
				var want []string
				if row.ordinary != "" {
					want = []string{row.ordinary}
				}
				if !slices.Equal(entry.Excluded, want) {
					t.Errorf("cold entry %+v; want only existing in-phase exclusions %q and no causal recovery", entry, want)
				}
			}
			if entry.Stands || entry.Final {
				t.Errorf("cold entry %+v; its deadline beyond the conservative census horizon cannot establish a final failure", entry)
			}
		})
	}
}

func TestCIRequestedALostColdSaveRecoversOnlyTheProcessStartFault(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		github   bool
		inPhase  bool
		excluded bool
	}{
		{name: "a final-only post-O 500 preserves the earlier standing failure", github: true},
		{name: "a final-only post-O C exit preserves the earlier standing failure"},
		{name: "a positively in-phase 500 still excludes its head", github: true, inPhase: true, excluded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const due, stood, later = crColdArrivalBase + 97, crColdArrivalBase + 98, crColdArrivalBase + 99
			e, k := crLostColdStartEvidence(t)
			w := e.run.WarmEnd
			o := k.Add(e.run.Timing.ColdTraffic + e.run.Timing.Drain)
			horizon := k.Add(-time.Second)
			e.endBefore(horizon)
			e.final, e.run.Ended = o.Add(30*time.Second), o.Add(30*time.Second)
			e.request(due, k.Add(6*time.Second-crAnswerBound))
			e.request(stood, w.Add(time.Second))
			e.record(later, k.Add(40*time.Second))
			if row.github {
				at := o.Add(5 * time.Second)
				if row.inPhase {
					at = horizon.Add(-time.Second)
				}
				e.calls = append(e.calls, crGitHubRequest{T: at.Add(-time.Second), Done: at, Method: "GET", Route: crRouteCheckRuns, Status: 500, SHA: crHeadSHA(stood), Number: stood, Page: 1, PerPage: 100})
			}
			dir := e.sealed(t)
			final, _ := crSealOf(t, dir, crSealKindFinal)
			seals, problems := crReadSeals(dir)
			if len(problems) != 0 {
				t.Fatal(problems)
			}
			r := newCrSealReader(dir, seals)
			rows, ok := crWitnessRows(r, &final, time.Time{}, crFileRecord, crRecordKept)
			if !ok || !slices.ContainsFunc(rows, func(r crRecordRow) bool {
				return r.Process != nil && r.Process.Name == crDispatchC && r.Process.Exited.After(o) && r.T.Equal(r.Process.Exited)
			}) {
				t.Fatal("the independently verified final prefix must hold C's actual post-O exit event")
			}
			if got := r.actualK(seals, time.Time{}); !got.IsZero() {
				t.Fatalf("actual K %s; a process pair must not recover the lost cold signal", got)
			}
			j := crJudged(t, dir)
			verdict := "FIXED_FAIL"
			if row.excluded {
				verdict = "INVALID"
			}
			crRequireVerdict(t, j, verdict, "no O seal", "missing cold signal")
			if !j.Cold.End.Equal(horizon) {
				t.Errorf("cold horizon %s, want the positive producer's %s, not C start or final %s", j.Cold.End, horizon, final.At)
			}
			if entry := crEntryOf(t, j.Cold, crKeyVerify, due); !crExcludedBy(entry, "the replacement started 7.985s after the cold exit, past 5s") || entry.Stands || entry.Final {
				t.Errorf("cold entry %+v; only the verified process pair excludes the overlapping request beyond the census horizon", entry)
			}
			entry := crEntryOf(t, j.Cold, crKeyVerify, stood)
			if crExcludedBy(entry, "GitHub 500") != row.excluded || entry.Stands == row.excluded || entry.Final == row.excluded {
				t.Errorf("independent cold entry %+v; want in-phase GitHub exclusion %t and standing final failure %t", entry, row.excluded, !row.excluded)
			}
			if !row.excluded && len(entry.Excluded) != 0 {
				t.Errorf("independent cold entry %+v; neither the later start interval nor final-only sources may exclude it", entry)
			}
		})
	}
}

func TestCIRequestedALostColdSaveDoesNotRaiseTheCensusToCStart(t *testing.T) {
	t.Parallel()
	const due, after = crColdArrivalBase + 100, crColdArrivalBase + 101
	e, k := crLostColdStartEvidence(t)
	started, horizon := k.Add(50*time.Second), k.Add(-time.Second)
	e.process(t, crDispatchC).Started = started
	e.run.Replacement.Started, e.run.NoDispatch.Until = started, started
	e.endBefore(horizon)
	e.final = k.Add(52 * time.Second)
	request := e.request(due, k.Add(6*time.Second-crAnswerBound))
	e.request(after, k.Add(40*time.Second))
	e.answer(due, request, k.Add(40*time.Second))
	dir := e.sealed(t)
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "INVALID", "no O seal", "missing cold signal")
	if !j.Cold.End.Equal(horizon) {
		t.Errorf("cold horizon %s, want positive producer %s, not replacement start %s", j.Cold.End, horizon, started)
	}
	entry := crEntryOf(t, j.Cold, crKeyVerify, due)
	if !entry.AnsweredAt.IsZero() || !entry.Fails || !crExcludedBy(entry, "the replacement started 49.985s after the cold exit, past 5s") {
		t.Errorf("cold entry %+v; its K+40s head record stays outside the census even though the process-only fault ends at K+50s", entry)
	}
	if slices.ContainsFunc(j.Cold.Entries, func(entry crCensusEntry) bool { return entry.Head == crFixtureKey(after) }) {
		t.Error("the cold census admitted a K+40s request through the later C start")
	}
}

func TestCIRequestedALostSaveAfterTheColdSignalStillShowsALateColdExit(t *testing.T) {
	t.Parallel()
	const due, later = crColdArrivalBase + 62, crColdArrivalBase + 65
	for _, row := range []struct {
		name     string
		exit     time.Duration
		excluded bool
	}{
		{"the survivor exits 12 s after K", 12 * time.Second, true},
		{"the survivor exits 9.8 s after K, 10.1 s after K's schedule", 9800 * time.Millisecond, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			k := e.run.Cold.SignalAt
			exited := k.Add(row.exit)
			e.process(t, crDispatchB).Exited = exited
			e.process(t, crDispatchC).Started = exited.Add(40 * time.Millisecond)
			e.sent(crColdArrivalBase, crKindSettled, k, &e.coldArrivals)
			e.request(due, k.Add(11*time.Second-crAnswerBound))
			e.record(later, k.Add(40*time.Second))
			e.endBefore(k.Add(-30 * time.Second))
			e.final, e.lostSave = k.Add(42*time.Second), true
			dir := e.sealed(t)
			final, _ := crSealOf(t, dir, crSealKindFinal)
			if run := crReadSealed(dir, &final, nil, nil).run; !run.Cold.SignalAt.IsZero() || !run.Cold.Scheduled.Before(k) {
				t.Fatalf("the final seal holds cold %+v; want the record before K, as when the save after K is lost, with K's schedule before K", run.Cold)
			}
			j := crJudged(t, dir)
			verdict := "FIXED_FAIL"
			if row.excluded {
				verdict = "INVALID"
			}
			crRequireVerdict(t, j, verdict, "no O seal")
			if entry := crEntryOf(t, j.Cold, crKeyVerify, due); crExcludedBy(entry, "the cold exit was confirmed") != row.excluded || entry.Final == row.excluded {
				t.Errorf("cold entry %+v; K is the sealed first cold arrival's schedule, never K's own schedule, and the survivor's sealed exit came %s after it, so a missed exit bound inside its ten minutes is %t", entry, row.exit, row.excluded)
			}
		})
	}
}

func TestCIRequestedTheListenerAndEachDispatchShowTheirRealCILoops(t *testing.T) {
	t.Parallel()
	const listenerReason = "listener did not report that its settlements wait for Dispatch's verify"
	replacementReason := crDispatchC + " did not enable its real CI reconcile/verify loops"
	for _, row := range []struct {
		name  string
		plant func(e *crEvidence)
		want  []string
	}{
		{"every process shows its loops", func(*crEvidence) {}, nil},
		{"a listener whose settlements do not wait for Dispatch's verify", func(e *crEvidence) {
			e.listener = slices.DeleteFunc(e.listener, func(line string) bool { return strings.Contains(line, crListenerGuardOn) })
			e.listenerLog(e.run.T0.Add(-2*time.Minute), crListenerGuardOn, "verify_via_dispatch", false)
		}, []string{listenerReason}},
		{"a replacement that never started its CI verify watch", func(e *crEvidence) {
			e.dispatch[crDispatchC] = slices.DeleteFunc(e.dispatch[crDispatchC], func(line string) bool { return strings.Contains(line, crVerifyWatchWarmUp) })
		}, []string{replacementReason}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			row.plant(e)
			j := e.judge(t)
			for _, reason := range []string{listenerReason, replacementReason} {
				got := slices.ContainsFunc(j.Reasons, func(r string) bool { return strings.Contains(r, reason) })
				if want := slices.Contains(row.want, reason); got != want {
					t.Errorf("reason %q held %t, want %t; reasons: %q", reason, got, want, j.Reasons)
				}
			}
		})
	}
}

func TestCIRequestedAPresentBoundaryKeepsAStandingFailureAfterItsWritersRecover(t *testing.T) {
	t.Parallel()
	for _, phase := range []struct {
		name string
		kind string
		cold bool
	}{
		{name: "W", kind: crSealKindWarm},
		{name: "O", kind: crSealKindCold, cold: true},
	} {
		t.Run(phase.name, func(t *testing.T) {
			t.Parallel()
			for _, suffix := range []struct {
				name        string
				damagedFile string
				postphase   bool
			}{
				{name: "intact later suffix"},
				{name: "damaged later suffix", damagedFile: crLogFile("listener")},
				{name: "damaged later KV suffix", damagedFile: crFileKV},
				{name: "intact later suffix with only a postphase gap", postphase: true},
				{name: "damaged later KV suffix with only a postphase gap", damagedFile: crFileKV, postphase: true},
			} {
				t.Run(suffix.name, func(t *testing.T) {
					t.Parallel()
					head := 1_000_106
					e := crSmallEvidence("fixed")
					h := e.run.WarmEnd
					if phase.cold {
						head, h = crColdArrivalBase+106, e.run.ObservationEnd
					}
					const stalledOffset, coveredOffset, shortOffset, afterOffset = 1, 2, 3, 4
					e.kv = slices.DeleteFunc(e.kv, func(row crKVEntry) bool { return row.T.After(h.Add(-70 * time.Second)) })
					e.rev = 0
					for _, row := range e.kv {
						e.rev = max(e.rev, row.Rev)
					}
					var missing uint64
					if !suffix.postphase {
						e.record(head+5, h.Add(-20*time.Minute))
						missing = e.next()
						e.record(head+6, h.Add(-15*time.Minute))
					}
					request := e.request(head, h.Add(-crAnswerBound-40*time.Second))
					e.request(head+shortOffset, h.Add(-crAnswerBound-20*time.Second))
					e.record(head+stalledOffset, h.Add(-70*time.Second))
					e.record(head+coveredOffset, h.Add(-time.Second))
					e.rewrite(head+afterOffset, 1, h.Add(time.Second))
					if suffix.postphase {
						missing = e.next()
					}
					e.answer(head, request, h.Add(2*time.Second))
					e.calls = append(e.calls, crGitHubRequest{
						T: h.Add(2 * time.Second), Done: h.Add(3 * time.Second), Method: "GET", Route: crRouteCheckRuns,
						Status: 500, SHA: crHeadSHA(head), Number: head, Page: 1, PerPage: 100,
					})
					gapReason := fmt.Sprintf("observer %s recorded gaps=1 [{From:%d To:%d ", crKVStream, missing, missing)
					checkRecovery := func(j *crJudgment) *crJudgment {
						t.Helper()
						crRequireVerdict(t, j, "FIXED_FAIL")
						selected := j.Warm
						if phase.cold {
							selected = j.Cold
						}
						hasGap := slices.ContainsFunc(selected.Invalid, func(reason string) bool { return strings.Contains(reason, gapReason) })
						if hasGap == suffix.postphase {
							t.Errorf("phase gap reason present %t, want %t for revision %d; invalid: %q", hasGap, !suffix.postphase, missing, selected.Invalid)
						}
						armHasGap := slices.ContainsFunc(j.Reasons, func(reason string) bool {
							return strings.Contains(reason, selected.Phase+" phase ") && strings.Contains(reason, gapReason)
						})
						if armHasGap == suffix.postphase {
							t.Errorf("arm gap reason present %t, want %t for revision %d; reasons: %q", armHasGap, !suffix.postphase, missing, j.Reasons)
						}
						for _, entry := range selected.Entries {
							if crExcludedBy(entry, fmt.Sprintf("a KV observer gap of revisions %d to %d", missing, missing)) {
								t.Errorf("entry %+v; the gap must remain disjoint from every request window", entry)
							}
						}
						return selected
					}
					dir := e.write(t)
					if phase.cold {
						e.until = e.run.WarmCensus.Retain.Started
						e.seal(t, dir)
					}
					e.appendRecord(func(row crRecordRow) {
						crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{row})
					}, e.recordRows(), h.Add(-2*time.Second), h.Add(-2*time.Second))
					rows, releaseRecord := crStallRecordSave(t, dir, h.Add(-time.Second))
					kv, entered, releaseKV := crStalledWriter(t, filepath.Join(dir, crFileKV), crFixtureKey(head+stalledOffset))
					clock := &crTestClock{at: h.Add(-70 * time.Second)}
					kv.now = clock.now
					t.Cleanup(func() { _ = kv.close() })
					fed, _ := e.sorted()
					observer := crKVFed(t, e.rev, kv, nil, fed)
					t.Cleanup(releaseKV)
					testwait.Receive(t, "the pre-boundary KV write to stall", entered)
					sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileRecord: rows, crFileKV: kv})
					if err != nil {
						t.Fatal(err)
					}
					calls := 0
					sealer.now = func() time.Time {
						calls++
						if calls == 1 {
							return h
						}
						return h.Add(crCatchUpBound + time.Millisecond)
					}
					marked, markDone := make(chan time.Time, 1), make(chan struct{})
					t.Cleanup(func() {
						releaseKV()
						releaseRecord()
						testwait.Receive(t, "the delayed boundary marker to finish", markDone)
					})
					boundary, err := sealer.boundary(phase.kind, []*crStreamObserver{observer}, func(at time.Time) {
						defer close(markDone)
						marked <- at
						record := crRunAt(e.run, at)
						rows.writeAt(at, func(time.Time) any { return crRecordRow{T: at, Record: &record} })
					}, "")
					if err == nil || boundary.Kind != phase.kind || !boundary.At.Equal(h) {
						t.Fatalf("boundary %+v, error %v; want a present %s seal and a delayed-marker error at %s", boundary, err, phase.name, h)
					}
					if at := testwait.Receive(t, "the boundary marker to receive its stamp", marked); !at.Equal(h) {
						t.Fatalf("marker at %s, want %s", at, h)
					}
					for file, at := range map[string]time.Time{crFileKV: h.Add(-70 * time.Second), crFileRecord: h.Add(-time.Second)} {
						if src := boundary.source(file); !src.Stalled || !src.Failed.Equal(at) {
							t.Fatalf("boundary source %+v; want a real stalled write at %s", src, at)
						}
					}
					atBoundary := crJudged(t, dir)
					selected := atBoundary.Warm
					if phase.cold {
						selected = atBoundary.Cold
					}
					if entry := crEntryOf(t, selected, crKeyVerify, head); entry.Stands || entry.Final || len(entry.Excluded) == 0 ||
						entry.Contribution != "not judged: the arm is INVALID" {
						t.Fatalf("boundary-only entry %+v; its window reaches the KV writer's source-local stall", entry)
					}
					rows.now = func() time.Time { return h.Add(31 * time.Second) }
					clock.set(h.Add(31 * time.Second))
					releaseKV()
					crWritten(t, observer, e.rev)
					releaseRecord()
					testwait.Receive(t, "the recovered boundary marker to flush", markDone)
					recovery, err := crSealFinal(dir, h.Add(40*time.Second))
					if err != nil {
						t.Fatal(err)
					}
					if recovery.Number <= boundary.Number || recovery.source(crFileKV).Stalled || !recovery.source(crFileRecord).Stalled {
						t.Fatalf("recovery %+v; want a later capture with the KV stall cleared and the record stall kept", recovery)
					}
					intact := checkRecovery(crJudged(t, dir))
					file := suffix.damagedFile
					if file == "" {
						file = crFileKV
					}
					path := filepath.Join(dir, file)
					if file == crFileKV {
						clock.set(h.Add(41 * time.Second))
						row := crKVEntry{Rev: e.next(), T: h.Add(41 * time.Second), Op: "put", Kind: crKeyOther, Key: "after-recovery"}
						observer.send(crObserved{seq: row.Rev, stored: row.T, line: row})
						crWritten(t, observer, row.Rev)
					} else {
						crAppendLine(t, path, "time="+h.Add(41*time.Second).Format(time.RFC3339Nano)+" level=INFO msg=after-recovery")
					}
					final, err := crSealFinal(dir, h.Add(42*time.Second))
					if err != nil {
						t.Fatal(err)
					}
					damaged := suffix.damagedFile != ""
					if damaged {
						crFlipAt(t, path, recovery.source(file).Bytes+2)
					}
					if !crReadSealed(dir, &recovery, nil, nil).holds(crOfKind(crKeyVerify)) ||
						crReadSealed(dir, &final, nil, nil).holds(crOfKind(crKeyVerify)) == damaged {
						t.Fatalf("source integrity does not match damaged later suffix %t in %s", damaged, file)
					}
					j := crJudged(t, dir)
					selected = checkRecovery(j)
					byKindAndKey := func(a, b crCensusEntry) int {
						if order := strings.Compare(a.Kind, b.Kind); order != 0 {
							return order
						}
						return strings.Compare(a.Key, b.Key)
					}
					entries, intactEntries := slices.Clone(selected.Entries), slices.Clone(intact.Entries)
					slices.SortFunc(entries, byKindAndKey)
					slices.SortFunc(intactEntries, byKindAndKey)
					if !bytes.Equal(crMarshal(t, entries), crMarshal(t, intactEntries)) {
						t.Error("later suffix changed the recovered requests' classifications, exclusions, finality or contributions")
					}
					if phase.cold {
						if !bytes.Equal(crMarshal(t, j.Warm), crMarshal(t, atBoundary.Warm)) {
							t.Error("later cold captures changed the independently frozen warm judgment")
						}
					}
					if !selected.End.Equal(h) {
						t.Errorf("phase end %s, want actual %s at %s", selected.End, phase.name, h)
					}
					if entry := crEntryOf(t, selected, crKeyVerify, head); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 ||
						!entry.AnsweredAt.IsZero() || entry.Outcome != "unanswered" || entry.Contribution != "failure that stands, final" {
						t.Errorf("recovered entry %+v; the verified prefix before %s proves its W/O-40s deadline was missed, without the later answer or GitHub error", entry, phase.name)
					}
					if entry := crEntryOf(t, selected, crKeyVerify, head+shortOffset); entry.Stands || entry.Final ||
						entry.Contribution != "failure, not final: the evidence is INVALID" {
						t.Errorf("short-margin entry %+v; its deadline is only 20s before %s, not the required 30s", entry, phase.name)
					}
					if slices.ContainsFunc(selected.Entries, func(entry crCensusEntry) bool { return entry.Head == crFixtureKey(head+afterOffset) }) {
						t.Error("the phase census admitted a request written after its boundary")
					}
				})
			}
			for _, row := range []struct {
				name      string
				damage    string
				postphase bool
			}{
				{name: "staggered calls and KV truncation", damage: "staggered"},
				{name: "reverse KV calls and record truncation", damage: "reverse"},
				{name: "no source damage"},
				{name: "staggered truncation with only a postphase gap", damage: "staggered", postphase: true},
				{name: "no matching verify capture", damage: "no matching verify capture"},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					crStaggeredGap(t, phase.cold, row.damage, row.postphase)
				})
			}
		})
	}
}

func crStaggeredGap(t *testing.T, cold bool, damage string, postphase bool) {
	t.Helper()
	head, e := 1_000_150, crSmallEvidence("fixed")
	h, kind := e.run.WarmEnd, crSealKindWarm
	if cold {
		head, h, kind = crColdArrivalBase+150, e.run.ObservationEnd, crSealKindCold
	}
	aAt := h.Add(-5 * time.Second)
	e.kv = slices.DeleteFunc(e.kv, func(entry crKVEntry) bool { return entry.T.After(aAt) })
	e.rev = 0
	for _, entry := range e.kv {
		e.rev = max(e.rev, entry.Rev)
	}
	request := e.request(head, h.Add(-crAnswerBound-40*time.Second))
	e.request(head+1, h.Add(-crAnswerBound-20*time.Second))
	if damage == "no matching verify capture" {
		e.request(head+4, h.Add(-crAnswerBound-time.Second))
	}
	e.record(head+3, aAt)
	dir := e.write(t)
	file, err := os.Create(filepath.Join(dir, crFileKV))
	if err != nil {
		t.Fatal(err)
	}
	kv := newCrJSONL(file.Name(), file, file)
	clock := &crTestClock{at: aAt}
	kv.now = clock.now
	t.Cleanup(func() { _ = kv.close() })
	observer := crKVFed(t, e.rev, kv, nil, nil)
	identity := observer.stream.CachedInfo().Created.UnixNano()
	if identity <= 0 {
		t.Fatalf("the actual KV target has no positive stream identity: %d", identity)
	}
	e.run.KVIdentity = identity
	for i := range e.kv {
		if record := e.kv[i].Rec; record != nil && record.VerifiedStream == crFixtureStream {
			copied := *record
			copied.VerifiedStream = identity
			e.kv[i].Rec = &copied
		}
	}
	fed, _ := e.sorted()
	for _, entry := range fed {
		observer.send(crObserved{seq: entry.Rev, stored: entry.T, line: entry})
	}
	crWritten(t, observer, e.rev)
	if cold {
		e.until = e.run.WarmCensus.Retain.Started
		e.seal(t, dir)
	}
	e.appendRecord(func(record crRecordRow) {
		crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{record})
	}, e.recordRows(), aAt, aAt)
	saved := crRowsIn[crRecordRow](t, filepath.Join(dir, crFileRecord))
	recordFile, err := os.Create(filepath.Join(dir, crFileRecord))
	if err != nil {
		t.Fatal(err)
	}
	rows := newCrJSONL(recordFile.Name(), recordFile, recordFile)
	rows.now = clock.now
	t.Cleanup(func() { _ = rows.close() })
	for _, record := range saved {
		rows.writeAt(record.T, func(time.Time) any { return record })
	}
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileRecord: rows, crFileKV: kv})
	if err != nil {
		t.Fatal(err)
	}
	sealer.now = clock.now
	observe := func(at time.Time) []crBoundaryObserver {
		return append([]crBoundaryObserver{observer.snapshot(at, time.Now().Add(time.Second), false)}, e.tick(dir, at)[1:]...)
	}
	a, err := crSealAt(sealer, crSealKindTick, aAt, observe(aAt), "")
	if err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(observer.conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	publish := func(revision uint64) {
		t.Helper()
		if got := crPublish(t, ctx, js, "kv.staggered"); got != revision {
			t.Fatalf("stream revision %d, want %d", got, revision)
		}
	}
	send := func(at time.Time, key string) {
		t.Helper()
		clock.set(at)
		entry := crKVEntry{Rev: e.next(), T: at, Op: "put", Kind: crKeyOther, Key: key}
		publish(entry.Rev)
		observer.send(crObserved{seq: entry.Rev, stored: at, line: entry})
		crWritten(t, observer, entry.Rev)
	}
	before, after := h.Add(-4*time.Second), h.Add(-2*time.Second)
	if postphase {
		before, after = h.Add(time.Second), h.Add(2*time.Second)
	}
	send(before, "before-staggered-gap")
	missing := e.next()
	publish(missing)
	send(after, "after-staggered-gap")
	call := crGitHubRequest{T: h.Add(-3 * time.Second), Done: h.Add(-2 * time.Second), Method: "GET",
		Route: crRouteCheckRuns, Status: 200, SHA: crHeadSHA(head), Number: head, Page: 1, PerPage: 100}
	crAppendLine(t, filepath.Join(dir, crFileCalls), string(crMarshal(t, call)))
	const note = "staggered_notification_note"
	rows.writeAt(h.Add(-time.Second), func(at time.Time) any {
		return crRecordRow{T: at, Stream: e.run.NotificationObserver.Stream, Note: &crFaultRecord{At: at, Error: note}}
	})
	clock.set(h.Add(3 * time.Second))
	bRecord := crRunAt(e.run, h)
	rows.writeAt(h, func(time.Time) any { return crRecordRow{T: h, Record: &bRecord} })
	b, err := crSealAt(sealer, kind, h, observe(h), "")
	if err != nil {
		t.Fatal(err)
	}
	boundaryJudgment := crJudged(t, dir)
	bLast := e.rev
	e.rewrite(head+2, 1, h.Add(3*time.Second))
	e.answer(head, request, h.Add(4*time.Second))
	for _, entry := range e.kv {
		if entry.Rev > bLast {
			clock.set(entry.T)
			publish(entry.Rev)
			observer.send(crObserved{seq: entry.Rev, stored: entry.T, line: entry})
			crWritten(t, observer, entry.Rev)
		}
	}
	clock.set(h.Add(20 * time.Second))
	rows.writeAt(h.Add(20*time.Second), func(at time.Time) any {
		return crRecordRow{T: at, Stream: e.run.NotificationObserver.Stream, Note: &crFaultRecord{At: at, Error: "postphase_notification_note"}}
	})
	send(h.Add(40*time.Second), "after-staggered-boundary")
	cAt := h.Add(40 * time.Second)
	cRecord := crRunAt(e.run, cAt)
	rows.writeAt(cAt, func(time.Time) any { return crRecordRow{T: cAt, Record: &cRecord} })
	c, err := crSealAt(sealer, crSealKindExit, cAt, observe(cAt), "")
	if err != nil {
		t.Fatal(err)
	}
	if a.Number >= b.Number || b.Number >= c.Number || b.Kind != kind || !b.At.Equal(h) ||
		a.source(crFileCalls).Bytes >= b.source(crFileCalls).Bytes || b.source(crFileKV).Bytes >= c.source(crFileKV).Bytes ||
		b.source(crFileRecord).Bytes >= c.source(crFileRecord).Bytes {
		t.Fatalf("captures A=%+v B=%+v C=%+v do not hold the required staggered source lengths", a, b, c)
	}
	truncate := func(file string, prefix crSeal) {
		t.Helper()
		if err := os.Truncate(filepath.Join(dir, file), prefix.source(file).Bytes); err != nil {
			t.Fatal(err)
		}
	}
	switch damage {
	case "staggered":
		truncate(crFileCalls, a)
	case "reverse":
		truncate(crFileKV, a)
	case "no matching verify capture":
		truncate(crFileCalls, a)
		if err := os.Truncate(filepath.Join(dir, crLogFile("listener")), 0); err != nil {
			t.Fatal(err)
		}
	}
	baseline := crJudged(t, dir)
	switch damage {
	case "staggered":
		truncate(crFileKV, b)
	case "reverse":
		truncate(crFileCalls, b)
		truncate(crFileRecord, b)
	case "no matching verify capture":
		truncate(crFileKV, b)
	}
	seals, problems := crReadSeals(dir)
	if len(problems) != 0 {
		t.Fatalf("source truncation changed the intact seals: %q", problems)
	}
	reader := newCrSealReader(dir, seals).phase(h)
	aView, bView, cView := reader.at(&a, h), reader.at(&b, h), reader.at(&c, h)
	if damage == "no matching verify capture" {
		for _, censusKind := range []string{crKeyVerify, crEntryGiveUp} {
			if reader.latest(reader.seals, crOfKind(censusKind)) != nil {
				t.Fatalf("a capture still matches the %s census after its listener source was truncated", censusKind)
			}
		}
		if reader.latest(reader.seals, crOfKind(crKeyRead)) != aView ||
			reader.latest(reader.seals, crOfFiles(crFileKV, crFileRecord)) != bView ||
			reader.latest(reader.seals, crOfFiles(crFileRecord)) != cView {
			t.Fatal("no-matching-kind damage did not retain census A, gap source B and record source C")
		}
		j := crJudged(t, dir)
		crRequireVerdict(t, baseline, "INVALID")
		crRequireVerdict(t, j, "INVALID")
		selected, baselinePhase := j.Warm, baseline.Warm
		if cold {
			selected, baselinePhase = j.Cold, baseline.Cold
			if !bytes.Equal(crMarshal(t, j.Warm), crMarshal(t, baseline.Warm)) {
				t.Error("no-matching-kind cold damage changed the independently frozen warm judgment")
			}
		}
		overlapping := crEntryOf(t, selected, crKeyVerify, head+4)
		baselineEntry := crEntryOf(t, baselinePhase, crKeyVerify, head+4)
		gapExclusion := fmt.Sprintf("a KV observer gap of revisions %d to %d", missing, missing)
		if !overlapping.Written.Equal(h.Add(-crAnswerBound-time.Second)) ||
			len(overlapping.Excluded) == 0 || overlapping.Stands || overlapping.Final ||
			overlapping.Contribution != "not judged: the arm is INVALID" ||
			!crExcludedBy(overlapping, "source "+crLogFile("listener")) || crExcludedBy(overlapping, gapExclusion) {
			t.Errorf("overlapping source-excluded entry %+v gained a recovered gap or changed its outcome", overlapping)
		}
		if !crExcludedBy(baselineEntry, gapExclusion) {
			t.Fatalf("baseline overlapping entry %+v lacks the KV gap exclusion before KV truncation", baselineEntry)
		}
		expected := slices.DeleteFunc(slices.Clone(baselineEntry.Excluded), func(reason string) bool {
			return strings.Contains(reason, gapExclusion)
		})
		kvFault := slices.IndexFunc(cView.sources, func(f crSourceFault) bool { return f.file == crFileKV && f.mismatch() })
		if kvFault < 0 {
			t.Fatal("end capture C did not record a KV source mismatch after truncation")
		}
		if len(expected) != 2 || !strings.Contains(expected[0], crFileCalls) || !strings.Contains(expected[1], crLogFile("listener")) {
			t.Fatalf("unexpected baseline source exclusions %q for overlapping entry", expected)
		}
		wantExcluded := append([]string{cView.sources[kvFault].describe()}, expected...)
		if !bytes.Equal(crMarshal(t, overlapping.Excluded), crMarshal(t, wantExcluded)) {
			t.Errorf("overlapping entry exclusions %q, want exact capture-local exclusions %q", overlapping.Excluded, wantExcluded)
		}
		wantEntry := baselineEntry
		wantEntry.Excluded = wantExcluded
		if !bytes.Equal(crMarshal(t, overlapping), crMarshal(t, wantEntry)) {
			t.Errorf("source-excluded end entry %+v, want unchanged outcome and exact local exclusions %+v", overlapping, wantEntry)
		}
		for _, entry := range selected.Entries {
			if entry.Kind != crKeyVerify && entry.Kind != crEntryGiveUp {
				continue
			}
			if crExcludedBy(entry, gapExclusion) {
				t.Errorf("source-excluded end entry %+v gained recovered gap exclusion %q", entry, gapExclusion)
			}
		}
		faults := reader.exclusions(reader.seals, h, e.run.Cold.SignalAt)
		if !slices.ContainsFunc(faults, func(fault crPhaseFaults) bool {
			return slices.Contains(fault.exclusions(overlapping.Kind, overlapping.Head, overlapping.Written), gapExclusion)
		}) {
			t.Fatal("the independently verified gap does not overlap the source-excluded request's ten-minute window")
		}
		gapReason := fmt.Sprintf("From:%d To:%d ", missing, missing)
		armReasons := slices.DeleteFunc(slices.Clone(j.Reasons), func(reason string) bool {
			return !strings.HasPrefix(reason, selected.Phase+" phase ")
		})
		for _, reasons := range [][]string{selected.Invalid, armReasons} {
			gaps, notes := 0, 0
			for _, reason := range reasons {
				if strings.Contains(reason, gapReason) {
					gaps++
				}
				if strings.Contains(reason, note) {
					notes++
				}
				if strings.Contains(reason, "postphase_notification_note") {
					t.Errorf("postphase observer note entered the reason list: %q", reasons)
				}
			}
			if gaps != 1 || notes != 1 {
				t.Errorf("observer gap/note counts %d/%d, want 1/1 despite no matching verify capture; reasons: %q", gaps, notes, reasons)
			}
		}
		if !selected.End.Equal(h) {
			t.Errorf("phase end %s, want actual boundary %s", selected.End, h)
		}
		short := crEntryOf(t, selected, crKeyVerify, head+1)
		if short.Stands || short.Final || short.Contribution != "not judged: the arm is INVALID" {
			t.Errorf("source-excluded short-margin entry %+v changed its finality or contribution", short)
		}
		if slices.ContainsFunc(selected.Entries, func(entry crCensusEntry) bool { return entry.Head == crFixtureKey(head+2) }) {
			t.Error("the source-excluded end census admitted a post-boundary request")
		}
		return
	}
	wantCensus, wantKV, wantRecord := cView, cView, cView
	switch damage {
	case "staggered":
		wantCensus, wantKV = aView, bView
	case "reverse":
		wantCensus, wantKV, wantRecord = aView, aView, bView
	}
	for _, censusKind := range crEveryKind {
		if reader.latest(reader.seals, crOfKind(censusKind)) != wantCensus {
			t.Fatalf("the %s census did not select its expected intact source prefix under %q damage", censusKind, damage)
		}
	}
	if reader.latest(reader.seals, crOfFiles(crFileKV, crFileRecord)) != wantKV ||
		reader.latest(reader.seals, crOfFiles(crFileRecord)) != wantRecord {
		t.Fatalf("independent KV+record and record selections do not match %q damage", damage)
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, baseline, "FIXED_FAIL")
	crRequireVerdict(t, j, "FIXED_FAIL")
	selected, baselinePhase := j.Warm, baseline.Warm
	if cold {
		selected, baselinePhase = j.Cold, baseline.Cold
		if !bytes.Equal(crMarshal(t, j.Warm), crMarshal(t, baseline.Warm)) {
			t.Error("staggered cold damage changed the independently frozen warm judgment")
		}
	}
	reasonJudgments := []*crJudgment{baseline, j}
	if damage == "" {
		reasonJudgments[0] = boundaryJudgment
		baselinePhase = boundaryJudgment.Warm
		if cold {
			baselinePhase = boundaryJudgment.Cold
		}
	}
	gapReason := fmt.Sprintf("From:%d To:%d ", missing, missing)
	wantGap := !postphase && damage != "reverse"
	for _, judgment := range reasonJudgments {
		phase := judgment.Warm
		if cold {
			phase = judgment.Cold
		}
		armReasons := slices.DeleteFunc(slices.Clone(judgment.Reasons), func(reason string) bool {
			return !strings.HasPrefix(reason, phase.Phase+" phase ")
		})
		hasGap := slices.ContainsFunc(phase.Invalid, func(reason string) bool { return strings.Contains(reason, gapReason) })
		armHasGap := slices.ContainsFunc(armReasons, func(reason string) bool { return strings.Contains(reason, gapReason) })
		if hasGap != wantGap || armHasGap != wantGap {
			t.Errorf("phase/arm gap reason present %t/%t, want %t for revision %d; phase invalid: %q; arm reasons: %q",
				hasGap, armHasGap, wantGap, missing, phase.Invalid, armReasons)
		}
		for _, reasons := range [][]string{phase.Invalid, armReasons} {
			gaps, notes := 0, 0
			for _, reason := range reasons {
				if strings.Contains(reason, gapReason) {
					gaps++
				}
				if strings.Contains(reason, note) {
					notes++
				}
				if strings.Contains(reason, "postphase_notification_note") {
					t.Errorf("postphase observer note entered the reason list: %q", reasons)
				}
			}
			if wantGap && gaps != 1 || !wantGap && gaps != 0 || notes != 1 {
				t.Errorf("observer gap/note counts %d/%d, want gap present %t and exactly one note in %q", gaps, notes, wantGap, reasons)
			}
		}
	}
	byKindAndKey := func(a, b crCensusEntry) int {
		if order := strings.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return strings.Compare(a.Key, b.Key)
	}
	entries, baselineEntries := slices.Clone(selected.Entries), slices.Clone(baselinePhase.Entries)
	slices.SortFunc(entries, byKindAndKey)
	slices.SortFunc(baselineEntries, byKindAndKey)
	if !bytes.Equal(crMarshal(t, entries), crMarshal(t, baselineEntries)) {
		t.Error("staggered truncation changed census classifications, exclusions, finality or contributions")
	}
	for _, entry := range selected.Entries {
		if crExcludedBy(entry, fmt.Sprintf("a KV observer gap of revisions %d to %d", missing, missing)) {
			t.Errorf("entry %+v; the selected gap must remain disjoint from every request window", entry)
		}
	}
	if !selected.End.Equal(h) {
		t.Errorf("phase end %s, want actual boundary %s", selected.End, h)
	}
	if entry := crEntryOf(t, selected, crKeyVerify, head); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 ||
		!entry.AnsweredAt.IsZero() || entry.Outcome != "unanswered" || entry.Contribution != "failure that stands, final" {
		t.Errorf("standing entry %+v; staggered truncation changed its recovered outcome", entry)
	}
	short := crEntryOf(t, selected, crKeyVerify, head+1)
	if damage == "" {
		if !short.Stands || !short.Final || len(short.Excluded) != 0 || short.Contribution != "failure that stands, final" {
			t.Errorf("short-margin entry %+v; the intact actual boundary proves its deadline before the later no-catch-up capture", short)
		}
	} else if short.Stands || short.Final || len(short.Excluded) != 0 || short.Contribution != "failure, not final: the evidence is INVALID" {
		t.Errorf("short-margin entry %+v; the tick's 30-second margin does not prove its deadline", short)
	}
	if slices.ContainsFunc(selected.Entries, func(entry crCensusEntry) bool { return entry.Head == crFixtureKey(head+2) }) {
		t.Error("the phase census admitted a request written after its boundary")
	}
}

func crRecoveredO(t *testing.T, fault string) (*crJudgment, *crJudgment, time.Time) {
	t.Helper()
	const head = crColdArrivalBase + 120
	e := crValidEvidence("fixed")
	o := e.run.ObservationEnd
	e.record(head, o.Add(-time.Second))
	e.until = e.run.WarmCensus.Retain.Started
	dir := e.sealed(t)
	remaining := slices.DeleteFunc(e.recordRows(), func(row crRecordRow) bool { return !row.T.After(e.until) })
	remaining = e.appendRecord(func(row crRecordRow) {
		crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{row})
	}, remaining, o.Add(-2*time.Second), o.Add(-2*time.Second))
	saved := crRowsIn[crRecordRow](t, filepath.Join(dir, crFileRecord))
	recordMarker := "unused_record_stall"
	if fault == "record fault" {
		recordMarker = "in_phase_ticker_fault"
	}
	rows, recordEntered, releaseRecord := crStalledWriter(t, filepath.Join(dir, crFileRecord), recordMarker)
	recordClock := &crTestClock{at: o.Add(-2 * time.Second)}
	rows.now = recordClock.now
	t.Cleanup(func() { _ = rows.close() })
	t.Cleanup(releaseRecord)
	for _, row := range saved {
		rows.writeAt(row.T, func(time.Time) any { return row })
	}
	faultDone := make(chan struct{})
	if fault == "record fault" {
		recordClock.set(o.Add(-time.Second))
		go func() {
			defer close(faultDone)
			rows.write(func(at time.Time) any {
				return crRecordRow{T: at, Fault: &crFaultRecord{At: at, Error: recordMarker}}
			})
		}()
		testwait.Receive(t, "the in-phase fault row to stall", recordEntered)
	} else {
		close(faultDone)
	}
	markDone := make(chan struct{})
	mark := func() {
		defer close(markDone)
		snapshot := crRunAt(e.run, o)
		rows.writeAt(o, func(time.Time) any { return crRecordRow{T: o, Record: &snapshot} })
	}
	if fault == "record fault" {
		go mark()
	} else {
		mark()
	}
	t.Cleanup(func() {
		releaseRecord()
		testwait.Receive(t, "the fault row to finish", faultDone)
		testwait.Receive(t, "the O marker to finish", markDone)
	})
	kvMarker := "unused_kv_stall"
	if fault == "late KV" {
		kvMarker = crFixtureKey(head)
	}
	kv, kvEntered, releaseKV := crStalledWriter(t, filepath.Join(dir, crFileKV), kvMarker)
	kvClock := &crTestClock{at: o.Add(-time.Second)}
	kv.now = kvClock.now
	t.Cleanup(func() { _ = kv.close() })
	fed, notes := e.sorted()
	observer := crKVFed(t, e.rev, kv, nil, fed)
	t.Cleanup(releaseKV)
	if fault == "late KV" {
		testwait.Receive(t, "the non-request KV row to stall", kvEntered)
	} else {
		crWritten(t, observer, e.rev)
	}
	noteFile, err := os.Create(filepath.Join(dir, crFileNotifications))
	if err != nil {
		t.Fatal(err)
	}
	noteRows := newCrJSONL(noteFile.Name(), noteFile, noteFile)
	noteRows.now = kvClock.now
	t.Cleanup(func() { _ = noteRows.close() })
	_, uri := testnats.Start(t)
	hold := testnats.StartReplyHold(t, uri)
	js, ctx := crStreamsAt(t, hold.URL())
	target := uint64(len(notes))
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: crTestNotes, Subjects: []string{"notes.>"}, FirstSeq: target, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatal(err)
	}
	if got := crPublish(t, ctx, js, "notes.fixture.target.checks"); got != target {
		t.Fatalf("notification target %d, want %d", got, target)
	}
	noteObserver := newCrStreamObserver("notifications", stream, false, noteRows, nil, nil)
	noteObserver.conn, noteObserver.filter = js.Conn(), "notes.fixture.*.checks"
	t.Cleanup(func() {
		noteObserver.closeChannel()
		<-noteObserver.done
	})
	for _, note := range notes {
		noteObserver.send(crObserved{seq: note.Seq, stored: note.T, line: note})
	}
	crWritten(t, noteObserver, target)
	reading := observer.snapshot(o, time.Now().Add(time.Second), false)
	var noteReading crBoundaryObserver
	if fault == "target failure" {
		withheld := hold.Hold("$JS.API.STREAM.MSG.GET." + crTestNotes).Withheld()
		done := make(chan crBoundaryObserver, 1)
		go func() { done <- noteObserver.snapshot(o, time.Now().Add(300*time.Millisecond), false) }()
		testwait.Receive(t, "the O notification target reply to be withheld", withheld)
		noteReading = testwait.Receive(t, "the bounded O target read to end", done)
		if noteReading.Error == "" || !noteReading.Missed || noteReading.CaughtUp {
			t.Fatalf("O notification reading %+v; want an actual failed target read", noteReading)
		}
		hold.Release()
	} else {
		noteReading = noteObserver.snapshot(o, time.Now().Add(time.Second), false)
	}
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: kv, crFileRecord: rows, crFileNotifications: noteRows})
	if err != nil {
		t.Fatal(err)
	}
	sealer.now = func() time.Time { return o.Add(crCatchUpBound + time.Second) }
	boundary, err := crSealAt(sealer, crSealKindCold, o, []crBoundaryObserver{reading, noteReading}, "")
	if err != nil {
		t.Fatal(err)
	}
	if fault == "late KV" {
		if src := boundary.source(crFileKV); !src.Stalled || !src.Failed.Equal(o.Add(-time.Second)) {
			t.Fatalf("O KV source %+v; want the real pre-O row still stalled at O+30s", src)
		}
		if observed, ok := crKVAt(boundary.Observers); !ok || observed.Error != "" || !observed.Missed || observed.HeldSeq != e.rev || !observed.HeldStored.Equal(o.Add(-time.Second)) {
			t.Fatalf("O KV reading %+v; want its successful target read holding the pre-O non-request row", observed)
		}
	}
	if fault == "record fault" {
		if src := boundary.source(crFileRecord); !src.Stalled || !src.Failed.Equal(o.Add(-time.Second)) {
			t.Fatalf("O record source %+v; want the fault row and queued O marker still unwritten", src)
		}
	}
	before := crJudged(t, dir)
	for _, entry := range before.Cold.Entries {
		if len(entry.Excluded) != 0 {
			t.Fatalf("cold entry %+v; this control requires the late fault outside every request window", entry)
		}
	}
	recordClock.set(o.Add(31 * time.Second))
	kvClock.set(o.Add(31 * time.Second))
	releaseKV()
	crWritten(t, observer, e.rev)
	releaseRecord()
	testwait.Receive(t, "the recovered fault row to flush", faultDone)
	testwait.Receive(t, "the recovered O marker to flush", markDone)
	exit := o.Add(40 * time.Second)
	for _, row := range remaining {
		if !row.T.After(exit) {
			rows.writeAt(row.T, func(time.Time) any { return row })
		}
	}
	snapshot := crRunAt(e.run, exit)
	snapshot.Ended = exit
	rows.writeAt(exit, func(time.Time) any { return crRecordRow{T: exit, Record: &snapshot} })
	exitKV := observer.snapshot(exit, time.Now().Add(time.Second), false)
	exitNotes := noteObserver.snapshot(exit, time.Now().Add(time.Second), false)
	if !exitKV.CaughtUp || !exitNotes.CaughtUp || exitKV.Error != "" || exitNotes.Error != "" {
		t.Fatalf("exit readings KV %+v, notifications %+v; want both later target reads successful", exitKV, exitNotes)
	}
	sealer.now = func() time.Time { return exit.Add(crCatchUpBound + time.Second) }
	recovery, err := crSealAt(sealer, crSealKindExit, exit, []crBoundaryObserver{exitKV, exitNotes}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{crFileKV, crFileRecord, crFileNotifications} {
		if src := recovery.source(file); src.Stalled || src.Error != "" {
			t.Fatalf("exit source %+v; want the real writer recovered", src)
		}
	}
	if fault == "late KV" && !recovery.source(crFileKV).Reached.Equal(o.Add(31*time.Second)) {
		t.Fatalf("recovered KV source %+v; want the formerly held row completed at O+31s", recovery.source(crFileKV))
	}
	return before, crJudged(t, dir), o
}

func TestCIRequestedAValidOAndItsActualExitStayValid(t *testing.T) {
	t.Parallel()
	before, after, _ := crRecoveredO(t, "")
	crRequireVerdict(t, before, "FIXED_PASS")
	crRequireVerdict(t, after, "FIXED_PASS")
	if !bytes.Equal(crMarshal(t, before.Warm), crMarshal(t, after.Warm)) {
		t.Error("the actual exit changed the independently frozen warm judgment")
	}
}

func TestCIRequestedALatePreOKVFlushDoesNotRepairOsDeadline(t *testing.T) {
	t.Parallel()
	before, after, _ := crRecoveredO(t, "late KV")
	crRequireVerdict(t, before, "INVALID")
	crRequireVerdict(t, after, "INVALID")
}

func TestCIRequestedAFailedOTargetReadIsNotRepairedByExit(t *testing.T) {
	t.Parallel()
	before, after, _ := crRecoveredO(t, "target failure")
	crRequireVerdict(t, before, "INVALID")
	crRequireVerdict(t, after, "INVALID")
}

func TestCIRequestedARecoveredPreOFaultReachesArmValidityAndMetadata(t *testing.T) {
	t.Parallel()
	before, after, o := crRecoveredO(t, "record fault")
	crRequireVerdict(t, before, "INVALID")
	if !after.End.Equal(o) {
		t.Errorf("arm end %s; want recovered in-phase O marker %s", after.End, o)
	}
	crRequireVerdict(t, after, "INVALID", "in_phase_ticker_fault")
}

func TestCIRequestedInPhaseObserverFaultsOutsideRequestsSurviveExit(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"none", "KV gap", "notification note"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			e := crValidEvidence("fixed")
			o := e.run.ObservationEnd
			switch fault {
			case "KV gap":
				e.record(crColdArrivalBase+121, o.Add(-3*time.Minute))
				e.next()
				e.record(crColdArrivalBase+122, o.Add(-time.Minute))
			case "notification note":
				e.run.NotificationObserver.Errors = append(e.run.NotificationObserver.Errors, crFaultRecord{At: o.Add(-2 * time.Minute), Error: "in_phase_notification_fault"})
			}
			dir := e.sealed(t)
			before := crJudged(t, dir)
			want := "INVALID"
			if fault == "none" {
				want = "FIXED_PASS"
			}
			crRequireVerdict(t, before, want)
			for _, entry := range before.Cold.Entries {
				if len(entry.Excluded) != 0 {
					t.Fatalf("cold entry %+v; this control requires a fault outside every request window", entry)
				}
			}
			sealer, err := newCrSealer(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			exit := o.Add(40 * time.Second)
			snapshot := crRunAt(e.run, exit)
			snapshot.Ended = exit
			crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{{T: exit, Record: &snapshot}})
			if _, err := crSealAt(sealer, crSealKindExit, exit, e.catchUp(dir, e.coldObservers, exit), ""); err != nil {
				t.Fatal(err)
			}
			after := crJudged(t, dir)
			crRequireVerdict(t, after, want)
			if !bytes.Equal(crMarshal(t, before.Warm), crMarshal(t, after.Warm)) {
				t.Error("the exit changed the independently frozen warm judgment")
			}
			if fault == "none" {
				if _, err := crSealFinal(dir, exit.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				crRequireVerdict(t, crJudged(t, dir), "FIXED_PASS")
			}
		})
	}
}

func TestCIRequestedACompleteWDeadlineSurvivesAnIdenticalPrefixFinal(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"unanswered", "late in-phase", "timely in-phase"} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			const head = 1_000_123
			e := crSmallEvidence("fixed")
			w := e.run.WarmEnd
			deleted := w.Add(time.Minute)
			switch answer {
			case "late in-phase":
				deleted = w.Add(-5 * time.Second)
			case "timely in-phase":
				deleted = w.Add(-40 * time.Second)
			}
			e.sent(head, crKindWithheld, e.run.MeasuredEnd.Add(-time.Minute), &e.arrivals)
			e.readAnswered(head, w.Add(-crAnswerBound-20*time.Second), deleted, crDispatchB)
			e.until = w
			dir := e.sealed(t)
			if err := os.Remove(filepath.Join(dir, crWarmArchive)); err != nil {
				t.Fatal(err)
			}
			warm, _ := crSealOf(t, dir, crSealKindWarm)
			seals, problems := crReadSeals(dir)
			if len(problems) != 0 || len(seals) != 1 || seals[0].Kind != crSealKindWarm {
				t.Fatalf("seals %+v, problems %q; want W with no retained-archive seal", seals, problems)
			}
			before := crJudged(t, dir)
			entry := crEntryOf(t, before.Warm, crKeyRead, head)
			fails := answer != "timely in-phase"
			if !entry.Written.Add(crAnswerBound).Equal(w.Add(-20*time.Second)) || entry.Stands != fails || entry.Final != fails || len(entry.Excluded) != 0 {
				t.Fatalf("W entry %+v; want deadline W-20s, final failure %t, and no exclusion", entry, fails)
			}
			if answer == "late in-phase" && (entry.Outcome != "late_answer" || !entry.AnsweredAt.Equal(deleted)) {
				t.Fatalf("W entry %+v; want the current late answer at %s", entry, deleted)
			}
			final, err := crSealFinal(dir, w.Add(10*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			for _, source := range warm.Sources {
				got := final.source(source.File)
				if got.Bytes != source.Bytes || got.Lines != source.Lines || got.SHA256 != source.SHA256 {
					t.Fatalf("final source %+v differs from W's deciding prefix %+v", got, source)
				}
			}
			after := crJudged(t, dir)
			if got := crEntryOf(t, after.Warm, crKeyRead, head); !bytes.Equal(crMarshal(t, got), crMarshal(t, entry)) {
				t.Errorf("final entry %+v; want unchanged complete-W entry %+v", got, entry)
			}
			want := "INVALID"
			if fails {
				want = "FIXED_FAIL"
			}
			crRequireVerdict(t, before, want)
			crRequireVerdict(t, after, want)
		})
	}
}

func TestCIRequestedACompleteODeadlineSurvivesExitWhenTheArmIsInvalid(t *testing.T) {
	t.Parallel()
	const head = crColdArrivalBase + 124
	e := crSmallEvidence("fixed")
	o := e.run.ObservationEnd
	e.sent(head, crKindWithheld, e.run.ColdTrafficEnd.Add(-time.Minute), &e.coldArrivals)
	e.readAnswered(head, o.Add(-crAnswerBound-20*time.Second), o.Add(time.Minute), crDispatchC)
	dir := e.sealed(t)
	before := crJudged(t, dir)
	entry := crEntryOf(t, before.Cold, crKeyRead, head)
	if !entry.Stands || !entry.Final || len(entry.Excluded) != 0 || len(before.Warm.Invalid) == 0 {
		t.Fatalf("O entry %+v and warm invalidity %q; want an independently standing failure in an already invalid arm", entry, before.Warm.Invalid)
	}
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crSealAt(sealer, crSealKindExit, o.Add(5*time.Second), e.catchUp(dir, e.coldObservers, o.Add(5*time.Second)), ""); err != nil {
		t.Fatal(err)
	}
	after := crJudged(t, dir)
	if got := crEntryOf(t, after.Cold, crKeyRead, head); !bytes.Equal(crMarshal(t, got), crMarshal(t, entry)) {
		t.Errorf("exit entry %+v; want unchanged complete-O entry %+v", got, entry)
	}
	crRequireVerdict(t, before, "FIXED_FAIL")
	crRequireVerdict(t, after, "FIXED_FAIL")
}

func TestCIRequestedARecoveredReadRewriteDoesNotInheritAnotherRevisionsHorizon(t *testing.T) {
	t.Parallel()
	const head = 1_000_125
	e := crSmallEvidence("fixed")
	w := e.run.WarmEnd
	e.kv = slices.DeleteFunc(e.kv, func(row crKVEntry) bool { return row.T.After(w.Add(-26 * time.Minute)) })
	e.rev = 0
	for _, row := range e.kv {
		e.rev = max(e.rev, row.Rev)
	}
	first := e.next()
	e.kv = append(e.kv, crKVEntry{Rev: first, T: w.Add(-25 * time.Minute), Op: "put", Kind: crKeyRead, Key: "read." + crFixtureKey(head)})
	rewrite := e.next()
	e.kv = append(e.kv, crKVEntry{Rev: rewrite, T: w.Add(-crAnswerBound - 20*time.Second), Op: "put", Kind: crKeyRead, Key: "read." + crFixtureKey(head)})
	e.record(head+1, w.Add(-time.Second))
	e.until = w
	dir := e.write(t)
	kv, entered, release := crStalledWriter(t, filepath.Join(dir, crFileKV), `"rev":`+strconv.FormatUint(rewrite, 10)+`,`)
	clock := &crTestClock{at: w.Add(-time.Second)}
	kv.now = clock.now
	t.Cleanup(func() { _ = kv.close() })
	fed, _ := e.sorted()
	observer := crKVFed(t, e.rev, kv, nil, fed)
	t.Cleanup(release)
	testwait.Receive(t, "the second read revision to stall", entered)
	e.warmObservers[0] = observer.snapshot(w, time.Now().Add(time.Second), false)
	e.beforeSeal = func(_ *testing.T, sealer *crSealer, _ time.Time) { sealer.writers[crFileKV] = kv }
	e.seal(t, dir)
	before := crJudged(t, dir)
	old := crEntryOf(t, before.Warm, crKeyRead, head)
	if old.Rev != first || !old.Stands || !old.Final || len(old.Excluded) != 0 {
		t.Fatalf("earlier read %+v; want revision %d independently proved before the held rewrite", old, first)
	}
	if slices.ContainsFunc(before.Warm.Entries, func(entry crCensusEntry) bool { return entry.Kind == crKeyRead && entry.Rev == rewrite }) {
		t.Fatal("W already contains the held rewrite")
	}
	clock.set(w.Add(31 * time.Second))
	release()
	crWritten(t, observer, e.rev)
	if _, err := crSealFinal(dir, w.Add(40*time.Second)); err != nil {
		t.Fatal(err)
	}
	after := crJudged(t, dir)
	found := false
	for _, entry := range after.Warm.Entries {
		if entry.Kind != crKeyRead || entry.Head != crFixtureKey(head) {
			continue
		}
		switch entry.Rev {
		case first:
			if !entry.Stands || !entry.Final {
				t.Errorf("original revision lost its independent proof: %+v", entry)
			}
		case rewrite:
			found = true
			if entry.Stands || entry.Final || !entry.PastBound || len(entry.Excluded) != 0 {
				t.Errorf("recovered rewrite %+v; its W-20s deadline has no independent proof and needs the 30s recovery margin", entry)
			}
		}
	}
	if !found {
		t.Fatal("the recovered census omitted the second native read revision")
	}
}

func TestCIRequestedARecoveredInPhaseExclusionRevokesTheSameReadsFailure(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		want   string
		margin time.Duration
	}{
		{"the pending row is a harness-made error on the head", 500, "INVALID", 20 * time.Second},
		{"the pending row is a clean answer", 200, "FIXED_FAIL", 40 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const head = 1_000_126
			e := crSmallEvidence("fixed")
			w := e.run.WarmEnd
			pending, exit := w.Add(-time.Second), w.Add(40*time.Second)
			e.sent(head, crKindWithheld, e.run.MeasuredEnd.Add(-time.Minute), &e.arrivals)
			e.readAnswered(head, w.Add(-crAnswerBound-row.margin), w.Add(time.Minute), crDispatchB)
			e.until = w
			dir := e.write(t)
			calls, entered, release := crStalledWriter(t, filepath.Join(dir, crFileCalls), `"done":"`+pending.Format(time.RFC3339Nano)+`"`)
			clock := &crTestClock{at: pending}
			calls.now = clock.now
			t.Cleanup(func() { _ = calls.close() })
			t.Cleanup(release)
			for _, call := range e.calls {
				calls.write(func(time.Time) any { return call })
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				calls.write(func(at time.Time) any {
					return crGitHubRequest{T: at.Add(-time.Millisecond), Done: at, Method: "GET", Route: crRouteCheckRuns, Status: row.status, SHA: crHeadSHA(head), Number: head, Page: 1, PerPage: 100}
				})
			}()
			t.Cleanup(func() {
				release()
				testwait.Receive(t, "the pending GitHub call row to finish", done)
			})
			testwait.Receive(t, "the in-phase GitHub call row to stall", entered)
			e.beforeSeal = func(_ *testing.T, sealer *crSealer, _ time.Time) { sealer.writers[crFileCalls] = calls }
			e.seal(t, dir)
			undecided := func(seal, dir string) {
				t.Helper()
				j := crJudged(t, dir)
				if entry := crEntryOf(t, j.Warm, crKeyRead, head); entry.Stands || entry.Final || !crExcludedBy(entry, "source "+crFileCalls) || j.Verdict != "INVALID" {
					t.Errorf("verdict %s and entry %+v from the %s seal; the row it holds as pending may be a harness-made error on this head, so the missed deadline is not judged", j.Verdict, entry, seal)
				}
			}
			undecided("W", dir)
			clock.set(w.Add(31 * time.Second))
			release()
			testwait.Receive(t, "the pending GitHub call row to flush", done)
			killed := t.TempDir()
			if err := os.CopyFS(killed, os.DirFS(dir)); err != nil {
				t.Fatal(err)
			}
			if _, err := crSealFinal(killed, exit); err != nil {
				t.Fatal(err)
			}
			undecided("final", killed)
			sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileCalls: calls})
			if err != nil {
				t.Fatal(err)
			}
			recovery, err := crSealAt(sealer, crSealKindExit, exit, e.tick(dir, exit), "")
			if err != nil {
				t.Fatal(err)
			}
			if src := recovery.source(crFileCalls); src.Stalled || src.Error != "" {
				t.Fatalf("exit source %+v; want the real writer recovered", src)
			}
			after := crJudged(t, dir)
			stands := row.want == "FIXED_FAIL"
			if entry := crEntryOf(t, after.Warm, crKeyRead, head); entry.Stands != stands || entry.Final != stands ||
				(len(entry.Excluded) == 0) != stands || crExcludedBy(entry, "GitHub 500") == stands {
				t.Errorf("recovered entry %+v; the live exit seal holds the row of status %d, so the missed deadline stands: %t", entry, row.status, stands)
			}
			crRequireVerdict(t, after, row.want)
		})
	}
}

func TestCIRequestedAGitHubCallStalledAfterWLeavesTheWarmFailureFinal(t *testing.T) {
	t.Parallel()
	const head = 1_000_128
	e := crSmallEvidence("fixed")
	w := e.run.WarmEnd
	stalled, tick := w.Add(5*time.Second), w.Add(40*time.Second)
	e.sent(head, crKindWithheld, e.run.MeasuredEnd.Add(-time.Minute), &e.arrivals)
	e.readAnswered(head, w.Add(-crAnswerBound-20*time.Second), w.Add(time.Minute), crDispatchB)
	e.until = w
	dir := e.sealed(t)
	clock := &crTestClock{at: w}
	calls := crRewritten(t, filepath.Join(dir, crFileCalls), clock.now)
	clock.set(stalled)
	calls.event()
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileCalls: calls})
	if err != nil {
		t.Fatal(err)
	}
	sealer.now = func() time.Time { return tick.Add(crCatchUpBound + time.Millisecond) }
	seal, err := crSealAt(sealer, crSealKindTick, tick, e.tick(dir, tick), "")
	if err != nil {
		t.Fatal(err)
	}
	if src := seal.source(crFileCalls); !src.Stalled || !src.Failed.Equal(stalled) {
		t.Fatalf("tick source %+v; want a call row stamped %s, after W, still pending", src, stalled)
	}
	stands := func(seal string) {
		t.Helper()
		j := crJudged(t, dir)
		if entry := crEntryOf(t, j.Warm, crKeyRead, head); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
			t.Errorf("warm entry %+v from the %s seal; the calls through W are whole, so a row pending after W reopens nothing", entry, seal)
		}
		crRequireVerdict(t, j, "FIXED_FAIL")
	}
	stands("tick")
	if _, err := crSealFinal(dir, tick.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	stands("final")
}

func TestCIRequestedAVerifyHorizonFollowsItsNativeClaimAcrossARecoveredRewrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		claim string
		late  bool
		want  string
	}{
		{name: "same_claim", claim: "original", want: "FIXED_FAIL"},
		{name: "same_claim_recovered_late_answer", claim: "original", late: true, want: "FIXED_FAIL"},
		{name: "regenerated_claim_same_episode", claim: "replacement", want: "INVALID"},
		{name: "unknown_claim_rewrite", want: "INVALID"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const head = 1_000_127
			e := crSmallEvidence("fixed")
			w := e.run.WarmEnd
			e.kv = slices.DeleteFunc(e.kv, func(entry crKVEntry) bool { return entry.T.After(w.Add(-26 * time.Minute)) })
			e.rev = 0
			for _, entry := range e.kv {
				e.rev = max(e.rev, entry.Rev)
			}
			first := e.request(head, w.Add(-crAnswerBound-20*time.Second))
			e.kv[len(e.kv)-1].Value = json.RawMessage(`{"generation":1,"claim_id":"original"}`)
			rewrite := e.rewrite(head, 1, w.Add(-10*time.Second))
			if row.claim != "" {
				e.kv[len(e.kv)-1].Value = crMarshal(t, map[string]any{"generation": 1, "claim_id": row.claim})
			}
			if row.late {
				e.answer(head, rewrite, w.Add(-5*time.Second))
			}
			e.record(head+1, w.Add(-time.Second))
			e.until = w
			dir := e.write(t)
			kv, entered, release := crStalledWriter(t, filepath.Join(dir, crFileKV), `"rev":`+strconv.FormatUint(rewrite, 10)+`,`)
			clock := &crTestClock{at: w.Add(-time.Second)}
			kv.now = clock.now
			t.Cleanup(func() { _ = kv.close() })
			fed, _ := e.sorted()
			observer := crKVFed(t, e.rev, kv, nil, fed)
			t.Cleanup(release)
			testwait.Receive(t, "the same-episode verify rewrite to stall", entered)
			e.warmObservers[0] = observer.snapshot(w, time.Now().Add(time.Second), false)
			e.beforeSeal = func(_ *testing.T, sealer *crSealer, _ time.Time) { sealer.writers[crFileKV] = kv }
			e.seal(t, dir)
			before := crJudged(t, dir)
			earlier := crEntryOf(t, before.Warm, crKeyVerify, head)
			if !earlier.Stands || !earlier.Final || len(earlier.Excluded) != 0 {
				t.Fatalf("W entry %+v; want the original claim's independently proved W-20s deadline", earlier)
			}
			clock.set(w.Add(31 * time.Second))
			release()
			crWritten(t, observer, e.rev)
			if _, err := crSealFinal(dir, w.Add(40*time.Second)); err != nil {
				t.Fatal(err)
			}
			after := crJudged(t, dir)
			entry := crEntryOf(t, after.Warm, crKeyVerify, head)
			if entry.Episode != 1 || !entry.Written.Equal(earlier.Written) || !entry.Fails || !entry.PastBound || len(entry.Excluded) != 0 {
				t.Fatalf("recovered entry %+v; want the same grouped episode and first write with current failure classification", entry)
			}
			episode := after.Warm.Verify[slices.IndexFunc(after.Warm.Verify, func(ep *crVerifyEpisode) bool { return ep.Head == crFixtureKey(head) })]
			if len(episode.Requests) != 2 || episode.Requests[0].Rev != first || episode.Requests[1].Rev != rewrite {
				t.Fatalf("recovered native episode %+v; want first revision %d and newer revision %d", episode, first, rewrite)
			}
			if row.late && (entry.Outcome != "late_answer" || !entry.AnsweredAt.Equal(w.Add(-5*time.Second))) {
				t.Errorf("recovered late answer %+v; keep its current late classification and nonzero answer timestamp", entry)
			}
			stands := row.claim == "original"
			if entry.Stands != stands || entry.Final != stands {
				t.Errorf("recovered entry %+v; native claim %q may inherit original claim's horizon: %t", entry, row.claim, stands)
			}
			crRequireVerdict(t, before, "FIXED_FAIL")
			crRequireVerdict(t, after, row.want)
		})
	}
}
