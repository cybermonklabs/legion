package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCIRequestedJudgeRejectsStaleAndForeignAnswers(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	head := crOwner + "." + crRepo + ".pr42." + crHeadSHA(42)
	const stream int64 = 123456
	const episode uint64 = 7
	kv := []crKVEntry{
		{Rev: 10, T: at, Kind: crKeyVerify, Key: "verify." + head, Op: "put", Generation: episode},
		{Rev: 20, T: at.Add(2 * time.Minute), Kind: crKeyVerify, Key: "verify." + head, Op: "put", Generation: episode},
		{Rev: 21, T: at.Add(130 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: &crRecordSummary{VerifiedRev: 10, VerifiedStream: stream, ClaimGeneration: episode}},
		{Rev: 22, T: at.Add(140 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: &crRecordSummary{VerifiedRev: 20, VerifiedStream: stream + 1, ClaimGeneration: episode}},
		{Rev: 23, T: at.Add(150 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: &crRecordSummary{VerifiedRev: 21, VerifiedStream: stream, ClaimGeneration: episode + 1}},
		{Rev: 24, T: at.Add(160 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: &crRecordSummary{VerifiedRev: 22, VerifiedStream: stream, ClaimGeneration: episode}},
	}
	logs := []crLogLine{{T: at.Add(161 * time.Second), Message: "checks settlement published", Fields: map[string]string{
		"owner": crOwner, "repo": crRepo, "number": "42", "sha": crHeadSHA(42), "generation": "7", "verify_request": "20",
	}}}
	notes := []crNotification{{T: at.Add(161 * time.Second), DedupeKey: "github.checks." + crOwner + "/" + crRepo + ".pr.42." + crHeadSHA(42) + ".g7"}}
	episodes, problems := crBuildEpisodes(kv, stream, logs, notes, time.Time{}, at.Add(20*time.Minute))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	if len(episodes) != 1 {
		t.Fatalf("episodes=%d, want 1", len(episodes))
	}
	e := episodes[0]
	if e.Outcome != "settled" || !e.AcceptedAt.Equal(at.Add(160*time.Second)) {
		t.Fatalf("outcome=%s accepted=%s", e.Outcome, e.AcceptedAt)
	}
	if len(e.Stamps) != 4 {
		t.Fatalf("stamps=%d, want 4", len(e.Stamps))
	}
	for i, stamp := range e.Stamps {
		if stamp.Accepted != (i == 3) {
			t.Fatalf("stamp %d accepted=%t; only the last current-stream/current-claim stamp answers", i, stamp.Accepted)
		}
	}
}

func TestCIRequestedJudgeProtocolBoundaries(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	kill := t0.Add(time.Hour + 250*time.Millisecond)
	end := t0.Add(2 * time.Hour)
	for _, row := range []struct {
		offset time.Duration
		want   string
	}{
		{-time.Nanosecond, "preparation"}, {0, "first-10m"}, {10*time.Minute - time.Nanosecond, "first-10m"},
		{10 * time.Minute, "rest-first-hour"}, {time.Hour, "rest-first-hour"}, {kill.Sub(t0), "10m-after-kill"},
		{kill.Sub(t0) + 10*time.Minute, "rest-second-hour"}, {2 * time.Hour, "drain"},
	} {
		if got := crWindow(t0.Add(row.offset), t0, kill, end); got != row.want {
			t.Errorf("window(%s)=%s, want %s", row.offset, got, row.want)
		}
	}
	if !crWithinBound(t0, t0.Add(10*time.Minute)) {
		t.Error("an answer exactly at the ten-minute bound must count")
	}
	if crWithinBound(t0, t0.Add(10*time.Minute+time.Nanosecond)) {
		t.Error("an answer after the original bound must not count")
	}
	if crWithinBound(t0, time.Time{}) || crWithinBound(t0, t0.Add(-time.Nanosecond)) {
		t.Error("a missing or pre-request answer must not count")
	}
	history := []crHeadEvent{{T: t0, Event: "registered", SHA: "head", UnfinishedRuns: []uint64{1}}, {T: t0.Add(time.Minute), Event: "completed", SHA: "head"}}
	if crFakeSettledBy(history, "head", t0.Add(time.Minute-time.Nanosecond)) {
		t.Error("a head the fake completed after the instant must not be settled at it")
	}
	if !crFakeSettledBy(history, "head", t0.Add(time.Minute)) {
		t.Error("a head the fake completed at the instant must be settled at it")
	}
	if crFakeSettledBy(history, "unknown", end) {
		t.Error("a head the fake had not registered by the instant must not be settled at it")
	}
}

func TestCIRequestedReadRequiresObservationsBeforeDelete(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	sha := crHeadSHA(42)
	head := crOwner + "." + crRepo + ".pr42." + sha
	history := []crHeadEvent{{T: at.Add(-time.Minute), Event: "registered", SHA: sha, Runs: 1, Suites: 1, UnfinishedRuns: []uint64{1}}, {T: at, Event: "completed", SHA: sha}}
	logs := []crLogLine{{T: at.Add(10 * time.Minute), Message: "ci verify read a held head from GitHub", Fields: map[string]string{"repository": crOwner + "/" + crRepo, "pr": "42", "sha": sha, "request": "10"}}}
	var calls []crGitHubRequest
	for _, route := range []string{crRouteCheckRuns, crRouteCheckSuites, crRouteStatus} {
		calls = append(calls, crGitHubRequest{T: at.Add(time.Second), Done: at.Add(2 * time.Second), SHA: sha, Route: route, Status: 200, Page: 1, PerPage: 100, Objects: 1, Total: 1})
	}
	for _, row := range []struct {
		name       string
		recordRev  uint64
		unfinished bool
		want       string
	}{
		{"observed-before-delete", 11, false, "answered"},
		{"observed-only-after-delete", 13, false, "delete_without_matching_github_observations"},
		{"record-still-running", 11, true, "delete_without_matching_github_observations"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st := &crRecordSummary{Checks: 1, Suites: 1, AllSuccessful: true}
			if row.unfinished {
				st.UnfinishedRuns = []uint64{1}
			}
			kv := []crKVEntry{
				{Rev: 10, T: at, Kind: crKeyRead, Key: "read." + head, Op: "put"},
				{Rev: row.recordRev, T: at.Add(3 * time.Second), Kind: crKeyRecord, Key: head, Op: "put", Rec: st},
				{Rev: 12, T: at.Add(10 * time.Minute), Kind: crKeyRead, Key: "read." + head, Op: "del"},
			}
			reads := crBuildReads(kv, 123, logs, history, calls, at.Add(20*time.Minute))
			if len(reads) != 1 || reads[0].Outcome != row.want {
				t.Fatalf("reads=%+v; want outcome %s", reads, row.want)
			}
		})
	}
}

func TestCIRequestedJudgeCountsActualDistinctHeads(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	kill := t0.Add(time.Hour + 250*time.Millisecond)
	end := t0.Add(2 * time.Hour)
	run := crRunRecord{T0: t0, MeasuredEnd: end, Kill: crKillRecord{SignalAt: kill}}
	run.Options.Inputs.MinimumDistinctVerifyPerHour = 2
	windows := map[string]*crWindowSummary{}
	for _, name := range []string{"preparation", "first-10m", "rest-first-hour", "10m-after-kill", "rest-second-hour", "drain"} {
		windows[name] = &crWindowSummary{Name: name}
	}
	request := func(kind, head, op string, at time.Time) crKVEntry {
		return crKVEntry{Kind: kind, Key: kind + "." + head, Op: op, T: at}
	}
	shaA, shaB := crHeadSHA(1), crHeadSHA(2)
	a1, a2 := "owner.repo.pr1."+shaA, "owner.repo.pr2."+shaA
	aUpper, aOther := "Owner.Repo.pr3."+strings.ToUpper(shaA), "other.repo.pr1."+shaA
	b1, bUpper := "owner.repo.pr1."+shaB, "OWNER.REPO.pr1."+strings.ToUpper(shaB)
	c, d := "owner.repo.pr4."+crHeadSHA(3), "owner.repo.pr5."+crHeadSHA(4)
	readOnly, deletedOnly := "owner.repo.pr6."+crHeadSHA(6), "owner.repo.pr7."+crHeadSHA(7)
	kv := []crKVEntry{
		request(crKeyVerify, a1, "put", t0.Add(-time.Minute)),
		request(crKeyVerify, a1, "put", t0),
		request(crKeyVerify, a1, "put", t0.Add(time.Second)),
		request(crKeyVerify, a1, "del", t0.Add(2*time.Minute)),
		request(crKeyVerify, deletedOnly, "del", t0.Add(2*time.Minute)),
		request(crKeyVerify, a2, "put", t0.Add(3*time.Minute)),
		request(crKeyVerify, aUpper, "put", t0.Add(4*time.Minute)),
		request(crKeyVerify, b1, "put", t0.Add(5*time.Minute)),
		request(crKeyVerify, aOther, "put", t0.Add(6*time.Minute)),
		request(crKeyRead, a2, "put", t0.Add(7*time.Minute)),
		{Kind: crKeyRecord, Key: "owner.repo.pr8." + crHeadSHA(8), Op: "put", T: t0.Add(8 * time.Minute)},
		request(crKeyVerify, a1, "put", t0.Add(10*time.Minute)),
		request(crKeyRead, aUpper, "put", t0.Add(20*time.Minute)),
		request(crKeyRead, readOnly, "put", t0.Add(30*time.Minute)),
		request(crKeyVerify, c, "put", t0.Add(time.Hour-time.Nanosecond)),
		request(crKeyVerify, a2, "put", t0.Add(time.Hour)),
		request(crKeyVerify, a1, "put", kill),
		request(crKeyRead, b1, "put", kill.Add(time.Minute)),
		request(crKeyVerify, bUpper, "put", kill.Add(2*time.Minute)),
		request(crKeyVerify, a1, "put", kill.Add(10*time.Minute)),
		request(crKeyVerify, d, "put", end.Add(-time.Nanosecond)),
		request(crKeyVerify, c, "put", end),
		request(crKeyRead, a1, "put", end.Add(time.Minute)),
	}
	hours := crCountActualHeads(kv, &run, windows)
	wantHours := []crHourSummary{
		{Hour: 1, VerifyDistinctHeads: 4, ReadDistinctHeads: 2, MinimumVerify: 2},
		{Hour: 2, VerifyDistinctHeads: 3, ReadDistinctHeads: 1, MinimumVerify: 2},
	}
	if !slices.Equal(hours, wantHours) {
		t.Errorf("distinct actual request heads per hour: got %+v, want %+v", hours, wantHours)
	}
	for name, want := range map[string][2]int{
		"preparation":      {1, 0},
		"first-10m":        {3, 1},
		"rest-first-hour":  {2, 2},
		"10m-after-kill":   {2, 1},
		"rest-second-hour": {2, 0},
		"drain":            {1, 1},
	} {
		w := windows[name]
		if got := [2]int{w.VerifyDistinctHeads, w.ReadDistinctHeads}; got != want {
			t.Errorf("window %s: verify and read distinct heads %v, want %v", name, got, want)
		}
	}
	if crRecordKeyOf(crKeyVerify+"."+a1) == crRecordKeyOf(crKeyVerify+"."+a2) {
		t.Error("request correlation must keep the pull-request number")
	}
}

const crFixtureStream int64 = 424242

type crEvidence struct {
	run          crRunRecord
	kv           []crKVEntry
	notes        []crNotification
	history      []crHeadEvent
	calls        []crGitHubRequest
	arrivals     []crArrival
	preparation  []crArrival
	coldPrepared []crArrival
	coldArrivals []crArrival
	webhooks     []crWebhookLine
	leases       []crLeaseSample
	listener     []string
	dispatch     map[string][]string
	passes       []crReconcilePass
	rev          uint64
	kvLines      crRowLines[crKVEntry]
	noteLines    crRowLines[crNotification]
}

const crFixtureRetain = `"$RT_STORE" put "$1" "$2"`

func crValidEvidence(mode string) *crEvidence {
	return crReproducing(crAnsweredEvidence(mode))
}

func crSmallEvidence(mode string) *crEvidence {
	return crReproducing(crFilledEvidence(mode, 0, 0, 0))
}

func crEvidenceFor(mode, verdict string) *crEvidence {
	if verdict == "INVALID" {
		return crSmallEvidence(mode)
	}
	return crValidEvidence(mode)
}

func crPreflightEvidence(mode string) *crEvidence {
	e := crSmallEvidence(mode)
	e.preflight()
	return e
}

func crReproducing(e *crEvidence) *crEvidence {
	if e.run.Mode == "baseline" {
		n, at := 1_000_004, e.run.T0.Add(30*time.Minute)
		e.answer(n, e.request(n, at), at.Add(11*time.Minute))
	}
	return e
}

type crFill struct {
	mode                                string
	firstHour, secondHour, coldHalfHour int
}

var crFilled sync.Map

func crFilledEvidence(mode string, firstHour, secondHour, coldHalfHour int) *crEvidence {
	build, _ := crFilled.LoadOrStore(crFill{mode, firstHour, secondHour, coldHalfHour}, sync.OnceValue(func() *crEvidence {
		e := crBuiltEvidence(mode, firstHour, secondHour, coldHalfHour)
		kv, notes := e.sorted()
		e.kvLines, e.noteLines = crLinesOf(kv), crLinesOf(notes)
		return e
	}))
	return build.(func() *crEvidence)().clone()
}

func crAnsweredEvidence(mode string) *crEvidence {
	return crFilledEvidence(mode, 3615, 3615, 1808)
}

func (e *crEvidence) clone() *crEvidence {
	c := *e
	c.run.Processes, c.run.Errors = slices.Clone(e.run.Processes), slices.Clone(e.run.Errors)
	c.run.WarmObservers, c.run.ColdObservers = slices.Clone(e.run.WarmObservers), slices.Clone(e.run.ColdObservers)
	c.run.KVObserver.Gaps, c.run.KVObserver.Errors = slices.Clone(e.run.KVObserver.Gaps), slices.Clone(e.run.KVObserver.Errors)
	c.run.NotificationObserver.Gaps, c.run.NotificationObserver.Errors = slices.Clone(e.run.NotificationObserver.Gaps), slices.Clone(e.run.NotificationObserver.Errors)
	c.kv, c.notes, c.history, c.calls = slices.Clone(e.kv), slices.Clone(e.notes), slices.Clone(e.history), slices.Clone(e.calls)
	c.arrivals, c.preparation, c.coldPrepared, c.coldArrivals = slices.Clone(e.arrivals), slices.Clone(e.preparation), slices.Clone(e.coldPrepared), slices.Clone(e.coldArrivals)
	c.webhooks, c.leases, c.listener, c.passes = slices.Clone(e.webhooks), slices.Clone(e.leases), slices.Clone(e.listener), slices.Clone(e.passes)
	c.dispatch = map[string][]string{}
	for name, lines := range e.dispatch {
		c.dispatch[name] = slices.Clone(lines)
	}
	return &c
}

func crBuiltEvidence(mode string, firstHour, secondHour, coldHalfHour int) *crEvidence {
	t0 := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	kill := t0.Add(time.Hour + 250*time.Millisecond)
	end := t0.Add(crMeasuredDuration)
	drain := 31 * time.Minute
	w := end.Add(drain)
	f := w.Add(2 * time.Minute)
	k := f.Add(9*time.Minute + 300*time.Millisecond)
	coldEnd := k.Add(30 * time.Minute)
	o := coldEnd.Add(drain)
	const dispatchBin = "/fixture/bin/envoy-dispatch"
	inputs := crInputs{OpenHeads: 1747, UnreadHeads: 694, StampedHeads: 1053, VerifyHeadsPerHour: 3780, MinimumDistinctVerifyPerHour: 3615,
		WithheldCompleteAfter: time.Minute, PreparedHeads: 9, EmptySeededHeads: 32, FailingSeededHeads: 32, EmptyPushedPerHour: 12, FailingPushedPerHour: 12,
		InjectedFailureWindow: 90 * time.Minute}
	e := &crEvidence{dispatch: map[string][]string{}}
	e.run = crRunRecord{
		Version: crEvidenceVersion, Mode: mode, Timing: crScenarioTiming(drain, inputs.InjectedFailureWindow, false),
		Started: t0.Add(-15 * time.Minute), Ended: o.Add(time.Minute),
		Options: crOptions{Mode: mode, Drain: drain, RetainCommand: crFixtureRetain,
			Binaries: crBinaries{Dispatch: dispatchBin, Listener: "/fixture/bin/envoy-listener"}, Inputs: inputs},
		Resources:        map[string]string{"gomaxprocs": "2"},
		Schema:           crSchemaRecord{MigratedAt: t0.Add(-12 * time.Minute), Applied: 300, Newest: 20261201000000},
		Seeded:           t0.Add(-11 * time.Minute),
		KVIdentity:       crFixtureStream,
		ObserverAttached: t0.Add(-10 * time.Minute),
		PreparationStart: t0.Add(-crPrepareFirst),
		T0:               t0, MeasuredEnd: end, WarmEnd: w,
		WarmObservers: []crBoundaryObserver{
			{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", CaughtUp: true, CaughtUpAt: w.Add(40 * time.Millisecond)},
			{Stream: "notifications", Filter: crSettlementSubjects(), CaughtUp: true, CaughtUpAt: w.Add(60 * time.Millisecond)},
		},
		WarmCensus: crWarmCensus{Dir: crWarmDir, Archive: crWarmArchive,
			Retain: crRetainRecord{Command: crFixtureRetain, Started: w.Add(time.Minute), Ended: f, Exit: 0, Output: []string{"stored warm-census.tar"}}},
		Retained: f, ColdPreparationStart: f,
		Cold: crColdRecord{Scheduled: f.Add(9 * time.Minute), Sample: crLeaseSample{T: k.Add(-100 * time.Millisecond), Holder: crDispatchB, Holders: 1},
			SignalAt: k, PID: 102, Name: crDispatchB, Signal: "SIGKILL", ExitedAt: k.Add(15 * time.Millisecond), ExitWithinBound: true},
		Replacement:    crReplacementRecord{Name: crDispatchC, PID: 103, Started: k.Add(40 * time.Millisecond), Ready: k.Add(3 * time.Second), StartedWithinBound: true},
		NoDispatch:     crInterval{From: k.Add(15 * time.Millisecond), Until: k.Add(40 * time.Millisecond)},
		ColdTrafficEnd: coldEnd, ObservationEnd: o, RealElapsedSeconds: o.Sub(t0).Seconds(),
		ColdObservers: []crBoundaryObserver{
			{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", CaughtUp: true, CaughtUpAt: o.Add(40 * time.Millisecond)},
			{Stream: "notifications", Filter: crSettlementSubjects(), CaughtUp: true, CaughtUpAt: o.Add(60 * time.Millisecond)},
		},
		Identities: crIdentities{WarmPreparation: [2]int{695, 703}, Warm: [2]int{crWarmArrivalBase, crWarmArrivalBase + 99_999},
			ColdPreparation: [2]int{crColdPreparationBase, crColdPreparationBase + 8}, Cold: [2]int{crColdArrivalBase, crColdArrivalBase + 99_999}},
		Kill: crKillRecord{Scheduled: t0.Add(time.Hour), Sample: crLeaseSample{T: kill.Add(-100 * time.Millisecond), Holder: crDispatchA, Holders: 1},
			SignalAt: kill, PID: 101, Name: crDispatchA, Signal: "SIGKILL", ExitedAt: kill.Add(10 * time.Millisecond), ExitWithinBound: true,
			Takeover: crLeaseSample{T: kill.Add(30 * time.Second), Holder: crDispatchB, Holders: 1}},
		KVObserver:           crObserverRecord{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", CaughtUp: true},
		NotificationObserver: crObserverRecord{Stream: "notifications", Filter: crSettlementSubjects(), CaughtUp: true},
		Processes: []crProcessRecord{
			{Name: "postgres", PID: 90, Binary: "/fixture/bin/postgres", Started: t0.Add(-13 * time.Minute)},
			{Name: "nats", PID: 91, Binary: "/fixture/bin/nats-server", Started: t0.Add(-11 * time.Minute)},
			{Name: "listener", PID: 92, Binary: "/fixture/bin/envoy-listener", Started: t0.Add(-11 * time.Minute)},
			{Name: crDispatchA, PID: 101, Binary: dispatchBin, Started: t0.Add(2 * time.Millisecond), Exited: kill.Add(10 * time.Millisecond), Exit: "signal: killed"},
			{Name: crDispatchB, PID: 102, Binary: dispatchBin, Started: t0.Add(4 * time.Millisecond), Exited: k.Add(15 * time.Millisecond), Exit: "signal: killed"},
			{Name: crDispatchC, PID: 103, Binary: dispatchBin, Started: k.Add(40 * time.Millisecond), Exited: o.Add(20 * time.Second), Exit: "signal: terminated"},
		},
		Completed: true,
	}
	e.leases = []crLeaseSample{{T: t0.Add(-10 * time.Minute)}, {T: t0.Add(5 * time.Second), Holder: crDispatchA, Holders: 1}, {T: kill.Add(30 * time.Second), Holder: crDispatchB, Holders: 1}}
	e.listenerLog(t0.Add(-11*time.Minute), crListenerGuardOn, "verify_via_dispatch", true)
	for _, name := range []string{crDispatchA, crDispatchB} {
		e.dispatchLog(name, t0.Add(time.Second), crVerifyWatchWarmUp, "bucket", "envoy_ci_state", "outcome", "completed")
	}
	e.dispatchLog(crDispatchC, k.Add(time.Second), crVerifyWatchWarmUp, "bucket", "envoy_ci_state", "outcome", "completed")
	pass := func(process string, at time.Time) {
		e.passes = append(e.passes, crReconcilePass{T: at, Duration: 5 * time.Minute, Process: process, HeadsUnread: 5, Heads: 5, HeadsFailed: 1, HeadsWaiting: 2, HeadsHeld: 3})
	}
	for at := t0.Add(30 * time.Second); at.Before(k); at = at.Add(5 * time.Minute) {
		process := crDispatchA
		if !at.Before(kill) {
			process = crDispatchB
		}
		pass(process, at)
	}
	for at := k.Add(5*time.Minute + 4*time.Second); at.Before(o); at = at.Add(5 * time.Minute) {
		pass(crDispatchC, at)
	}
	settle := func(n int, at time.Time) { e.answer(n, e.request(n, at), at.Add(2*time.Second)) }
	const empty, failing, prepared = 3, 5, 701
	for _, n := range []int{empty, failing} {
		kind := crKindEmpty
		if n == failing {
			kind = crKindFailing
		}
		e.history = append(e.history, crHeadEvent{T: e.run.Seeded, Event: "registered", Kind: string(kind), Number: n, SHA: crHeadSHA(n)})
	}
	for i := range 9 {
		e.sent(695+i, crKindPrepared, t0.Add(-crPrepareFirst+time.Duration(i)*time.Minute), &e.preparation)
	}
	e.read(prepared, t0.Add(time.Minute), crDispatchA)
	settle(1_000_001, t0.Add(2*time.Minute))
	e.calls = append(e.calls, crGitHubRequest{T: t0.Add(3 * time.Minute), Done: t0.Add(3*time.Minute + 700*time.Millisecond), Method: "GET",
		Route: crRouteCheckRuns, Status: 502, DelayMs: 688, Injected: true, Auth: "token", SHA: crHeadSHA(failing), Number: failing, Note: "injected 502"})
	e.sent(1_000_002, crKindWithheld, t0.Add(10*time.Minute), &e.arrivals)
	e.read(1_000_002, t0.Add(21*time.Minute), crDispatchA)
	settle(1_000_003, t0.Add(25*time.Minute))
	e.sent(1_000_005, crKindWithheld, kill.Add(-4*time.Minute), &e.arrivals)
	e.read(1_000_005, kill.Add(7*time.Minute), crDispatchB)
	settle(1_000_006, kill.Add(8*time.Minute))
	for i := range 9 {
		e.sent(crColdPreparationBase+i, crKindPrepared, f.Add(time.Duration(i)*time.Minute), &e.coldPrepared)
	}
	e.read(crColdPreparationBase, k.Add(time.Minute), crDispatchC)
	settle(crColdArrivalBase+1, k.Add(2*time.Minute))
	e.fill(t0, t0.Add(time.Hour), t0.Add(time.Minute), 1_010_000, firstHour, false)
	e.fill(t0.Add(time.Hour), end, t0.Add(61*time.Minute), 1_020_000, secondHour, false)
	e.fill(k, coldEnd, k.Add(10*time.Minute), crColdArrivalBase+10_000, coldHalfHour, true)
	return e
}

func (e *crEvidence) fill(from, before, start time.Time, base, want int, cold bool) {
	coldSHA := map[string]bool{}
	for _, a := range e.coldArrivals {
		coldSHA[a.SHA] = true
	}
	heads := map[string]bool{}
	for _, x := range e.kv {
		sha := crHeadSHAFromKey(x.Key)
		if x.Op == "put" && x.Kind == crKeyVerify && !x.T.Before(from) && x.T.Before(before) && (!cold || coldSHA[sha]) {
			heads[sha] = true
		}
	}
	missing := want - len(heads)
	if missing <= 0 {
		return
	}
	step := before.Sub(start) / time.Duration(missing+1)
	for i := range missing {
		n, at := base+i, start.Add(time.Duration(i+1)*step+7*time.Millisecond)
		if cold {
			sent := at.Add(-time.Minute)
			e.coldArrivals = append(e.coldArrivals, crArrival{Scheduled: sent, Started: sent, Finished: sent.Add(30 * time.Millisecond), Number: n, SHA: crHeadSHA(n), Kind: string(crKindSettled)})
		}
		request := e.next()
		e.kv = append(e.kv, crKVEntry{Rev: request, T: at, Op: "put", Kind: crKeyVerify, Key: "verify." + crFixtureKey(n), Generation: 1})
		e.answer(n, request, at.Add(2*time.Second))
	}
}

func crFixtureKey(n int) string {
	return crOwner + "." + crRepo + ".pr" + strconv.Itoa(n) + "." + crHeadSHA(n)
}

func (e *crEvidence) next() uint64 {
	e.rev++
	return e.rev
}

func (e *crEvidence) sent(n int, kind crHeadKind, at time.Time, arrivals *[]crArrival) {
	sha := crHeadSHA(n)
	registered := crHeadEvent{T: at, Event: "registered", Kind: string(kind), Number: n, SHA: sha, Runs: 1, Suites: 1}
	if kind.withheld() {
		registered.UnfinishedRuns, registered.UnfinishedSuites = []uint64{uint64(n)*10000 + 1}, []uint64{uint64(n)*100 + 1}
	}
	e.history = append(e.history, registered)
	*arrivals = append(*arrivals, crArrival{Scheduled: at, Started: at.Add(time.Millisecond), Finished: at.Add(30 * time.Millisecond), Number: n, SHA: sha, Kind: string(kind)})
	e.webhooks = append(e.webhooks, crWebhookLine{T: at.Add(2 * time.Millisecond), Done: at.Add(12 * time.Millisecond), Delivery: "ci-requested-" + sha + "-0", SHA: sha, Event: "check_run", Status: 200})
	if kind.withheld() {
		e.history = append(e.history, crHeadEvent{T: at.Add(time.Minute), Event: "completed", Kind: string(kind), Number: n, SHA: sha})
	}
}

func (e *crEvidence) request(n int, at time.Time) uint64 {
	sent, arrivals := at.Add(-time.Minute), &e.arrivals
	switch {
	case at.After(e.run.WarmEnd):
		arrivals = &e.coldArrivals
		if last := e.run.ColdTrafficEnd.Add(-time.Second); sent.After(last) {
			sent = last
		}
		if sent.Before(e.run.Cold.SignalAt) {
			sent = e.run.Cold.SignalAt
		}
	case !sent.Before(e.run.MeasuredEnd):
		sent = e.run.MeasuredEnd.Add(-time.Second)
	}
	e.sent(n, crKindSettled, sent, arrivals)
	request := e.next()
	e.kv = append(e.kv, crKVEntry{Rev: request, T: at, Op: "put", Kind: crKeyVerify, Key: "verify." + crFixtureKey(n), Generation: 1})
	return request
}

func (e *crEvidence) answer(n int, request uint64, at time.Time) {
	e.answerEpisode(n, request, 1, at)
}

func (e *crEvidence) answerEpisode(n int, request, episode uint64, at time.Time) {
	head, sha := crFixtureKey(n), crHeadSHA(n)
	e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: at, Op: "put", Kind: crKeyRecord, Key: head,
		Rec: &crRecordSummary{VerifiedRev: request, VerifiedStream: crFixtureStream, ClaimGeneration: episode, Checks: 1, Suites: 1, AllSuccessful: true}})
	e.listenerLog(at.Add(time.Second), "checks settlement published", "owner", crOwner, "repo", crRepo, "number", strconv.Itoa(n), "sha", sha, "generation", episode, "verify_request", request)
	e.notes = append(e.notes, crNotification{Seq: uint64(len(e.notes) + 1), T: at.Add(time.Second),
		DedupeKey: fmt.Sprintf("github.checks.%s/%s.pr.%d.%s.g%d", crOwner, crRepo, n, sha, episode)})
}

func (e *crEvidence) read(n int, at time.Time, process string) {
	e.readAnswered(n, at, at.Add(5*time.Second), process)
}

func (e *crEvidence) readAnswered(n int, at, deleted time.Time, process string) {
	head, sha := crFixtureKey(n), crHeadSHA(n)
	request := e.next()
	e.kv = append(e.kv, crKVEntry{Rev: request, T: at, Op: "put", Kind: crKeyRead, Key: "read." + head})
	for i, route := range []string{crRouteCheckRuns, crRouteCheckSuites, crRouteStatus} {
		objects := 1
		if route == crRouteStatus {
			objects = 0
		}
		e.calls = append(e.calls, crGitHubRequest{T: deleted.Add(-4*time.Second + time.Duration(i)*time.Millisecond), Done: deleted.Add(-3 * time.Second), Method: "GET",
			Route: route, Status: 200, SHA: sha, Number: n, Page: 1, PerPage: 100, Objects: objects, Total: objects})
	}
	e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: deleted.Add(-2 * time.Second), Op: "put", Kind: crKeyRecord, Key: head, Rec: &crRecordSummary{Checks: 1, Suites: 1, AllSuccessful: true}})
	e.dispatchLog(process, deleted.Add(-time.Second), "ci verify read a held head from GitHub", "repository", crOwner+"/"+crRepo, "pr", n, "sha", sha, "request", request)
	e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: deleted, Op: "del", Kind: crKeyRead, Key: "read." + head})
}

