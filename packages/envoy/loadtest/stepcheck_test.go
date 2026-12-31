package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	fixWarmupS   = 300.0
	fixDurationS = 3600.0
	fixFactor    = 2.0
	fixLoopWrite = 7.0
	fixLoopRead  = 77.0
	fixStarts    = 3.5
	fixUnitLifeS = 300.0
	fixGenerator = "vm-10.80.0.4"
)

type stepFixture struct {
	sum        summary
	cgroup     *cgroupFile
	cloudsql   map[string]any
	statements map[string]any
	size       map[string]any
	profile    []byte
}

func newStepFixture() *stepFixture {
	return &stepFixture{
		sum:      fixtureLoopSummary(),
		cgroup:   fixtureLoopCgroup(),
		cloudsql: map[string]any{"limit_cores": 16.0, "cores_mean": 6.2, "cores_peak_60s": 9.1, "utilization_mean": 0.3875, "memory_bytes_mean": 21.0 * (1 << 30)},
		statements: map[string]any{
			"statements": []any{
				map[string]any{"query": "select * from comments where issue_id = $1", "calls": 412_000, "mean_ms": 18.4, "total_ms": 7_580_800},
				map[string]any{"query": "insert into comments ...", "calls": 190_000, "mean_ms": 9.1, "total_ms": 1_729_000},
			},
			"lock_waits": []any{
				map[string]any{"lock_type": "transactionid", "target": "xid 912", "mode": "ShareLock",
					"waiter_query": "insert into events ...", "blocker_query": "update issues ...",
					"observations": 12, "seen_for_s": 4.5, "wait_ms_max": 96, "wait_ms_mean": 40},
			},
		},
		size:    map[string]any{"start_bytes": 61 << 30, "end_bytes": 63 << 30},
		profile: []byte("a CPU profile of Dispatch"),
	}
}

func fixtureLoopSummary() summary {
	ev, req := 4+fixLoopWrite, 60+fixLoopRead
	offered, sent := int(ev*fixDurationS), int(req*fixDurationS)
	units := int(fixStarts * (fixWarmupS + fixDurationS))
	receipts := 120_000
	writeMs := stat{N: offered, P50: 22, P90: 60, P99: 140, Max: 900}
	readMs := stat{N: sent, P50: 9, P90: 30, P99: 85, Max: 700}
	kind := func(share float64) kindSummary {
		n := int(float64(offered) * share)
		return kindSummary{PrimaryType: "comment.created", Offered: n, Committed: n, WriteMs: writeMs,
			DeliveryMsFromArrival: stat{N: n, P50: 40, P99: 180, Max: 500},
			DeliveryMsFromCommit:  stat{N: n, P50: 20, P99: 120, Max: 400}}
	}
	route := func() routeSummary {
		return routeSummary{Count: sent / 7, LatencyMs: readMs, Status: map[string]int{"200": sent / 7}}
	}
	events := eventsSummary{
		Offered: offered, OfferedPerS: ev, Committed: offered, CommittedPerS: ev,
		ByKind: map[string]kindSummary{
			kindVerdict: kind(0.2), kindRequirement: kind(0.1), kindStatus: kind(0.1),
			kindComment: kind(0.3), kindAnchored: kind(0.3),
		},
		DeliveryMsFromArrival: stat{N: receipts, P50: 40, P90: 120, P99: 180, Max: 900},
		DeliveryMsFromCommit:  stat{N: receipts, P50: 20, P90: 80, P99: 120, Max: 800},
		DeliveryMsFromPublish: stat{N: receipts, P50: 12, P90: 40, P99: 70, Max: 400},
		IssueTopicReceipts:    receipts, ExpectedIssueTopicReceipts: receipts,
		ByClass: map[string]classDelivery{
			deliveryClassUnit:   {Sessions: units, Expected: receipts - 4_000, Received: receipts - 4_000, Duplicate: 9},
			deliveryClassDriver: {Sessions: 1, Expected: 4_000, Received: 4_000, Boundary: 3},
		},
	}
	requests := requestsSummary{TargetPerS: req, Sent: sent, SentPerS: req, OK2xx: sent, LatencyMs: readMs,
		Routes: map[string]routeSummary{
			"loop GET /api/v1/issues/{key}/comments":                            route(),
			"loop GET /api/v2/artifacts/{review_page_artifact_id}?include=text": route(),
			"loop GET /api/v1/search?q={search_term}&project={project}":         route(),
			"browser GET /api/v1/issues":                                        route(),
		}}
	population := func(name string, evs, reqs float64) populationSummary {
		off, st := int(evs*fixDurationS), int(reqs*fixDurationS)
		return populationSummary{Name: name, EventsPerS: evs, RequestsPerS: reqs,
			Events:   eventsSummary{Offered: off, OfferedPerS: evs, Committed: off, CommittedPerS: evs},
			Requests: requestsSummary{TargetPerS: reqs, Sent: st, SentPerS: reqs, OK2xx: st}}
	}
	return summary{
		Config: summaryConfig{EventsPerS: ev, RequestsPerS: req, Sessions: 400, LoopFactor: fixFactor,
			WarmupS: fixWarmupS, DurationS: fixDurationS, GraceS: 20, GeneratorRole: fixGenerator,
			LoopSeed: "loopseed.seed.json"},
		Events:   events,
		Requests: requests,
		Populations: []populationSummary{
			population(populationBaseline, 4, 60),
			population(populationLoop, fixLoopWrite, fixLoopRead),
		},
		Resources: &resourcesSummary{WindowS: fixDurationS,
			CPUCoresMean: map[string]float64{"loadgen": 1.4}, RSSMiBMax: map[string]float64{"loadgen": 420},
			PoolAcquireGoroutines: stat{N: 720, P50: 0, P90: 1, P99: 2, Max: 3},
			PGConnsTotal:          stat{N: 720, P50: 120, Max: 240},
			HeapLiveMiB:           stat{N: 240, P50: 900, Max: 1400}},
		CommitOrderLock: lockSummary{Samples: 25_000, Waiters: stat{N: 25_000, P50: 0, P90: 2, Max: 7}, HeldFraction: 0.18},
		UngrantedLocks:  ungrantedSummary{Samples: 900, ShareWithAny: 0.02},
		Sessions:        sessionsSummary{Registered: 400, NATSSubscriptions: 800},
		LoopSessions: &loopSessionsSummary{
			UnitStartsPerS: fixStarts, UnitLifeS: fixUnitLifeS, ReceiptDeadlineMs: 1000, Listeners: 4,
			Started: int64(units + 1), Stopped: int64(units), ExitMessages: int64(units),
			StartMs:       stat{N: units, P50: 30, P90: 70, P99: 140, Max: 900},
			SubscribeMs:   stat{N: units, P50: 12, P90: 30, P99: 80, Max: 400},
			UnsubscribeMs: stat{N: units, P50: 11, P90: 28, P99: 75, Max: 380},
			Concurrent: stat{N: int(fixWarmupS + fixDurationS), P50: fixStarts * fixUnitLifeS,
				P90: 1080, P99: 1100, Max: 1120},
			MostOnOneProposal: 28, Spilled: 140, DriverTopics: 614, DriverSubscribed: true},
		Loop: &loopRun{Requests: []loopRequests{{Class: loopClassVerdict, Requests: 2000}},
			Reopens: 240, CapExceeded: 12, NewParts: 3, PageReads: 800},
		Pacing: fixturePacing(sent, offered),
	}
}

