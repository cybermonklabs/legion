package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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
	for i := range e.run.WarmObservers {
		o := &e.run.WarmObservers[i]
		if o.Stream == stream {
			o.CaughtUp, o.Missed, o.CaughtUpAt = false, true, time.Time{}
		}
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
		e.coldPrepared[i].Scheduled = e.run.Retained.Add(time.Duration(i) * e.run.Timing.ColdPreparationStep)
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
	e.run.NotificationObserver.Errors = []string{crTimeText(e.run.WarmEnd.Add(time.Second)) + " consume: planted after W"}
	j := e.judge(t)
	crRequireVerdict(t, j, "FIXED_FAIL", "cold phase INVALID: observer notifications recorded gaps=0")
	crRequirePhase(t, j.Warm, "FAIL")
	if entry := crEntryOf(t, j.Warm, crKeyVerify, n); entry.Outcome != "open_at_end" || !entry.Final {
		t.Errorf("warm entry %+v; an observer error after W leaves its open_at_end failure at W final", entry)
	}
}

func TestCIRequestedTheColdVerdictJudgesUnexpectedExitsUpToO(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 20
	for _, row := range []struct {
		name    string
		exit    time.Duration
		verdict string
		valid   bool
	}{
		{"an exit just after O stays out of the cold verdict", time.Second, "FIXED_FAIL", true},
		{"an exit before O makes the arm INVALID", -time.Minute, "INVALID", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crValidEvidence("fixed")
			o := e.run.ObservationEnd
			e.request(n, o.Add(-2*time.Minute))
			replacement := e.process(t, crDispatchC)
			replacement.Exited, replacement.Exit, replacement.Unexpected = o.Add(row.exit), "exit status 2", true
			j := e.judge(t)
			if row.valid {
				crRequireVerdict(t, j, row.verdict)
				if len(j.Invalid) != 0 || len(j.Warm.Invalid) != 0 || len(j.Cold.Invalid) != 0 {
					t.Errorf("arm reasons %q, warm reasons %q, cold reasons %q; an exit after O is no evidence of the appended phase, so the arm stays valid", j.Invalid, j.Warm.Invalid, j.Cold.Invalid)
				}
			} else {
				crRequireVerdict(t, j, row.verdict, "cold phase INVALID: early child exit: "+crDispatchC)
			}
			if entry := crEntryOf(t, j.Cold, crKeyVerify, n); entry.Outcome != "open_at_end" || entry.Final != row.valid || entry.Stands {
				t.Errorf("appended entry %+v; an open_at_end at O is final only in a valid arm (valid %t)", entry, row.valid)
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
	for i := range e.run.WarmObservers {
		if o := &e.run.WarmObservers[i]; o.Stream == crKVStream {
			o.Error, o.Missed, o.CaughtUp, o.CaughtUpAt = "read the target: planted", true, false, time.Time{}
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
		{"a target first reached just past W + 30 s", func(e *crEvidence) {
			e.run.WarmObservers[0].CaughtUpAt = e.run.WarmEnd.Add(crCatchUpBound + time.Nanosecond)
		}, "INVALID", "warm phase INVALID: observer " + crKVStream + " did not write every message"},
		{"a target reached at W + 30 s", func(e *crEvidence) {
			e.run.WarmObservers[0].CaughtUpAt = e.run.WarmEnd.Add(crCatchUpBound)
		}, "FIXED_PASS", ""},
		{"a target first reached just past O + 30 s", func(e *crEvidence) {
			e.run.ColdObservers[1].CaughtUpAt = e.run.ObservationEnd.Add(crCatchUpBound + time.Nanosecond)
		}, "INVALID", "cold phase INVALID: observer notifications did not write every message"},
		{"an arm that reached O with no catch-up recorded there", func(e *crEvidence) { e.run.ColdObservers = nil },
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
			e.run.Completed, e.run.ObservationEnd, e.run.Ended = false, time.Time{}, end
			e.run.Errors = append(e.run.Errors, "context canceled")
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
			dir := e.sealed(t)
			view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
			if err != nil {
				t.Fatal(err)
			}
			frozen := view.Warm
			kept := t.TempDir()
			if err := os.CopyFS(filepath.Join(kept, crWarmDir), os.DirFS(filepath.Join(dir, crWarmDir))); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{crWarmArchive, crWarmDigest} {
				raw, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(kept, name), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			run := e.run
			run.Completed, run.ObservationEnd, run.Ended = false, time.Time{}, run.Retained.Add(5*time.Minute)
			run.Cold, run.Replacement, run.NoDispatch, run.ColdTrafficEnd, run.Identities.Cold = crColdRecord{}, crReplacementRecord{}, crInterval{}, time.Time{}, [2]int{}
			run.Processes = slices.DeleteFunc(slices.Clone(run.Processes), func(p crProcessRecord) bool { return p.Name == crDispatchC })
			if err := crWriteJSON(filepath.Join(kept, "run.json"), run); err != nil {
				t.Fatal(err)
			}
			j, err := crJudgeRun(kept)
			if err != nil {
				t.Fatal(err)
			}
			crRequireVerdict(t, j, row.verdict, "the appended evidence is missing")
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
	t.Run("the manifest names each file's cutoff, observer target, size and digest", func(t *testing.T) {
		t.Parallel()
		e := failing()
		dir := e.sealed(t)
		var manifest []crManifestFile
		if err := readJSONFile(filepath.Join(dir, crWarmDir, "manifest.json"), &manifest); err != nil {
			t.Fatal(err)
		}
		for _, m := range manifest {
			raw, err := os.ReadFile(filepath.Join(dir, crWarmDir, m.File))
			if err != nil || int64(len(raw)) != m.Size || sha256Hex(raw) != m.SHA256 || !m.Cutoff.Equal(e.run.WarmEnd) {
				t.Errorf("manifest entry %+v does not describe warm/%s (%d bytes, read error %v)", m, m.File, len(raw), err)
			}
			if m.File == "kv.jsonl" && m.ObserverTarget != e.run.WarmObservers[0].TargetSeq {
				t.Errorf("kv.jsonl names observer target %d, want the KV target %d fixed at W", m.ObserverTarget, e.run.WarmObservers[0].TargetSeq)
			}
		}
		if len(manifest) < 14 {
			t.Errorf("the manifest names %d files, want every cut evidence file, run.json, summary.json and census.json", len(manifest))
		}
		archive, err := os.ReadFile(filepath.Join(dir, crWarmArchive))
		if err != nil {
			t.Fatal(err)
		}
		digest, err := os.ReadFile(filepath.Join(dir, crWarmDigest))
		if err != nil || sha256Hex(archive) != e.run.WarmCensus.SHA256 || string(digest) != e.run.WarmCensus.SHA256+"  "+crWarmArchive+"\n" {
			t.Errorf("archive sha256 %s, recorded %s, digest file %q (%v)", sha256Hex(archive), e.run.WarmCensus.SHA256, digest, err)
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

func TestCIRequestedUndecodableAppendedEvidenceLeavesTheWarmVerdictToTheArchive(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"kv.jsonl", "cold-arrivals.jsonl"} {
		t.Run("a truncated last line in "+file, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			late := e.run.T0.Add(30 * time.Minute)
			e.answer(1_000_048, e.request(1_000_048, late), late.Add(11*time.Minute))
			dir := e.sealed(t)
			crCutLastLine(t, filepath.Join(dir, file))
			j, err := crJudgeRun(dir)
			if err != nil {
				t.Fatalf("judge: %v; a Job killed mid-write still gets the warm verdict of its archive", err)
			}
			crRequireVerdict(t, j, "FIXED_FAIL", "cold phase INVALID: the appended evidence cannot be decoded")
			crRequirePhase(t, j.Warm, "FAIL")
			crRequirePhase(t, j.Cold, "INVALID")
		})
	}
}

func TestCIRequestedADamagedAppendedFileKeepsEachColdFailureWhoseOwnEvidenceIsIntact(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 21
	for _, row := range []struct {
		file          string
		judged        bool
		verdict, cold string
	}{
		{"cold-arrivals.jsonl", true, "FIXED_FAIL", "FAIL"},
		{"kv.jsonl", false, "INVALID", "INVALID"},
	} {
		t.Run("a truncated last line in "+row.file, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			at := e.run.Cold.SignalAt.Add(3 * time.Minute)
			e.answer(n, e.request(n, at), at.Add(11*time.Minute))
			dir := e.sealed(t)
			crCutLastLine(t, filepath.Join(dir, row.file))
			j, err := crJudgeRun(dir)
			if err != nil {
				t.Fatal(err)
			}
			crRequireVerdict(t, j, row.verdict, "cold phase "+row.cold+": the appended evidence cannot be decoded")
			entry := crEntryOf(t, j.Cold, crKeyVerify, n)
			switch {
			case row.judged && (!entry.Stands || !entry.Final):
				t.Errorf("appended entry %+v; a failure whose own evidence is intact stands beside a damaged %s", entry, row.file)
			case !row.judged && (entry.Final || len(entry.Excluded) == 0):
				t.Errorf("appended entry %+v; a failure read from a damaged %s is not judged", entry, row.file)
			}
		})
	}
}

func TestCIRequestedDamageBeyondTheColdCutLeavesTheColdCensusWhole(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 23
	for _, row := range []struct {
		name, file string
		plant      func(e *crEvidence)
	}{
		{"a complete row past O's cut, then a damaged row", "kv.jsonl", func(e *crEvidence) { e.record(n, e.run.ObservationEnd.Add(time.Minute)) }},
		{"a complete row past O's cut, then a damaged row", "github-requests.jsonl", func(e *crEvidence) {
			at := e.run.ObservationEnd.Add(time.Minute)
			e.calls = append(e.calls, crGitHubRequest{T: at, Done: at.Add(700 * time.Millisecond), Method: "GET", Route: crRouteCheckRuns, Status: 200,
				Auth: "token", SHA: crHeadSHA(n), Number: n, Page: 1, PerPage: 100, Objects: 1, Total: 1})
		}},
		{"the cut's own target, then a damaged first row after it", "kv.jsonl", nil},
		{"the cut's own target, then a damaged first row after it", "notifications.jsonl", nil},
	} {
		t.Run(row.name+" in "+row.file, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			at := e.run.Cold.SignalAt.Add(3 * time.Minute)
			e.answer(n, e.request(n, at), at.Add(11*time.Minute))
			if row.plant != nil {
				row.plant(e)
			} else {
				stream := crKVStream
				if row.file == "notifications.jsonl" {
					stream = "notifications"
				}
				if last := e.lastWritten(stream, time.Time{}); e.lastWritten(stream, e.run.ObservationEnd) != last {
					t.Fatalf("%s holds rows after O; the row needs its last complete row, %d, to be O's target", row.file, last)
				}
			}
			dir := e.sealed(t)
			crAppendCutLine(t, filepath.Join(dir, row.file))
			j, err := crJudgeRun(dir)
			if err != nil {
				t.Fatal(err)
			}
			crRequireVerdict(t, j, "FIXED_FAIL")
			if slices.ContainsFunc(j.Reasons, func(r string) bool { return strings.Contains(r, "the appended evidence cannot be decoded") }) {
				t.Errorf("reasons %q; a line damaged after the file's complete rows reach O's cut is no appended evidence, so it makes nothing INVALID", j.Reasons)
			}
			if entry := crEntryOf(t, j.Cold, crKeyVerify, n); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
				t.Errorf("appended entry %+v; damage beyond O's cut leaves the failure judged, standing and final", entry)
			}
		})
	}
}

func TestCIRequestedARequestDependsOnlyOnTheFilesItsOutcomeIsReadFrom(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 24
	unanswered := func(e *crEvidence) {
		k := e.run.Cold.SignalAt
		e.sent(n, crKindWithheld, k.Add(time.Minute), &e.coldArrivals)
		e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: k.Add(12 * time.Minute), Op: "put", Kind: crKeyRead, Key: "read." + crFixtureKey(n)})
	}
	late := func(e *crEvidence) {
		k := e.run.Cold.SignalAt
		e.sent(n, crKindWithheld, k.Add(time.Minute), &e.coldArrivals)
		e.readAnswered(n, k.Add(12*time.Minute), k.Add(23*time.Minute), crDispatchC)
	}
	for _, row := range []struct {
		name   string
		plant  func(e *crEvidence)
		file   string
		judged bool
	}{
		{"an unanswered read beside a damaged log of the live Dispatch", unanswered, "logs/" + crDispatchC + ".log", true},
		{"an unanswered read beside a damaged github-heads.jsonl", unanswered, "github-heads.jsonl", true},
		{"a read the replacement answered late beside a damaged log of the process killed at minute 60", late, "logs/" + crDispatchA + ".log", true},
		{"a read the replacement answered late beside its own damaged log", late, "logs/" + crDispatchC + ".log", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			row.plant(e)
			dir := e.sealed(t)
			crAppendCutLine(t, filepath.Join(dir, row.file))
			j, err := crJudgeRun(dir)
			if err != nil {
				t.Fatal(err)
			}
			verdict, cold := "INVALID", "INVALID"
			if row.judged {
				verdict, cold = "FIXED_FAIL", "FAIL"
			}
			crRequireVerdict(t, j, verdict, "cold phase "+cold+": the appended evidence cannot be decoded")
			entry := crEntryOf(t, j.Cold, crKeyRead, n)
			switch {
			case row.judged && (!entry.Stands || !entry.Final || len(entry.Excluded) != 0):
				t.Errorf("appended read %+v; %s decides nothing of its outcome, so its failure stands", entry, row.file)
			case !row.judged && (entry.Final || len(entry.Excluded) == 0):
				t.Errorf("appended read %+v; its outcome is read from %s, so it is not judged", entry, row.file)
			}
		})
	}
}

func TestCIRequestedTheWarmFallbackJudgesEachFileAgainstWsCut(t *testing.T) {
	t.Parallel()
	const n = 1_000_054
	for _, row := range []struct {
		name    string
		afterW  bool
		verdict string
	}{
		{"a kv.jsonl whose rows reach W before a damaged row", true, "FIXED_FAIL"},
		{"a kv.jsonl damaged before W's cut", false, "INVALID"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			late := e.run.T0.Add(30 * time.Minute)
			e.answer(n, e.request(n, late), late.Add(11*time.Minute))
			if row.afterW {
				const cold = crColdArrivalBase + 25
				at := e.run.Cold.SignalAt.Add(3 * time.Minute)
				e.answer(cold, e.request(cold, at), at.Add(2*time.Second))
			}
			dir := e.sealed(t)
			if err := os.Remove(filepath.Join(dir, crWarmArchive)); err != nil {
				t.Fatal(err)
			}
			crCutLastLine(t, filepath.Join(dir, "kv.jsonl"))
			j, err := crJudgeRun(dir)
			if err != nil {
				t.Fatal(err)
			}
			crRequireVerdict(t, j, row.verdict)
			damaged := slices.ContainsFunc(j.Warm.Invalid, func(r string) bool { return strings.Contains(r, "the warm evidence cannot be decoded") })
			entry := crEntryOf(t, j.Warm, crKeyVerify, n)
			switch {
			case row.afterW && (damaged || !entry.Stands || !entry.Final):
				t.Errorf("warm entry %+v, warm reasons %q; damage past W's cut leaves the in-memory warm failure standing and adds no warm reason", entry, j.Warm.Invalid)
			case !row.afterW && (!damaged || entry.Final || len(entry.Excluded) == 0):
				t.Errorf("warm entry %+v, warm reasons %q; damage within W's cut makes the warm phase INVALID and leaves the request read from it unjudged", entry, j.Warm.Invalid)
			}
		})
	}
}

func crCutLastLine(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.TrimSuffix(b, []byte("\n"))
	start := bytes.LastIndexByte(body, '\n') + 1
	if err := os.WriteFile(path, body[:start+(len(body)-start)/2], 0o600); err != nil {
		t.Fatal(err)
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
	supervisor, err := newCrSupervisor(t.TempDir())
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
	err = crColdSignal(context.Background(), crLeaseSample{T: time.Now().UTC()}, survivor, &record, func(at time.Time) {
		k = at
		steps = append(steps, "cold traffic")
	}, func() (*crChild, error) {
		steps = append(steps, "replacement")
		return supervisor.start(crDispatchC, "/bin/sleep", nil, false, "60")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(steps, []string{"cold traffic", "replacement"}) || k.IsZero() || !k.Equal(record.Cold.SignalAt) {
		t.Errorf("steps %q with the cold traffic starting at %s and the signal at %s; the cold traffic starts at K, before the exit is confirmed and the replacement starts", steps, k, record.Cold.SignalAt)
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