func (e *crEvidence) listenerLog(at time.Time, msg string, fields ...any) {
	line := map[string]any{"time": at.Format(time.RFC3339Nano), "level": "INFO", "msg": msg}
	for i := 0; i+1 < len(fields); i += 2 {
		line[fields[i].(string)] = fields[i+1]
	}
	b, err := json.Marshal(line)
	if err != nil {
		panic(err)
	}
	e.listener = append(e.listener, string(b))
}

func (e *crEvidence) dispatchLog(process string, at time.Time, msg string, fields ...any) {
	var line strings.Builder
	fmt.Fprintf(&line, "time=%s level=INFO msg=%s", at.Format(time.RFC3339Nano), strconv.Quote(msg))
	for i := 0; i+1 < len(fields); i += 2 {
		fmt.Fprintf(&line, " %s=%v", fields[i], fields[i+1])
	}
	e.dispatch[process] = append(e.dispatch[process], line.String())
}

func (e *crEvidence) process(t *testing.T, name string) *crProcessRecord {
	t.Helper()
	for i := range e.run.Processes {
		if e.run.Processes[i].Name == name {
			return &e.run.Processes[i]
		}
	}
	t.Fatalf("no process %s", name)
	return nil
}

func (e *crEvidence) window(at time.Time) string {
	if at.After(e.run.WarmEnd) {
		return crColdWindow(at, e.run.Cold.SignalAt, e.run.Cold.SignalAt.Add(e.run.Timing.ColdTraffic))
	}
	return crWindow(at, e.run.T0, e.run.Kill.SignalAt, e.run.MeasuredEnd)
}