func fixturePacing(requests, events int) *pacingSummary {
	over, second := 1.03, 1_802
	return &pacingSummary{OverScheduleLimit: overScheduleLimit, MinJudgedSchedule: minJudgedSchedule,
		Requests: pacingKind{Scheduled: requests, Sent: requests, MaxOver: &over, MaxOverSecond: &second},
		Events:   pacingKind{Scheduled: events, Sent: events, MaxOver: &over, MaxOverSecond: &second}}
}

func fixtureLoopCgroup() *cgroupFile {
	role := func(cores, limit float64) cgroupRole {
		peak, ws := cores*1.4, float64(2<<30)
		wsMax := int64(3 << 30)
		return cgroupRole{Samples: 720, CoresMean: &cores, CoresPeak5s: &peak, LimitCores: &limit,
			WorkingSetBytesMean: &ws, WorkingSetBytesMax: &wsMax}
	}
	return &cgroupFile{WindowS: fixDurationS, Roles: map[string]cgroupRole{
		dispatchRoleName: role(7.4, 16), authProxyRoleName: role(0.08, 0.2), "dispatch-listener": role(0.12, 0.5),
		"hub-listener": role(0.14, 0.5), "load-listener-1": role(0.2, 0.5), "load-listener-2": role(0.2, 0.5),
		"load-listener-3": role(0.19, 0.5), "load-listener-4": role(0.05, 0.5), natsRoleName: role(0.9, 2),
		"vm-10.80.0.2": role(8.1, 32), "vm-10.80.0.3": role(1.1, 2), fixGenerator: role(4.2, 16),
	}}
}

func (f *stepFixture) write(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	for file, v := range map[string]any{
		"summary.json": f.sum, "cgroup.json": f.cgroup, "cloudsql-cpu.json": f.cloudsql,
		"pg-statements.json": f.statements, "pg-size.json": f.size,
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != "null" {
			writeReplayAccountingFixture(t, dir, file, string(b))
		}
	}
	if len(f.profile) > 0 {
		writeReplayAccountingFixture(t, dir, "cpu.pprof", string(f.profile))
	}
	return dir
}

func (f *stepFixture) readCheck(t *testing.T, name string) *stepCheck {
	t.Helper()
	sc, err := readStepCheck(f.write(t, name))
	if err != nil {
		t.Fatalf("step-check: %v", err)
	}
	return sc
}