const crFixturePassDuration = 1500 * time.Millisecond

func (e *crEvidence) judge(t *testing.T) *crJudgment {
	t.Helper()
	j, err := crJudgeRun(e.sealed(t))
	if err != nil {
		t.Fatalf("judge: %v", err)
	}
	return j
}

func (e *crEvidence) sealed(t *testing.T) string {
	t.Helper()
	dir := e.write(t)
	e.seal(t, dir)
	return dir
}

func (e *crEvidence) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := crWriteJSON(filepath.Join(dir, "run.json"), e.run); err != nil {
		t.Fatal(err)
	}
	kv, notes := e.sorted()
	crWriteLines(t, filepath.Join(dir, "kv.jsonl"), kv, e.kvLines, crSameKV)
	crWriteLines(t, filepath.Join(dir, "notifications.jsonl"), notes, e.noteLines, func(a, b crNotification) bool { return a == b })
	crWriteRows(t, filepath.Join(dir, "github-heads.jsonl"), e.history)
	crWriteRows(t, filepath.Join(dir, "github-requests.jsonl"), e.calls)
	crWriteRows(t, filepath.Join(dir, "arrivals.jsonl"), e.arrivals)
	crWriteRows(t, filepath.Join(dir, "preparation.jsonl"), e.preparation)
	crWriteRows(t, filepath.Join(dir, "cold-preparation.jsonl"), e.coldPrepared)
	crWriteRows(t, filepath.Join(dir, "cold-arrivals.jsonl"), e.coldArrivals)
	crWriteRows(t, filepath.Join(dir, "webhooks.jsonl"), e.webhooks)
	crWriteRows(t, filepath.Join(dir, "lease.jsonl"), e.leases)
	logs := map[string][]string{"listener": e.listener}
	for _, name := range crDispatchNames {
		logs[name] = slices.Clone(e.dispatch[name])
	}
	for _, pass := range e.passes {
		duration := pass.Duration
		if duration == 0 {
			duration = crFixturePassDuration
		}
		logs[pass.Process] = append(logs[pass.Process], fmt.Sprintf(`time=%s level=INFO msg="ci reconcile pass" heads_unread=%d heads_recorded=0 heads=%d records=0 rate_limited=false requests=%d heads_failed=%d heads_waiting=%d heads_held=%d heads_given_up=0 listener_marks=true marks_read=true deadline_reached=%t duration=%s`,
			pass.T.Format(time.RFC3339Nano), pass.HeadsUnread, pass.Heads, 3*pass.Heads, pass.HeadsFailed, pass.HeadsWaiting, pass.HeadsHeld, pass.Deadline, duration))
	}
	if err := os.Mkdir(filepath.Join(dir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, lines := range logs {
		if err := os.WriteFile(filepath.Join(dir, "logs", name+".log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func (e *crEvidence) lastWritten(stream string, at time.Time) uint64 {
	var last uint64
	if stream == crKVStream {
		for _, entry := range e.kv {
			if at.IsZero() || !entry.T.After(at) {
				last = max(last, entry.Rev)
			}
		}
		return last
	}
	for _, n := range e.notes {
		if at.IsZero() || !n.T.After(at) {
			last = max(last, n.Seq)
		}
	}
	return last
}

func (e *crEvidence) catchUp(observers []crBoundaryObserver, at time.Time) []crBoundaryObserver {
	observers = slices.Clone(observers)
	for i := range observers {
		o := &observers[i]
		record := e.run.NotificationObserver
		if o.Stream == crKVStream {
			record = e.run.KVObserver
		}
		written := e.lastWritten(o.Stream, at)
		if o.TargetSeq == 0 && o.Error == "" {
			o.TargetSeq = written
		}
		if o.WrittenSeq == 0 {
			o.WrittenSeq = written
		}
		o.Gaps, o.Errors = crObserverCut(record, at, o.cut())
	}
	return observers
}

func (e *crEvidence) seal(t *testing.T, dir string) {
	t.Helper()
	for _, o := range []*crObserverRecord{&e.run.KVObserver, &e.run.NotificationObserver} {
		if o.LastSeq == 0 {
			o.LastSeq = e.lastWritten(o.Stream, time.Time{})
			o.EndSeq = o.LastSeq
		}
	}
	e.run.WarmObservers = e.catchUp(e.run.WarmObservers, e.run.WarmEnd)
	if e.run.ObservationEnd.IsZero() {
		e.run.ColdObservers = nil
	} else {
		e.run.ColdObservers = e.catchUp(e.run.ColdObservers, e.run.ObservationEnd)
	}
	view := crWarmView(e.run, e.run.WarmEnd)
	view.RealElapsedSeconds = e.run.WarmEnd.Sub(e.run.T0).Seconds()
	census, err := crSealWarm(dir, view)
	if err != nil {
		t.Fatalf("seal the warm census: %v", err)
	}
	census.Retain = e.run.WarmCensus.Retain
	e.run.WarmCensus = census
	if err := crWriteJSON(filepath.Join(dir, "run.json"), e.run); err != nil {
		t.Fatal(err)
	}
}

func (e *crEvidence) sorted() ([]crKVEntry, []crNotification) {
	kv := slices.Clone(e.kv)
	slices.SortStableFunc(kv, func(a, b crKVEntry) int { return cmp.Compare(a.Rev, b.Rev) })
	notes := slices.Clone(e.notes)
	slices.SortStableFunc(notes, func(a, b crNotification) int { return cmp.Compare(a.Seq, b.Seq) })
	return kv, notes
}

type crRowLines[T any] struct {
	rows  []T
	lines [][]byte
}

func crLinesOf[T any](rows []T) crRowLines[T] {
	encoded := crRowLines[T]{rows: rows}
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			panic(err)
		}
		encoded.lines = append(encoded.lines, append(line, '\n'))
	}
	return encoded
}

func crSameKV(a, b crKVEntry) bool {
	return a.Rev == b.Rev && a.T == b.T && a.Op == b.Op && a.Key == b.Key && a.Kind == b.Kind && a.Bytes == b.Bytes &&
		bytes.Equal(a.Value, b.Value) && a.Generation == b.Generation && a.Rec == b.Rec && a.Error == b.Error
}

func crWriteRows[T any](t *testing.T, path string, rows []T) {
	t.Helper()
	crWriteLines(t, path, rows, crRowLines[T]{}, nil)
}

func crWriteLines[T any](t *testing.T, path string, rows []T, encoded crRowLines[T], same func(a, b T) bool) {
	t.Helper()
	var b bytes.Buffer
	for i, row := range rows {
		if i < len(encoded.rows) && same(row, encoded.rows[i]) {
			b.Write(encoded.lines[i])
			continue
		}
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(line, '\n'))
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func crRequireVerdict(t *testing.T, j *crJudgment, verdict string, reasons ...string) {
	t.Helper()
	wantOK := verdict == "FIXED_PASS" || verdict == "BASELINE_REPRODUCED"
	if j.Verdict != verdict || j.OK != wantOK {
		t.Fatalf("verdict %s (ok %t), want %s; reasons: %q", j.Verdict, j.OK, verdict, j.Reasons)
	}
	for _, want := range reasons {
		if !slices.ContainsFunc(j.Reasons, func(reason string) bool { return strings.Contains(reason, want) }) {
			t.Errorf("no reason holds %q; reasons: %q", want, j.Reasons)
		}
	}
}

func TestCIRequestedJudgeRejectsWarmDispatch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		change  func(t *testing.T, e *crEvidence)
		verdict string
		reason  string
	}{
		{"both processes start cold at T0", func(*testing.T, *crEvidence) {}, "BASELINE_REPRODUCED", ""},
		{"one process served and reconciled before T0", func(t *testing.T, e *crEvidence) {
			warm := e.run.T0.Add(-15 * time.Minute)
			e.process(t, crDispatchA).Started = warm
			e.dispatchLog(crDispatchA, warm.Add(time.Second), crVerifyWatchWarmUp, "bucket", "envoy_ci_state", "outcome", "completed")
			e.passes = append(e.passes, crReconcilePass{T: warm.Add(30 * time.Second), Process: crDispatchA, HeadsUnread: 5, Heads: 5, HeadsWaiting: 5})
		}, "INVALID", "before measured T0"},
		{"a Dispatch server migrated the schema before T0", func(t *testing.T, e *crEvidence) {
			e.run.Processes = append(e.run.Processes, crProcessRecord{Name: "ci-requested-dispatch-bootstrap", PID: 93, Binary: e.run.Options.Binaries.Dispatch,
				Started: e.run.T0.Add(-14 * time.Minute), Exited: e.run.T0.Add(-12 * time.Minute), Exit: "signal: terminated"})
		}, "INVALID", "ran the tested Dispatch binary"},
		{"the second process starts after measured time began without it", func(t *testing.T, e *crEvidence) {
			e.process(t, crDispatchB).Started = e.run.T0.Add(2 * time.Minute)
		}, "INVALID", "not within"},
		{"a preparation webhook goes after T0", func(t *testing.T, e *crEvidence) {
			for i := range e.webhooks {
				if e.webhooks[i].SHA == e.preparation[0].SHA {
					e.webhooks[i].T, e.webhooks[i].Done = e.run.T0.Add(time.Second), e.run.T0.Add(2*time.Second)
				}
			}
		}, "INVALID", "not before measured T0"},
		{"the rows are seeded after T0", func(t *testing.T, e *crEvidence) {
			e.run.Seeded = e.run.T0.Add(time.Second)
		}, "INVALID", "seeded before measured T0"},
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
			if j.Chronology.Cold != (row.reason == "") {
				t.Errorf("chronology cold %t; reasons: %q", j.Chronology.Cold, j.Reasons)
			}
		})
	}
}

func TestCIRequestedBaselineRequiresBackgroundCoverage(t *testing.T) {
	t.Parallel()
	const (
		firstHolder = "retry-state sample missing: the first-hour reconcile pass"
		newHolder   = "retry-state sample missing: the post-kill reconcile pass"
	)
	set := func(process string, from, before func(e *crEvidence) time.Time, change func(*crReconcilePass)) func(*crEvidence) {
		return func(e *crEvidence) {
			for i := range e.passes {
				started := e.passes[i].T.Add(-e.passes[i].Duration)
				if e.passes[i].Process == process && !started.Before(from(e)) && started.Before(before(e)) {
					change(&e.passes[i])
				}
			}
		}
	}
	firstHour := func(e *crEvidence) time.Time { return e.run.T0.Add(10 * time.Minute) }
	kill := func(e *crEvidence) time.Time { return e.run.Kill.SignalAt }
	afterKill := func(e *crEvidence) time.Time { return e.run.Kill.SignalAt.Add(10 * time.Minute) }
	takeover := func(second time.Duration) func(*crEvidence) {
		return func(e *crEvidence) {
			at := e.run.Kill.SignalAt
			e.passes = slices.DeleteFunc(e.passes, func(pass crReconcilePass) bool { return pass.Process == crDispatchB })
			e.passes = append(e.passes,
				crReconcilePass{T: at.Add(5*time.Minute + 4*time.Second), Duration: 5 * time.Minute, Process: crDispatchB,
					HeadsUnread: 106, Heads: 73, HeadsFailed: 32, HeadsWaiting: 73},
				crReconcilePass{T: at.Add(10*time.Minute + 360*time.Millisecond), Duration: second, Process: crDispatchB,
					HeadsUnread: 106, Heads: 73, HeadsFailed: 32, HeadsWaiting: 73, HeadsHeld: 73})
		}
	}
	for _, row := range []struct {
		name    string
		mode    string
		change  func(*crEvidence)
		verdict string
		reasons []string
	}{
		{"a baseline with a held, waiting pass of each lease holder that both request kinds reach", "baseline", func(*crEvidence) {}, "BASELINE_REPRODUCED", nil},
		{"a baseline whose first holder holds no head in the rest of the first hour", "baseline",
			set(crDispatchA, firstHour, kill, func(p *crReconcilePass) { p.HeadsHeld = 0 }), "INVALID", []string{firstHolder}},
		{"a baseline whose new holder has no waiting head in its passes after the kill", "baseline",
			set(crDispatchB, kill, afterKill, func(p *crReconcilePass) { p.HeadsWaiting = 0 }), "INVALID", []string{newHolder}},
		{"a baseline whose passes hold no request between their start and their line", "baseline", func(e *crEvidence) {
			for i := range e.passes {
				e.passes[i].Duration = time.Millisecond
			}
		}, "INVALID", []string{firstHolder, newHolder}},
		{"a baseline whose passes all ended at their bound", "baseline", func(e *crEvidence) {
			for i := range e.passes {
				e.passes[i].Deadline = true
			}
		}, "BASELINE_REPRODUCED", nil},
		{"a baseline whose new holder's held pass started in the window and logged after it", "baseline", takeover(5 * time.Minute), "BASELINE_REPRODUCED", nil},
		{"a baseline whose new holder's held pass started after the window", "baseline", takeover(100 * time.Millisecond), "INVALID", []string{newHolder}},
		{"a pass line with no readable duration", "baseline", func(e *crEvidence) { e.passes[0].Duration = -time.Second }, "INVALID",
			[]string{"has no readable duration"}},
		{"a pass line whose counter is no count", "baseline", func(e *crEvidence) { e.passes[0].HeadsHeld = -1 }, "INVALID",
			[]string{"its heads_held \"-1\" is no count"}},
		{"a fixed run that keeps no held or waiting head", "fixed", func(e *crEvidence) {
			for i := range e.passes {
				e.passes[i].HeadsHeld, e.passes[i].HeadsWaiting = 0, 0
			}
		}, "FIXED_PASS", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crEvidenceFor(row.mode, row.verdict)
			row.change(e)
			j := e.judge(t)
			crRequireVerdict(t, j, row.verdict, row.reasons...)
			if len(j.Background) != 5 {
				t.Errorf("%d retry-state samples posted in a %s run, want the 2 warm and 3 cold ones, reported in every mode", len(j.Background), row.mode)
			}
			for _, c := range j.Background {
				if !c.Qualified || c.Pass == nil {
					continue
				}
				requests := !strings.HasPrefix(c.Case, "survivor's last") && !strings.HasPrefix(c.Case, "replacement's first")
				if c.Pass.Process != c.Holder || requests && (c.Pass.HeadsHeld == 0 || c.Pass.HeadsWaiting == 0 || c.VerifyRequests == 0 || c.ReadRequests == 0) {
					t.Errorf("the %s qualified on %+v with %d verify and %d read requests", c.Case, *c.Pass, c.VerifyRequests, c.ReadRequests)
				}
			}
			readable := 0
			for _, pass := range e.passes {
				if pass.Duration >= 0 && pass.HeadsHeld >= 0 {
					readable++
				}
			}
			if len(j.ReconcileLines) != readable {
				t.Errorf("%d reconcile pass lines posted, want each of the %d with a readable duration and counters", len(j.ReconcileLines), readable)
			}
			for _, pass := range j.ReconcileLines {
				if pass.Window != e.window(pass.T) || !pass.Started.Equal(pass.T.Add(-pass.Duration)) {
					t.Errorf("pass line at %s posted started %s in window %s, want its line time less its duration %s, in its line's window", pass.T, pass.Started, pass.Window, pass.Duration)
				}
			}
		})
	}
}