func (f *stepFixture) check(t *testing.T, name string) ([]stepClause, int) {
	t.Helper()
	sc := f.readCheck(t, name)
	clauses := sc.clauses()
	return clauses, printStepCheck(io.Discard, sc, clauses)
}

func findStepCheckClause(t *testing.T, clauses []stepClause, name string) stepClause {
	t.Helper()
	var exact, group []stepClause
	for _, clause := range clauses {
		if clause.name == name {
			exact = append(exact, clause)
		} else if strings.HasPrefix(clause.name, name+" ") {
			group = append(group, clause)
		}
	}
	got := exact
	if len(got) == 0 {
		got = group
	}
	if len(got) != 1 {
		t.Fatalf("step check reports %d clauses named %q, want one", len(got), name)
	}
	return got[0]
}

func wantClause(t *testing.T, clauses []stepClause, name, verdict string, readings ...string) {
	t.Helper()
	got := findStepCheckClause(t, clauses, name)
	if string(got.verdict) != verdict {
		t.Errorf("clause %q verdict = %q, want %q: %s", name, got.verdict, verdict, got.reading)
	}
	for _, want := range readings {
		if !strings.Contains(got.reading, want) {
			t.Errorf("clause %q measured %q, want evidence %q", name, got.reading, want)
		}
	}
}

func TestStepCheckPassesAConformingStep(t *testing.T) {
	f := newStepFixture()
	dir := f.write(t, "2x")
	sc, err := readStepCheck(dir)
	if err != nil {
		t.Fatal(err)
	}
	clauses := sc.clauses()
	if len(clauses) == 0 || printStepCheck(io.Discard, sc, clauses) != 0 {
		t.Fatalf("conforming step did not pass: %+v", clauses)
	}
	for _, clause := range clauses {
		if clause.verdict != clauseOK {
			t.Errorf("conforming step has %q verdict %q: %s", clause.name, clause.verdict, clause.reading)
		}
	}
	wantClause(t, clauses, "R5 baseline target", "ok", "writes 4.00/s", "reads 60.00/s")
	wantClause(t, clauses, "R5 loop target", "ok", "writes 7.00/s", "reads 77.00/s", "unit starts 3.50/s")
	wantClause(t, clauses, "R5 unit sessions on one proposal", "ok", "most on one proposal 28, bound 30")
	wantClause(t, clauses, "R8 (c)", "ok", "p99 from arrival 180 ms over 120,000 receipts")
	if err := runStepCheck([]string{dir}); err != nil {
		t.Errorf("the command refused a conforming step: %v", err)
	}
}

func TestStepCheckRatesMatchSchedule(t *testing.T) {
	f := newStepFixture()
	s := &f.sum
	s.Config.Schedule = schedule{{Factor: 1, DurationS: 900}, {Factor: 2, DurationS: 2700}}
	const mean = 1.75
	s.Events.OfferedPerS *= mean
	s.Events.Offered = int(s.Events.OfferedPerS * s.Config.DurationS)
	s.Requests.TargetPerS *= mean
	s.Requests.SentPerS *= mean
	s.Requests.Sent = int(s.Requests.SentPerS * s.Config.DurationS)
	for i := range s.Populations {
		p := &s.Populations[i]
		p.Events.OfferedPerS *= mean
		p.Requests.TargetPerS *= mean
		p.Requests.SentPerS *= mean
	}

	out, _ := f.check(t, "2x-scheduled")
	wantClause(t, out, "R5 writes offered", "ok")
	wantClause(t, out, "R5 reads sent", "ok")
	for _, p := range s.Populations {
		wantClause(t, out, "R5 writes offered ("+p.Name+")", "ok")
		wantClause(t, out, "R5 reads sent ("+p.Name+")", "ok")
	}
}

func TestStepCheckHoldsEachPopulationToItsRecordedReadTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		share   float64
		verdict string
	}{
		{"on-target", 1, "ok"},
		{"ninety-percent", 0.9, "FAIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStepFixture()
			s := &f.sum
			s.Config.Schedule = schedule{{Factor: 1, DurationS: 1440}, {Factor: 0.1, DurationS: 720}, {Factor: 1, DurationS: 1440}}
			s.Config.RequestsPerS = 150
			s.Requests.TargetPerS, s.Requests.SentPerS = 100, 100*tc.share
			s.Events.OfferedPerS *= 0.82
			for i, reads := range []struct{ rate, target float64 }{{100, 80}, {50, 20}} {
				p := &s.Populations[i]
				p.RequestsPerS = reads.rate
				p.Requests.TargetPerS, p.Requests.SentPerS = reads.target, reads.target*tc.share
				p.Events.OfferedPerS *= 0.82
			}

			out, _ := f.check(t, tc.name)
			wantClause(t, out, "R5 reads sent", tc.verdict, "target 100.00/s")
			wantClause(t, out, "R5 reads sent (baseline)", tc.verdict, "target 80.00/s")
			wantClause(t, out, "R5 reads sent (loop)", tc.verdict, "target 20.00/s")
			for _, name := range []string{"R5 writes offered", "R5 writes offered (baseline)", "R5 writes offered (loop)"} {
				wantClause(t, out, name, "ok")
			}
		})
	}
}