func TestCIRequestedJudgeSeparatesInjectedFaults(t *testing.T) {
	t.Parallel()
	injected := func(e *crEvidence) *crGitHubRequest {
		for i := range e.calls {
			if e.calls[i].Injected {
				return &e.calls[i]
			}
		}
		panic("the evidence holds no injected answer")
	}
	for _, row := range []struct {
		name    string
		change  func(*crEvidence)
		verdict string
		reasons []string
	}{
		{"a planned 502 of a background-failing head", func(*crEvidence) {}, "BASELINE_REPRODUCED", nil},
		{"an unplanned 502", func(e *crEvidence) { injected(e).Injected = false }, "INVALID",
			[]string{"returned an unexpected 502"}},
		{"a planned 502 after the injected-failure window", func(e *crEvidence) {
			call := injected(e)
			call.T, call.Done = e.run.T0.Add(100*time.Minute), e.run.T0.Add(100*time.Minute+time.Second)
		}, "INVALID", []string{"outside the injected-failure window"}},
		{"a planned 502 of a head GitHub holds CI of", func(e *crEvidence) {
			call := injected(e)
			call.SHA, call.Number = crHeadSHA(1_000_002), 1_000_002
		}, "INVALID", []string{"is not the planned 502"}},
		{"a background-failing head the listener asked to read", func(e *crEvidence) {
			failing := injected(e)
			head := crOwner + "." + crRepo + ".pr" + strconv.Itoa(failing.Number) + "." + failing.SHA
			e.kv = append(e.kv, crKVEntry{Rev: 10_000, T: failing.T.Add(-time.Minute), Op: "put", Kind: crKeyRead, Key: "read." + head})
		}, "INVALID", []string{"became a listener read request target", "reached a listener request target"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crEvidenceFor("baseline", row.verdict)
			row.change(e)
			j := e.judge(t)
			crRequireVerdict(t, j, row.verdict, row.reasons...)
			if j.InjectedFaults != 1 && row.name != "an unplanned 502" {
				t.Errorf("injected 502 answers %d, want 1", j.InjectedFaults)
			}
		})
	}
}

func TestCIRequestedVerifyRequestWaitsUntilItsAnswerOrItsEpisodesEnd(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	const n = 42
	head, sha := crFixtureKey(n), crHeadSHA(n)
	named := func(more ...string) map[string]string {
		fields := map[string]string{"owner": crOwner, "repo": crRepo, "number": strconv.Itoa(n), "sha": sha}
		for i := 0; i+1 < len(more); i += 2 {
			fields[more[i]] = more[i+1]
		}
		return fields
	}
	for _, row := range []struct {
		name                              string
		answered, superseded, gaveUp, end time.Duration
		waited                            time.Duration
		past                              bool
	}{
		{name: "answered at the bound", answered: crAnswerBound, end: time.Hour, waited: crAnswerBound},
		{name: "answered a nanosecond past the bound", answered: crAnswerBound + time.Nanosecond, end: time.Hour, waited: crAnswerBound + time.Nanosecond, past: true},
		{name: "superseded unanswered a nanosecond before the bound", superseded: crAnswerBound - time.Nanosecond, end: time.Hour, waited: crAnswerBound - time.Nanosecond},
		{name: "superseded unanswered at the bound", superseded: crAnswerBound, end: time.Hour, waited: crAnswerBound, past: true},
		{name: "given up unanswered a nanosecond before the bound", gaveUp: crAnswerBound - time.Nanosecond, end: time.Hour, waited: crAnswerBound - time.Nanosecond},
		{name: "given up unanswered at the bound", gaveUp: crAnswerBound, end: time.Hour, waited: crAnswerBound, past: true},
		{name: "open at the run's end a nanosecond before the bound", end: crAnswerBound - time.Nanosecond, waited: crAnswerBound - time.Nanosecond},
		{name: "open at the run's end at the bound", end: crAnswerBound, waited: crAnswerBound, past: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kv := []crKVEntry{{Rev: 10, T: at, Kind: crKeyVerify, Key: "verify." + head, Op: "put", Generation: 1}}
			var logs []crLogLine
			var notes []crNotification
			if row.answered != 0 {
				kv = append(kv, crKVEntry{Rev: 11, T: at.Add(row.answered), Kind: crKeyRecord, Key: head, Op: "put",
					Rec: &crRecordSummary{VerifiedRev: 10, VerifiedStream: crFixtureStream, ClaimGeneration: 1}})
				logs = append(logs, crLogLine{T: at.Add(row.answered + time.Second), Message: "checks settlement published", Fields: named("generation", "1", "verify_request", "10")})
				notes = append(notes, crNotification{T: at.Add(row.answered + time.Second), DedupeKey: fmt.Sprintf("github.checks.%s/%s.pr.%d.%s.g1", crOwner, crRepo, n, sha)})
			}
			if row.superseded != 0 {
				kv = append(kv, crKVEntry{Rev: 12, T: at.Add(row.superseded), Kind: crKeyVerify, Key: "verify." + head, Op: "put", Generation: 2})
			}
			if row.gaveUp != 0 {
				logs = append(logs, crLogLine{T: at.Add(row.gaveUp), Message: "checks verify gave up; the head is not announced until Dispatch answers a later episode", Fields: named("request", "10")})
			}
			episodes, problems := crBuildEpisodes(kv, crFixtureStream, logs, notes, time.Time{}, at.Add(row.end))
			if len(problems) != 0 {
				t.Fatal(problems)
			}
			if ep := episodes[0]; ep.PastBound != row.past || ep.waited() != row.waited {
				t.Errorf("past the bound %t after a wait of %s (outcome %s), want %t after %s", ep.PastBound, ep.waited(), ep.Outcome, row.past, row.waited)
			}
		})
	}
}