func readTarget(t *testing.T, cfg runConfig, factors string) (perS, windowS float64) {
	t.Helper()
	sched, err := parseSchedule(factors)
	if err != nil {
		t.Fatal(err)
	}
	cfg.duration, cfg.schedule = sched.total(), sched
	st := newStep(cfg, seedFile{}, log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	return st.requestTarget(), sched.total().Seconds()
}

func parsedRouteMix(t *testing.T, text string) routeMix {
	t.Helper()
	mix, err := parseRouteMix("test", text)
	if err != nil {
		t.Fatal(err)
	}
	return mix
}

func wantReadsCriterion(t *testing.T, reads requestsSummary, verdict string) {
	t.Helper()
	f := newStepFixture()
	reads.Routes, reads.LatencyMs = f.sum.Requests.Routes, f.sum.Requests.LatencyMs
	f.sum.Requests = reads
	out, _ := f.check(t, "2x")
	wantClause(t, out, "R8 (b)", verdict)
}

func TestAConstantReadRatePassesAtNinetyFivePercentHoweverItsScheduleIsSplit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		requests float64
		factors  string
		sent     int
		below    bool
		verdict  string
		failed   int
	}{
		{"unsplit-855", 100, "1x:9s", 855, false, "ok", 0},
		{"split-855", 100, "1x:7s,1x:1s,1x:1s", 855, false, "ok", 0},
		{"fractional-split-855", 100, "1x:8.3s,1x:700ms", 855, false, "ok", 0},
		{"unsplit-854", 100, "1x:9s", 854, true, "FAIL", 2},
		{"split-854", 100, "1x:7s,1x:1s,1x:1s", 854, true, "FAIL", 2},
		{"fractional-split-854", 100, "1x:8.3s,1x:700ms", 854, true, "FAIL", 2},
		{"decimal-rate-unsplit-1121", 11.8, "1x:100s", 1121, false, "ok", 0},
		{"decimal-rate-split-1121", 11.8, "1x:89s,1x:11s", 1121, false, "ok", 0},
		{"decimal-rate-unsplit-1120", 11.8, "1x:100s", 1120, true, "FAIL", 2},
		{"decimal-rate-split-1120", 11.8, "1x:89s,1x:11s", 1120, true, "FAIL", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target, windowS := readTarget(t, runConfig{requests: tc.requests}, tc.factors)
			sent := slices.Repeat([]reqRec{{route: "GET /api/v1/projects", status: 200}}, tc.sent)
			reads := summarizeRequests(sent, 0, nil, target, windowS)
			if reads.BelowTarget != tc.below {
				t.Errorf("the step sent %v of %v requests/s and reports below_target %t, want %t", reads.SentPerS, reads.TargetPerS, reads.BelowTarget, tc.below)
			}

			f := newStepFixture()
			s := &f.sum
			reads.Routes, reads.LatencyMs = s.Requests.Routes, s.Requests.LatencyMs
			s.Config.RequestsPerS, s.Requests = tc.requests, reads
			out, failed := f.check(t, tc.name)
			wantClause(t, out, "R5 reads sent", tc.verdict, fmt.Sprintf("target %.2f/s", tc.requests))
			wantClause(t, out, "R8 (b)", tc.verdict)
			if failed != tc.failed {
				t.Errorf("%d clauses failed, want %d: %+v", failed, tc.failed, out)
			}
		})
	}
}

func TestAReadRateHeldForTheWholeWindowIsItsOwnTarget(t *testing.T) {
	t.Parallel()
	total, baseline := 150.8, 60.0
	loop := total - baseline
	target, windowS := readTarget(t, runConfig{requests: loop}, "1x:100s")
	sent := slices.Repeat([]reqRec{{route: "GET /api/v1/projects", status: 200}}, 8626)
	reads := summarizeRequests(sent, 0, nil, target, windowS)
	if reads.TargetPerS != loop || reads.BelowTarget {
		t.Errorf("a step of %v requests/s that sent %v has target %v and below_target %t, want its own rate and false", loop, reads.SentPerS, reads.TargetPerS, reads.BelowTarget)
	}
}