func TestCIRequestedBaselineIsReproducedOnlyByAVerifyRequestPastTheAnswerBound(t *testing.T) {
	t.Parallel()
	const n, cold = 1_000_007, crColdArrivalBase + 7
	giveUp := func(e *crEvidence, request uint64, at time.Time) {
		e.listenerLog(at, "checks verify gave up; the head is not announced until Dispatch answers a later episode",
			"owner", crOwner, "repo", crRepo, "number", strconv.Itoa(n), "sha", crHeadSHA(n), "request", request)
	}
	late := func(after time.Duration) func(*crEvidence) {
		return func(e *crEvidence) {
			at := e.run.T0.Add(30 * time.Minute)
			e.answer(n, e.request(n, at), at.Add(after))
		}
	}
	open := func(age time.Duration) func(*crEvidence) {
		return func(e *crEvidence) { e.request(cold, e.run.ObservationEnd.Add(-age)) }
	}
	for _, row := range []struct {
		name    string
		head    int
		change  func(*crEvidence)
		verdict string
		past    crPastBound
		atEnd   int
		giveUps int
	}{
		{"every verify request answered within 10 minutes of its write", n, func(*crEvidence) {}, "BASELINE_NOT_REPRODUCED", crPastBound{}, 0, 0},
		{"one verify request answered 11 minutes after its write", n, late(11 * time.Minute), "BASELINE_REPRODUCED",
			crPastBound{Total: 1, Answered: 1, LongestMs: durationMs(11 * time.Minute)}, 0, 0},
		{"one verify request answered exactly 10 minutes after its write", n, late(10 * time.Minute), "BASELINE_NOT_REPRODUCED", crPastBound{}, 0, 0},
		{"one verify request unanswered at the run's end 11 minutes after its write", cold, open(11 * time.Minute), "BASELINE_REPRODUCED",
			crPastBound{Total: 1, OpenAtEnd: 1, LongestMs: durationMs(11 * time.Minute)}, 1, 0},
		{"one verify request unanswered at the run's end 9 minutes after its write", cold, open(9 * time.Minute), "BASELINE_NOT_REPRODUCED", crPastBound{}, 1, 0},
		{"one verify request the head's next episode superseded unanswered 11 minutes after its write", cold, func(e *crEvidence) {
			at := e.run.ObservationEnd.Add(-16 * time.Minute)
			e.request(cold, at)
			e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: at.Add(11 * time.Minute), Op: "put", Kind: crKeyVerify, Key: "verify." + crFixtureKey(cold), Generation: 2})
		}, "BASELINE_REPRODUCED", crPastBound{Total: 1, Superseded: 1, LongestMs: durationMs(11 * time.Minute)}, 1, 0},
		{"one verify request the listener gave up unanswered 10 minutes after its write", n, func(e *crEvidence) {
			at := e.run.T0.Add(30 * time.Minute)
			giveUp(e, e.request(n, at), at.Add(10*time.Minute))
		}, "BASELINE_REPRODUCED", crPastBound{Total: 1, GaveUp: 1, LongestMs: durationMs(10 * time.Minute)}, 0, 1},
		{"give-ups of settled heads with every verify request answered or ended within 10 minutes", n, func(e *crEvidence) {
			at := e.run.T0.Add(30 * time.Minute)
			request := e.request(n, at)
			e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: at.Add(4 * time.Minute), Op: "del", Kind: crKeyVerify, Key: "verify." + crFixtureKey(n)})
			giveUp(e, request, at.Add(4*time.Minute+time.Second))
		}, "BASELINE_NOT_REPRODUCED", crPastBound{}, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crAnsweredEvidence("baseline")
			row.change(e)
			j := e.judge(t)
			crRequireVerdict(t, j, row.verdict)
			if j.VerifyPastBound != row.past || j.VerifyUnansweredAtEnd != row.atEnd {
				t.Errorf("past the bound %+v with %d unanswered at the run's end, want %+v with %d", j.VerifyPastBound, j.VerifyUnansweredAtEnd, row.past, row.atEnd)
			}
			if j.ListenerGiveUps != row.giveUps || j.SettledHeadGiveUps != row.giveUps {
				t.Errorf("give-ups %d, of settled heads %d, want %d", j.ListenerGiveUps, j.SettledHeadGiveUps, row.giveUps)
			}
			if (j.Reproduction != nil) != (row.past.Total > 0) || j.Reproduction != nil && j.Reproduction.Episode.Head != crFixtureKey(row.head) {
				t.Errorf("reproduction %+v, want the first request past the bound, of head %d", j.Reproduction, row.head)
			}
		})
	}
}

func TestCIRequestedFixedPassesOnlyWhenEveryVerifyRequestIsAnsweredWithinTheBound(t *testing.T) {
	t.Parallel()
	const n = 1_000_008
	late := func(after time.Duration) func(*crEvidence) {
		return func(e *crEvidence) {
			at := e.run.Kill.SignalAt.Add(20 * time.Minute)
			e.answer(n, e.request(n, at), at.Add(after))
		}
	}
	for _, row := range []struct {
		name             string
		change           func(*crEvidence)
		verdict          string
		past             crPastBound
		verifyMs, readMs float64
		readFailures     int
		notBeforeNext    int
	}{
		{"every request answered within seconds of its write", func(*crEvidence) {}, "FIXED_PASS", crPastBound{}, durationMs(2 * time.Second), durationMs(5 * time.Second), 0, 0},
		{"one verify request answered exactly 10 minutes after its write", late(10 * time.Minute), "FIXED_PASS", crPastBound{}, durationMs(10 * time.Minute), durationMs(5 * time.Second), 0, 0},
		{"one verify request answered 11 minutes after its write", late(11 * time.Minute), "FIXED_FAIL",
			crPastBound{Total: 1, Answered: 1, LongestMs: durationMs(11 * time.Minute)}, durationMs(11 * time.Minute), durationMs(5 * time.Second), 0, 0},
		{"a read request never deleted, which the head's next read request found pending", func(e *crEvidence) {
			at := e.run.Kill.SignalAt.Add(20 * time.Minute)
			e.sent(n, crKindWithheld, at.Add(-15*time.Minute), &e.arrivals)
			e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: at, Op: "put", Kind: crKeyRead, Key: "read." + crFixtureKey(n)})
			e.read(n, at.Add(20*time.Minute), crDispatchB)
		}, "FIXED_FAIL", crPastBound{}, durationMs(2 * time.Second), durationMs(5 * time.Second), 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crValidEvidence("fixed")
			row.change(e)
			j := e.judge(t)
			crRequireVerdict(t, j, row.verdict)
			if j.VerifyPastBound != row.past {
				t.Errorf("past the bound %+v, want %+v", j.VerifyPastBound, row.past)
			}
			if j.LongestVerifyAnswerMs != row.verifyMs || j.LongestReadAnswerMs != row.readMs {
				t.Errorf("longest verify answer %.3f ms and read answer %.3f ms, want %.3f and %.3f", j.LongestVerifyAnswerMs, j.LongestReadAnswerMs, row.verifyMs, row.readMs)
			}
			if j.ReadFailures != row.readFailures || j.ReadsNotBeforeNext != row.notBeforeNext {
				t.Errorf("read failures %d, not answered before the head's next read request %d, want %d and %d", j.ReadFailures, j.ReadsNotBeforeNext, row.readFailures, row.notBeforeNext)
			}
		})
	}
}