func TestAStepPassesAtNinetyFivePercentOfWhatItsJudgedSpansPlan(t *testing.T) {
	t.Parallel()
	const warmup = 20 * time.Second
	shared := parsedRouteMix(t, "10 loop agent GET /api/v1/issues/{key}/comments\n45 loop agent GET /api/v1/projects group=1\n45 loop agent GET /api/v1/issues/{key} group=2")
	unequal := parsedRouteMix(t, "1 loop agent GET /api/v1/projects group=1\n3 loop agent GET /api/v1/issues/{key} group=2")
	twoPopulations := runConfig{bothSeeds: true, loop: &loopSeed{}, requests: 12.4, baselineRequests: 4.3}
	routeGroups := runConfig{requests: 100, warmup: warmup, groupWarmup: warmup, routes: shared}
	besideGroups := runConfig{bothSeeds: true, loop: &loopSeed{}, requests: 11.8, baselineRequests: 11.8,
		warmup: warmup, groupWarmup: warmup, routes: shared}
	for _, tc := range []struct {
		name    string
		cfg     runConfig
		factors string
		enough  int
	}{
		{"two-populations", twoPopulations, "1x:100s", 1178},
		{"two-populations-split", twoPopulations, "1x:89s,1x:11s", 1178},
		{"varying-rate", runConfig{requests: 11.8}, "1x:89s,2x:5.5s", 1121},
		{"route-groups-one-factor", routeGroups, "1x:100s", 4180},
		{"route-groups-equal-factors", routeGroups, "1x:89s,1x:11s", 4180},
		{"route-groups-varying-without-warm-up", runConfig{requests: 100, routes: unequal}, "1x:50s,2x:50s", 8313},
		{"beside-route-groups-equal-factors", besideGroups, "1x:44.5s,1x:70s,1x:5.5s", 1121},
		{"beside-route-groups-varying", besideGroups, "1x:44.5s,1x:5.5s,3x:20s,1x:44.5s,1x:5.5s", 1121},
	} {
		for _, end := range []struct {
			sent    int
			below   bool
			verdict string
		}{{tc.enough, false, "ok"}, {tc.enough - 1, true, "FAIL"}} {
			t.Run(fmt.Sprintf("%s-%d", tc.name, end.sent), func(t *testing.T) {
				t.Parallel()
				target, windowS := readTarget(t, tc.cfg, tc.factors)
				sent := slices.Repeat([]reqRec{{route: "GET /api/v1/projects", status: 200}}, end.sent)
				reads := summarizeRequests(sent, 0, nil, target, windowS)
				if reads.BelowTarget != end.below {
					t.Errorf("the step sent %v of %v requests/s and reports below_target %t, want %t", reads.SentPerS, reads.TargetPerS, reads.BelowTarget, end.below)
				}
				wantReadsCriterion(t, reads, end.verdict)
			})
		}
	}
}

func TestAStepJudgedForItsWholeWindowKeepsItsConfiguredTarget(t *testing.T) {
	t.Parallel()
	const (
		perS    = 1846.4
		warmup  = 20 * time.Second
		factors = "3x:397s,1x:261s,0.5x:138s,1x:104s"
		enough  = 2850380
	)
	one := parsedRouteMix(t, "1 loop agent GET /api/v1/projects group=1")
	two := parsedRouteMix(t, "1 loop agent GET /api/v1/projects group=1\n1 loop agent GET /api/v1/issues/{key} group=2")
	oneToTwo := parsedRouteMix(t, "1 loop agent GET /api/v1/projects group=1\n2 loop agent GET /api/v1/issues/{key} group=2")
	for _, tc := range []struct {
		name    string
		cfg     runConfig
		factors string
		enough  int
	}{
		{"one-route-group", runConfig{requests: perS, warmup: warmup, groupWarmup: warmup, routes: one}, factors, enough},
		{"beside-one-route-group", runConfig{bothSeeds: true, loop: &loopSeed{}, requests: perS, baselineRequests: perS,
			warmup: warmup, groupWarmup: warmup, routes: one}, factors, enough},
		{"beside-route-groups-without-warm-up", runConfig{bothSeeds: true, loop: &loopSeed{}, requests: perS, baselineRequests: perS, routes: two}, factors, enough},
		{"equal-route-groups-without-warm-up", runConfig{requests: 2 * perS, routes: two}, factors, enough},
		{"unequal-route-groups-with-one-mean-factor", runConfig{requests: 100.4, routes: oneToTwo}, "1x:100s,2x:350s,1x:100s,2x:350s", 76304},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target, windowS := readTarget(t, tc.cfg, tc.factors)
			for sent, verdict := range map[int]string{tc.enough: "ok", tc.enough - 1: "FAIL"} {
				wantReadsCriterion(t, requestsSummary{TargetPerS: target, Sent: sent, OK2xx: sent, SentPerS: float64(sent) / windowS}, verdict)
			}
		})
	}
}

func TestRequestTargetsKeepNonfiniteDerivedArithmeticExplicit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		routes   string
		factors  string
		requests float64
		want     float64
	}{
		{"scheduled-rate", "1e-300 loop agent GET /api/v1/projects group=1\n1e30 loop agent GET /api/v1/issues/{key} group=2", "2e307x:1s,1x:1s", 10, 5e307},
		{"running-weight", "1e308 loop agent GET /api/v1/projects group=1\n1e308 loop agent GET /api/v1/issues/{key} group=1", "", 0, math.NaN()},
		{"total-weight", "1e308 loop agent GET /api/v1/projects group=1\n1.5e308 loop agent GET /api/v1/issues/{key} group=2", "1x:1s,2x:1s", 0, math.NaN()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sched, err := parseSchedule(tc.factors)
			if err != nil {
				t.Fatal(err)
			}
			st := newStep(runConfig{requests: tc.requests, routes: parsedRouteMix(t, tc.routes),
				duration: 2 * time.Second, schedule: sched}, seedFile{}, log.New(io.Discard, "", 0), 0)
			st.openWindow(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
			for _, target := range []float64{st.populationRequestTarget(st.pops[0]), st.requestTarget()} {
				if target != tc.want && !(math.IsNaN(target) && math.IsNaN(tc.want)) {
					t.Errorf("target %v, want %v", target, tc.want)
				}
			}
		})
	}
}

func TestStepCheckFlagsAHalfReadRate(t *testing.T) {
	f := newStepFixture()
	half := fixLoopRead / 2
	req := 60 + half
	f.sum.Config.RequestsPerS = req
	f.sum.Requests.TargetPerS = req
	f.sum.Requests.Sent = int(req * fixDurationS)
	f.sum.Requests.SentPerS = req
	f.sum.Requests.OK2xx = f.sum.Requests.Sent
	loop := &f.sum.Populations[1]
	loop.RequestsPerS = half
	loop.Requests = requestsSummary{TargetPerS: half, Sent: int(half * fixDurationS), SentPerS: half, OK2xx: int(half * fixDurationS)}

	out, failed := f.check(t, "2x-half-reads")
	if failed != 1 {
		t.Errorf("%d clauses failed, want the loop target alone: %+v", failed, out)
	}
	wantClause(t, out, "R5 loop target", "FAIL",
		"factor 2 from config.loop_factor", "reads 38.50/s = 1x (-50.00%)", "writes 7.00/s = 2x (+0.00%)")
	wantClause(t, out, "R5 reads sent", "ok")
	wantClause(t, out, "R5 reads sent (loop)", "ok")
	if err := runStepCheck([]string{f.write(t, "2x-half-reads-again")}); err == nil {
		t.Error("the command passed a step whose read rate is half its target")
	}
}

func TestStepCheckNamesAMissingR6Measurement(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*stepFixture)
		clause string
		want   []string
	}{
		{"no unsubscribe latency", func(f *stepFixture) { f.sum.LoopSessions.UnsubscribeMs = stat{} },
			"R6 unsubscribe latency", []string{"no sample"}},
		{"no write latency for one kind", func(f *stepFixture) {
			k := f.sum.Events.ByKind[kindStatus]
			k.WriteMs = stat{}
			f.sum.Events.ByKind[kindStatus] = k
		}, "R6 write latency by kind", []string{"no latency for status"}},
		{"no statements file", func(f *stepFixture) { f.statements = nil },
			"R6 Postgres's slowest statements and lock waits", []string{"holds no pg-statements.json", "nothing read them"}},
		{"a statements file of no statement", func(f *stepFixture) { f.statements["statements"] = []any{} },
			"R6 Postgres's slowest statements and lock waits", []string{"statements: []", "found no statement"}},
		{"no lock waits in it", func(f *stepFixture) { delete(f.statements, "lock_waits") },
			"R6 Postgres's slowest statements and lock waits", []string{"holds no lock_waits array"}},
		{"no Cloud SQL memory", func(f *stepFixture) { delete(f.cloudsql, "memory_bytes_mean") },
			"R6 Postgres CPU and memory", []string{"cores mean 6.20 of 16 vCPUs", "holds no memory_bytes_mean"}},
		{"no database size", func(f *stepFixture) { f.size = nil },
			"R6 the database's size at the start and the end", []string{"holds no pg-size.json"}},
		{"a database that shrank", func(f *stepFixture) { f.size["end_bytes"] = 60 << 30 },
			"R6 the database's size at the start and the end", []string{"under start_bytes", "61,440 MiB"}},
		{"no CPU profile", func(f *stepFixture) { f.profile = nil },
			"R6 Dispatch's CPU profile", []string{"holds no cpu.pprof"}},
		{"no listener role", func(f *stepFixture) {
			for role := range f.cgroup.Roles {
				if strings.Contains(role, listenerRoleMark) {
					delete(f.cgroup.Roles, role)
				}
			}
		}, "R6 listener CPU and memory", []string{"no role whose name carries listener"}},
		{"no memory for the Auth Proxy", func(f *stepFixture) {
			r := f.cgroup.Roles[authProxyRoleName]
			r.WorkingSetBytesMax = nil
			f.cgroup.Roles[authProxyRoleName] = r
		}, "R6 the Auth Proxy CPU and memory", []string{"working set max none"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newStepFixture()
			c.change(f)
			out, failed := f.check(t, "2x")
			wantClause(t, out, c.clause, "FAIL", c.want...)
			if failed != 1 {
				t.Errorf("%d clauses failed, want %q alone: %+v", failed, c.clause, out)
			}
		})
	}
}

func TestStepCheckFailsTheCriterionTheMissingPoolSampleIsJudgedOn(t *testing.T) {
	f := newStepFixture()
	f.sum.Resources.PoolAcquireGoroutines = stat{}
	out, failed := f.check(t, "2x-no-pool-sample")
	wantClause(t, out, "R6 requests waiting for a database connection", "FAIL", "measured no pool acquire waiter")
	wantClause(t, out, "R8 (e) Dispatch's pool acquire waiters p50 = 0", "FAIL",
		"fail: the sampler measured no pool acquire waiter")
	if failed != 2 {
		t.Errorf("%d clauses failed, want R6's pool reading and criterion (e): %+v", failed, out)
	}
}

func TestStepCheckFlagsAProposalOverTheBound(t *testing.T) {
	f := newStepFixture()
	f.sum.LoopSessions.MostOnOneProposal = 31
	sc := f.readCheck(t, "2x-over-the-bound")
	clauses := sc.clauses()
	wantClause(t, clauses, "R5 unit sessions on one proposal", "FAIL", "most on one proposal 31, bound 30")
	var report strings.Builder
	if failed := printStepCheck(&report, sc, clauses); failed != 1 {
		t.Errorf("%d clauses failed, want the bound alone: %+v", failed, clauses)
	}
	_, verdict, found := strings.Cut(report.String(), "\nstep-check 2x-over-the-bound: ")
	var failed, total int
	if n, err := fmt.Sscanf(verdict, "%d of %d clauses failed", &failed, &total); !found || n != 2 || err != nil || failed != 1 || total < failed {
		t.Errorf("printed verdict = %q, want 1 of the judged clauses failed", verdict)
	}
}

func TestStepCheckFlagsAnR8CriterionWithNoVerdict(t *testing.T) {
	f := newStepFixture()
	f.cloudsql = nil
	out, failed := f.check(t, "2x-no-cloudsql")
	wantClause(t, out, "R8 (h) the Cloud SQL instance's cores mean < 0.9 × its vCPUs, from cloudsql-cpu.json",
		"FAIL", "no pass and no fail", "the step has no cloudsql-cpu.json")
	wantClause(t, out, "R6 Postgres CPU and memory", "FAIL", "holds no cloudsql-cpu.json")
	if failed != 2 {
		t.Errorf("%d clauses failed, want the Cloud SQL reading and criterion (h): %+v", failed, out)
	}
}

func TestStepCheckJudgesTheBaselineStepByWhatItDrove(t *testing.T) {
	f := newStepFixture()
	s := &f.sum
	s.Config.EventsPerS, s.Config.RequestsPerS, s.Config.LoopFactor = 4, 60, 0
	offered, sent := int(4*fixDurationS), int(60*fixDurationS)
	s.Events.Offered, s.Events.OfferedPerS = offered, 4
	s.Events.Committed, s.Events.CommittedPerS = offered, 4
	s.Events.ByClass = nil
	s.Requests.TargetPerS, s.Requests.SentPerS = 60, 60
	s.Requests.Sent, s.Requests.OK2xx = sent, sent
	s.Populations = []populationSummary{
		{Name: populationBaseline, EventsPerS: 4, RequestsPerS: 60,
			Events:   eventsSummary{Offered: offered, OfferedPerS: 4, Committed: offered, CommittedPerS: 4},
			Requests: requestsSummary{TargetPerS: 60, Sent: sent, SentPerS: 60, OK2xx: sent}},
		{Name: populationLoop},
	}
	s.LoopSessions = nil

	out, failed := f.check(t, "baseline")
	if failed != 0 {
		t.Errorf("%d clauses failed on the baseline step: %+v", failed, out)
	}
	for _, name := range []string{"R5 loop target", "R5 unit starts", "R5 concurrent unit sessions",
		"R5 unit sessions on one proposal", "R6 delivery by session class", "R6 session start latency",
		"R6 unit sessions at the same time",
		"R8 (g) no notification a loop session was owed is lost: every class of events.by_class lost 0"} {
		wantClause(t, out, name, "n/a")
	}
	wantClause(t, out, "R5 baseline target", "ok", "writes 4.00/s of R5's 4.00/s")
}

func TestStepCheckCountsAFailedR8CriterionAsAFailedClause(t *testing.T) {
	f := newStepFixture()
	f.sum.Events.DeliveryMsFromArrival.P99 = 20_681

	out, failed := f.check(t, "2x-delivery-past-the-bound")
	wantClause(t, out, "R8 (c) delivery p99 from arrival ≤ 1,000 ms", "FAIL", "20,681 ms")
	if failed != 1 {
		t.Errorf("%d clauses failed, want criterion (c) alone: %+v", failed, out)
	}
	if err := runStepCheck([]string{f.write(t, "2x-delivery-past-the-bound-again")}); err == nil {
		t.Error("the command passed a step whose delivery p99 is past the criterion's bound")
	}
}

func TestStepCheckReportsNoNegativeLoss(t *testing.T) {
	f := newStepFixture()
	e := &f.sum.Events
	const boundary = 142
	unit := e.ByClass[deliveryClassUnit]
	unit.Received = unit.Expected + boundary
	unit.Boundary = boundary
	e.ByClass[deliveryClassUnit] = unit
	driver := e.ByClass[deliveryClassDriver]
	driver.Lost = 17
	e.ByClass[deliveryClassDriver] = driver
	e.IssueTopicReceipts = e.ExpectedIssueTopicReceipts + boundary
	e.Missing = e.ExpectedIssueTopicReceipts - e.IssueTopicReceipts

	sc := f.readCheck(t, "2x-boundary-receipts")
	lost, boundaryPairs, duplicate := countStepNotifications(&sc.step.sum.Events)
	if lost != 17 || boundaryPairs != 145 || duplicate != 9 {
		t.Fatalf("notification totals: lost %d, boundary %d, duplicate %d; want 17, 145, 9", lost, boundaryPairs, duplicate)
	}
	if clause := sc.notificationCountsClause(); clause.verdict != clauseOK {
		t.Errorf("a complete notification reading was refused: %+v", clause)
	}
	line := renderedStepCheckClause(t, sc, "R6 notifications expected, received, lost and duplicate")
	_, reading, hasReading := strings.Cut(line, ": ")
	_, rest, found := strings.Cut(reading, ", lost ")
	printedLoss, _, hasDuplicate := strings.Cut(rest, ", duplicate ")
	if !hasReading || !found || !hasDuplicate || printedLoss != "17" {
		t.Errorf("reported notification loss = %q, want 17 in %q", printedLoss, line)
	}
}

func renderedStepCheckClause(t *testing.T, sc *stepCheck, name string) string {
	t.Helper()
	var report strings.Builder
	printStepCheck(&report, sc, sc.clauses())
	for line := range strings.SplitSeq(report.String(), "\n") {
		if strings.HasPrefix(line, name+" ") || strings.HasPrefix(line, name+":") {
			return line
		}
	}
	t.Fatalf("report has no %q clause:\n%s", name, report.String())
	return ""
}

func TestStepCheckReadsCriterionFFromWhatTheStepHolds(t *testing.T) {
	const clause = "R8 (f)"
	for _, c := range []struct {
		name   string
		change func(*stepFixture)
		want   stepFileState
		reason []string
	}{
		{"no cgroup.json", func(f *stepFixture) { f.cgroup = nil }, filesNoCgroup, []string{"no cgroup.json"}},
		{"a cgroup.json of no role", func(f *stepFixture) {
			f.cgroup.Roles = map[string]cgroupRole{}
			f.sum.Config.GeneratorRole = ""
		}, filesNoRoles, []string{"cgroup.json", "no role at all"}},
		{"a cgroup.json that did not sample Dispatch", func(f *stepFixture) {
			delete(f.cgroup.Roles, dispatchRoleName)
		}, filesNoDispatch, []string{"no dispatch role", "auth-proxy"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newStepFixture()
			c.change(f)
			sc := f.readCheck(t, "2x-"+strings.ReplaceAll(c.name, " ", "-"))
			if got := stepFiles(sc.step); got != c.want {
				t.Errorf("step file evidence = %v, want %v", got, c.want)
			}
			result := findStepCheckClause(t, sc.clauses(), clause)
			if result.verdict != clauseFail {
				t.Errorf("criterion (f) accepted incomplete files: %+v", result)
			}
			line := renderedStepCheckClause(t, sc, clause)
			for _, want := range c.reason {
				if !strings.Contains(line, want) {
					t.Errorf("criterion (f) reason missing %q in %q", want, line)
				}
			}
		})
	}
}

func TestStepCheckSetsAsideAStepWhoseGeneratorBrokeItsSchedule(t *testing.T) {
	const rule = "R8 set-aside rule:"
	f := newStepFixture()
	_, f.sum.SetAside = judgePacing(arrivalsFile{Window: []arrivalSecond{{Second: 95, RequestsScheduled: 640, RequestsSent: 3540}}}, paceTargets{requests: true})
	out, failed := f.check(t, "2x-stalled")
	if failed != 0 {
		t.Errorf("%d clauses failed on a set-aside step, want none: set aside is no failure: %+v", failed, out)
	}
	wantClause(t, out, rule, setAsideWord, "second 95: 3540 requests sent against 640 scheduled (5.53x)")
	if err := runStepCheck([]string{f.write(t, "2x-stalled-again")}); err == nil || !strings.Contains(err.Error(), "set aside") {
		t.Errorf("the command gave %v on a set-aside step, want an error that says set aside", err)
	}

	f = newStepFixture()
	f.sum.Pacing = nil
	out, failed = f.check(t, "2x-no-pacing")
	if failed != 1 {
		t.Errorf("%d clauses failed, want the set-aside rule alone: %+v", failed, out)
	}
	wantClause(t, out, rule, "FAIL", "summary.json records no pacing")
	out, _ = newStepFixture().check(t, "2x-on-schedule")
	wantClause(t, out, rule, "ok", "requests most over schedule 1.03x (s 1802)")
}
