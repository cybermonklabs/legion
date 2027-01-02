package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestShapesReportNamesAShapeOnlyOnceEveryCheaperShapeIsOut(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUP95, measureFail))
	runs := []testRun{
		shared("prod-32", 4060, passingLines()), shared("prod-32", 4060, passingLines()),
		shared("larger-48", 6090, passingLines()), shared("larger-48", 6090, passingLines()),
		shared("cheap-16", 2030, passingLines()), shared("cheap-16", 2030, cpuFails),
		shared("once-24", 3000, passingLines()),
		shared("once-50", 7000, passingLines()),
	}
	sum, err := runShapesReportOn(t, runs...)
	if err == nil || sum.Named != nil {
		t.Fatalf("named = %v, err %v: prod-32 is eligible, but once-24, cheaper, can still be named", sum.Named, err)
	}
	if len(sum.SecondRuns) != 1 || sum.SecondRuns[0] != "once-24" || len(sum.Waiting) != 1 {
		t.Fatalf("second_runs=%v waiting=%v, want once-24 alone: cheap-16 is out and once-50 costs more than prod-32", sum.SecondRuns, sum.Waiting)
	}
	if s := shapeNamed(t, sum, "cheap-16"); !s.Out || s.Eligible {
		t.Fatalf("cheap-16: out=%v eligible=%v, want a failing counted run to rule it out", s.Out, s.Eligible)
	}
	sum, err = runShapesReportOn(t, append(runs, shared("once-24", 3000, cpuFails))...)
	if err != nil || sum.Named == nil || *sum.Named != "prod-32" {
		t.Fatalf("named = %v, err %v, want prod-32 once once-24's second run failed", sum.Named, err)
	}
}

func TestShapesReportNamesTheNextSecondRunWhenNoShapeIsEligible(t *testing.T) {
	sum, err := runShapesReportOn(t,
		shared("prod-32", 4060, passingLines()),
		shared("larger-48", 6090, passingLines()),
		shared("cheap-16", 2030, withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))),
	)
	var status exitStatusError
	if !errors.As(err, &status) || status.status != 1 {
		t.Fatalf("err = %v, want exit 1 when no shape is eligible", err)
	}
	if c := caseOf(t, sum, shapeShared); sum.Named != nil || !slices.Equal(sum.SecondRuns, []string{"prod-32"}) || c.LadderNext {
		t.Fatalf("named=%v second_runs=%v ladder_next=%v, want prod-32's second run alone: one second run in the case, its cheapest pass", sum.Named, sum.SecondRuns, c.LadderNext)
	}
}

func TestShapesReportCountsAVoidRunAsNoRun(t *testing.T) {
	sum, err := runShapesReportOn(t,
		shared("a", 3000, passingLines()),
		shared("a", 3000, withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))),
		shared("a", 3000, withLine(passingLines(), gatedLine("load.peak_offered_rps", measureUnmeasured))),
		shared("a", 3000, withoutLine(passingLines(), "void.embed.query.p95")),
	)
	if err == nil {
		t.Fatal("a shape with one counted pass and three void runs was named")
	}
	s := shapeNamed(t, sum, "a")
	if s.CountedPasses != 1 || s.CountedFails != 0 {
		t.Fatalf("a: counted passes=%d fails=%d, want 1 and 0: each void run counts neither way", s.CountedPasses, s.CountedFails)
	}
	for i, r := range s.Runs[1:] {
		if !r.Void || r.Passes {
			t.Fatalf("run %d: void=%v passes=%v, want void", i+1, r.Void, r.Passes)
		}
	}
}

func TestShapesReportVoidsARunThatLacksADecidingReadingAndMissesNoLimit(t *testing.T) {
	for lack, lines := range map[string][]measure{
		"the search p99":       withLine(passingLines(), gatedLine("family.search.read.p99", measureUnmeasured)),
		"the CPU's p95":        withLine(passingLines(), gatedLine(measureDBCPUP95, measureUnmeasured)),
		"the CPU's top minute": withoutLine(passingLines(), measureDBCPUMax),
	} {
		sum, _ := runShapesReportOn(t,
			shared("lacks", 3000, lines),
			shared("lacks-and-misses", 3500, withLine(lines, gatedLine("route.GET /api/v1/search.p95", measureFail))),
		)
		if s := shapeNamed(t, sum, "lacks"); !s.Runs[0].Void || s.Runs[0].VoidClass != voidNoReading || s.CountedPasses+s.CountedFails != 0 {
			t.Errorf("%s: void=%v class=%q counted=%d, want a run void for its missing reading", lack, s.Runs[0].Void, s.Runs[0].VoidClass, s.CountedPasses+s.CountedFails)
		}
		if s := shapeNamed(t, sum, "lacks-and-misses"); s.Runs[0].Void || s.CountedFails != 1 {
			t.Errorf("%s, beside a missed limit: void=%v counted_fails=%d, want a counted fail", lack, s.Runs[0].Void, s.CountedFails)
		}
	}
}

func TestShapesReportVoidsARunThatDidNotConnectAsProductionDoes(t *testing.T) {
	without := func(side string) any {
		p := testSQLProxy(testSQLProxyVersion)
		p[side] = nil
		return p
	}
	direct := json.RawMessage("null")
	failed := withLine(passingLines(), gatedLine(measureDBCPUP95, measureFail))
	runs := []testRun{
		{shape: "direct", c: shapeShared, regional: 3000, measures: passingLines(), neighbours: true, sqlProxy: direct},
		{shape: "direct-over-limit", c: shapeShared, regional: 3100, measures: failed, neighbours: true, sqlProxy: direct},
		{shape: "servers-direct", c: shapeShared, regional: 3200, measures: passingLines(), neighbours: true, sqlProxy: without("servers")},
		{shape: "driver-direct", c: shapeShared, regional: 3300, measures: passingLines(), neighbours: true, sqlProxy: without("driver")},
		{shape: "other-version", c: shapeShared, regional: 3400, measures: passingLines(), neighbours: true, sqlProxy: testSQLProxy("2.26.20-alpine")},
		{shape: "no-neighbours", c: shapeAlone, regional: 3500, measures: passingLines(), sqlProxy: without("driver")},
		{shape: "production", c: shapeShared, regional: 3600, measures: passingLines(), neighbours: true, sqlProxy: testSQLProxy(testSQLProxyVersion)},
	}
	sum, _ := runShapesReportOn(t, runs...)
	for shape, why := range map[string]string{"direct": "directly", "direct-over-limit": "directly", "servers-direct": "Dispatch's servers", "driver-direct": "neighbour load", "other-version": "2.26.20"} {
		s := shapeNamed(t, sum, shape)
		if r := s.Runs[0]; !r.Void || r.VoidClass != voidSQLProxy || !strings.Contains(strings.Join(r.VoidReasons, ";"), why) || s.CountedPasses+s.CountedFails != 0 {
			t.Errorf("%s: void=%v class=%q reasons=%q counted=%d, want a run of class %s naming %q that counts for nothing", shape, r.Void, r.VoidClass, r.VoidReasons,
				s.CountedPasses+s.CountedFails, voidSQLProxy, why)
		}
	}
	for _, shape := range []string{"no-neighbours", "production"} {
		if s := shapeNamed(t, sum, shape); s.Runs[0].Void || s.CountedPasses != 1 {
			t.Errorf("%s: void %q, counted passes %d, want a counted pass", shape, s.Runs[0].VoidReasons, s.CountedPasses)
		}
	}

	sum, _ = runShapesReportIn(t, t.TempDir(), []string{"-recall-not-gating"}, runs[0])
	if r := shapeNamed(t, sum, "direct").Runs[0]; r.Void || !r.Passes {
		t.Errorf("a dry run that connected directly: void %q, passes %v, want no void for it", r.VoidReasons, r.Passes)
	}
	root := t.TempDir()
	args := append([]string{"-out", filepath.Join(root, "out")}, dropFlags(runArgs(t, root, runs[6:]), "-sql-proxy-version")...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "-sql-proxy-version") {
		t.Errorf("a report of counted runs told no version of production's proxy answered %v, want a refusal naming -sql-proxy-version", err)
	}
	if err := runShapesReport(append(args, "-recall-not-gating")); err != nil && strings.Contains(err.Error(), "-sql-proxy-version") {
		t.Errorf("a dry run's report told no version of production's proxy was refused: %v", err)
	}
}

func TestShapesReportJudgesSearchRouteLinesAndNoOtherRoute(t *testing.T) {
	searchRoute := withLine(passingLines(), gatedLine("route.POST /api/v2/projects/{key}/related-searches.p99", measureFail))
	otherRoute := withLine(passingLines(), gatedLine("route.GET /api/v1/issues/{key}.p95", measureFail))
	sum, err := runShapesReportOn(t,
		testRun{shape: "search-route-fails", c: shapeAlone, regional: 3000, measures: searchRoute},
		testRun{shape: "search-route-fails", c: shapeAlone, regional: 3000, measures: passingLines()},
		testRun{shape: "other-route-fails", c: shapeAlone, regional: 3500, measures: otherRoute},
		testRun{shape: "other-route-fails", c: shapeAlone, regional: 3500, measures: otherRoute},
	)
	if err != nil {
		t.Fatal(err)
	}
	if s := shapeNamed(t, sum, "search-route-fails"); s.Runs[0].Search || s.Eligible {
		t.Fatal("a failed route line of a search route left the run's search passing")
	}
	if sum.Named == nil || *sum.Named != "other-route-fails" {
		t.Fatalf("named = %v, want other-route-fails: a route outside search is no part of the choice", sum.Named)
	}
}

func TestShapesReportHoldsEachCaseToItsNeighbourLoad(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		testRun{shape: "shared-without", c: shapeShared, regional: 1000, measures: passingLines()},
		testRun{shape: "alone-with", c: shapeAlone, regional: 1100, measures: passingLines(), neighbours: true},
		testRun{shape: "shared-with", c: shapeShared, regional: 1200, measures: passingLines(), neighbours: true},
	)
	if r := shapeNamed(t, sum, "alone-with").Runs[0]; r.Passes || !strings.Contains(strings.Join(r.Reasons, ";"), shapeNeighbourFile) {
		t.Fatalf("alone-with: passes=%v reasons=%q, want refused naming %s", r.Passes, r.Reasons, shapeNeighbourFile)
	}
	if r := shapeNamed(t, sum, "shared-with").Runs[0]; !r.Passes || len(r.Neighbour) != 0 {
		t.Errorf("shared-with: passes=%v and the neighbour rows %+v, want a pass and no row for the neighbour CPU that no file gives", r.Passes, r.Neighbour)
	}
	if s := shapeNamed(t, sum, "shared-without"); !s.Runs[0].Void || s.Runs[0].VoidClass != voidNoReading || s.CountedFails != 0 {
		t.Errorf("shared-without: %+v, want a void run: a lost neighbour load says nothing of the shape", s.Runs[0])
	}
}

func TestShapesReportRefusesInputsItCannotDecide(t *testing.T) {
	for name, c := range map[string]struct {
		runs  []testRun
		extra bool
	}{
		"monthly total": {runs: []testRun{{shape: "x", c: shapeAlone, regional: 0, measures: passingLines()}}, extra: true},
		"share a tier": {runs: []testRun{{shape: "x", c: shapeAlone, regional: 10, measures: passingLines()},
			{shape: "x", c: shapeAlone, tier: "db-custom-48-319488", regional: 10, measures: passingLines()}}, extra: true},
		"-alone-extra": {runs: []testRun{{shape: "x", c: shapeAlone, regional: 10, measures: passingLines()}}},
	} {
		root := t.TempDir()
		args := append(testReportFlags(t, root), "-out", filepath.Join(root, "out"))
		if c.extra {
			args = append(args, "-alone-extra", writeAloneExtra(t, root))
		}
		for i, r := range c.runs {
			args = append(args, "-run", writeTestRun(t, root, i, r))
		}
		if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("err = %v, want a refusal naming %q", err, name)
		}
	}
	if err := runShapesReport(append(testReportFlags(t, t.TempDir()), "-out", t.TempDir(), "-run", "x:shared:/a", "-run", "x:alone:/b")); err == nil {
		t.Fatal("one shape given as shared and as alone was accepted")
	}
}

func TestShapesReportRefusesARunWithoutItsRunRecord(t *testing.T) {
	for name, r := range map[string]testRun{
		"no run.json":       {noRecord: true},
		"an unknown kind":   {kind: "warmup"},
		"an unknown layout": {layout: "B"},
		"no dump snapshot":  {record: map[string]any{"copy": testCopy, "wave": 1, "kind": "first", "replay_start": nil}},
		"no copy":           {record: map[string]any{"dump_snapshot": testDump1, "wave": 1, "kind": "first", "replay_start": nil}},
		"no wave":           {record: map[string]any{"dump_snapshot": testDump1, "copy": testCopy, "kind": "first", "replay_start": nil}},
	} {
		r.shape, r.c, r.regional, r.measures, r.neighbours = "x", shapeShared, 3000, passingLines(), true
		root := t.TempDir()
		arg := writeTestRun(t, root, 0, r)
		_, dir, _ := strings.Cut(arg, ":"+string(shapeShared)+":")
		if err := runShapesReport(append(testReportFlags(t, root), "-out", filepath.Join(root, "out"), "-run", arg)); err == nil || !strings.Contains(err.Error(), dir) {
			t.Fatalf("%s: err = %v, want a refusal naming the run %s", name, err, dir)
		}
	}
}

func TestShapesReportPricesAShapeAloneWithItsNeighboursInstances(t *testing.T) {
	alone := testRun{shape: "alone-32", c: shapeAlone, regional: 3500, measures: passingLines()}
	sum, err := runShapesReportOn(t, alone, alone,
		shared("prod-32", 4060, passingLines()), shared("prod-32", 4060, passingLines()))
	if err != nil {
		t.Fatal(err)
	}
	if s := shapeNamed(t, sum, "alone-32"); s.PriceRegionalUSD != 3500+testAloneExtraRegional || s.ExtrasRegionalUSD != testAloneExtraRegional {
		t.Fatalf("alone-32: regional %.0f with extras %.0f, want %.0f with %.0f", s.PriceRegionalUSD, s.ExtrasRegionalUSD, 3500+testAloneExtraRegional, testAloneExtraRegional)
	}
	if sum.Named == nil || *sum.Named != "prod-32" {
		t.Fatalf("named = %v, want prod-32: alone-32 alone is cheaper, but not with the instances its neighbours take", sum.Named)
	}
}

func TestShapesReportClimbsTheLadderOnlyWhenNoShapeCanStillBeNamed(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	void := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	sum, _ := runShapesReportOn(t,
		shared("passed-then-failed", 4000, passingLines()), shared("passed-then-failed", 4000, cpuFails),
		shared("failed", 3000, cpuFails),
	)
	if c := caseOf(t, sum, shapeShared); !c.LadderNext || len(sum.SecondRuns) != 0 {
		t.Fatalf("ladder_next=%v second_runs=%v, want the ladder: every shape has a failing counted run", c.LadderNext, sum.SecondRuns)
	}
	sum, _ = runShapesReportOn(t,
		shared("failed", 3000, cpuFails),
		shared("all-void", 3500, void),
	)
	if c := caseOf(t, sum, shapeShared); c.LadderNext || len(sum.Rerun) != 1 || sum.Rerun[0] != "all-void" {
		t.Fatalf("ladder_next=%v rerun=%v, want all-void to run again before the ladder", c.LadderNext, sum.Rerun)
	}
}

func TestShapesReportFailsAShortRunThatAlreadyMissesALimit(t *testing.T) {
	short := withLine(passingLines(), gatedLine("load.sent_over_offered", measureFail))
	sum, _ := runShapesReportOn(t,
		shared("short-and-slow", 3000, withLine(short, gatedLine("family.search.read.p95", measureFail))),
		shared("short-and-hot", 3200, withLine(short, gatedLine(measureDBCPUP95, measureFail))),
		shared("short-only", 3500, short),
	)
	for _, name := range []string{"short-and-slow", "short-and-hot"} {
		if s := shapeNamed(t, sum, name); s.CountedFails != 1 || s.Runs[0].Void {
			t.Fatalf("%s: counted_fails=%d void=%v, want a counted fail: more load only worsens a missed limit, a CPU line's as a search line's", name, s.CountedFails, s.Runs[0].Void)
		}
	}
	if s := shapeNamed(t, sum, "short-only"); !s.Runs[0].Void || s.CountedFails != 0 {
		t.Fatalf("short-only: void=%v counted_fails=%d, want void: a short run that misses nothing says nothing", s.Runs[0].Void, s.CountedFails)
	}
}

// TestARunShortOfItsPlannedLoadFailsWhereItAlsoMissesALimit: a run that fell short of the plan of a load
// by agents, as a whole or on one route, is void alone and counts as a fail beside a limit it missed.
func TestARunShortOfItsPlannedLoadFailsWhereItAlsoMissesALimit(t *testing.T) {
	t.Parallel()
	for name, line := range map[string]string{"plan": measureLoadPlan, "route": fmt.Sprintf(measureLoadRouteFormat, "GET", "/api/v1/issues/{key}")} {
		short := withLine(passingLines(), gatedLine(line, measureFail))
		sum, _ := runShapesReportOn(t,
			shared(name+"-and-hot", 3200, withLine(short, gatedLine(measureDBCPUP95, measureFail))),
			shared(name+"-only", 3500, short))
		if s := shapeNamed(t, sum, name+"-and-hot"); s.Runs[0].Void || s.CountedFails != 1 {
			t.Errorf("short of %s and over the CPU limit: void=%v counted_fails=%d, want a counted fail: less load than planned already missed", line, s.Runs[0].Void, s.CountedFails)
		}
		if s := shapeNamed(t, sum, name+"-only"); !s.Runs[0].Void || s.CountedFails != 0 {
			t.Errorf("short of %s alone: void=%v counted_fails=%d, want void", line, s.Runs[0].Void, s.CountedFails)
		}
	}
}

func TestShapesReportStopsAShapeOnRepeatedVoids(t *testing.T) {
	serverCPU := withLine(passingLines(), voidLine("void.dispatch.dispatch-0.cpu_p95", measureFail))
	embedder := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	coldGraph := withLine(passingLines(), voidLine("void.search.graph_not_walkable", measureFail))
	neverWarm := shared("graph-twice", 3400, nil)
	neverWarm.coldGraphs = []string{"meaning_vectors_p_big_hnsw"}
	short := withLine(passingLines(), gatedLine("load.sent_over_offered", measureFail))
	sum, _ := runShapesReportOn(t,
		shared("cpu-twice", 3000, serverCPU), shared("cpu-twice", 3000, passingLines()), shared("cpu-twice", 3000, serverCPU),
		shared("embed-twice", 3100, embedder), shared("embed-twice", 3100, embedder),
		shared("embed-then-short", 3200, embedder), shared("embed-then-short", 3200, short),
		shared("cpu-then-embed", 3300, serverCPU), shared("cpu-then-embed", 3300, embedder),
		neverWarm, shared("graph-twice", 3400, coldGraph),
	)
	for name, want := range map[string]string{"cpu-twice": "server's CPU", "embed-twice": voidEmbedder, "embed-then-short": voidShort, "graph-twice": voidColdGraph} {
		if s := shapeNamed(t, sum, name); !s.Out || !strings.Contains(s.Stopped, want) {
			t.Fatalf("%s: out=%v stopped=%q, want stopped naming %q", name, s.Out, s.Stopped, want)
		}
	}
	first := shapeNamed(t, sum, "graph-twice").Runs[0]
	if !first.Void || first.VoidClass != voidColdGraph || len(first.VoidReasons) != 1 ||
		!strings.Contains(first.VoidReasons[0], "meaning_vectors_p_big_hnsw") || strings.Contains(first.VoidReasons[0], "p_small") {
		t.Fatalf("graph-twice's first run = %+v, want void for a cold graph naming the large graph still cold, with no report", first)
	}
	if s := shapeNamed(t, sum, "cpu-then-embed"); s.Stopped != "" || s.Out {
		t.Fatalf("cpu-then-embed: stopped=%q, want no stop: a server-CPU void reruns on a larger fleet, and only one other void followed", s.Stopped)
	}
	if len(sum.Rerun) != 1 || sum.Rerun[0] != "cpu-then-embed" {
		t.Fatalf("rerun = %v, want cpu-then-embed alone", sum.Rerun)
	}
}

func TestShapesReportRerunsAFirstRunAtAnyPriceAndASecondOnlyBelowTheEligible(t *testing.T) {
	void := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	root := t.TempDir()
	args := append([]string{"-out", filepath.Join(root, "out"), "-second-run", "dear-96"}, runArgs(t, root, []testRun{
		shared("prod-32", 4060, passingLines()), shared("prod-32", 4060, passingLines()),
		shared("dear-64", 8000, void),
		shared("dear-48", 6000, passingLines()),
		shared("dear-96", 12000, passingLines()),
	})...)
	if err := runShapesReport(args); err != nil {
		t.Fatalf("err = %v, want prod-32 named: no cheaper shape can still be named", err)
	}
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportFile))
	if err != nil {
		t.Fatal(err)
	}
	var sum shapesSummary
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.Rerun) != 1 || sum.Rerun[0] != "dear-64" {
		t.Fatalf("rerun = %v, want dear-64: a void first run reruns whatever it costs", sum.Rerun)
	}
	if len(sum.SecondRuns) != 0 {
		t.Fatalf("second_runs = %v, want none: dear-48 costs more than prod-32, which has two passing runs", sum.SecondRuns)
	}
	if len(sum.SecondRunAsked) != 1 || sum.SecondRunAsked[0] != "dear-96" {
		t.Fatalf("second_run_asked = %v, want dear-96, asked for at any price", sum.SecondRunAsked)
	}
}

func TestShapesReportTakesAnOperatorsStop(t *testing.T) {
	root := t.TempDir()
	args := append([]string{"-out", filepath.Join(root, "out"), "-stopped", "n4-48=its copy was ready too late for its first run"},
		runArgs(t, root, []testRun{shared("n4-48", 3000, passingLines()), shared("prod-32", 4060, passingLines()), shared("prod-32", 4060, passingLines())})...)
	err := runShapesReport(args)
	sum := readShapesSummary(t, filepath.Join(root, "out"))
	if s := shapeNamed(t, sum, "n4-48"); !s.Out || s.Held || s.Stopped != "its copy was ready too late for its first run" {
		t.Fatalf("n4-48: out=%v held=%v stopped=%q, want it out on the operator's stop, as given", s.Out, s.Held, s.Stopped)
	}
	if c := caseOf(t, sum, shapeShared); err == nil || sum.Named != nil || c.Blocked == nil || !slices.Equal(c.StoppedOut, []string{"n4-48"}) {
		t.Fatalf("named=%v blocked=%v stopped_out=%v err %v, want nothing named: n4-48's stop makes the shared case wait for the architect, though prod-32 is eligible",
			sum.Named, c.Blocked, c.StoppedOut, err)
	}
	if err := runShapesReport(append(args, "-stopped", "nowhere=no such shape")); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("err = %v, want a refusal naming the stop of a shape no run gives", err)
	}
}

func TestShapesReportPassesTheSecondRunOverAStoppedOrHeldShape(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("c", 4000, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("a", 3000, nil), testDump1, testCopy, "second", 2)),
		late(on(shared("a", 3000, nil), testDump2, testCopy, "second", 1)),
	)
	if a := shapeNamed(t, sum, "a"); !a.Held || caseOf(t, sum, shapeShared).Blocked == nil || !slices.Equal(sum.SecondRuns, []string{"b"}) {
		t.Fatalf("a held=%v, second_runs=%v, want a held, the shared case waiting for the architect, and its second run on b, the next cheapest first-run pass", a.Held, sum.SecondRuns)
	}
	sum, _ = runShapesReportIn(t, t.TempDir(), []string{"-stopped", "a=its copy was ready too late"},
		shared("a", 3000, passingLines()), shared("b", 3500, passingLines()), shared("c", 4000, passingLines()))
	if !slices.Equal(sum.SecondRuns, []string{"b"}) {
		t.Fatalf("second_runs = %v, want b: a, the cheapest first-run pass, is stopped", sum.SecondRuns)
	}
}

func TestShapesReportTakesTheDatabaseOwnersRulingOnAHeldShape(t *testing.T) {
	runs := []testRun{
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("steady", 3500, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("steady", 3500, passingLines()), testDump1, testCopy, "second", 3),
		late(on(shared("a", 3000, nil), testDump1, testCopy, "second", 2)),
		late(on(shared("a", 3000, nil), testDump2, testCopy, "second", 1)),
	}
	want := shapeHeldRuling{Ruling: shapeHeldStop, Reference: "ruling-stop"}
	sum, _ := runShapesReportIn(t, t.TempDir(), []string{"-held-ruling", "a=stop:ruling-stop"}, runs...)
	a := shapeNamed(t, sum, "a")
	if a.HeldRuling == nil || *a.HeldRuling != want || !a.Held || !a.Out || a.StopResolution == "" || caseOf(t, sum, shapeShared).Blocked != nil || len(sum.NextDump) != 0 || sum.Named == nil || *sum.Named != "steady" {
		t.Fatalf("stop: a held_ruling=%+v held=%v out=%v stop_resolution=%q, next_dump=%v, named=%v, want the ruling posted as the hold's resolution, a kept out, no run of a owed and steady named",
			a.HeldRuling, a.Held, a.Out, a.StopResolution, sum.NextDump, sum.Named)
	}
	root := t.TempDir()
	sum, err := runShapesReportIn(t, root, []string{"-held-ruling", "a=first:ruling-first"}, runs...)
	if a := shapeNamed(t, sum, "a"); a.HeldRuling == nil || a.HeldRuling.Ruling != shapeHeldFirst || a.Out || a.Stopped != "" || caseOf(t, sum, shapeShared).Blocked != nil {
		t.Fatalf("first: a held_ruling=%+v out=%v stopped=%q, want a back in the campaign, pending again", a.HeldRuling, a.Out, a.Stopped)
	}
	if len(sum.NextDump) != 1 || sum.NextDump[0].Shape != "a" || sum.NextDump[0].HeldRuling != shapeHeldFirst || err == nil || sum.Named != nil {
		t.Fatalf("first: next_dump=%+v named=%v err %v, want a's run owed first on the next dump, and steady, dearer, not named before a is judged", sum.NextDump, sum.Named, err)
	}
	if md, readErr := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile)); readErr != nil || !strings.Contains(string(md), "ruling-first") {
		t.Fatalf("SHAPES.md (%v) does not post the ruling's reference:\n%s", readErr, md)
	}
	for _, flags := range [][]string{{"-held-ruling", "a=window:ruling-window"}, {"-held-ruling", "a=window:ruling-window", "-stop-resolution", "a=answer-a"}} {
		sum, err = runShapesReportIn(t, t.TempDir(), flags, runs...)
		if a := shapeNamed(t, sum, "a"); !a.Out || !strings.Contains(a.Stopped, "ruling-window") || a.StopResolution != "" || a.WindowRuling != nil ||
			caseOf(t, sum, shapeShared).Blocked == nil || len(sum.NextDump) != 0 || err == nil || sum.Named != nil {
			t.Fatalf("%v: a out=%v stopped=%q stop_resolution=%q window_ruling=%+v, next_dump=%+v named=%v err %v, want a out on no dump with no resolution, the case waiting and nothing named",
				flags, a.Out, a.Stopped, a.StopResolution, a.WindowRuling, sum.NextDump, sum.Named, err)
		}
	}
	sum, _ = runShapesReportIn(t, t.TempDir(), []string{"-held-ruling", "a=window:ruling-window", "-window-ruling", "a=first:window-first"}, runs...)
	if a := shapeNamed(t, sum, "a"); a.Out || a.HeldRuling == nil || a.HeldRuling.Ruling != shapeHeldWindow || a.WindowRuling == nil || a.WindowRuling.Reference != "window-first" ||
		len(sum.NextDump) != 1 || sum.NextDump[0].HeldRuling != shapeHeldFirst {
		t.Fatalf("window ruled first: a out=%v held_ruling=%+v window_ruling=%+v next_dump=%+v, want a pending again, its run owed first", a.Out, a.HeldRuling, a.WindowRuling, sum.NextDump)
	}
	sum, err = runShapesReportIn(t, t.TempDir(), []string{"-held-ruling", "a=window:ruling-window", "-window-ruling", "a=stop:window-stop"}, runs...)
	if a := shapeNamed(t, sum, "a"); err != nil || !a.Out || !strings.Contains(a.StopResolution, "window-stop") || sum.Named == nil || *sum.Named != "steady" {
		t.Fatalf("window ruled stop: a out=%v stop_resolution=%q, named=%v err %v, want the window's stop posted as a's resolution and steady named", a.Out, a.StopResolution, sum.Named, err)
	}
	judged := append(slices.Clone(runs), on(shared("a", 3000, passingLines()), testDump3, testCopy, "second", 1))
	sum, err = runShapesReportIn(t, t.TempDir(), []string{"-held-ruling", "a=first:ruling-first"}, judged...)
	if err != nil || sum.Named == nil || *sum.Named != "a" || len(sum.NextDump) != 0 {
		t.Fatalf("named=%v next_dump=%+v err %v, want a named: its own run on dump 3, its second pass, judged it", sum.Named, sum.NextDump, err)
	}
	for _, c := range []struct {
		flags []string
		want  string
	}{
		{[]string{"-held-ruling", "steady=stop:ruling-steady"}, "steady"},
		{[]string{"-held-ruling", "nowhere=stop:ruling-nowhere"}, "nowhere"},
		{[]string{"-held-ruling", "a=later:ruling-a"}, "a=later:ruling-a"},
		{[]string{"-held-ruling", "a=person:ruling-a"}, "a=person:ruling-a"},
		{[]string{"-held-ruling", "a=stop"}, "a=stop"},
		{[]string{"-held-ruling", "a=window:ruling-a", "-held-ruling", "a=stop:answer-a"}, "answer-a"},
		{[]string{"-window-ruling", "a=first:window-a"}, "window-a"},
		{[]string{"-held-ruling", "a=first:ruling-a", "-window-ruling", "a=stop:window-a"}, "window-a"},
		{[]string{"-held-ruling", "a=window:ruling-a", "-window-ruling", "a=window:window-a"}, "a=window:window-a"},
		{[]string{"-window-ruling", "steady=stop:window-steady"}, "steady"},
	} {
		root := t.TempDir()
		args := append(append([]string{"-out", filepath.Join(root, "out")}, c.flags...), runArgs(t, root, runs)...)
		if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%v: err = %v, want a refusal naming %s: on a held shape the database owner rules stop, first or window, and the window's ruling first or stop, each with its reference", c.flags, err, c.want)
		}
	}
}

func TestShapesReportHoldsAShapeRuledFirstAgainAndTakesANewRuling(t *testing.T) {
	lateA := func(dump string, wave int) testRun {
		return late(on(shared("a", 3000, nil), dump, testCopy, "second", wave))
	}
	runs := []testRun{
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("steady", 3500, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("steady", 3500, passingLines()), testDump1, testCopy, "second", 3),
		lateA(testDump1, 2), lateA(testDump2, 1), lateA(testDump3, 1), lateA("2026-12-22T06:00:00Z", 1),
	}
	for _, first := range [][]string{{"-held-ruling", "a=first:ruling-1"}, {"-held-ruling", "a=window:ruling-1", "-window-ruling", "a=first:window-1"}} {
		sum, err := runShapesReportIn(t, t.TempDir(), first, runs...)
		if a := shapeNamed(t, sum, "a"); !a.Held || !a.Out || a.HeldRuling != nil || a.WindowRuling != nil || caseOf(t, sum, shapeShared).Blocked == nil ||
			slices.ContainsFunc(sum.NextDump, func(n shapeNextDumpRun) bool { return n.Shape == "a" }) || err == nil || sum.Named != nil {
			t.Fatalf("%v: a held=%v out=%v held_ruling=%+v window_ruling=%+v, next_dump=%+v, named=%v, want a held again, out with no ruling on its new hold, no run of it owed and nothing named",
				first, a.Held, a.Out, a.HeldRuling, a.WindowRuling, sum.NextDump, sum.Named)
		}
		sum, err = runShapesReportIn(t, t.TempDir(), append(slices.Clone(first), "-held-ruling", "a=stop:ruling-2"), runs...)
		if a := shapeNamed(t, sum, "a"); a.HeldRuling == nil || a.HeldRuling.Reference != "ruling-2" || !a.Out || a.StopResolution == "" || err != nil || sum.Named == nil || *sum.Named != "steady" {
			t.Fatalf("%v: a held_ruling=%+v out=%v stop_resolution=%q, named=%v err %v, want the new hold's stop ruling posted and steady named", first, a.HeldRuling, a.Out, a.StopResolution, sum.Named, err)
		}
	}
	root := t.TempDir()
	args := append([]string{"-out", filepath.Join(root, "out"), "-held-ruling", "a=first:ruling-1", "-held-ruling", "a=first:ruling-2", "-held-ruling", "a=stop:ruling-3"},
		runArgs(t, root, runs)...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "ruling-3") {
		t.Fatalf("err = %v, want a refusal naming ruling-3, a ruling for a third hold the rule has not made", err)
	}
}

func TestShapesReportKeepsTheVerdictOfARunWhoseJobEndedAfterIt(t *testing.T) {
	prod, alone := specRun(t, "prod-32", 7176.50, passingLines()), specRun(t, "alone-32", 7176.50, passingLines())
	runs := []testRun{shipping(prod, "prewarm-stop.json"), on(prod, testDump1, testCopy, "second", 2), alone, on(alone, testDump1, testCopy, "second", 2)}
	root := t.TempDir()
	flags := []string{"-table", lostTable(t, root),
		"-job-ended", filepath.Join(root, "prod-32-0") + "=evicted", "-job-ended", filepath.Join(root, "alone-32-3") + "=evicted"}
	sum, err := runShapesReportIn(t, root, flags, runs...)
	p, a := shapeNamed(t, sum, "prod-32"), shapeNamed(t, sum, "alone-32")
	if err != nil || sum.Named == nil || *sum.Named != "prod-32" || p.CountedPasses != 2 || p.Stopped != "" || a.CountedPasses != 2 {
		t.Fatalf("named=%v err %v, prod-32 counted passes %d stopped %q, alone-32 counted passes %d, want both runs' verdicts kept and prod-32 named",
			sum.Named, err, p.CountedPasses, p.Stopped, a.CountedPasses)
	}
	if r := p.Runs[0]; r.JobEnded != "evicted" || !slices.Equal(r.Lost, []string{"prewarm-restart.json", "prewarm-restart-2.json", "related-checks.json"}) {
		t.Fatalf("prod-32's first run: job_ended %q lost %v, want its two restarts' and its related checks' readings posted as lost", r.JobEnded, r.Lost)
	}
	if r := a.Runs[1]; r.JobEnded != "evicted" || !slices.Equal(r.Lost, []string{"related-checks.json"}) {
		t.Fatalf("alone-32's second run: job_ended %q lost %v, want its related checks' alone: a second run takes no restart step", r.JobEnded, r.Lost)
	}
	for name, args := range map[string][]string{
		"ghost":  {"-table", flags[1], "-job-ended", filepath.Join(root, "ghost") + "=evicted"},
		"-table": {"-job-ended", filepath.Join(root, "prod-32-0") + "=evicted"},
	} {
		if err := runShapesReport(append(append([]string{"-out", t.TempDir(), "-alone-extra", writeAloneExtra(t, root)}, args...), runArgs(t, root, runs)...)); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("err = %v, want a refusal naming %s", err, name)
		}
	}
}

// A run that somebody ends after its restart leaves no shape.json and nothing of the steps that were still to come.
func TestShapesReportCountsTheJudgedHourOfARunEndedAfterItsRestart(t *testing.T) {
	ended := shipping(specRun(t, "prod-32", 7176.50, passingLines()), "prewarm-stop.json", "prewarm-restart.json", "prewarm-restart-2.json")
	ended.files[shapeRecordFile] = nil
	ended.files[copyRecordFile] = map[string]any{"ready_at": testDump1, "source": map[string]any{"kind": copySourceDump}}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-table", lostTable(t, root), "-job-ended", filepath.Join(root, "prod-32-0") + "=its instance was deleted"}, ended)
	p := shapeNamed(t, sum, "prod-32")
	if r := p.Runs[0]; !r.Counted || r.Void || p.CountedPasses != 1 || p.Stopped != "" {
		t.Errorf("the ended run: counted=%v void %q passes %d stopped %q, want its judged hour counted as a pass", r.Counted, r.VoidReasons, p.CountedPasses, p.Stopped)
	}
}

func TestShapesReportOfADryRunNamesEachPlannedStepWithNoRecord(t *testing.T) {
	restarts := []string{"prewarm-stop.json", "prewarm-restart.json", "prewarm-restart-2.json"}
	for name, c := range map[string]struct {
		held, lacks []string
		noTable     bool
		running     bool
		uncounted   bool
		says        string
	}{
		"every step has its record": {held: restarts},
		"two restarts never ran":    {held: restarts[:1], lacks: restarts[1:], says: "prewarm-restart.json, prewarm-restart-2.json"},
		"its restarts are to come":  {held: restarts[:1], lacks: restarts[1:], running: true, says: "restarts not run yet"},
		"its run does not count":    {held: restarts[:1], lacks: restarts[1:], uncounted: true, says: "prewarm-restart.json, prewarm-restart-2.json"},
		"nothing names its steps":   {held: restarts, noTable: true, says: "nothing names its planned steps"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			var table []string
			if !c.noTable {
				table = []string{"-table", lostTable(t, root)}
			}
			run := shipping(specRun(t, "prod-32", 7176.50, passingLines()), c.held...)
			if c.uncounted {
				run.settings = []map[string]any{}
			}
			flags := append(slices.Clone(table), "-recall-not-gating")
			if c.running {
				flags = append(flags, "-running", filepath.Join(root, "prod-32-0"))
			}
			sum, _ := runShapesReportIn(t, root, flags, run)
			r := shapeNamed(t, sum, "prod-32").Runs[0]
			decision := reportDecision(t, filepath.Join(root, "out"))
			if r.Counted == c.uncounted || !slices.Equal(r.Lacks, c.lacks) {
				t.Errorf("counted=%v lacks %v, want the run's verdict as it was and %v named", r.Counted, r.Lacks, c.lacks)
			}
			if (c.says != "") != strings.Contains(decision, "not complete") || !strings.Contains(decision, c.says) || c.running != strings.Contains(decision, "not run yet") {
				t.Errorf("the dry run's decision is %q, want this half called not complete: %t, with %q", decision, c.says != "", c.says)
			}
			runShapesReportIn(t, root, table, run)
			if decision := reportDecision(t, filepath.Join(root, "out")); strings.Contains(decision, "not complete") {
				t.Errorf("a campaign's decision is %q, want no word of the steps still to come: its run counts before they have run", decision)
			}
		})
	}
}

func TestShapesReportTakesTheVerdictOfARunWhoseJobEndedWithAndWithoutARecallCheck(t *testing.T) {
	runs := []testRun{withRecall(specRun(t, "prod-32", 7176.50, passingLines()), recallNone), specRun(t, "large-48", 9204.14, passingLines())}
	for _, recall := range []bool{false, true} {
		root := t.TempDir()
		flags := []string{"-table", writeTable(t, root, specLadders, specTableShapes()), "-job-ended", filepath.Join(root, "prod-32-0") + "=failed after its step 2"}
		if recall {
			flags = append(flags, "-recall", testCopy+"="+writeRecall(t, root, "scratch-large-48-1", testCommit, true))
		}
		sum, _ := runShapesReportIn(t, root, flags, runs...)
		if p := shapeNamed(t, sum, "prod-32"); p.CountedPasses != 1 || p.Stopped != "" || p.Out || p.Runs[0].Pending != "" || len(p.Runs[0].Lost) == 0 {
			t.Errorf("with its copy's check given %v: prod-32 counted passes %d stopped %q out %v pending %q lost %v, want its step-2 readings' verdict taken, a pass, no stop and its lost readings posted",
				recall, p.CountedPasses, p.Stopped, p.Out, p.Runs[0].Pending, p.Runs[0].Lost)
		}
	}
}

func TestShapesReportOwesTheTakenShapesLostReadingsOneRunOfTheLostRunsKind(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	prod, alone := specRun(t, "prod-32", 7176.50, passingLines()), specRun(t, "alone-32", 7176.50, passingLines())
	base := []testRun{shipping(prod, "prewarm-stop.json"), on(prod, testDump1, testCopy, "second", 2), alone, on(alone, testDump1, testCopy, "second", 2)}
	report := func(ended []int, extra []string, runs ...testRun) (shapesSummary, string, error) {
		root := t.TempDir()
		flags := append([]string{"-table", lostTable(t, root)}, extra...)
		for _, i := range ended {
			flags = append(flags, "-job-ended", filepath.Join(root, fmt.Sprintf("%s-%d", runs[i].shape, i))+"=evicted")
		}
		sum, err := runShapesReportIn(t, root, flags, runs...)
		return sum, root, err
	}
	sum, root, err := report([]int{0, 2}, nil, base...)
	if a := shapeNamed(t, sum, "alone-32"); err != nil || len(sum.NextDump) != 1 || len(a.Runs[0].Lost) == 0 || !a.Eligible {
		t.Fatalf("err %v, next_dump %+v, alone-32 lost %v eligible %v, want one run owed, and alone-32's lost readings posted and owed nothing: it is not taken",
			err, sum.NextDump, a.Runs[0].Lost, a.Eligible)
	}
	if n := sum.NextDump[0]; n.Shape != "prod-32" || n.Kind != shapeKindFirst || n.Dir != filepath.Join(root, "prod-32-0") || !slices.Equal(n.Steps, []string{"1", "2", "restart", "restart-2"}) {
		t.Fatalf("next_dump = %+v, want prod-32's first run owed again, running steps 1, 2, restart and restart-2 alone", n)
	}
	owed := on(prod, testDump2, testCopy, "first", 1)
	sum, root, err = report([]int{0, 2}, nil, append(slices.Clone(base), owed)...)
	if p := shapeNamed(t, sum, "prod-32"); err != nil || len(sum.NextDump) != 0 || p.CountedPasses != 3 ||
		p.Runs[0].ReadFrom != filepath.Join(root, "prod-32-4") || p.Runs[2].ForLost != filepath.Join(root, "prod-32-0") {
		t.Fatalf("err %v, next_dump %+v, prod-32 counted passes %d, read_from %q, for_lost %q, want nothing owed, the owed run counted and the lost readings read from it",
			err, sum.NextDump, p.CountedPasses, p.Runs[0].ReadFrom, p.Runs[2].ForLost)
	}
	sum, root, _ = report([]int{0, 2}, []string{"-taken", "prod-32"}, append(slices.Clone(base), on(specRun(t, "prod-32", 7176.50, cpuFails), testDump2, testCopy, "first", 1))...)
	if p := shapeNamed(t, sum, "prod-32"); sum.TakeAgain == nil || !strings.Contains(*sum.TakeAgain, filepath.Join(root, "prod-32-4")) || !p.Out || p.Eligible || sum.Named != nil {
		t.Fatalf("take_again = %v, prod-32 out %v eligible %v, named %v, want prod-32's failed run for its lost readings posted, the owner taking a shape again, and prod-32 failed and not named",
			sum.TakeAgain, p.Out, p.Eligible, sum.Named)
	}
	sum, _, _ = report([]int{0, 2}, nil, append(slices.Clone(base), late(on(prod, testDump2, testCopy, "first", 1)))...)
	if len(sum.NextDump) != 1 || sum.NextDump[0].Kind != shapeKindFirst || !slices.Equal(sum.NextDump[0].Steps, []string{"1", "2", "restart", "restart-2"}) {
		t.Fatalf("next_dump = %+v, want the late owed run owed again on its steps, a late run like any of the shape's", sum.NextDump)
	}
	again := append(slices.Clone(base), shipping(on(prod, testDump2, testCopy, "first", 1), "prewarm-restart.json", "related-checks.json"))
	sum, _, err = report([]int{0, 2, 4}, nil, again...)
	if p := shapeNamed(t, sum, "prod-32"); !p.Held || !p.Out || !slices.Equal(p.Runs[2].Lost, []string{"prewarm-restart-2.json"}) || len(sum.NextDump) != 0 || err == nil || sum.Named != nil {
		t.Fatalf("prod-32 held=%v out=%v, owed run lost %v, next_dump %+v, named %v, want it held for the owner's ruling on the readings lost twice, nothing owed and nothing named",
			p.Held, p.Out, p.Runs[2].Lost, sum.NextDump, sum.Named)
	}
	sum, _, _ = report([]int{0, 2, 4}, []string{"-held-ruling", "prod-32=first:ruling-lost"}, again...)
	if len(sum.NextDump) != 1 || sum.NextDump[0].HeldRuling != shapeHeldFirst || !slices.Equal(sum.NextDump[0].Steps, []string{"1", "2", "restart-2"}) {
		t.Fatalf("next_dump = %+v, want prod-32, ruled first, owed a run first for restart-2 alone", sum.NextDump)
	}
}

func TestShapesReportMovesTheRunsOfACopyWhoseRecallCheckHadNoResultAndStopsTheCopyOnTwoDumpsInARow(t *testing.T) {
	aOn := func(dump, copyID string) testRun {
		return withRecall(on(shared("a", 3000, passingLines()), dump, copyID, "first", 1), recallNone)
	}
	b := on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1)
	lost := func(copyID, dump string) []string { return []string{"-host-lost", copyID + "@" + dump} }
	sum, _ := runShapesReportIn(t, t.TempDir(), lost("copy-aprime", testDump1), aOn(testDump1, "copy-aprime"), b)
	if a := shapeNamed(t, sum, "a"); !a.Runs[0].NextDump || a.Runs[0].Pending != "" || a.CountedPasses != 0 || slices.Contains(sum.Pending, "a") || !slices.Equal(owedNextDump(sum), []string{"a:first"}) {
		t.Fatalf("a's run next_dump=%v pending=%q, pending %v, next_dump %v, want a's run late to the next dump, pending on nothing", a.Runs[0].NextDump, a.Runs[0].Pending, sum.Pending, owedNextDump(sum))
	}
	root := t.TempDir()
	record := filepath.Join(root, "recall-no-result.json")
	if err := os.WriteFile(record, []byte(`{"instance": "scratch-a-0", "server_commit": "`+testCommit+`", "command_sha256": "5eed", "exit_status": 1, "outcome": "no_result"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sum, _ = runShapesReportIn(t, root, append([]string{"-recall", "copy-aprime=" + record}, lost("copy-aprime-2", testDump2)...),
		aOn(testDump1, "copy-aprime"), b, aOn(testDump2, "copy-aprime-2"))
	a, c := shapeNamed(t, sum, "a"), caseOf(t, sum, shapeShared)
	if a.Held || a.Out || a.Stopped != "" || a.Runs[0].Void || !a.Runs[0].NextDump || slices.Contains(sum.Rerun, "a") || len(sum.NextDump) != 0 || c.Blocked == nil {
		t.Fatalf("a held=%v out=%v stopped=%q, rerun %v, next_dump %v, blocked %v, want a no shape stop and no hold, nothing of it run again and its case waiting for the architect",
			a.Held, a.Out, a.Stopped, sum.Rerun, owedNextDump(sum), c.Blocked)
	}
	if len(sum.CopiesStopped) != 1 || sum.CopiesStopped[0].Copy != "copy-aprime-2" || !slices.Equal(sum.CopiesStopped[0].Shapes, []string{"a"}) {
		t.Fatalf("copies_stopped = %+v, want copy-aprime-2's runs, a's, stopped: no result on two dumps in a row", sum.CopiesStopped)
	}
	if i := slices.IndexFunc(sum.Recalls, func(r shapeRecall) bool { return r.Copy == "copy-aprime" }); i < 0 || sum.Recalls[i].Outcome != shapeRecallNoResult || a.Runs[0].VoidClass != "" {
		t.Fatalf("recalls = %+v, want copy-aprime's check posted with no result", sum.Recalls)
	}
	s := func(kind string) testRun { return on(shared("s", 4000, passingLines()), testDump2, "copy-2", kind, 1) }
	sum, _ = runShapesReportIn(t, t.TempDir(), lost("copy-2", testDump2), on(shared("s", 4000, passingLines()), testDump1, testCopy, "first", 1),
		withRecall(s("second"), recallNone), s("control"), s("control-delay"))
	owedRuns := owedNextDump(sum)
	slices.Sort(owedRuns)
	if !slices.Equal(owedRuns, []string{"s:control", "s:control-delay", "s:second"}) {
		t.Fatalf("next_dump = %v, want s's second run and both its controls owed together", owedRuns)
	}
	for _, c := range []struct{ value, want string }{
		{testCopy + "@" + testDump1, testCopy},
		{"nowhere@" + testDump1, "nowhere"},
		{"copy-aprime", "copy-aprime"},
	} {
		root := t.TempDir()
		args := append([]string{"-out", filepath.Join(root, "out"), "-host-lost", c.value}, runArgs(t, root, []testRun{aOn(testDump1, "copy-aprime"), b})...)
		if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("-host-lost %s: err = %v, want a refusal naming %s", c.value, err, c.want)
		}
	}
}

func TestShapesReportHoldsTheRunsOfACopyWhoseRecallControlNeverFell(t *testing.T) {
	root := t.TempDir()
	record := filepath.Join(root, "recall-control.json")
	if err := os.WriteFile(record, []byte(`{"instance": "scratch-a-0", "server_commit": "`+testCommit+`", "command_sha256": "5eed", "exit_status": 1,
		"outcome": "control_never_falls", "readings": [{"kind": "issue", "case": "related", "form": "hnsw", "mean": 0.995}], "controls": [{"kind": "issue", "mean": 0.999}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sum, _ := runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + record},
		withRecall(on(shared("a", 3000, passingLines()), testDump1, "copy-aprime", "first", 1), recallNone),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1))
	if len(sum.CopiesHeldCheck) != 1 || sum.CopiesHeldCheck[0].Copy != "copy-aprime" || !slices.Equal(sum.CopiesHeldCheck[0].Shapes, []string{"a"}) {
		t.Fatalf("copies_held_check = %+v, want copy-aprime's runs, a's, held for the architect", sum.CopiesHeldCheck)
	}
	if a := shapeNamed(t, sum, "a"); a.Runs[0].Void || a.Runs[0].NextDump || a.CountedPasses != 0 || a.Held || a.Stopped != "" || len(sum.NextDump) != 0 ||
		slices.Contains(sum.Rerun, "a") || len(sum.CopiesStopped) != 0 || caseOf(t, sum, shapeShared).Blocked == nil {
		t.Fatalf("a's run void=%v next_dump=%v, counted passes %d, held %v stopped %q, next_dump %v, rerun %v, copies_stopped %+v, blocked %v, want a's run held: no verdict, no rerun, no shape stop and its case waiting",
			a.Runs[0].Void, a.Runs[0].NextDump, a.CountedPasses, a.Held, a.Stopped, owedNextDump(sum), sum.Rerun, sum.CopiesStopped, caseOf(t, sum, shapeShared).Blocked)
	}
	if err := runShapesReport(append([]string{"-out", filepath.Join(t.TempDir(), "out"), "-recall", "copy-aprime=" + writeRecallForm(t, root)},
		runArgs(t, t.TempDir(), []testRun{withRecall(on(shared("a", 3000, passingLines()), testDump1, "copy-aprime", "first", 1), recallNone)})...)); err == nil || !strings.Contains(err.Error(), "outcome") {
		t.Fatalf("err = %v, want a record with no outcome refused, naming it", err)
	}
}

func TestShapesReportHoldsACopysRunsOnAnInvalidRecallCheckUntilALaterRecordReplacesIt(t *testing.T) {
	record := func(root, name, instance, outcome, endedAt string, exit int) string {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"instance": %q, "server_commit": %q, "command_sha256": "5eed", "ended_at": %q, "exit_status": %d, "outcome": %q, "output_tail": ["V|%s"]}`,
			instance, testCommit, endedAt, exit, outcome, outcome)), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	aOn := func(dump, copyID string) testRun {
		return withRecall(on(shared("a", 3000, passingLines()), dump, copyID, "first", 1), recallNone)
	}
	b := on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1)
	root := t.TempDir()
	invalid := record(root, "invalid.json", "scratch-a-0", shapeRecallInvalid, "2026-12-01T20:30:00Z", 2)
	sum, _ := runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + invalid, "-recall", "copy-aprime-2=" + record(root, "miss.json", "scratch-a-2", shapeRecallMiss, "2026-12-08T20:30:00Z", 1)},
		aOn(testDump1, "copy-aprime"), b, aOn(testDump2, "copy-aprime-2"))
	a := shapeNamed(t, sum, "a")
	if len(sum.CopiesHeldCheck) != 1 || sum.CopiesHeldCheck[0].Copy != "copy-aprime" || !strings.Contains(sum.CopiesHeldCheck[0].Reason, "invalid") ||
		a.Runs[0].Void || a.Runs[0].NextDump || a.Runs[0].Pending == "" {
		t.Fatalf("copies_held_check %+v, a's dump-1 run void=%v next_dump=%v pending=%q, want copy-aprime's runs held for its invalid check, with no verdict and nothing moved",
			sum.CopiesHeldCheck, a.Runs[0].Void, a.Runs[0].NextDump, a.Runs[0].Pending)
	}
	if len(sum.CopiesStopped) != 1 || sum.CopiesStopped[0].Copy != "copy-aprime-2" || !slices.Equal(sum.CopiesStopped[0].Shapes, []string{"a"}) {
		t.Fatalf("copies_stopped = %+v, want copy-aprime-2's runs, a's, stopped: the invalid check and the miss are two dumps in a row with no pass", sum.CopiesStopped)
	}
	root = t.TempDir()
	invalid = record(root, "invalid.json", "scratch-a-0", shapeRecallInvalid, "2026-12-01T20:30:00Z", 2)
	sum, _ = runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + invalid, "-recall", "copy-aprime-2=" + record(root, "noproof.json", "scratch-a-2", shapeRecallControlNeverFalls, "2026-12-08T20:30:00Z", 0)},
		aOn(testDump1, "copy-aprime"), b, aOn(testDump2, "copy-aprime-2"))
	if len(sum.CopiesStopped) != 1 || sum.CopiesStopped[0].Copy != "copy-aprime-2" || len(sum.CopiesHeldCheck) != 2 {
		t.Fatalf("copies_stopped %+v, copies_held_check %+v, want copy-aprime-2's runs stopped and both dumps' runs held", sum.CopiesStopped, sum.CopiesHeldCheck)
	}
	root = t.TempDir()
	invalid = record(root, "invalid.json", "scratch-a-0", shapeRecallInvalid, "2026-12-01T20:30:00Z", 2)
	pass := record(root, "pass.json", "scratch-a-0", shapeRecallPass, "2026-12-01T23:00:00Z", 0)
	sum, _ = runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + pass, "-recall", "copy-aprime=" + invalid}, aOn(testDump1, "copy-aprime"), b)
	i := slices.IndexFunc(sum.Recalls, func(r shapeRecall) bool { return r.Copy == "copy-aprime" })
	if a := shapeNamed(t, sum, "a"); len(sum.CopiesHeldCheck) != 0 || a.CountedPasses != 1 || i < 0 || sum.Recalls[i].Outcome != shapeRecallPass {
		t.Fatalf("copies_held_check %+v, a counted passes %d, recalls %+v, want the later passing check read: a's run counted", sum.CopiesHeldCheck, a.CountedPasses, sum.Recalls)
	}
	root = t.TempDir()
	invalid = record(root, "invalid.json", "scratch-a-0", shapeRecallInvalid, "2026-12-01T20:30:00Z", 2)
	args := append([]string{"-out", filepath.Join(root, "out"), "-alone-extra", writeAloneExtra(t, root), "-recall", "copy-aprime=" + invalid, "-recall", "copy-aprime=" + invalid},
		runArgs(t, root, []testRun{aOn(testDump1, "copy-aprime")})...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "ended at") {
		t.Fatalf("err = %v, want two records of one check at one ended_at refused", err)
	}
}

func TestShapesReportLetsNoRecallCheckGateAVerdictUnderRecallNotGating(t *testing.T) {
	root := t.TempDir()
	invalid := filepath.Join(root, "invalid.json")
	if err := os.WriteFile(invalid, []byte(`{"instance": "scratch-b-2", "server_commit": "`+testCommit+`", "ended_at": "2026-12-01T20:30:00Z", "exit_status": 0, "outcome": "invalid"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := withRecall(on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1), recallNone)
	runs := []testRun{a, a, withRecall(on(shared("b", 3500, passingLines()), testDump1, "copy-b", "first", 1), recallNone)}
	sum, err := runShapesReportIn(t, root, []string{"-recall-not-gating", "-recall", "copy-b=" + invalid}, runs...)
	if !sum.RecallNotGating || len(sum.Pending) != 0 || len(sum.CopiesHeldCheck) != 0 || len(sum.Recalls) != 1 || shapeNamed(t, sum, "b").CountedPasses != 1 ||
		err != nil || sum.Named == nil || *sum.Named != "a" {
		t.Fatalf("recall_not_gating %v, pending %v, copies_held_check %+v, recalls %d, b counted passes %d, named %v err %v, want every verdict taken, the check posted, and a named",
			sum.RecallNotGating, sum.Pending, sum.CopiesHeldCheck, len(sum.Recalls), shapeNamed(t, sum, "b").CountedPasses, sum.Named, err)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	if first := strings.Split(string(md), "\n")[2]; strings.Count(first, "copy "+testCopy+" ") != 1 || !strings.Contains(first, "no record") || !strings.Contains(first, "ended invalid") {
		t.Errorf("SHAPES.md opens with %q, want copy-b's invalid check and, once, the copy %s, whose check gave no record", first, testCopy)
	}
	args := append([]string{"-out", filepath.Join(t.TempDir(), "out"), "-recall-not-gating", "-host-lost", testCopy + "@" + testDump1}, runArgs(t, t.TempDir(), runs[:1])...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "-recall-not-gating") {
		t.Fatalf("err = %v, want -host-lost refused beside -recall-not-gating", err)
	}
}

func TestShapesReportNamesTheCheapestPassingShapeWithNoRecallCheck(t *testing.T) {
	const said = "no recall check ran, the plan asks for none, and recall was not measured at this size"
	root := t.TempDir()
	a := withRecall(shared("a", 3000, passingLines()), recallNone)
	sum, err := runShapesReportIn(t, root, nil, a, a, withRecall(on(shared("b", 3500, passingLines()), testDump1, "copy-b", "first", 1), recallNone))
	if err != nil || sum.Named == nil || *sum.Named != "a" || len(sum.Pending) != 0 || sum.RecallCheck != said {
		t.Fatalf("named %v, pending %v, recall_check %q, err %v, want a named, nothing pending and %q", sum.Named, sum.Pending, sum.RecallCheck, err, said)
	}
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	if md := strings.ToLower(string(b)); strings.Count(md, said) != 1 || strings.Contains(md, "recall at ten times") || strings.Contains(md, "recall check on its dump") {
		t.Errorf("%s does not say %q once, or speaks of a check's result:\n%s", shapesReportMarkdownFile, said, b)
	}
}

func TestShapesReportSaysThatNoRecallCheckRan(t *testing.T) {
	const said = "no recall check ran, the plan asks for none, and recall was not measured at this size"
	run := withRecall(on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1), recallNone)
	root := t.TempDir()
	if sum, err := runShapesReportIn(t, root, []string{"-recall-not-gating", "-rehearsal", "a first try", "-no-recall-check"}, run); sum.RecallCheck != said {
		t.Fatalf("shapes.json's recall_check is %q (run error %v), want %q", sum.RecallCheck, err, said)
	}
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	md := string(b)
	_, checks, _ := strings.Cut(md, "## Recall checks")
	checks, _, _ = strings.Cut(checks, "\n## ")
	if d := reportDecision(t, filepath.Join(root, "out")); !strings.Contains(d, said) || !strings.Contains(strings.ToLower(checks), said) || strings.Contains(md, "has given no record") {
		t.Errorf("the decision %q and the section of the recall checks %q do not both say %q, or a check is said to have given no record", d, checks, said)
	}
}

func TestShapesReportTakesASetupStopOnADryRunsRecordAlone(t *testing.T) {
	stop := func(root string) string {
		path := filepath.Join(root, "setup-stop.json")
		if err := os.WriteFile(path, []byte(`{"instance": "scratch-a-0", "server_commit": "`+testCommit+`", "ended_at": "2026-12-01T20:30:00Z", "exit_status": 4, `+
			`"outcome": "setup_stop", "not_ready": "pass_index:search_items(project_key,kind,issue_key)"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	a := withRecall(on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1), recallNone)
	root := t.TempDir()
	sum, err := runShapesReportIn(t, root, []string{"-recall-not-gating", "-recall", testCopy + "=" + stop(root)}, a, a)
	if err != nil || len(sum.Recalls) != 1 || sum.Recalls[0].Outcome != shapeRecallSetupStop || sum.Recalls[0].NotReady == "" || len(sum.CopiesStopped) != 0 ||
		len(sum.CopiesHeldCheck) != 0 || len(sum.NextDump) != 0 || len(sum.Pending) != 0 || sum.Named == nil || *sum.Named != "a" {
		t.Fatalf("err %v, recalls %+v, copies_stopped %+v, copies_held_check %+v, next_dump %+v, pending %v, named %v, want the dry run's setup stop posted with what was not ready, no stop, no hold, nothing moved and a named",
			err, sum.Recalls, sum.CopiesStopped, sum.CopiesHeldCheck, sum.NextDump, sum.Pending, sum.Named)
	}
	root = t.TempDir()
	args := append([]string{"-out", filepath.Join(root, "out"), "-recall", testCopy + "=" + stop(root)}, runArgs(t, root, []testRun{a, a})...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), shapeRecallSetupStop) {
		t.Fatalf("err = %v, want a counted copy's setup_stop refused, naming it: there the stop ends no_result", err)
	}
}

func TestShapesReportHoldsACopyOnACampaignInputFaultAndCountsANoProofRuledAPass(t *testing.T) {
	write := func(root, name, fields string) string {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte(`{"server_commit": "`+testCommit+`", "command_sha256": "5eed", `+fields+`}`), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	aOn := func(dump, copyID string) testRun {
		return withRecall(on(shared("a", 3000, passingLines()), dump, copyID, "first", 1), recallNone)
	}
	b := on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1)
	runs := []testRun{aOn(testDump1, "copy-aprime"), b, aOn(testDump2, "copy-aprime-2")}
	missOn2 := `"instance": "scratch-a-2", "ended_at": "2026-12-08T20:30:00Z", "exit_status": 1, "outcome": "miss"`
	root := t.TempDir()
	fault := write(root, "fault.json", `"instance": "scratch-a-0", "ended_at": "2026-12-01T20:30:00Z", "exit_status": 3, "outcome": "no_result", "fault": "campaign_input"`)
	sum, _ := runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + fault, "-recall", "copy-aprime-2=" + write(root, "miss.json", missOn2)}, runs...)
	if a := shapeNamed(t, sum, "a"); len(sum.CopiesHeldCheck) != 1 || sum.CopiesHeldCheck[0].Copy != "copy-aprime" || !strings.Contains(sum.CopiesHeldCheck[0].Reason, "campaign's inputs") ||
		a.Runs[0].NextDump || a.Runs[0].Pending == "" || len(sum.CopiesStopped) != 0 {
		t.Fatalf("copies_held_check %+v, a's dump-1 run next_dump=%v pending=%q, copies_stopped %+v, want copy-aprime's runs held for the architect, nothing moved, and no stop: the fault is the campaign's",
			sum.CopiesHeldCheck, a.Runs[0].NextDump, a.Runs[0].Pending, sum.CopiesStopped)
	}
	root = t.TempDir()
	ruled := write(root, "ruled.json", `"instance": "scratch-a-0", "ended_at": "2026-12-01T20:30:00Z", "exit_status": 0, "outcome": "pass", "verdict": "no_proof", "decided_by": "ruling-a"`)
	sum, _ = runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + ruled, "-recall", "copy-aprime-2=" + write(root, "miss.json", missOn2)}, runs...)
	i := slices.IndexFunc(sum.Recalls, func(r shapeRecall) bool { return r.Copy == "copy-aprime" })
	if a := shapeNamed(t, sum, "a"); len(sum.CopiesHeldCheck) != 0 || len(sum.CopiesStopped) != 0 || a.Runs[0].Pending != "" || a.CountedPasses != 1 || i < 0 || sum.Recalls[i].DecidedBy != "ruling-a" {
		t.Fatalf("copies_held_check %+v, copies_stopped %+v, a's dump-1 run pending %q, counted passes %d, want the ruled no_proof a pass posted with its ruling, holding nothing and stopping nothing",
			sum.CopiesHeldCheck, sum.CopiesStopped, a.Runs[0].Pending, a.CountedPasses)
	}
	for name, end := range map[string]string{"no_proof": `"verdict": "no_proof"`, "a miss": `"verdict": "miss"`, "a form below its floor at the limit": `"limit": {"seconds": 7200}`} {
		root = t.TempDir()
		unruled := write(root, "unruled.json", `"instance": "scratch-a-0", "ended_at": "2026-12-01T20:30:00Z", "exit_status": 0, "outcome": "pass", `+end)
		args := append([]string{"-out", filepath.Join(root, "out"), "-recall", "copy-aprime=" + unruled}, runArgs(t, root, runs[:1])...)
		if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "decided_by") {
			t.Errorf("err = %v, want a pass over %s with no ruling refused, naming decided_by", err, name)
		}
	}
}

func TestShapesReportNamesNoShapeWhileAMissStandsAtTheCampaignsServerCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		record map[string]any
		flags  []string
		named  bool
		row    string
		// provisional is a check that never finished, whatever was ruled on it.
		provisional bool
		dryRun      bool
	}{
		{name: "a miss", record: map[string]any{"outcome": "miss", "verdict": "miss"}, row: "miss"},
		{name: "a miss read at the limit", record: map[string]any{"outcome": "miss", "limit": map[string]any{"seconds": 7200}, "reason": "the check reached its limit of 7200 s"}, row: "limit of 7200 s"},
		{name: "a miss ruled to stand", record: map[string]any{"outcome": "miss", "verdict": "miss", "decided_by": "ruling-b"}, row: "ruled a miss by ruling-b"},
		{name: "a miss at another server commit", record: map[string]any{"outcome": "miss", "verdict": "miss", "server_commit": "0ddba11"}, named: true, row: "miss"},
		{name: "a miss ruled a pass", record: map[string]any{"outcome": "pass", "verdict": "miss", "decided_by": "ruling-b"}, named: true, row: "ruled a pass by ruling-b"},
		{name: "a miss read at the limit, ruled a pass", record: map[string]any{"outcome": "pass", "limit": map[string]any{"seconds": 7200}, "decided_by": "ruling-b"}, named: true, row: "ruled a pass by ruling-b", provisional: true},
		{name: "no check gating", record: map[string]any{"outcome": "miss", "verdict": "miss"}, flags: []string{"-recall-not-gating"}, named: true, row: "miss", dryRun: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			record := map[string]any{"instance": "scratch-b-0", "server_commit": testCommit, "ended_at": "2026-12-01T20:30:00Z", "exit_status": 0}
			maps.Copy(record, tc.record)
			missed := filepath.Join(root, "b.json")
			if err := writeIndentedJSON(missed, record); err != nil {
				t.Fatal(err)
			}
			b := withRecall(on(shared("b", 3500, passingLines()), testDump1, "copy-b", "first", 1), recallNone)
			b.serverCommit = record["server_commit"].(string)
			if tc.dryRun {
				b.files = map[string]any{shapeRecordFile: map[string]any{"copy_source_kind": copySourceSeed, "copy_build_started_at": "2026-12-01T06:00:00Z",
					"copy_ready_at": "2026-12-01T10:00:00Z", "run_started_at": "2026-12-01T13:00:00Z"}}
			}
			sum, err := runShapesReportIn(t, root, append([]string{"-recall", "copy-b=" + missed}, tc.flags...), b,
				on(shared("a", 3000, passingLines()), testDump1, "copy-a", "first", 1), on(shared("a", 3000, passingLines()), testDump1, "copy-a", "second", 2))
			if a := shapeNamed(t, sum, "a"); a.CountedPasses != 2 {
				t.Errorf("a, whose own copy's check passed, counts %d passes, want both its runs", a.CountedPasses)
			}
			md, readErr := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
			if readErr != nil {
				t.Fatal(readErr)
			}
			lines := strings.Split(string(md), "\n")
			decision := lines[slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "**Decision: ") })]
			if row := lines[slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "| copy-b | "+testDump1+" |") })]; !strings.Contains(row, tc.row) {
				t.Errorf("the missed check's row is %q, want it to say %q", row, tc.row)
			}
			for what, line := range map[string]string{"first line": lines[2], "decision": strings.TrimPrefix(decision, "**Decision: ")} {
				if dry := strings.Contains(line, "dry run on the seed") && strings.Contains(line, "copy-b") && strings.Contains(line, "ended miss"); dry != tc.dryRun {
					t.Errorf("SHAPES.md's %s is %q; says it is of a dry run and how its check ended: %t, want %t", what, line, dry, tc.dryRun)
				}
			}
			if stands := strings.Contains(string(md), "no shape is named while any copy's check that missed stands"); stands == tc.dryRun || strings.Contains(decision, "named shape is") != (tc.named && !tc.dryRun) {
				t.Errorf("SHAPES.md says that a standing miss stops the naming: %t, and decides %q; want neither that nor a named shape of a dry run", stands, decision)
			}
			if tc.named {
				if err != nil || sum.Named == nil || *sum.Named != "a" || sum.RecallMissed != nil {
					t.Errorf("named %v, recall_missed %v, err %v, want a named: no miss stands at the campaign's server commit", sum.Named, sum.RecallMissed, err)
				}
				if (sum.Provisional != nil) != tc.provisional || tc.provisional && !strings.Contains(*sum.Provisional, "ruling-b") {
					t.Errorf("the name is provisional for %v, want that %t", sum.Provisional, tc.provisional)
				}
				return
			}
			if err == nil || sum.Named != nil || caseOf(t, sum, shapeShared).Named != nil || sum.RecallMissed == nil {
				t.Fatalf("named %v, cases %+v, recall_missed %v, err %v, want nothing named while the miss stands", sum.Named, sum.Cases, sum.RecallMissed, err)
			}
			for _, part := range []string{"copy-b", "copy-a", testCommit} {
				if !strings.Contains(*sum.RecallMissed, part) || !strings.Contains(decision, part) {
					t.Errorf("recall_missed %q and the decision %q, want both to name %s", *sum.RecallMissed, decision, part)
				}
			}
			if ruled := record["decided_by"] != nil; strings.Contains(*sum.RecallMissed, "by hand") == ruled || strings.Contains(*sum.RecallMissed, "ruling-b") != ruled {
				t.Errorf("recall_missed %q, want it to ask for the decision by hand unless ruled (%t), and to name the ruling", *sum.RecallMissed, ruled)
			}
		})
	}
}

func TestShapesReportPassesOverADumpWhoseRecallCheckCountsTowardNoStop(t *testing.T) {
	missOn := func(dump, copyID string) testRun {
		return withRecall(on(shared("a", 3000, passingLines()), dump, copyID, "first", 1), recallMissed)
	}
	b := on(shared("b", 3500, passingLines()), testDump1, "copy-b", "first", 1)
	waitsOn2 := withRecall(on(shared("a", 3000, passingLines()), testDump2, "copy-2", "first", 1), recallNone)
	for _, c := range []struct{ fault, outcome, pending string }{
		{"campaign_input", "no_result", "held:"}, {"awaiting_dry_run", "no_result", "pending:"}, {"awaiting_dry_run", "invalid", "pending:"}, {"", "incomplete_at_limit", ""},
	} {
		root := t.TempDir()
		record := filepath.Join(root, "dump-2.json")
		if err := os.WriteFile(record, []byte(`{"instance": "scratch-a-2", "server_commit": "`+testCommit+`", "command_sha256": "5eed", "ended_at": "2026-12-08T20:30:00Z", "exit_status": 3, "outcome": "`+c.outcome+`", "fault": "`+c.fault+`"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		sum, _ := runShapesReportIn(t, root, []string{"-recall", "copy-2=" + record}, missOn(testDump1, "copy-1"), b, waitsOn2, missOn(testDump3, "copy-3"))
		if len(sum.CopiesStopped) != 1 || sum.CopiesStopped[0].Copy != "copy-3" || !slices.Equal(sum.CopiesStopped[0].Shapes, []string{"a"}) ||
			!strings.Contains(sum.CopiesStopped[0].Reason, testDump1) || !strings.Contains(sum.CopiesStopped[0].Reason, testDump3) {
			t.Fatalf("%s %s: copies_stopped %+v, want copy-3's runs, a's, stopped on the misses on dumps 1 and 3: dump 2's check counts toward no stop and breaks no row", c.fault, c.outcome, sum.CopiesStopped)
		}
		a := shapeNamed(t, sum, "a")
		i := slices.IndexFunc(a.Runs, func(r shapeRun) bool { return r.Record.Copy == "copy-2" })
		held := slices.ContainsFunc(sum.CopiesHeldCheck, func(h shapeCopyStop) bool { return h.Copy == "copy-2" })
		if i < 0 || a.Runs[i].NextDump || !strings.HasPrefix(a.Runs[i].Pending, c.pending) || held != (c.fault == "campaign_input") {
			t.Fatalf("%s %s: a's dump-2 run %+v, copy-2 in copies_held_check %v, want it %s and not moved, and the copy held only for an input refusal: a fix waiting for its dry run holds nothing", c.fault, c.outcome, a.Runs, held, c.pending)
		}
	}
}

func TestShapesReportCountsTheRunsOfACheckStoppedAtItsLimitUnlessOneAtItsServerCommitMissed(t *testing.T) {
	t.Parallel()
	const otherCommit = "0ddba11"
	beside := func(name, dump, copyID, recall, commit string) testRun {
		r := withRecall(on(shared(name, 3500, passingLines()), dump, copyID, "first", 1), recall)
		r.serverCommit = commit
		return r
	}
	for _, tc := range []struct {
		name          string
		before, after []testRun
		flags         []string
		void          bool
		provisional   bool
	}{
		{name: "no other check", provisional: true},
		{name: "another copy's pass", before: []testRun{beside("b", testDump1, "copy-b", "", testCommit)}, provisional: true},
		{name: "another copy's miss", before: []testRun{beside("b", testDump1, "copy-b", recallMissed, testCommit)}, void: true},
		{name: "another copy's miss on a later dump", after: []testRun{beside("b", testDump2, "copy-b", recallMissed, testCommit)}, void: true},
		{name: "a miss at another server commit", before: []testRun{beside("b", testDump1, "copy-b", recallMissed, otherCommit)}, provisional: true},
		{name: "no check gating", flags: []string{"-recall-not-gating"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			limited := filepath.Join(root, "limited.json")
			if err := writeIndentedJSON(limited, map[string]any{"instance": fmt.Sprintf("scratch-a-%d", len(tc.before)), "server_commit": testCommit, "ended_at": "2026-12-01T20:30:00Z",
				"exit_status": 5, "outcome": "incomplete_at_limit", "reason": "the check reached its limit of 7200 s", "limit": map[string]any{"seconds": 7200}}); err != nil {
				t.Fatal(err)
			}
			runs := slices.Clone(tc.before)
			for i, kind := range []string{"first", "second"} {
				runs = append(runs, withRecall(on(shared("a", 3000, passingLines()), testDump1, "copy-a", kind, i+1), recallNone))
			}
			passes := beside("c", testDump1, "copy-c", "", testCommit)
			runs = append(append(runs, passes), tc.after...)
			sum, _ := runShapesReportIn(t, root, append([]string{"-recall", "copy-a=" + limited}, tc.flags...), runs...)
			a := shapeNamed(t, sum, "a")
			if len(sum.CopiesHeldCheck) != 0 || slices.ContainsFunc(sum.CopiesStopped, func(s shapeCopyStop) bool { return s.Copy == "copy-a" }) {
				t.Errorf("the check stopped at its limit held %+v and stopped %+v, want neither for its copy", sum.CopiesHeldCheck, sum.CopiesStopped)
			}
			if c := shapeNamed(t, sum, "c"); c.CountedPasses != 1 {
				t.Errorf("c's run, whose own copy's check passed, counted passes %d, want its pass counted whatever another copy's check did", c.CountedPasses)
			}
			for _, r := range a.Runs {
				if r.Void != tc.void || r.Counted == tc.void || r.Pending != "" || (tc.void && r.VoidClass != voidRecall) {
					t.Errorf("a's run %s is void %t (%q), counted %t, pending %q, want it void for the miss %t, else counted", r.Dir, r.Void, r.VoidClass, r.Counted, r.Pending, tc.void)
				}
			}
			if tc.void {
				if sum.Named != nil && *sum.Named == "a" || !slices.Contains(owedNextDump(sum), "a:first") {
					t.Errorf("named %v and next_dump %v, want a not named and its runs owed", sum.Named, owedNextDump(sum))
				}
				return
			}
			if sum.Named == nil || *sum.Named != "a" || (sum.Provisional != nil) != tc.provisional {
				t.Fatalf("named %v, provisional %v, want a named, provisional %t", sum.Named, sum.Provisional, tc.provisional)
			}
			md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(string(md), "\n")
			decision := lines[slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "**Decision: ") })]
			row := lines[slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "| copy-a | "+testDump1+" |") })]
			if strings.Contains(decision, "provisional") != tc.provisional || !strings.Contains(row, "incomplete_at_limit") || !strings.Contains(row, "no pass") || !strings.Contains(row, "limit of 7200 s") {
				t.Errorf("%s decides %q and posts the check %q, want the decision provisional %t and the check no pass at its limit", shapesReportMarkdownFile, decision, row, tc.provisional)
			}
			if tc.provisional && (!strings.Contains(*sum.Provisional, "the recall at ten times is not shown") || !strings.Contains(*sum.Provisional, "copy-a")) {
				t.Errorf("provisional is %q, want it to name copy-a and say that the recall at ten times is not shown", *sum.Provisional)
			}
		})
	}
}

func TestShapesReportGivesTheSecondRunToTheCheapestPassWithAVerdictAndALaterPassItsOwn(t *testing.T) {
	pendingA := on(shared("a", 3000, withLine(passingLines(), lineAt(measureRunReadyToStart, 12, tenfoldBoundHours))), testDump1, "copy-aprime", "first", 1)
	ready := at(t, testDump1).Add(2 * time.Hour)
	pendingA.files = map[string]any{shapeRecordFile: map[string]any{"copy_build_started_at": testDump1, "copy_ready_at": ready.Format(time.RFC3339),
		"run_started_at": ready.Add(10 * time.Hour).Format(time.RFC3339)}}
	b := on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1)
	if sum, _ := runShapesReportOn(t, pendingA, b); !slices.Equal(sum.SecondRuns, []string{"b"}) || !slices.Contains(sum.Pending, "a") {
		t.Fatalf("second_runs=%v pending=%v, want b's second run: a, waiting on its harness fault, holds none back", sum.SecondRuns, sum.Pending)
	}
	alone := func(name string, regional float64, lines []measure, dump, copyID, kind string, wave int) testRun {
		r := on(testRun{shape: name, c: shapeAlone, regional: regional, measures: lines}, dump, copyID, kind, wave)
		if strings.HasPrefix(copyID, "copy-aprime") {
			r.layout = layoutAPrime
		}
		return r
	}
	n448 := alone("n4-48", 7600, passingLines(), testDump1, testCopy, "first", 1)
	n448Second := alone("n4-48", 7600, passingLines(), testDump1, testCopy, "second", 2)
	inrowLate := late(alone("n4-48-inrow", 7600, nil, testDump1, "copy-aprime", "first", 1))
	sum, _ := runShapesReportOn(t, n448, inrowLate)
	if !slices.Equal(sum.SecondRuns, []string{"n4-48"}) || !slices.Equal(owedNextDump(sum), []string{"n4-48-inrow:first"}) {
		t.Fatalf("second_runs=%v next_dump=%v, want n4-48's second run and n4-48-inrow's first owed to the next dump", sum.SecondRuns, owedNextDump(sum))
	}
	inrow := alone("n4-48-inrow", 7600, passingLines(), testDump2, "copy-aprime-2", "first", 1)
	for name, c := range map[string]struct {
		runs []testRun
		want []string
	}{
		"n4-48's second run under way": {[]testRun{n448, inrowLate, inrow}, []string{"n4-48", "n4-48-inrow"}},
		"n4-48's second run passed":    {[]testRun{n448, n448Second, inrowLate, inrow}, []string{"n4-48-inrow"}},
	} {
		if sum, _ := runShapesReportOn(t, c.runs...); !slices.Equal(sum.SecondRuns, c.want) {
			t.Fatalf("%s: second_runs = %v, want %v: n4-48-inrow, late when the case's second run was given, costs no more", name, sum.SecondRuns, c.want)
		}
	}
	dear := alone("dear", 8000, passingLines(), testDump2, testCopy, "first", 1)
	dearLate := late(alone("dear", 8000, nil, testDump1, testCopy, "first", 1))
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	for name, c := range map[string]struct {
		runs []testRun
		want []string
	}{
		"n4-48's second run under way": {[]testRun{n448, dearLate, dear}, []string{"n4-48"}},
		"n4-48's second run passed":    {[]testRun{n448, n448Second, dearLate, dear}, nil},
		"n4-48's second run failed":    {[]testRun{n448, alone("n4-48", 7600, cpuFails, testDump1, testCopy, "second", 2), dearLate, dear}, []string{"dear"}},
	} {
		if sum, _ := runShapesReportOn(t, c.runs...); !slices.Equal(sum.SecondRuns, c.want) {
			t.Fatalf("%s: second_runs = %v, want %v: dear, though its pass came later, costs more than n4-48, the shape given the case's second run, and gets one only as the next cheapest", name, sum.SecondRuns, c.want)
		}
	}
	cheap := []testRun{alone("e", 7000, passingLines(), testDump1, testCopy, "first", 1), alone("e", 7000, passingLines(), testDump1, testCopy, "second", 2)}
	if sum, _ := runShapesReportOn(t, append(cheap, n448, inrowLate, inrow)...); len(sum.SecondRuns) != 0 {
		t.Fatalf("second_runs = %v, want none: e, with two passing runs, costs less than n4-48 and n4-48-inrow", sum.SecondRuns)
	}
	root := t.TempDir()
	runs := []testRun{on(shared("b", 3000, passingLines()), testDump1, testCopy, "first", 1),
		withRecall(on(shared("c", 3000, passingLines()), testDump1, "copy-aprime", "first", 1), recallNone),
		on(shared("c", 3000, passingLines()), testDump1, "copy-aprime", "control-delay", 2)}
	recall := writeRecall(t, root, "scratch-c-2", testCommit, true)
	if sum, err := runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + recall}, runs...); !slices.Equal(sum.SecondRuns, []string{"b", "c"}) {
		t.Fatalf("second_runs = %v (err %v), want b's and c's own: c's verdict waited on the check its copy's wave-2 run hosted", sum.SecondRuns, err)
	}
	failed := on(shared("f", 2000, withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))), testDump1, testCopy, "first", 1)
	if c := caseOf(t, func() shapesSummary { sum, _ := runShapesReportOn(t, failed, pendingA); return sum }(), shapeShared); c.LadderNext {
		t.Fatalf("shared case %+v, want no tier while a has no verdict: a tier joins once every shape of the case has failed", c)
	}
}

func TestShapesReportNamesPastAStoppedShapeOnlyOnceItsResolutionIsPosted(t *testing.T) {
	embedder := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	runs := []testRun{shared("a", 3000, passingLines()), shared("a", 3000, embedder), shared("a", 3000, embedder),
		shared("b", 3500, passingLines()), shared("b", 3500, passingLines())}
	sum, err := runShapesReportOn(t, runs...)
	if c := caseOf(t, sum, shapeShared); err == nil || sum.Named != nil || c.Blocked == nil || !slices.Equal(c.StoppedOut, []string{"a"}) {
		t.Fatalf("named=%v blocked=%v stopped_out=%v err %v, want nothing named: b, the dearer, waits on a's stop, which has no posted resolution", sum.Named, c.Blocked, c.StoppedOut, err)
	}
	sum, err = runShapesReportIn(t, t.TempDir(), []string{"-stop-resolution", "a=spec-a"}, runs...)
	if a := shapeNamed(t, sum, "a"); err != nil || sum.Named == nil || *sum.Named != "b" || !a.Out || !strings.Contains(a.StopResolution, "spec-a") {
		t.Fatalf("named=%v err %v, a out=%v stop_resolution=%q, want b named once the owner's spec text resolves a's stop, the resolution posted", sum.Named, err, a.Out, a.StopResolution)
	}
	rerun := on(shared("a", 3000, passingLines()), testDump2, "copy-2", "rerun", 1)
	sum, err = runShapesReportOn(t, append(slices.Clone(runs), rerun)...)
	if a := shapeNamed(t, sum, "a"); err != nil || sum.Named == nil || *sum.Named != "a" || a.Stopped != "" || a.StopResolution == "" {
		t.Fatalf("named=%v err %v, a stopped=%q stop_resolution=%q, want a named: the rerun after its stop resolves it, posted, and is its second passing run", sum.Named, err, a.Stopped, a.StopResolution)
	}
	root := t.TempDir()
	if err := runShapesReport(append([]string{"-out", filepath.Join(root, "out"), "-stop-resolution", "nowhere=spec"}, runArgs(t, root, runs)...)); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("err = %v, want a refusal naming nowhere, a shape no run gives", err)
	}
}

func TestShapesReportMovesASecondRunAndItsControlsTogetherWhereAnyIsLate(t *testing.T) {
	alone := func(name string, regional float64, lines []measure, kind string, wave int) testRun {
		return on(testRun{shape: name, c: shapeAlone, regional: regional, measures: lines}, testDump1, testCopy, kind, wave)
	}
	inTime := []testRun{
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		alone("c", 2000, passingLines(), "first", 1),
		alone("c", 2000, passingLines(), "second", 2),
		alone("base-alone", 2000, passingLines(), "control", 2),
		alone("delay-alone", 2000, passingLines(), "control-delay", 2),
	}
	second := on(shared("a", 3000, passingLines()), testDump1, testCopy, "second", 2)
	base := on(shared("base-shared", 4060, passingLines()), testDump1, testCopy, "control", 2)
	delay := on(shared("delay-shared", 4060, passingLines()), testDump1, testCopy, "control-delay", 2)
	for name, runs := range map[string][]testRun{
		"a late control":    {second, base, late(delay)},
		"a late second run": {late(second), base, delay},
	} {
		sum, _ := runShapesReportOn(t, append(slices.Clone(inTime), runs...)...)
		owed := owedNextDump(sum)
		slices.Sort(owed)
		if a := shapeNamed(t, sum, "a"); a.CountedPasses != 1 || !slices.Equal(owed, []string{"a:second", "base-shared:control", "delay-shared:control-delay"}) {
			t.Fatalf("%s: a counted passes %d, next_dump %v, want the shared case's second run and both its controls owed together, and a's second run not counted", name, a.CountedPasses, owed)
		}
		if c := shapeNamed(t, sum, "c"); c.CountedPasses != 2 || !c.Eligible {
			t.Fatalf("%s: c counted passes %d, eligible %v, want the alone case's second run counted: its own controls were in time", name, c.CountedPasses, c.Eligible)
		}
	}
}

func TestShapesReportSaysTheOwnerTakesAShapeAgainWhereTheTakenShapeFailsItsSecondRunOrIsStopped(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	runs := []testRun{
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "second", 2),
		on(shared("a", 3000, cpuFails), testDump1, testCopy, "second", 3),
	}
	root := t.TempDir()
	sum, err := runShapesReportIn(t, root, []string{"-taken", "a"}, runs...)
	a := shapeNamed(t, sum, "a")
	if err != nil || sum.Named == nil || *sum.Named != "b" || sum.Taken == nil || *sum.Taken != "a" || !a.Taken || shapeNamed(t, sum, "b").Taken {
		t.Fatalf("named=%v taken=%v, err %v, want b named and a, which -taken names, marked taken", sum.Named, sum.Taken, err)
	}
	if sum.TakeAgain == nil || !strings.Contains(*sum.TakeAgain, a.Runs[1].Dir) {
		t.Fatalf("take_again = %v, want a's failed second run %s posted: the owner takes a shape again", sum.TakeAgain, a.Runs[1].Dir)
	}
	if md, readErr := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile)); readErr != nil || !strings.Contains(string(md), *sum.TakeAgain) {
		t.Fatalf("SHAPES.md (%v) does not say the owner takes a shape again:\n%s", readErr, md)
	}
	for _, flags := range [][]string{nil, {"-taken", "b"}} {
		if sum, _ := runShapesReportIn(t, t.TempDir(), flags, runs...); sum.TakeAgain != nil {
			t.Fatalf("%v: take_again = %q, want none: b, the shape taken, passed both its runs", flags, *sum.TakeAgain)
		}
	}
	sum, _ = runShapesReportIn(t, t.TempDir(), []string{"-taken", "a", "-stopped", "a=its copy was ready too late"}, runs[:3]...)
	if sum.TakeAgain == nil || !strings.Contains(*sum.TakeAgain, "its copy was ready too late") {
		t.Fatalf("take_again = %v, want a's stop posted: the owner takes a shape again", sum.TakeAgain)
	}
}

func TestShapesReportHoldsACaseForTheArchitectWhereAStopLeftNothingToName(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	embedder := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	sum, err := runShapesReportOn(t,
		shared("failed", 3000, cpuFails),
		shared("void-twice", 3500, embedder), shared("void-twice", 3500, embedder),
	)
	if c := caseOf(t, sum, shapeShared); c.LadderNext || !slices.Equal(c.StoppedOut, []string{"void-twice"}) || c.Blocked == nil || c.WhyNone != nil {
		t.Fatalf("ladder_next=%v stopped_out=%v blocked=%v why_none=%v, want no tier: void-twice's stop blocks it", c.LadderNext, c.StoppedOut, c.Blocked, c.WhyNone)
	}
	if err == nil || sum.CampaignStopped != nil || sum.Named != nil {
		t.Fatalf("campaign_stopped=%v named=%v err %v, want no stop and nothing named: the case waits for the architect", sum.CampaignStopped, sum.Named, err)
	}
}

func TestShapesReportGivesASecondRunToAShapeOfTheEligiblesPrice(t *testing.T) {
	sum, err := runShapesReportOn(t,
		shared("n4-48", 7600, passingLines()), shared("n4-48", 7600, passingLines()),
		shared("n4-48-inrow", 7600, passingLines()),
	)
	if err == nil || sum.Named != nil {
		t.Fatalf("named = %v, err %v, want none while n4-48-inrow, at n4-48's price, can still be named", sum.Named, err)
	}
	if len(sum.SecondRuns) != 1 || sum.SecondRuns[0] != "n4-48-inrow" {
		t.Fatalf("second_runs = %v, want n4-48-inrow: it costs no more than n4-48", sum.SecondRuns)
	}
}

func TestShapesReportSendsALateRunToTheNextDump(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		late(on(shared("a", 3000, nil), testDump1, testCopy, "first", 1)),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
	)
	if s := shapeNamed(t, sum, "a"); s.Out || s.Stopped != "" || s.CountedFails != 0 {
		t.Fatalf("a: out=%v stopped=%q counted_fails=%d, want a in the campaign with no counted run", s.Out, s.Stopped, s.CountedFails)
	}
	if owed := owedNextDump(sum); !slices.Equal(owed, []string{"a:first"}) || sum.CampaignStopped != nil {
		t.Fatalf("next_dump=%v campaign_stopped=%v, want a's first run owed and no stop: b's first-wave run was in time", owed, sum.CampaignStopped)
	}
	if !slices.Contains(sum.Waiting, "a") || slices.Contains(sum.Rerun, "a") {
		t.Fatalf("waiting=%v rerun=%v, want a waiting on its run on the next dump, and no run of it in this dump's next wave", sum.Waiting, sum.Rerun)
	}
}

func TestShapesReportHoldsAShapeLateOnTwoDumpsInARow(t *testing.T) {
	lateA := func(dump string, wave int, ran time.Duration) testRun {
		r := late(on(shared("a", 3000, nil), dump, testCopy, "second", wave))
		r.prewarmRan = ran
		return r
	}
	sum, err := runShapesReportOn(t,
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		lateA(testDump1, 2, 5*time.Hour),
		on(shared("b", 3500, passingLines()), testDump2, testCopy, "first", 1),
		lateA(testDump2, 1, 6*time.Hour),
	)
	if s := shapeNamed(t, sum, "a"); !s.Held || !s.Out || !strings.Contains(s.Stopped, "5h0m0s") || !strings.Contains(s.Stopped, "6h0m0s") {
		t.Fatalf("a: held=%v out=%v stopped=%q, want it held with its measured prewarms of 5 h and 6 h: its second run was late on dump 1 and again on dump 2", s.Held, s.Out, s.Stopped)
	}
	if owed := owedNextDump(sum); len(owed) != 0 {
		t.Fatalf("next_dump = %v, want none: dump 1's late run ran again on dump 2, where a was held", owed)
	}
	if c := caseOf(t, sum, shapeShared); err == nil || sum.Named != nil || c.Blocked == nil || !slices.Equal(c.StoppedOut, []string{"a"}) {
		t.Fatalf("named=%v blocked=%v stopped_out=%v err %v, want nothing named: a's hold makes the shared case wait for the architect, though b is eligible",
			sum.Named, c.Blocked, c.StoppedOut, err)
	}
}

func TestShapesReportHoldsEp32CacheWhoseRerankPrewarmIsLateAfterItsCloneAndPatchFit(t *testing.T) {
	run := func(dump string, prewarm time.Duration) testRun {
		r := late(on(specRun(t, "ep-32-cache", 7500, nil), dump, testCopy, "first", 1))
		snapshot := at(t, dump)
		ready, clone := snapshot.Add(2*time.Hour), snapshot.Add(20*time.Hour)
		patched, by := snapshot.Add(20*time.Hour+30*time.Minute), snapshot.Add(26*time.Hour)
		r.files = map[string]any{
			shapeRecordFile: map[string]any{"copy_build_started_at": dump, "copy_ready_at": stampUTC(ready), "start_by": stampUTC(by),
				"dispatch_env": map[string]string{shapeScopeSetting: "rerank"}},
			"verbs.json": []map[string]any{
				{"verb": "clone", "requested_at": stampUTC(clone), "returned_at": stampUTC(clone.Add(20 * time.Minute)), "end": "Complete", "exit": 0},
				{"verb": "set", "requested_at": stampUTC(clone.Add(20 * time.Minute)), "returned_at": stampUTC(patched), "end": "Complete", "exit": 0},
			},
			shapeGraphsWarmFile: map[string]any{"walkable_at": nil, "gave_up": shapeGraphsWaitLate,
				"server_started": stampUTC(patched), "read_at": stampUTC(patched.Add(prewarm)),
				"graphs": []map[string]any{{"graph": "meaning_vectors_p_big_hnsw", "large": true, "walkable": false}}},
		}
		return r
	}
	runs := []testRun{
		run(testDump1, 6*time.Hour),
		on(specRun(t, "alone-32", 3000, passingLines()), testDump1, testCopy, "first", 1),
	}
	root := t.TempDir()
	table := writeTable(t, root, specLadders, specTableShapes())
	sum, _ := runShapesReportIn(t, root, []string{"-table", table}, runs...)
	if ep := shapeNamed(t, sum, "ep-32-cache"); ep.Held || ep.Out || ep.Stopped != "" ||
		!slices.Equal(owedNextDump(sum), []string{"ep-32-cache:first"}) {
		t.Fatalf("after one dump ep-32-cache is held=%v out=%v stopped=%q, next_dump=%v, want its late first run owed with no hold",
			ep.Held, ep.Out, ep.Stopped, owedNextDump(sum))
	}
	runs = append(runs, run(testDump2, 7*time.Hour),
		on(specRun(t, "alone-32", 3000, passingLines()), testDump2, testCopy, "first", 1))
	sum, _ = runShapesReportIn(t, root, []string{"-table", table}, runs...)
	ep := shapeNamed(t, sum, "ep-32-cache")
	if !ep.Held || !ep.Out || !strings.Contains(ep.Stopped, "6h0m0s") || !strings.Contains(ep.Stopped, "7h0m0s") ||
		len(sum.NextDump) != 0 || sum.CampaignStopped != nil {
		t.Fatalf("after two dumps ep-32-cache is held=%v out=%v stopped=%q, next_dump=%v campaign_stopped=%v, want it held on both recorded rerank waits, with no campaign stop",
			ep.Held, ep.Out, ep.Stopped, owedNextDump(sum), sum.CampaignStopped)
	}
	for i, r := range ep.Runs {
		by := at(t, []string{testDump1, testDump2}[i]).Add(26 * time.Hour)
		if !r.Late || r.LateCause == runLateForPlace || r.StartBy == nil || !r.StartBy.Equal(by) ||
			r.PrewarmRanS == nil || *r.PrewarmRanS != []float64{21600, 25200}[i] {
			t.Fatalf("ep-32-cache run %d: late=%v cause=%q start_by=%v prewarm=%v, want its own rerank wait past %s, not want of a place",
				i+1, r.Late, r.LateCause, r.StartBy, r.PrewarmRanS, by)
		}
	}
	if other := shapeNamed(t, sum, "alone-32"); other.CountedPasses != 2 || other.Held || other.Out {
		t.Fatalf("alone-32: passes=%d held=%v out=%v, want both other runs counted while ep-32-cache is held", other.CountedPasses, other.Held, other.Out)
	}
}

func TestShapesReportMovesALateControlToTheNextDump(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("base", 4060, nil), testDump1, testCopy, "control", 1)),
	)
	if owed := owedNextDump(sum); !slices.Equal(owed, []string{"base:control"}) {
		t.Fatalf("next_dump = %v, want base's control run", owed)
	}
	if slices.ContainsFunc(sum.Shapes, func(s shapeResult) bool { return s.Name == "base" }) {
		t.Fatal("the control base is a candidate shape in shapes.json")
	}
}

func TestShapesReportCountsNoControlRunInAShape(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	sum, err := runShapesReportOn(t,
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("prod-32", 4060, cpuFails), testDump1, testCopy, "control", 1),
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "second", 2),
	)
	if err != nil || sum.Named == nil || *sum.Named != "prod-32" {
		t.Fatalf("named = %v, err %v, want prod-32: the control's failing run is the base's build, no run of the shape", sum.Named, err)
	}
	if s := shapeNamed(t, sum, "prod-32"); len(s.Runs) != 2 || s.CountedFails != 0 {
		t.Fatalf("prod-32: %d runs, counted_fails=%d, want its two runs and no fail", len(s.Runs), s.CountedFails)
	}
}

func TestShapesReportRefusesTwoPreparedCopiesOfOneDump(t *testing.T) {
	root := t.TempDir()
	runs := []testRun{on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1)}
	args := append([]string{"-out", filepath.Join(root, "out"), "-prepared", writePrepared(t, root, testDump1, testCopy, 6*time.Hour),
		"-prepared", writePrepared(t, root, testDump1, "copy-aprime", 6*time.Hour)}, runArgs(t, root, runs)...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), testCopy) || !strings.Contains(err.Error(), "copy-aprime") {
		t.Fatalf("err = %v, want two copies' records of one dump refused, naming both", err)
	}
}

func TestShapesReportHoldsAShapeLateFromItsCopyOnTwoDumpsInARow(t *testing.T) {
	inrow := testRun{shape: "n4-48-inrow", c: shapeAlone, regional: 3000, measures: passingLines(), layout: layoutAPrime}
	plan := func(clone string) campaignRun {
		return campaignRun{Name: "n4-48-inrow", CloneStart: at(t, clone)}
	}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-plan", writePlan(t, root, testDump2, plan("2026-12-09T08:00:00Z")),
		"-plan", writePlan(t, root, testDump3, plan("2026-12-16T09:00:00Z"))},
		on(inrow, testDump1, "copy-aprime-1", "first", 1),
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("prod-32", 4060, passingLines()), testDump2, "copy-2", "second", 1),
		on(shared("base", 4060, passingLines()), testDump3, "copy-3", "control", 1),
	)
	if s := shapeNamed(t, sum, "n4-48-inrow"); !s.Held || !s.Out {
		t.Fatalf("n4-48-inrow: held=%v out=%v next_dump=%+v, want it held: late from its copy on dumps 2 and 3, whether a place was free or not", s.Held, s.Out, sum.NextDump)
	}
}

func TestShapesReportHoldsAShapeAgainWhenItsCopyIsLateOnTwoMoreDumps(t *testing.T) {
	inrow := testRun{shape: "n4-48-inrow", c: shapeAlone, regional: 3000, measures: passingLines(), layout: layoutAPrime}
	root := t.TempDir()
	var plans []string
	for _, dump := range []string{testDump2, testDump3, "2026-12-22T06:00:00Z", "2026-12-29T06:00:00Z"} {
		plans = append(plans, "-plan", writePlan(t, root, dump, campaignRun{Name: "n4-48-inrow", CloneStart: at(t, dump).Add(23 * time.Hour)}))
	}
	runs := []testRun{on(inrow, testDump1, "copy-aprime-1", "first", 1), on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1)}
	sum, _ := runShapesReportIn(t, root, append(slices.Clone(plans), "-held-ruling", "n4-48-inrow=first:ruling-1"), runs...)
	if s := shapeNamed(t, sum, "n4-48-inrow"); !s.Held || !s.Out || s.HeldRuling != nil {
		t.Fatalf("n4-48-inrow: held=%v out=%v held_ruling=%+v, want it held again with no ruling on its new hold: late from its copy on dumps 4 and 5", s.Held, s.Out, s.HeldRuling)
	}
	sum, _ = runShapesReportIn(t, root, append(slices.Clone(plans), "-held-ruling", "n4-48-inrow=first:ruling-1", "-held-ruling", "n4-48-inrow=stop:ruling-2"), runs...)
	if s := shapeNamed(t, sum, "n4-48-inrow"); s.HeldRuling == nil || s.HeldRuling.Reference != "ruling-2" || s.StopResolution == "" {
		t.Fatalf("n4-48-inrow: held_ruling=%+v stop_resolution=%q, want its second hold's stop ruling taken", s.HeldRuling, s.StopResolution)
	}
}

func TestShapesReportBlocksTheAloneCaseOnAGrowthFloorsStopOfAShapeWithNoRun(t *testing.T) {
	cpuFails := readingLines(0.70, 0.95, 0.5, 1.2)
	root := t.TempDir()
	table := writeTable(t, root, specLadders, specTableShapes())
	runs := []testRun{specRun(t, "prod-32", 7176.50, readingLines(0.50, 0.70, 0.5, 1.2)), specRun(t, "prod-32", 7176.50, readingLines(0.52, 0.70, 0.5, 1.2)),
		specRun(t, "alone-32", 7176.50, cpuFails), specRun(t, "n4-48", 11779.78, cpuFails), specRun(t, "ep-32-cache", 9511.28, cpuFails)}
	sum, _ := runShapesReportIn(t, root, []string{"-table", table, "-stopped", "n4-48-inrow=its A' copy fell below its graphs' growth floor"}, runs...)
	a, s := caseOf(t, sum, shapeAlone), caseOf(t, sum, shapeShared)
	if a.Blocked == nil || a.LadderNext || a.LadderTier != nil || !slices.Equal(a.StoppedOut, []string{"n4-48-inrow"}) || s.Named == nil || *s.Named != "prod-32" {
		t.Fatalf("alone case %+v, shared case %+v, want the alone case waiting for the architect on n4-48-inrow's stop, with no tier added, and the shared case naming prod-32", a, s)
	}
	if s := shapeNamed(t, sum, "n4-48-inrow"); len(s.Runs) != 0 || !s.Out || s.State != shapeStateStopped {
		t.Fatalf("n4-48-inrow: runs %d out=%v state %q, want it posted stopped with no run", len(s.Runs), s.Out, s.State)
	}
}

func TestShapesReportClimbsTheLadderPastAHeldShapeRuledStopped(t *testing.T) {
	cpuFails := readingLines(0.70, 0.95, 0.5, 1.2)
	n448 := specRun(t, "n4-48", 7000, nil)
	n448.copyID = "copy-hd"
	runs := []testRun{specRun(t, "alone-32", 7176.50, cpuFails), late(on(n448, testDump1, "copy-hd", "first", 1)), late(on(n448, testDump2, "copy-hd", "first", 1))}
	root := t.TempDir()
	table := writeTable(t, root, specLadders, specTableShapes())
	sum, _ := runShapesReportIn(t, root, []string{"-table", table}, runs...)
	if c := caseOf(t, sum, shapeAlone); c.Blocked == nil || c.LadderNext {
		t.Fatalf("alone case %+v, want it waiting for the architect on n4-48's hold", c)
	}
	for _, ruling := range [][]string{{"-held-ruling", "n4-48=stop:ruling-n4"}, {"-held-ruling", "n4-48=window:ruling-n4", "-window-ruling", "n4-48=stop:window-n4"}} {
		sum, _ = runShapesReportIn(t, root, append([]string{"-table", table}, ruling...), runs...)
		if c := caseOf(t, sum, shapeAlone); c.Blocked != nil || !c.LadderNext || c.LadderName == nil || *c.LadderName != "alone-64" {
			t.Fatalf("%v: alone case %+v, want alone-64 added: alone-32 failed and n4-48, stopped, counts as failed", ruling, c)
		}
	}
	sum, _ = runShapesReportIn(t, root, []string{"-table", table, "-held-ruling", "n4-48=window:ruling-n4", "-stop-resolution", "n4-48=answer-n4"}, runs...)
	if c := caseOf(t, sum, shapeAlone); c.Blocked == nil || c.LadderNext {
		t.Fatalf("alone case %+v, want it waiting: the window's ruling on n4-48 has not come, and the owner's spec text does not answer it", c)
	}
}

func TestShapesReportNamesNoneForACaseOnlyWhereItsLastTierFailedOrTheSpecSaysSo(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	void := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	runs := []testRun{shared("prod-32", 4060, passingLines()), shared("prod-32", 4060, passingLines()),
		{shape: "alone-32", c: shapeAlone, regional: 2000, measures: cpuFails}}
	sum, err := runShapesReportIn(t, t.TempDir(), []string{"-case-none", "alone=spec-none"}, runs...)
	if a := caseOf(t, sum, shapeAlone); a.WhyNone == nil || !strings.Contains(*a.WhyNone, "spec-none") || a.LadderNext || err != nil || sum.Named == nil || *sum.Named != "prod-32" {
		t.Fatalf("alone case %+v, named=%v err %v, want it naming none on the owner's spec and prod-32 named", a, sum.Named, err)
	}
	if sum, _ := runShapesReportOn(t, runs...); caseOf(t, sum, shapeAlone).WhyNone != nil || !caseOf(t, sum, shapeAlone).LadderNext {
		t.Fatalf("alone case %+v, want its next tier: its last tier has not failed and no spec says none", caseOf(t, sum, shapeAlone))
	}
	owes := append(slices.Clone(runs), testRun{shape: "alone-48", c: shapeAlone, regional: 2500, measures: void})
	sum, _ = runShapesReportIn(t, t.TempDir(), []string{"-case-none", "alone=spec-none"}, owes...)
	if a := caseOf(t, sum, shapeAlone); a.WhyNone != nil || !slices.Contains(sum.Rerun, "alone-48") {
		t.Fatalf("alone case %+v, rerun %v, want no none while alone-48 still owes a run", a, sum.Rerun)
	}
	if err := runShapesReport(append(testReportFlags(t, t.TempDir()), "-out", t.TempDir(), "-run", "x:shared:/x", "-case-none", "both=spec")); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("err = %v, want a refusal naming both, no case", err)
	}
}

func TestShapesReportPassesOverALateRunBetweenTwoVoids(t *testing.T) {
	embedder := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	sum, _ := runShapesReportOn(t,
		on(shared("v", 3500, embedder), testDump1, testCopy, "first", 1),
		late(on(shared("v", 3500, nil), testDump1, testCopy, "rerun", 2)),
		on(shared("v", 3500, embedder), testDump2, "copy-2", "rerun", 1),
	)
	if s := shapeNamed(t, sum, "v"); !s.Out || !strings.Contains(s.Stopped, voidEmbedder) {
		t.Fatalf("v: out=%v stopped=%q, want stopped for two voids in a row: a late run replayed nothing between them", s.Out, s.Stopped)
	}
}

func TestShapesReportRoutesALateMoveToARestoreOntoItsDiskType(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-derived", writeDerive(t, root, testDump1, 25*time.Hour, "HYPERDISK_BALANCED", "n4-48"),
		"-prepared", writePrepared(t, root, testDump1, testCopy, 0)},
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1),
	)
	if len(sum.NextDumpRoutes) != 1 || sum.NextDumpRoutes[0].Shape != "n4-48" || sum.NextDumpRoutes[0].Route != shapeRouteRestore ||
		sum.NextDumpRoutes[0].DiskType != "HYPERDISK_BALANCED" {
		t.Fatalf("next_dump_routes = %+v, want n4-48 restored straight onto HYPERDISK_BALANCED: its move finished 25 h after the prepared copy was ready", sum.NextDumpRoutes)
	}
	if sum.CampaignStopped != nil {
		t.Fatalf("campaign_stopped = %q, want none: a late move is no stop", *sum.CampaignStopped)
	}
}

func TestShapesReportRoutesALateRunOnAMovedCopy(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-derived", writeDerive(t, root, testDump1, 2*time.Hour, "HYPERDISK_BALANCED", "n4-48")},
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("n4-48", 3000, nil), testDump1, "copy-hd", "first", 1)),
	)
	if len(sum.NextDumpRoutes) != 1 || sum.NextDumpRoutes[0].Shape != "n4-48" || sum.NextDumpRoutes[0].DiskType != "HYPERDISK_BALANCED" {
		t.Fatalf("next_dump_routes = %+v, want n4-48 restored straight onto HYPERDISK_BALANCED: its run on the moved copy was late", sum.NextDumpRoutes)
	}
	if s := shapeNamed(t, sum, "n4-48"); s.Stopped != "" || !slices.Equal(owedNextDump(sum), []string{"n4-48:first"}) {
		t.Fatalf("n4-48: stopped=%q, next_dump=%v, want no stop and its first run owed", s.Stopped, owedNextDump(sum))
	}
}

func TestShapesReportGivesNoRouteForAnInTimeMove(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-derived", writeDerive(t, root, testDump1, 2*time.Hour, "HYPERDISK_BALANCED", "n4-48")},
		on(shared("n4-48", 3000, passingLines()), testDump1, "copy-hd", "first", 1),
	)
	if len(sum.NextDumpRoutes) != 0 {
		t.Fatalf("next_dump_routes = %+v, want none: the move finished 2 h after the snapshot", sum.NextDumpRoutes)
	}
}

func TestShapesReportJudgesAMoveAgainstThePreparedCopysReadyTime(t *testing.T) {
	routes := func(moveAfter time.Duration) []shapeNextDumpRoute {
		t.Helper()
		root := t.TempDir()
		plan := filepath.Join(root, "plan.json")
		if err := writeIndentedJSON(plan, campaignPlan{DumpSnapshot: at(t, testDump1), CloneS: 1800,
			Waves: []campaignWave{{Wave: 1, Runs: []campaignRun{{Name: "n4-48", GraphWaitS: 3600, CopyFits: true, CloneFits: true}}}}}); err != nil {
			t.Fatal(err)
		}
		sum, _ := runShapesReportIn(t, root, []string{"-derived", writeDerive(t, root, testDump1, moveAfter, "HYPERDISK_BALANCED", "n4-48"),
			"-prepared", writePrepared(t, root, testDump1, testCopy, 10*time.Hour), "-plan", plan},
			on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1))
		return sum.NextDumpRoutes
	}
	if r := routes(25 * time.Hour); len(r) != 0 {
		t.Errorf("a move ending 25 h after the snapshot: next_dump_routes = %+v, want none: with its clone, patch and prewarm n4-48 starts 26.5 h after it, inside the prepared copy's ready time plus 24 hours", r)
	}
	if r := routes(33 * time.Hour); len(r) != 1 || r[0].Shape != "n4-48" {
		t.Errorf("a move ending 33 h after the snapshot: next_dump_routes = %+v, want n4-48 routed: with its clone, patch and prewarm it would start 34.5 h after it, past 34 h", r)
	}
	root := t.TempDir()
	args := append(testReportFlags(t, root), "-out", filepath.Join(root, "out"), "-derived", writeDerive(t, root, testDump1, 2*time.Hour, "HYPERDISK_BALANCED", "n4-48"),
		"-run", writeTestRun(t, root, 0, on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1)))
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "-derived") {
		t.Errorf("a move with no run of its shapes and no -prepared: err = %v, want it refused, naming -derived: nothing gives its runs' ready time", err)
	}
}

func TestShapesReportPostsTheColdGraphsAndPassLinesOfEachVoidOrLateRun(t *testing.T) {
	start := `dispatch-0: {"time":"2026-12-01T07:00:00Z","level":"INFO","msg":"` + prewarmStartMessage + `"}`
	done := `dispatch-0: {"time":"2026-12-01T07:10:00Z","level":"INFO","msg":"` + prewarmDoneMessage + `","took":"10m0s"}`
	lateRun := late(on(shared("a", 3000, nil), testDump1, testCopy, "first", 1))
	lateRun.texts = map[string]string{shapePrewarmLogFile: start + "\ndispatch-0: an unrelated line\n" + done + "\n"}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, lateRun,
		on(shared("b", 3500, withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))), testDump1, testCopy, "first", 1),
		on(shared("c", 4000, passingLines()), testDump1, testCopy, "first", 1),
	)
	a := shapeNamed(t, sum, "a").Runs[0].StillCold
	if a == nil || !slices.Equal(a.Graphs, []shapeColdGraph{{Graph: "meaning_vectors_p_big_hnsw", Why: "residency below the bound"}}) ||
		!slices.Equal(a.PassLines, []string{start, done}) || a.LogAbsent {
		t.Fatalf("a's still_cold = %+v, want its large cold graph with why, and its start and pass-end lines as written", a)
	}
	if b := shapeNamed(t, sum, "b").Runs[0].StillCold; b == nil || !b.LogAbsent || len(b.PassLines) != 0 {
		t.Fatalf("b's still_cold = %+v, want the void run to say its prewarm-log.txt is absent", b)
	}
	if c := shapeNamed(t, sum, "c").Runs[0].StillCold; c != nil {
		t.Fatalf("c's still_cold = %+v, want none for a counted run", c)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil || !strings.Contains(string(md), done) {
		t.Fatalf("SHAPES.md (%v) does not post a's pass-end line:\n%s", err, md)
	}
}

func TestShapesReportNamesTheWorkThatWasLeftInARunsHourAndCountsTheRun(t *testing.T) {
	left := on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1)
	left.files = map[string]any{reportFile: report{Schema: reportSchema, Measures: withJudgeTimes(t, left), Background: reportBackground{LateJobs: &lateJobsHour{
		Start: &lateJobsCount{Jobs: []lateJob{{"delivery_changes", 12, 401093}}}, End: &lateJobsCount{Jobs: []lateJob{{"delivery_changes", 0, 0}}}},
		KeywordIndex: &keywordIndexReading{NewText: newTextReading{Texts: 1, NeverTaken: 1}}}}}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, left)
	if r := shapeNamed(t, sum, "a").Runs[0]; !r.Counted || !r.Passes {
		t.Errorf("a run whose servers still had old work at its hour's start is counted %t and passes %t, want both", r.Counted, r.Passes)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil || !strings.Contains(string(md), " | not counted | delivery_changes 12 | none |") {
		t.Errorf("SHAPES.md (%v) does not name the work that was left at the hour's start:\n%s", err, md)
	}
	if want := ": New text misses INFRA-7302 R4, at most 2s at p95 and 10s at p99 from its commit until the keyword index took it: p50 none, p95 none, p99 none, highest none, over 1 texts."; !strings.Contains(string(md), want) {
		t.Errorf("SHAPES.md lacks %q:\n%s", want, md)
	}
}

func TestShapesReportKeepsEveryColdGraphKindAndBound(t *testing.T) {
	dir := t.TempDir()
	err := writeIndentedJSON(filepath.Join(dir, shapeGraphsWarmFile), map[string]any{
		"graphs": []map[string]any{
			{"graph": "public.one_issue", "kind": "issue", "kind_key": "issue", "bound": map[string]any{"bound": 5, "large_when": ">="}, "large": true, "walkable": false},
			{"graph": "public.one_document", "kind": "document_block", "kind_key": "document", "bound": map[string]any{"bound": 3, "large_when": ">"}, "large": true, "walkable": false},
			{"graph": "public.one_small", "kind": "ask_part", "large": false, "walkable": false},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cold, err := readStillCold(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cold.Graphs) != 2 || cold.Graphs[1].Kind != "document_block" || cold.Graphs[1].KindKey != "document" ||
		cold.Graphs[1].Bound == nil || *cold.Graphs[1].Bound != (meaningBound{Bound: 3, LargeWhen: ">"}) {
		t.Fatalf("still cold = %+v, want each graph and its kind's bound", cold)
	}
}

func TestShapesReportPostsTheColdGraphsAndPrewarmLogOfTheStepThatWasVoidOrLate(t *testing.T) {
	line := func(at string) string {
		return `dispatch-0: {"time":"` + at + `","level":"INFO","msg":"` + prewarmStartMessage + `"}`
	}
	stepWarm := func(graph string) map[string]any {
		return map[string]any{"walkable_at": nil, "gave_up": "stalled", "graphs": []any{map[string]any{"graph": graph, "large": true, "walkable": false, "why": "stalled"}}}
	}
	void := shared("a", 3000, nil)
	void.coldGraphs = []string{"meaning_vectors_p_big_hnsw"}
	void.files = map[string]any{shapeRecordFile: map[string]any{"void_step": "headroom-1.5"}, "graphs-warm-headroom-1.5.json": stepWarm("headroom_graph")}
	void.texts = map[string]string{shapePrewarmLogFile: line("2026-12-01T07:00:00Z") + "\n", "prewarm-log-headroom-1.5.txt": line("2026-12-01T12:00:00Z") + "\n"}
	lateRun := late(on(shared("b", 3500, nil), testDump1, testCopy, "first", 1))
	lateRun.files = map[string]any{shapeRecordFile: map[string]any{"late": true, "late_step": "prewarm-restart"}, "graphs-warm-restart.json": stepWarm("restart_graph")}
	lateRun.texts = map[string]string{shapePrewarmLogFile: line("2026-12-01T07:00:00Z") + "\n", "prewarm-log-restart.txt": line("2026-12-01T13:00:00Z") + "\n"}
	sum, _ := runShapesReportOn(t, void, lateRun, on(shared("c", 4000, passingLines()), testDump1, testCopy, "first", 1))
	for name, want := range map[string]struct {
		graph, log, line string
	}{"a": {"headroom_graph", "prewarm-log-headroom-1.5.txt", line("2026-12-01T12:00:00Z")}, "b": {"restart_graph", "prewarm-log-restart.txt", line("2026-12-01T13:00:00Z")}} {
		c := shapeNamed(t, sum, name).Runs[0].StillCold
		if c == nil || len(c.Graphs) != 1 || c.Graphs[0].Graph != want.graph || c.Log != want.log || !slices.Equal(c.PassLines, []string{want.line}) {
			t.Fatalf("%s's still_cold = %+v, want %s cold and %s's line, its step's files, not the measured step's", name, c, want.graph, want.log)
		}
	}
}

func TestShapesReportCountsNoWantOfAPlaceAgainstAShape(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{
		"-plan", writePlan(t, root, testDump2, campaignRun{Name: "a", CopyFits: true}, campaignRun{Name: "b", CopyFits: true, CloneFits: true}),
		"-plan", writePlan(t, root, testDump3, campaignRun{Name: "a", CopyFits: true}, campaignRun{Name: "b", CopyFits: true, CloneFits: true}, campaignRun{Name: "c", CopyFits: true, CloneFits: true})},
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump2, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump3, testCopy, "first", 1),
	)
	if s := shapeNamed(t, sum, "a"); s.Stopped != "" {
		t.Fatalf("a: stopped=%q, want no stop: it had no place on dumps 2 and 3, which counts against no shape", s.Stopped)
	}
	if len(sum.NextDump) != 1 || sum.NextDump[0].Shape != "a" || sum.NextDump[0].Dir != "" || !sum.NextDump[0].WaitingSince.Equal(at(t, testDump2)) {
		t.Fatalf("next_dump = %+v, want a's planned run alone, with no directory, waiting since dump 2: c's clone had a place in time, though its replay did not fit", sum.NextDump)
	}
}

func TestShapesReportCountsNoHoldForASecondRunLateOnlyOnARecallCheckThatHoldsNothing(t *testing.T) {
	second := func(name string, recallWait bool) campaignRun {
		return campaignRun{Name: name, Kind: shapeKindSecond, RecallWait: recallWait}
	}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{
		"-plan", writePlan(t, root, testDump2, second("a", true), second("b", false)),
		"-plan", writePlan(t, root, testDump3, second("a", true), second("b", false))},
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
	)
	if a := shapeNamed(t, sum, "a"); a.Held || a.Stopped != "" || !slices.Contains(owedNextDump(sum), "a:second") {
		t.Fatalf("a: held=%v stopped=%q next_dump=%v, want its second run owed and no hold: it waited on a recall check that holds nothing", a.Held, a.Stopped, owedNextDump(sum))
	}
	if b := shapeNamed(t, sum, "b"); !b.Held {
		t.Fatalf("b: held=%v next_dump=%v, want it held: late from its own steps on dumps 2 and 3", b.Held, owedNextDump(sum))
	}
}

func TestShapesReportCountsNoStopOrHoldForARunLateForTheRulingOnADatabasesLoad(t *testing.T) {
	forRuling := func(dump string) testRun {
		r := late(on(shared("a", 3000, nil), dump, testCopy, "first", 1))
		r.files = map[string]any{shapeRecordFile: map[string]any{"late": map[string]any{"cause": "for_load_ruling"}}}
		return r
	}
	planned := campaignRun{Name: "c", Kind: "first", CopyFits: true, LateCause: "for_load_ruling"}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-plan", writePlan(t, root, testDump2, planned), "-plan", writePlan(t, root, testDump3, planned)},
		forRuling(testDump1), forRuling(testDump2),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("c", 4000, passingLines()), testDump1, testCopy, "first", 1))
	for _, name := range []string{"a", "c"} {
		if s := shapeNamed(t, sum, name); s.Held || s.Stopped != "" {
			t.Errorf("%s: held=%v stopped=%q, want no hold and no stop: each of its late runs waited on the ruling on a database's load", name, s.Held, s.Stopped)
		}
	}
	if sum.CampaignStopped != nil {
		t.Errorf("campaign_stopped=%v, want none", *sum.CampaignStopped)
	}
	for _, want := range []string{"a:first", "c:first"} {
		if owed := owedNextDump(sum); !slices.Contains(owed, want) {
			t.Errorf("next_dump = %v, want %s owed", owed, want)
		}
	}
}

func TestShapesReportCountsNoStopOrHoldForARunLateForTheSearchIndexFix(t *testing.T) {
	forFix := campaignRun{Name: "a", LateCause: "for_search_index_fix"}
	own := campaignRun{Name: "b"}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-plan", writePlan(t, root, testDump2, forFix, own), "-plan", writePlan(t, root, testDump3, forFix, own)},
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1))
	if a := shapeNamed(t, sum, "a"); a.Held || a.Stopped != "" {
		t.Errorf("a: held=%v stopped=%q, want no hold and no stop: each of its late runs waited on INFRA-7302's fix of its copy's search index build", a.Held, a.Stopped)
	}
	if b := shapeNamed(t, sum, "b"); !b.Held {
		t.Errorf("b: held=%v next_dump=%v, want it held: late from its own steps on dumps 2 and 3", b.Held, owedNextDump(sum))
	}
	if sum.CampaignStopped != nil {
		t.Errorf("campaign_stopped=%v, want none", *sum.CampaignStopped)
	}
	i := slices.IndexFunc(sum.NextDump, func(n shapeNextDumpRun) bool { return n.Shape == "a" })
	if i < 0 || !strings.Contains(sum.NextDump[i].Reason, "INFRA-7302's fix") || !strings.Contains(sum.NextDump[i].Reason, "counts toward no stop and no hold") {
		t.Errorf("next_dump = %+v, want a's planned run owed, its reason naming INFRA-7302's fix of its copy's search index build", sum.NextDump)
	}
}

func TestShapesReportCountsNoStopOrHoldForARunLateForTheWordOnItsWalkDepth(t *testing.T) {
	late := campaignRun{Name: "a", LateCause: "for_walk_depth"}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-plan", writePlan(t, root, testDump2, late), "-plan", writePlan(t, root, testDump3, late)},
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1))
	if a := shapeNamed(t, sum, "a"); a.Held || a.Stopped != "" {
		t.Errorf("a: held=%v stopped=%q, want no hold and no stop: each of its late runs waited for the word on how deep the campaign's runs walk the meaning graphs", a.Held, a.Stopped)
	}
}

func TestShapesReportHoldsAShapeWhoseMoveDiedOnTwoDumpsInARow(t *testing.T) {
	root := t.TempDir()
	var flags []string
	for _, dump := range []string{testDump2, testDump3} {
		path := filepath.Join(root, "plan-moved-"+dump+".json")
		p := campaignPlan{DumpSnapshot: at(t, dump), Copies: campaignPlanCopies{{Copy: "hd", Runs: []string{"n4-48"}, Ready: at(t, dump).Add(3 * time.Hour), Moved: true}},
			Waves: []campaignWave{{Wave: 1, Runs: []campaignRun{{Name: "n4-48", CopyFits: true, CloneFits: true}}}}}
		if err := writeIndentedJSON(path, p); err != nil {
			t.Fatal(err)
		}
		flags = append(flags, "-plan", path, "-copy-died", "hd@"+dump)
	}
	sum, _ := runShapesReportIn(t, root, flags,
		on(shared("n4-48", 3000, passingLines()), testDump1, "hd", "first", 1),
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1))
	if s := shapeNamed(t, sum, "n4-48"); !s.Held {
		t.Fatalf("n4-48: held=%v next_dump=%v, want it held: its move died before its clone on dumps 2 and 3, late from its own steps each time", s.Held, owedNextDump(sum))
	}
}

func TestShapesReportHoldsALateShapeBesideARunInTime(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		late(on(shared("a", 3000, nil), testDump1, testCopy, "first", 1)),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("a", 3000, nil), testDump2, testCopy, "first", 1)),
		on(shared("base", 4060, passingLines()), testDump2, testCopy, "control", 1),
		on(shared("b", 3500, passingLines()), testDump2, testCopy, "first", 2),
	)
	if s := shapeNamed(t, sum, "a"); sum.CampaignStopped != nil || !s.Held || !s.Out {
		t.Fatalf("campaign_stopped=%v, a: held=%v out=%v, want no stop and a held: it was late on dumps 1 and 2", sum.CampaignStopped, s.Held, s.Out)
	}
}

func TestShapesReportNamesNoShapeWhoseCopysRecallCheckMissed(t *testing.T) {
	root := t.TempDir()
	sum, err := runShapesReportIn(t, root, []string{"-table", writeTable(t, root, specLadders, specTableShapes())}, specFixedSet(t, recallMissed)...)
	if err == nil || sum.Named != nil {
		t.Fatalf("named = %v, err %v, want none: the prepared copy's recall check missed, which alone-32, the cheapest passing shape, runs on", sum.Named, err)
	}
	for _, r := range shapeNamed(t, sum, "alone-32").Runs {
		if !r.Void || r.VoidClass != voidRecall {
			t.Fatalf("alone-32's run %s: void=%v class=%q, want void for its copy's recall miss", r.Dir, r.Void, r.VoidClass)
		}
	}
}

func TestShapesReportDecidesAClonesRunsByTheCheckOfTheCopyItClones(t *testing.T) {
	runs := func(recall string) []testRun {
		checked, clone := shared("checked", 3000, passingLines()), shared("clone", 3500, passingLines())
		checked.recall, clone.copyID, clone.recall = recall, "copy-hd", recallNone
		return []testRun{checked, clone}
	}
	of := func(recall string, flags ...string) shapeResult {
		sum, _ := runShapesReportIn(t, t.TempDir(), flags, runs(recall)...)
		return shapeNamed(t, sum, "clone")
	}
	cloned := []string{"-clone-of", "copy-hd=" + testCopy}
	if s := of("", cloned...); s.CountedPasses != 1 {
		t.Errorf("the checked copy passed: the clone's run counts %d passes (pending %q, void %q), want one", s.CountedPasses, s.Runs[0].Pending, s.Runs[0].VoidReasons)
	}
	if s := of(recallMissed, cloned...); s.CountedPasses+s.CountedFails != 0 || !s.Runs[0].Void || s.Runs[0].VoidClass != voidRecall {
		t.Errorf("the checked copy missed: the clone's run is void=%v class=%q and counts %d, want it void for the miss", s.Runs[0].Void, s.Runs[0].VoidClass, s.CountedPasses+s.CountedFails)
	}
	if s := of(recallMissed); s.CountedPasses != 1 || s.Runs[0].Void {
		t.Errorf("a copy that no flag calls a clone counts %d passes, void %q, want its run to stand whatever the other copy's check gave", s.CountedPasses, s.Runs[0].VoidReasons)
	}
}

func TestShapesReportJudgesTheSpecsSevenShapesEndToEnd(t *testing.T) {
	root := t.TempDir()
	sum, err := runShapesReportIn(t, root, []string{"-table", writeTable(t, root, specLadders, specTableShapes())}, specFixedSet(t, "")...)
	if err != nil || sum.Named == nil || *sum.Named != "alone-32" || sum.NamedLayout == nil || *sum.NamedLayout != layoutA {
		t.Fatalf("named = %v (layout %v), err %v, want alone-32, layout A: at 8176.50 with the other databases' instance it is cheaper than large-48, the shared case's", sum.Named, sum.NamedLayout, err)
	}
	if s, a := caseOf(t, sum, shapeShared), caseOf(t, sum, shapeAlone); s.Named == nil || *s.Named != "large-48" || a.Named == nil || *a.Named != "alone-32" {
		t.Fatalf("cases = %+v, want the shared case naming large-48, prod-32 having failed, and the alone case alone-32", sum.Cases)
	}
	if i := slices.IndexFunc(sum.Controls, func(c shapeControl) bool { return c.Name == "base" }); i < 0 || sum.Controls[i].Void || sum.Controls[i].Passes {
		t.Fatalf("controls = %+v, want base's run judged failing on its own search times, as any run is", sum.Controls)
	}
	for name, c := range map[string]struct {
		run   int
		class string
	}{"large-48": {1, voidNeighbourShort}, "n4-48": {0, voidInstanceDiffers}, "n4-48-inrow": {0, voidRunStart}} {
		if r := shapeNamed(t, sum, name).Runs[c.run]; !r.Void || r.VoidClass != c.class || len(r.VoidReasons) != 1 {
			t.Fatalf("%s's run %d: void=%v class=%q reasons=%q, want void for %s alone", name, c.run, r.Void, r.VoidClass, r.VoidReasons, c.class)
		}
	}
	if !slices.Equal(sum.Rerun, []string{"n4-48", "n4-48-inrow"}) || len(sum.SecondRuns) != 0 {
		t.Fatalf("rerun=%v second_runs=%v, want the two void alone shapes to run again and no second run: shared-64 and ep-32-cache cost more than their cases' named shapes", sum.Rerun, sum.SecondRuns)
	}
	if len(sum.NearMisses) != 1 || sum.NearMisses[0].Shape != "prod-32" || sum.NearMisses[0].Line != measureDBCPUP95 {
		t.Fatalf("near_misses = %+v, want prod-32's CPU p95 alone: 0.70 is within 10%% of 0.65", sum.NearMisses)
	}
	if r := shapeNamed(t, sum, "large-48").Runs[0]; r.Readings["db.disk.read_iops.max_1m"] != 41000 {
		t.Fatalf("large-48's readings = %v, want its disk's read IOPS beside the verdict", r.Readings)
	}
	for name, notes := range map[string]int{"prod-32": 1, "ep-32-cache": 2, "n4-48-inrow": 2} {
		if got := shapeNamed(t, sum, name).Notes; len(got) != notes {
			t.Fatalf("%s's notes = %q, want %d: the bundle of Enterprise Plus and the A′ bytes each add one to the word on scopes", name, got, notes)
		}
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	if named := postedInShapeRows(t, string(md)).workOut(t, "the shapes' rows of "+shapesReportMarkdownFile); named != *sum.Named {
		t.Fatalf("the shapes' rows alone work out %q as the named shape, and the harness named %s", named, *sum.Named)
	}
}

func TestShapesReportNamesTheCheaperOfTheCasesShapesWithTheAloneExtra(t *testing.T) {
	alone := func() testRun { return testRun{shape: "y", c: shapeAlone, regional: 3000, measures: passingLines()} }
	sum, err := runShapesReportOn(t, shared("x", 3500, passingLines()), shared("x", 3500, passingLines()), alone(), alone())
	if err != nil || sum.Named == nil || *sum.Named != "x" {
		t.Fatalf("named = %v, err %v, want x: y alone costs 3000 and 1000 for the other databases' instance, above x's 3500", sum.Named, err)
	}
	if a := caseOf(t, sum, shapeAlone); a.Named == nil || *a.Named != "y" {
		t.Fatalf("the alone case = %+v, want it naming y on its own", a)
	}
}

func TestShapesReportGivesEachCaseItsOwnSecondRun(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	alone := func(name string, regional float64, lines []measure) testRun {
		return testRun{shape: name, c: shapeAlone, regional: regional, measures: lines}
	}
	runs := []testRun{shared("a", 3000, passingLines()), shared("b", 3500, passingLines()), alone("c", 2000, passingLines()), alone("d", 2600, passingLines())}
	sum, _ := runShapesReportOn(t, runs...)
	if !slices.Equal(sum.SecondRuns, []string{"a", "c"}) {
		t.Fatalf("second_runs = %v, want a and c, each case's cheapest first-run pass, the shared case's first", sum.SecondRuns)
	}
	sum, _ = runShapesReportOn(t, append(runs, shared("a", 3000, cpuFails))...)
	if !slices.Equal(sum.SecondRuns, []string{"b", "c"}) {
		t.Fatalf("second_runs = %v, want b and c: a's second run failed, so b takes the shared case's", sum.SecondRuns)
	}
}

func TestShapesReportCountsACaseNamingNoneAtItsLastTierAsNoStopWhileTheOtherNames(t *testing.T) {
	cpuFails := readingLines(0.70, 0.95, 0.5, 1.2)
	sharedFailed := []testRun{specRun(t, "prod-32", 7176.50, cpuFails), specRun(t, "large-48", 9204.14, cpuFails), specRun(t, "shared-64", 11000, cpuFails),
		ladderRun(t, shapeShared, "db-custom-96-638976", 15000, cpuFails)}
	root := t.TempDir()
	sum, err := runShapesReportIn(t, root, []string{"-table", writeTable(t, root, specLadders, specTableShapes())}, append(slices.Clone(sharedFailed),
		specRun(t, "alone-32", 7176.50, passingLines()), specRun(t, "alone-32", 7176.50, passingLines()))...)
	if s := caseOf(t, sum, shapeShared); !s.NoCandidate || s.WhyNone == nil || sum.CampaignStopped != nil || err != nil || sum.Named == nil || *sum.Named != "alone-32" {
		t.Fatalf("shared case %+v, campaign_stopped=%v, named=%v, err %v, want the shared case naming none at 96, no stop, and alone-32 named", s, sum.CampaignStopped, sum.Named, err)
	}
	root = t.TempDir()
	sum, _ = runShapesReportIn(t, root, []string{"-table", writeTable(t, root, specLadders, specTableShapes())}, append(slices.Clone(sharedFailed),
		specRun(t, "alone-32", 7176.50, cpuFails), ladderRun(t, shapeAlone, "db-custom-64-425984", 13000, cpuFails),
		ladderRun(t, shapeAlone, "db-custom-96-638976", 16000, cpuFails))...)
	if sum.CampaignStopped == nil || sum.Named != nil {
		t.Fatalf("campaign_stopped=%v named=%v, want the campaign's stop: both cases name none", sum.CampaignStopped, sum.Named)
	}
}

func TestShapesReportAddsTheSharedCasesNinetySixOnceSixtyFourFailsItsSecondRun(t *testing.T) {
	cpuFails := readingLines(0.70, 0.95, 0.5, 1.2)
	root := t.TempDir()
	table := []string{"-table", writeTable(t, root, specLadders, specTableShapes())}
	runs := []testRun{specRun(t, "prod-32", 7176.50, cpuFails), specRun(t, "large-48", 9204.14, cpuFails),
		specRun(t, "shared-64", 11000, passingLines()), specRun(t, "shared-64", 11000, cpuFails)}
	sum, _ := runShapesReportIn(t, root, table, runs...)
	if s := caseOf(t, sum, shapeShared); !s.LadderNext || s.LadderTier == nil || *s.LadderTier != "db-custom-96-638976" || s.LadderName == nil || *s.LadderName != "shared-96" {
		t.Fatalf("shared case = %+v, want shared-96 added: shared-64's second run failed and every cheaper shared shape failed", s)
	}
	root = t.TempDir()
	table = []string{"-table", writeTable(t, root, specLadders, specTableShapes())}
	sum, _ = runShapesReportIn(t, root, table, append(runs, ladderRun(t, shapeShared, "db-custom-96-638976", 15000, passingLines()))...)
	if !slices.Equal(sum.SecondRuns, []string{"shared-96"}) || caseOf(t, sum, shapeShared).LadderNext {
		t.Fatalf("second_runs = %v, ladder_next %v, want shared-96's second run and no further tier", sum.SecondRuns, caseOf(t, sum, shapeShared).LadderNext)
	}
}

func TestShapesReportGoesOnWithTheOtherCaseWhileAStopBlocksACasesTier(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	embedder := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	alone := testRun{shape: "alone-32", c: shapeAlone, regional: 2000, measures: passingLines()}
	sum, err := runShapesReportOn(t, shared("failed", 3000, cpuFails), shared("void-twice", 3500, embedder), shared("void-twice", 3500, embedder), alone, alone)
	if c, a := caseOf(t, sum, shapeShared), caseOf(t, sum, shapeAlone); c.Blocked == nil || a.Named == nil || *a.Named != "alone-32" {
		t.Fatalf("shared case %+v, alone case %+v, want void-twice's stop to block the shared tier while the alone case names alone-32", c, a)
	}
	if sum.CampaignStopped != nil || sum.Named != nil || err == nil {
		t.Fatalf("campaign_stopped=%v named=%v err %v, want no stop and nothing named overall while the shared case waits for the architect", sum.CampaignStopped, sum.Named, err)
	}
}

func TestShapesReportNamesTheLayoutTheNamedShapesRunsRan(t *testing.T) {
	inrow := testRun{shape: "n4-48-inrow", c: shapeAlone, regional: 3000, measures: passingLines(), layout: layoutAPrime, copyID: "copy-aprime"}
	sum, err := runShapesReportOn(t, inrow, inrow, testRun{shape: "n4-48", c: shapeAlone, regional: 3200, measures: passingLines(), copyID: "copy-hd"})
	if err != nil || sum.Named == nil || *sum.Named != "n4-48-inrow" || sum.NamedLayout == nil || *sum.NamedLayout != layoutAPrime {
		t.Fatalf("named = %v, layout %v, err %v, want n4-48-inrow, layout A'", sum.Named, sum.NamedLayout, err)
	}
	mixed := inrow
	mixed.layout = layoutA
	root := t.TempDir()
	args := append([]string{"-out", filepath.Join(root, "out"), "-alone-extra", writeAloneExtra(t, root)}, runArgs(t, root, []testRun{inrow, mixed})...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "layout") {
		t.Fatalf("err = %v, want one shape's runs of two layouts refused as a changed setting", err)
	}
}

func TestShapesReportVoidsARunThatStartedMoreThanADayAfterItsCopyWasReady(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUP95, measureFail))
	startedAfter := func(name string, ready time.Duration) testRun {
		r := shared(name, 3000, cpuFails)
		start := at(t, testDump1).Add(30 * time.Hour)
		r.files = map[string]any{shapeRecordFile: map[string]any{"copy_build_started_at": testDump1, "copy_ready_at": start.Add(-ready).Format(time.RFC3339),
			"run_started_at": start.Format(time.RFC3339)}}
		return r
	}
	sum, _ := runShapesReportOn(t, startedAfter("late-start", 25*time.Hour), startedAfter("in-time", 23*time.Hour),
		on(startedAfter("second-in-time", 23*time.Hour), testDump1, testCopy, "second", 2),
		on(startedAfter("base-in-time", 23*time.Hour), testDump1, testCopy, "control", 2),
		on(startedAfter("delay-in-time", 23*time.Hour), testDump1, testCopy, "control-delay", 2))
	if r := shapeNamed(t, sum, "late-start").Runs[0]; !r.Void || r.VoidClass != voidRunStart {
		t.Fatalf("late-start: void=%v class=%q, want void: it started 25 h after its copy was ready", r.Void, r.VoidClass)
	}
	if s := shapeNamed(t, sum, "in-time"); s.Runs[0].Void || s.CountedFails != 1 {
		t.Fatalf("in-time: void=%v counted_fails=%d, want its CPU miss counted: it started 23 h after its copy was ready", s.Runs[0].Void, s.CountedFails)
	}
	if s := shapeNamed(t, sum, "second-in-time"); s.Runs[0].Void || s.Runs[0].Late || s.CountedFails != 1 {
		t.Fatalf("second-in-time: void=%v late=%v counted_fails=%d, want its CPU miss counted after an in-time verdict wait",
			s.Runs[0].Void, s.Runs[0].Late, s.CountedFails)
	}
	if len(sum.Controls) != 2 {
		t.Fatalf("controls=%+v, want the base and delayed controls after the verdict wait", sum.Controls)
	}
	for _, r := range sum.Controls {
		if r.Void || r.Late || !r.counted() {
			t.Fatalf("%s: void=%v late=%v counted=%v, want its in-time verdict counted", r.Name, r.Void, r.Late, r.counted())
		}
	}
}

func TestShapesReportCountsARunOfACopyBuiltInTimeButReadyAfterTwentyFourHours(t *testing.T) {
	r := shared("slow-copy", 3000, withLine(passingLines(), gatedLine(measureDBCPUP95, measureFail)))
	r.measures = append(r.measures, gatedLine(measureCopySnapshotToBuild, measureUnmeasured), gatedLine(measureRunReadyToStart, measureUnmeasured))
	snapshot := at(t, testDump1)
	r.files = map[string]any{shapeRecordFile: map[string]any{
		"copy_build_started_at": stampUTC(snapshot.Add(23 * time.Hour)),
		"copy_ready_at":         stampUTC(snapshot.Add(49 * time.Hour)),
		"run_started_at":        stampUTC(snapshot.Add(52 * time.Hour)),
	}}
	sum, _ := runShapesReportOn(t, r)
	s := shapeNamed(t, sum, "slow-copy")
	if r := s.Runs[0]; r.Void || r.NextDump || !r.Counted || r.WindowFrom != shapeWindowFromRecord || s.CountedFails != 1 || s.Held {
		t.Fatalf("slow-copy: void=%v next_dump=%v counted=%v window_from=%q counted_fails=%d held=%v, want its CPU miss counted: its copy started at 23 h, was ready at 49 h and served the run at 52 h",
			r.Void, r.NextDump, r.Counted, r.WindowFrom, s.CountedFails, s.Held)
	}
}

func TestShapesReportJudgesTheWindowOnTheJudgesLinesWhereShapeJsonAgrees(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUP95, measureFail))
	run := func(name string, start time.Duration, judge ...measure) testRun {
		r := shared(name, 3000, cpuFails)
		for _, m := range judge {
			r.measures = withLine(r.measures, m)
		}
		ready := at(t, testDump1).Add(2 * time.Hour)
		rec := map[string]any{"copy_build_started_at": testDump1, "copy_ready_at": ready.Format(time.RFC3339)}
		if start > 0 {
			rec["run_started_at"] = ready.Add(start).Format(time.RFC3339)
		}
		r.files = map[string]any{shapeRecordFile: rec}
		return r
	}
	unmeasured := []measure{gatedLine(measureRunReadyToStart, measureUnmeasured), gatedLine(measureCopySnapshotToBuild, measureUnmeasured)}
	sum, _ := runShapesReportOn(t,
		run("judge-in-time", 24*time.Hour+30*time.Second, lineAt(measureRunReadyToStart, (24*time.Hour-18*time.Second).Hours(), tenfoldBoundHours)),
		run("judge-late", 0, lineAt(measureRunReadyToStart, 25, tenfoldBoundHours)),
		run("apart", 10*time.Hour, lineAt(measureRunReadyToStart, 12, tenfoldBoundHours)),
		run("seed", 25*time.Hour, unmeasured...),
		run("judge-built-late", 3*time.Hour, lineAt(measureCopySnapshotToBuild, 25, tenfoldBoundHours)),
	)
	if s := shapeNamed(t, sum, "judge-in-time"); s.Runs[0].Void || s.CountedFails != 1 {
		t.Errorf("judge-in-time: void=%v %q counted_fails=%d, want its CPU miss counted: the judge's start, within 60 s of shape.json's, is inside 24 hours", s.Runs[0].Void, s.Runs[0].VoidReasons, s.CountedFails)
	}
	if r := shapeNamed(t, sum, "judge-late").Runs[0]; !r.Void || r.VoidClass != voidRunStart {
		t.Errorf("judge-late: void=%v class=%q, want void: the judge's run.ready_to_start_hours is 25 h", r.Void, r.VoidClass)
	}
	if r := shapeNamed(t, sum, "apart").Runs[0]; r.HarnessFault == "" || r.Pending == "" || r.Counted || r.Void ||
		!slices.Contains(sum.Pending, "apart") || len(sum.HarnessFaults) != 1 || !strings.Contains(sum.HarnessFaults[0], r.Dir) {
		t.Errorf("apart: harness_fault=%q pending=%q counted=%v void=%v, summary pending=%v harness_faults=%q, want a harness fault posted with the run, which stays pending: the judge's start and shape.json's are 2 h apart",
			r.HarnessFault, r.Pending, r.Counted, r.Void, sum.Pending, sum.HarnessFaults)
	}
	if r := shapeNamed(t, sum, "seed").Runs[0]; !r.Void || r.VoidClass != voidRunStart || r.WindowFrom != shapeWindowFromRecord {
		t.Errorf("seed: void=%v class=%q window_from=%q, want void from shape.json's start 25 h after its copy was ready, posted as judged from shape.json: the judge left both lines unmeasured", r.Void, r.VoidClass, r.WindowFrom)
	}
	if r := shapeNamed(t, sum, "judge-built-late").Runs[0]; !r.NextDump || r.Counted || shapeNamed(t, sum, "judge-built-late").Held {
		t.Errorf("judge-built-late: next_dump=%v counted=%v, want it moved with its copy void, no hold: the judge's copy.snapshot_to_build_hours is 25 h", r.NextDump, r.Counted)
	}
}

func TestShapesReportHoldsASeedRunToItsOwnWindowAlone(t *testing.T) {
	const manifestEnd = "2026-10-01T00:00:00Z"
	seed := func(name string, start time.Duration) testRun {
		r := on(shared(name, 3000, passingLines()), manifestEnd, testCopy, "first", 1)
		r.measures = append(r.measures, gatedLine(measureRunReadyToStart, measureUnmeasured), gatedLine(measureCopySnapshotToBuild, measureUnmeasured))
		built := at(t, "2026-12-01T06:00:00Z")
		r.files = map[string]any{shapeRecordFile: map[string]any{"copy_source_kind": copySourceSeed, "copy_build_started_at": built.Format(time.RFC3339),
			"copy_ready_at": built.Add(4 * time.Hour).Format(time.RFC3339), "run_started_at": built.Add(4*time.Hour + start).Format(time.RFC3339)}}
		return r
	}
	noShapeJSON := func(name string, start time.Duration, copied any) testRun {
		r := seed(name, start)
		ready := at(t, "2026-12-01T10:00:00Z")
		r.replayAfter = ready.Add(start).Sub(at(t, manifestEnd))
		r.files = map[string]any{shapeRecordFile: nil}
		if copied != nil {
			r.files[copyRecordFile] = copied
		}
		return r
	}
	copied := map[string]any{"ready_at": "2026-12-01T10:00:00Z", "source": map[string]any{"kind": copySourceSeed}}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-running", filepath.Join(root, "not-whole-4")}, seed("in-time", 3*time.Hour), seed("started-late", 25*time.Hour),
		noShapeJSON("no-record-in-time", 3*time.Hour, copied), noShapeJSON("no-record-late", 25*time.Hour, copied), noShapeJSON("not-whole", 3*time.Hour, nil), noShapeJSON("ended", 3*time.Hour, nil),
		noShapeJSON("no-ready-time", 3*time.Hour, map[string]any{"source": map[string]any{"kind": copySourceSeed}}))
	if r := shapeNamed(t, sum, "no-record-in-time").Runs[0]; !r.Counted || !strings.Contains(r.WindowFrom, "copy.json's ready_at") || !strings.Contains(r.WindowFrom, "run.json's replay_start") ||
		strings.Contains(r.WindowFrom, "shape.json's times") || !strings.Contains(r.WindowFrom, shapeSeedCopyBound) {
		t.Errorf("no-record-in-time: counted=%v void %q window_from=%q, want a run with no shape.json yet counted by its copy.json's and its run.json's times, both named", r.Counted, r.VoidReasons, r.WindowFrom)
	}
	if r := shapeNamed(t, sum, "no-record-late").Runs[0]; !r.Void || r.VoidClass != voidRunStart {
		t.Errorf("no-record-late: void=%v class=%q window_from=%q, want void for its start 25 h after its copy was ready, though it holds no shape.json", r.Void, r.VoidClass, r.WindowFrom)
	}
	if r := shapeNamed(t, sum, "not-whole").Runs[0]; r.Void || r.Counted || !strings.Contains(r.Pending, "copy.json") || strings.Contains(r.WindowFrom, "shape.json's times") {
		t.Errorf("not-whole: void=%v counted=%v pending=%q window_from=%q, want a run whose copy.json has not come pending, not void", r.Void, r.Counted, r.Pending, r.WindowFrom)
	}
	for _, name := range []string{"ended", "no-ready-time"} {
		if r := shapeNamed(t, sum, name).Runs[0]; !r.Void || r.Pending != "" || r.VoidClass != voidNoReading || !strings.Contains(strings.Join(r.VoidReasons, "; "), "ready_at") {
			t.Errorf("%s: void=%v pending=%q class=%q reasons %q, want void: its record is whole and gives no ready time", name, r.Void, r.Pending, r.VoidClass, r.VoidReasons)
		}
	}
	if s := shapeNamed(t, sum, "in-time"); s.Runs[0].Void || s.Runs[0].NextDump || s.CountedPasses != 1 || !strings.Contains(s.Runs[0].WindowFrom, shapeSeedCopyBound) {
		t.Errorf("in-time: void=%v %q next_dump=%v %q counted_passes=%d window_from=%q, want a counted pass, posted as a seed's run with no copy-build bound: its copy was built two months after the manifest's window end, which bounds no seed",
			s.Runs[0].Void, s.Runs[0].VoidReasons, s.Runs[0].NextDump, s.Runs[0].LateRule, s.CountedPasses, s.Runs[0].WindowFrom)
	}
	if r := shapeNamed(t, sum, "started-late").Runs[0]; !r.Void || r.VoidClass != voidRunStart || r.NextDump {
		t.Errorf("started-late: void=%v class=%q next_dump=%v, want void for its start 25 h after its copy was ready, its own window holding on a seed", r.Void, r.VoidClass, r.NextDump)
	}
}

func TestShapesReportPostsEachRunsStartAndStartByBesideTheJudgesLines(t *testing.T) {
	ready := at(t, testDump1).Add(2 * time.Hour)
	start, startBy := ready.Add(3*time.Hour), ready.Add(24*time.Hour)
	run := func(name string, judge ...measure) testRun {
		r := shared(name, 3000, passingLines())
		r.measures = append(r.measures, judge...)
		r.files = map[string]any{shapeRecordFile: map[string]any{"copy_build_started_at": testDump1, "copy_ready_at": ready.Format(time.RFC3339),
			"run_started_at": start.Format(time.RFC3339), "start_by": startBy.Format(time.RFC3339)}}
		return r
	}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, run("measured"),
		run("unmeasured", gatedLine(measureRunReadyToStart, measureUnmeasured), gatedLine(measureCopySnapshotToBuild, measureUnmeasured)))
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name     string
		measured bool
	}{{"measured", true}, {"unmeasured", false}} {
		r := shapeNamed(t, sum, c.name).Runs[0]
		if r.RunStartedAt == nil || !r.RunStartedAt.Equal(start) || r.StartBy == nil || !r.StartBy.Equal(startBy) ||
			r.JudgeRunStart == nil || r.JudgeCopyBuild == nil || (r.JudgeRunStart.Value != nil) != c.measured || (r.JudgeCopyBuild.Value != nil) != c.measured {
			t.Errorf("%s: run_started_at %v, start_by %v, judge_run_start %+v, judge_copy_build %+v, want %s and %s beside both judge lines, measured %v",
				c.name, r.RunStartedAt, r.StartBy, r.JudgeRunStart, r.JudgeCopyBuild, start, startBy, c.measured)
		}
		if !slices.ContainsFunc(strings.Split(string(md), "\n"), func(l string) bool {
			return strings.Contains(l, r.Dir) && strings.Contains(l, start.Format(time.RFC3339)) && strings.Contains(l, startBy.Format(time.RFC3339)) &&
				strings.Contains(l, string(measureUnmeasured)) != c.measured
		}) {
			t.Errorf("%s: %s has no row of run %s with its start %s and start-by %s beside the judge's lines (unmeasured: %v):\n%s", c.name, shapesReportMarkdownFile, r.Dir, start, startBy, !c.measured, md)
		}
	}
}

func TestShapesReportVoidsARunWhoseInstanceDiffersFromItsShape(t *testing.T) {
	root := t.TempDir()
	slow := specRun(t, "n4-48", 7000, passingLines())
	slow.instance["dataDiskProvisionedIops"] = 16000
	rerank := specRun(t, "ep-32-cache", 7500, passingLines())
	rerank.env = map[string]string{"DISPATCH_MEANING_PREWARM_SCOPE": "graphs"}
	warmed, unwarmed := specRun(t, "shared-64", 7600, passingLines()), specRun(t, "alone-32", 4000, passingLines())
	warmed.env = map[string]string{tableVectorArmsEnv: "on", tableSearchPagesWarmEnv: "69793218560"}
	unwarmed.env = map[string]string{tableVectorArmsEnv: "on"}
	shapes := specTableShapes()
	for _, s := range shapes {
		if s["name"] == "shared-64" || s["name"] == "alone-32" {
			s["search_pages_warm_bytes"] = 69793218560
		}
	}
	sum, _ := runShapesReportIn(t, root, []string{"-table", writeTable(t, root, specLadders, shapes)},
		slow, specRun(t, "n4-48", 7000, passingLines()), rerank, specRun(t, "prod-32", 4060, passingLines()), warmed, unwarmed)
	if r := shapeNamed(t, sum, "shared-64").Runs[0]; r.Void {
		t.Errorf("shared-64: void %q, want none: its servers had the bytes of its table entry", r.VoidReasons)
	}
	if r := shapeNamed(t, sum, "alone-32").Runs[0]; r.VoidClass != voidInstanceDiffers {
		t.Errorf("alone-32: void class %q, want the instance's differing: its servers never had the bytes that the table gives it", r.VoidClass)
	}
	s := shapeNamed(t, sum, "n4-48")
	if !s.Runs[0].Void || s.Runs[0].VoidClass != voidInstanceDiffers || s.Runs[1].Void || s.CountedPasses != 1 {
		t.Fatalf("n4-48: runs void %v and %v (%q), counted passes %d, want its run at 16,000 IOPS void and the one at 70,000 counted",
			s.Runs[0].Void, s.Runs[1].Void, s.Runs[0].VoidReasons, s.CountedPasses)
	}
	if r := shapeNamed(t, sum, "ep-32-cache").Runs[0]; r.VoidClass != voidInstanceDiffers {
		t.Fatalf("ep-32-cache: void class %q, want the instance's differing: its server prewarmed the graphs scope, not rerank", r.VoidClass)
	}
	if r := shapeNamed(t, sum, "prod-32").Runs[0]; r.Void {
		t.Fatalf("prod-32: void %q, want none: its instance is its shape's", r.VoidReasons)
	}
}

func TestShapesReportVoidsASharedRunWhoseNeighbourLoadFellShortInAMinute(t *testing.T) {
	fell := shared("fell-short", 3000, passingLines())
	fell.neighbour = &neighbourFile{ScheduleLowestMinuteShare: 0.94, ScheduleSentShare: 0.99}
	held := shared("held", 3500, passingLines())
	held.neighbour = &neighbourFile{ScheduleLowestMinuteShare: 0.96, ScheduleSentShare: 0.96}
	sum, _ := runShapesReportOn(t, fell, held)
	if r := shapeNamed(t, sum, "fell-short").Runs[0]; !r.Void || r.VoidClass != voidNeighbourShort {
		t.Fatalf("fell-short: void=%v class=%q, want void: its neighbour load sent 0.94 of a minute's schedule", r.Void, r.VoidClass)
	}
	if s := shapeNamed(t, sum, "held"); s.Runs[0].Void || s.CountedPasses != 1 {
		t.Fatalf("held: void=%v reasons=%q counted passes %d, want a counted pass at 0.96 in its lowest minute", s.Runs[0].Void, s.Runs[0].VoidReasons, s.CountedPasses)
	}
}

func TestShapesReportVoidsARunWhoseReplaySentUnderItsScheduleInAMinute(t *testing.T) {
	sent := func(r testRun, n int64) testRun {
		return withReplay(t, r, func(s *mixScheduleRecord) { s.Minutes[37].Sent, s.Minutes[37].Dropped = n, 20000-n })
	}
	sum, _ := runShapesReportOn(t, sent(shared("fell-short", 3000, passingLines()), 18800), sent(testRun{shape: "fell-alone", c: shapeAlone, regional: 3000, measures: passingLines()}, 18800),
		sent(shared("held", 3500, passingLines()), 19200))
	for _, name := range []string{"fell-short", "fell-alone"} {
		r := shapeNamed(t, sum, name).Runs[0]
		if !r.Void || r.VoidClass != voidShort || len(r.VoidReasons) != 1 {
			t.Fatalf("%s: void=%v class=%q reasons=%q, want void as %s alone: its replay sent 0.94 of a minute's schedule", name, r.Void, r.VoidClass, r.VoidReasons, voidShort)
		}
		for _, v := range []string{"37", "18800", "20000"} {
			if !strings.Contains(r.VoidReasons[0], v) {
				t.Errorf("%s's void reason %q does not name %s: it names source minute 37, its 18800 sent and 20000 offered", name, r.VoidReasons[0], v)
			}
		}
	}
	if s := shapeNamed(t, sum, "held"); s.Runs[0].Void || s.CountedPasses != 1 {
		t.Errorf("held: void=%v reasons=%q counted passes %d, want a counted pass: no minute of a schedule sent under 0.95 of what it offered", s.Runs[0].Void, s.Runs[0].VoidReasons, s.CountedPasses)
	}
}

func TestShapesReportVoidsARunWhoseReplayWasNotSpreadOverTheHourAsTheCampaignsScheduleIs(t *testing.T) {
	missed := withLine(passingLines(), gatedLine(measureDBCPUP95, measureFail))
	busiest := func(planned int64) func(*mixScheduleRecord) {
		return func(r *mixScheduleRecord) { r.Minutes[46].Offered, r.Minutes[46].Sent = planned, planned }
	}
	for _, c := range []struct {
		name   string
		change func(*mixScheduleRecord)
		files  map[string]any
		lines  []measure
		class  string
		says   []string
	}{
		{name: "as-scheduled", change: func(*mixScheduleRecord) {}},
		{name: "within-5-percent", change: busiest(41500)},
		{name: "over-5-percent", change: busiest(42500), class: voidNotSpread, says: []string{"1 of its 60 minutes", "source minute 46 with 42500 planned", "gives 40082"}},
		{name: "flat", change: flatten, class: voidNotSpread, says: []string{"source minute 46 with 20333 planned", "gives 39999", testScheduleName}},
		{name: "flat-over-a-limit", change: flatten, lines: missed, class: voidNotSpread, says: []string{"source minute 46"}},
		{name: "another-schedule", change: func(r *mixScheduleRecord) { r.Name, r.SHA256 = "schedule-2026-12-01T22.json", "0ddba11" }, class: voidNotSpread,
			says: []string{"schedule-2026-12-01T22.json", "0ddba11", testScheduleName}},
		{name: "another-start", change: func(r *mixScheduleRecord) { r.StartMinute = 5 }, class: voidNotSpread, says: []string{"from source minute 5", "from minute 0"}},
		{name: "a-minute-missing", change: func(r *mixScheduleRecord) { r.Minutes = slices.Delete(r.Minutes, 30, 31) }, class: voidNotSpread,
			says: []string{"source minute 31 in the place of minute 30"}},
		{name: "the-last-minutes-missing", change: func(r *mixScheduleRecord) { r.Minutes = r.Minutes[:45] }, class: voidNotSpread,
			says: []string{"counts 2700 s of a measured window of 3600 s"}},
		{name: "nothing-planned", change: func(r *mixScheduleRecord) {
			for i := range r.Minutes {
				r.Minutes[i].Offered, r.Minutes[i].Sent = 0, 0
			}
		}, class: voidNotSpread, says: []string{"60 minutes counts no planned request"}},
		{name: "no-schedule", files: map[string]any{summaryFileName: summary{Mix: &mixRecord{MixSHA256: "5ca1ab1e"}}}, class: voidNotSpread, says: []string{"records no schedule"}},
		{name: "no-summary", files: map[string]any{summaryFileName: nil}, class: voidNotSpread, says: []string{"records no schedule"}},
		{name: "planned-as-scheduled-and-sent-flat", change: func(r *mixScheduleRecord) {
			for i := range r.Minutes {
				r.Minutes[i].Sent = min(20333, r.Minutes[i].Offered)
			}
		}, class: voidShort, says: []string{"source minute 46 with 20333 sent of 40000 offered"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := shared("a", 3000, passingLines())
			if c.lines != nil {
				r.measures = c.lines
			}
			if r.files = c.files; c.change != nil {
				r = withReplay(t, r, c.change)
			}
			from := at(t, testDump1).Add(10 * time.Hour)
			r.files[reportFile] = report{Schema: reportSchema, Run: reportRun{Window: reportWindow{From: from, To: from.Add(time.Hour)}}, Measures: withJudgeTimes(t, r)}
			sum, _ := runShapesReportOn(t, r)
			s := shapeNamed(t, sum, "a")
			got := s.Runs[0]
			if c.class == "" {
				if got.Void || s.CountedPasses != 1 {
					t.Fatalf("void=%v reasons=%q counted passes %d, want a counted pass", got.Void, got.VoidReasons, s.CountedPasses)
				}
				return
			}
			if !got.Void || got.VoidClass != c.class || len(got.VoidReasons) != 1 || s.CountedPasses+s.CountedFails != 0 {
				t.Fatalf("void=%v class=%q reasons=%q counted=%d, want a run void as %s alone that counts for nothing", got.Void, got.VoidClass, got.VoidReasons, s.CountedPasses+s.CountedFails, c.class)
			}
			for _, v := range c.says {
				if !strings.Contains(got.VoidReasons[0], v) {
					t.Errorf("the void reason %q does not say %q", got.VoidReasons[0], v)
				}
			}
		})
	}
}

func TestShapesReportHoldsOnlyATrialOnTheSeedToNoSchedule(t *testing.T) {
	trial := func(kind string) testRun {
		r := shared("a", 3000, passingLines())
		r.files = map[string]any{summaryFileName: nil, shapeRecordFile: map[string]any{"copy_source_kind": kind, "copy_build_started_at": testDump1,
			"copy_ready_at": testDump1, "run_started_at": "2026-12-01T16:00:00Z"}}
		return r
	}
	report := func(kind string, flags ...string) (shapesSummary, error) {
		root := t.TempDir()
		out := filepath.Join(root, "out")
		args := append([]string{"-out", out, "-alone-extra", writeAloneExtra(t, root)}, dropFlags(runArgs(t, root, []testRun{trial(kind)}), "-schedule", "-schedule-start-minute")...)
		err := runShapesReport(append(args, flags...))
		if _, statErr := os.Stat(filepath.Join(out, shapesReportFile)); statErr != nil {
			return shapesSummary{}, err
		}
		return readShapesSummary(t, out), err
	}
	rehearsal := []string{"-rehearsal", "a trial of the steps"}
	sum, _ := report(copySourceSeed, rehearsal...)
	if s := shapeNamed(t, sum, "a"); s.Runs[0].Void || s.CountedPasses != 1 {
		t.Errorf("a trial on the seed that sends no hour: void %q, counted passes %d, want a counted pass", s.Runs[0].VoidReasons, s.CountedPasses)
	}
	sum, _ = report(copySourceDump, rehearsal...)
	if r := shapeNamed(t, sum, "a").Runs[0]; !r.Void || r.VoidClass != voidNotSpread || !strings.Contains(strings.Join(r.VoidReasons, ";"), "names no schedule") {
		t.Errorf("the same trial on a dump's copy: void=%v class=%q reasons=%q, want void as %s", r.Void, r.VoidClass, r.VoidReasons, voidNotSpread)
	}
	if _, err := report(copySourceSeed); err == nil || !strings.Contains(err.Error(), "-schedule is required") {
		t.Errorf("a report that is no rehearsal's and names no schedule answered %v, want a refusal naming -schedule", err)
	}
	if err := runShapesReport(append(runArgs(t, t.TempDir(), nil), "-run", "a:shared:/a", "-out", t.TempDir(), "-schedule-start-minute", "60")); err == nil || !strings.Contains(err.Error(), "-schedule-start-minute 60") {
		t.Errorf("a window that starts at minute 60 of its hour answered %v, want a refusal naming -schedule-start-minute", err)
	}
}

func TestShapesReportRefusesNeighbourFilesInFieldsTheirWritersDoNotWrite(t *testing.T) {
	for name, files := range map[string]map[string]any{
		shapeNeighbourFile:   {shapeNeighbourFile: map[string]any{"databases": []any{}, "sent_share": 1}},
		neighbourCPUFileName: {neighbourCPUFileName: map[string]any{"groups": []any{map[string]any{"name": "monitoring", "of_target": 1.0}}}},
	} {
		r := shared("a", 3000, passingLines())
		r.files = files
		root := t.TempDir()
		if err := runShapesReport(append(testReportFlags(t, root), "-out", filepath.Join(root, "out"), "-run", writeTestRun(t, root, 0, r))); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s in made-up fields: err = %v, want it refused, naming it", name, err)
		}
	}
}

func TestShapesReportNamesTheLowerCPUOfTwoShapesAtOnePrice(t *testing.T) {
	sum, err := runShapesReportOn(t,
		shared("x", 5000, readingLines(0.60, 0.70, 0.5, 1.2)), shared("x", 5000, readingLines(0.58, 0.70, 0.5, 1.2)),
		shared("y", 5000, readingLines(0.50, 0.70, 0.5, 1.2)), shared("y", 5000, readingLines(0.52, 0.70, 0.5, 1.2)),
	)
	if err != nil || sum.Named == nil || *sum.Named != "y" {
		t.Fatalf("named = %v, err %v, want y: at x's price, its CPU p95 of 0.52 is below x's 0.60", sum.Named, err)
	}
}

func TestShapesReportListsTheLinesThatMissedTheirLimitByUnderATenth(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		shared("near", 3000, readingLines(0.70, 0.80, 1.05, 2.0)),
		shared("far", 3500, readingLines(0.80, 0.95, 0.5, 1.2)),
	)
	var got []string
	for _, m := range sum.NearMisses {
		got = append(got, m.Shape+" "+m.Line)
	}
	if !slices.Equal(got, []string{"near " + measureDBCPUP95, "near family.search.read.p95"}) {
		t.Fatalf("near_misses = %v, want near's CPU p95 (0.70 of 0.65) and search p95 (1.05 s of 1 s); far's 0.80 and 0.95 miss by more", got)
	}
}

func TestShapesReportClimbsTheAloneCasesLadderAndNamesNoneAfterItsLastTier(t *testing.T) {
	cpuFails := readingLines(0.70, 0.95, 0.5, 1.2)
	runs := []testRun{specRun(t, "alone-32", 7176.50, cpuFails)}
	for i, want := range []string{"alone-64", "alone-96", ""} {
		root := t.TempDir()
		sum, err := runShapesReportIn(t, root, []string{"-table", writeTable(t, root, specLadders, specTableShapes())}, runs...)
		c := caseOf(t, sum, shapeAlone)
		if want != "" && (!c.LadderNext || c.LadderName == nil || *c.LadderName != want || sum.CampaignStopped != nil) {
			t.Fatalf("after %d tiers: alone case %+v, want %s next", i, c, want)
		}
		if want == "" && (c.LadderNext || !c.NoCandidate || c.WhyNone == nil || sum.CampaignStopped == nil || err == nil) {
			t.Fatalf("after the ladder: alone case %+v, campaign_stopped=%v, err %v, want no candidate and, the case alone, the campaign stopped", c, sum.CampaignStopped, err)
		}
		if want != "" {
			runs = append(runs, ladderRun(t, shapeAlone, *c.LadderTier, 9000+float64(i)*3000, cpuFails))
		}
	}
}

func TestShapesReportRefusesAShapeWhoseSettingChangedDuringTheCampaign(t *testing.T) {
	first := shared("a", 3000, passingLines())
	first.env = map[string]string{"DISPATCH_MEANING_PREWARM_SESSIONS": "8"}
	changed := first
	changed.env = map[string]string{"DISPATCH_MEANING_PREWARM_SESSIONS": "16"}
	cached := shared("b", 3500, passingLines())
	cachedAgain := cached
	cachedAgain.instance = map[string]any{"dataCacheEnabled": true}
	for name, runs := range map[string][]testRun{"dispatch_env": {first, changed}, "data cache": {cached, cachedAgain}} {
		root := t.TempDir()
		args := append(testReportFlags(t, root), "-out", filepath.Join(root, "out"))
		var dirs []string
		for i, r := range runs {
			arg := writeTestRun(t, root, i, r)
			args = append(args, "-run", arg)
			dirs = append(dirs, arg[strings.LastIndex(arg, ":")+1:])
		}
		if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), dirs[0]) || !strings.Contains(err.Error(), dirs[1]) {
			t.Fatalf("%s: err = %v, want a refusal naming both runs: a changed setting makes a new shape", name, err)
		}
	}
}

func TestShapesReportCountsAShapesRunsOnlyOnTheCampaignsServerCommit(t *testing.T) {
	old := on(shared("a", 3000, passingLines()), testDump1, "copy-1", "first", 1)
	old.serverCommit = "c0ffee1"
	head := on(shared("a", 3000, passingLines()), testDump2, "copy-2", "first", 1)
	head.serverCommit = "c0ffee2"
	sum, err := runShapesReportOn(t, old, head)
	s := shapeNamed(t, sum, "a")
	if err == nil || s.Eligible || s.CountedPasses != 1 || s.Runs[0].NotCounted == "" || s.Runs[1].NotCounted != "" {
		t.Fatalf("a: eligible=%v counted passes %d, not counted %q and %q, err %v, want only its run on c0ffee2, the last commit, counted",
			s.Eligible, s.CountedPasses, s.Runs[0].NotCounted, s.Runs[1].NotCounted, err)
	}
}

func TestShapesReportCountsNoRunWithoutItsVersionPass(t *testing.T) {
	setting := func(value string, set bool) []map[string]any {
		return []map[string]any{{"name": "DISPATCH_VERSION_PASS", "value": value, "rule": "the value given with -version-pass", "set": set, "why": "the build lists no DISPATCH_VERSION_PASS"}}
	}
	run := func(dump, copyID, kind string, settings []map[string]any) testRun {
		r := on(shared("a", 3000, passingLines()), dump, copyID, kind, 1)
		r.settings = settings
		return r
	}
	for name, tc := range map[string]struct {
		settings []map[string]any
		says     string
	}{
		"no record of it":            {[]map[string]any{{"name": "DISPATCH_MEANING_GRAPH_BUILD_WORKERS", "value": "0", "rule": "0", "set": true}}, "holds no value of DISPATCH_VERSION_PASS"},
		"a value its build took not": {setting("off", false), "the build lists no DISPATCH_VERSION_PASS"},
	} {
		root := t.TempDir()
		sum, err := runShapesReportIn(t, root, nil, run(testDump1, "copy-1", "first", tc.settings), run(testDump2, "copy-2", "first", setting("off", true)))
		s := shapeNamed(t, sum, "a")
		if err == nil || s.Eligible || s.CountedPasses != 1 || !strings.Contains(s.Runs[0].NotCounted, tc.says) || s.Runs[1].NotCounted != "" {
			t.Errorf("%s: eligible=%v counted passes %d, not counted %q and %q, err %v, want only the run that ran with the setting counted, the other naming %q",
				name, s.Eligible, s.CountedPasses, s.Runs[0].NotCounted, s.Runs[1].NotCounted, err, tc.says)
		}
		md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
		if err != nil {
			t.Fatal(err)
		}
		if rows := markdownRows(t, string(md), "Shape", "Run", "Copy"); len(rows) != 2 || markdownCell(t, rows[1], "Version pass") != "off" || markdownCell(t, rows[0], "Counted") != "no" {
			t.Errorf("%s: %s posts the runs %v, want the second's version pass off and the first not counted", name, shapesReportMarkdownFile, rows)
		}
	}
	control := run(testDump2, "copy-2", "control", setting("off", false))
	control.shape = "base"
	early := []map[string]any{{"name": "DISPATCH_VERSION_PASS", "value": "off", "rule": "the value given with -version-pass"}}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, run(testDump2, "copy-2", "first", early), control)
	if len(sum.Controls) != 1 || sum.Controls[0].NotCounted != "" {
		t.Errorf("the base's control, on a build without the version pass, reads %+v, want nothing against it: that build runs no pass", sum.Controls)
	}
	if r := shapeNamed(t, sum, "a").Runs[0]; r.NotCounted != "" || !r.Counted {
		t.Errorf("a run judged at the end of its measured step, before its shape.json, reads counted %v, not counted %q, want it counted on the value it was started with", r.Counted, r.NotCounted)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for first, want := range map[string]string{"Shape": "off, not confirmed", "Control": "off, not taken"} {
		if rows := markdownRows(t, string(md), first, "Run", "Copy"); len(rows) != 1 || markdownCell(t, rows[0], "Version pass") != want {
			t.Errorf("%s posts the %s rows %v, want the version pass %q", shapesReportMarkdownFile, first, rows, want)
		}
	}
}

func TestShapesReportVoidsEveryRunOfACopyOnTheCommitItsRecallMissed(t *testing.T) {
	embedder := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	sum, _ := runShapesReportOn(t,
		on(shared("a", 3000, embedder), testDump1, "copy-1", "first", 1),
		on(shared("b", 3500, passingLines()), testDump1, "copy-aprime-1", "first", 1),
		withRecall(on(shared("a", 3000, passingLines()), testDump2, "copy-2", "rerun", 1), recallMissed),
		on(shared("delay", 4060, passingLines()), testDump2, "copy-2", "control-delay", 2),
		on(shared("base", 4060, passingLines()), testDump2, "copy-2", "control", 2),
		on(shared("b", 3500, passingLines()), testDump2, "copy-aprime-2", "second", 1),
	)
	a := shapeNamed(t, sum, "a")
	if r := a.Runs[1]; !r.Void || r.VoidClass != voidRecall || a.Stopped != "" || a.Out {
		t.Fatalf("a: second run void=%v class=%q, stopped=%q, want its run void for the miss and no stop: a recall void is none of two voids in a row", r.Void, r.VoidClass, a.Stopped)
	}
	controls := map[string]shapeControl{}
	for _, c := range sum.Controls {
		controls[c.Name] = c
	}
	if controls["delay"].VoidClass != voidRecall || controls["base"].Void {
		t.Fatalf("controls: delay's void class %q, base void %v, want the head's control void for the miss and the base's build outside it",
			controls["delay"].VoidClass, controls["base"].Void)
	}
	if s := shapeNamed(t, sum, "b"); s.CountedPasses != 2 || !s.Eligible {
		t.Fatalf("b: counted passes %d, eligible %v, want both its runs counted: its copy's checks passed", s.CountedPasses, s.Eligible)
	}
	if owed := owedNextDump(sum); !slices.Equal(owed, []string{"a:rerun", "delay:control-delay"}) || sum.CampaignStopped != nil {
		t.Fatalf("next_dump=%v campaign_stopped=%v, want a's run and the head's control owed, and no stop for one miss", owed, sum.CampaignStopped)
	}
}

func TestShapesReportStopsACopysRunsOnNoRecallPassOnTwoDumpsInARow(t *testing.T) {
	missOn := func(dump, copyID string) testRun {
		return withRecall(on(shared("a", 3000, passingLines()), dump, copyID, "first", 1), recallMissed)
	}
	b := on(shared("b", 3500, passingLines()), testDump1, "copy-b", "first", 1)
	stopped := func(sum shapesSummary, copyID string) bool {
		return len(sum.CopiesStopped) == 1 && sum.CopiesStopped[0].Copy == copyID && slices.Equal(sum.CopiesStopped[0].Shapes, []string{"a"})
	}
	sum, _ := runShapesReportOn(t, missOn(testDump1, "copy-1"), b, missOn(testDump2, "copy-2"))
	if a := shapeNamed(t, sum, "a"); !stopped(sum, "copy-2") || sum.CampaignStopped != nil || a.Held || a.Stopped != "" || len(sum.NextDump) != 0 {
		t.Fatalf("copies_stopped %+v, campaign_stopped %v, a held %v stopped %q, next_dump %v, want copy-2's runs, a's, stopped, no shape stop and nothing owed",
			sum.CopiesStopped, sum.CampaignStopped, a.Held, a.Stopped, owedNextDump(sum))
	}
	root := t.TempDir()
	prepared := []string{"-prepared", writePrepared(t, root, testDump1, "copy-1", 6*time.Hour), "-prepared", writePrepared(t, root, testDump2, "copy-2", 6*time.Hour)}
	if sum, _ := runShapesReportIn(t, root, prepared, missOn(testDump1, "copy-1"), b, missOn(testDump2, "copy-2")); sum.CampaignStopped == nil || !strings.Contains(*sum.CampaignStopped, "copy-2") {
		t.Fatalf("campaign_stopped = %v, want the prepared copy copy-2's stop to stop the campaign", sum.CampaignStopped)
	}
	noResult := withRecall(on(shared("a", 3000, passingLines()), testDump2, "copy-2", "first", 1), recallNone)
	if sum, _ := runShapesReportIn(t, t.TempDir(), []string{"-host-lost", "copy-2@" + testDump2}, missOn(testDump1, "copy-1"), b, noResult); !stopped(sum, "copy-2") {
		t.Fatalf("copies_stopped = %+v, want copy-2's runs stopped: a miss and no result count together", sum.CopiesStopped)
	}
	sum, _ = runShapesReportOn(t, missOn(testDump1, "copy-1"), on(shared("a", 3000, passingLines()), testDump2, "copy-2", "first", 1), missOn(testDump3, "copy-3"))
	if sum.CampaignStopped != nil || len(sum.CopiesStopped) != 0 {
		t.Fatalf("campaign_stopped %v, copies_stopped %+v, want none: dump 2's check passed between the misses", sum.CampaignStopped, sum.CopiesStopped)
	}
}

func TestShapesReportBreaksATieAtOnePriceOnTheHighestCPUP95OfTheCountedRuns(t *testing.T) {
	sum, err := runShapesReportOn(t,
		shared("x", 5000, readingLines(0.50, 0.70, 0.5, 1.2)), shared("x", 5000, readingLines(0.62, 0.70, 0.5, 1.2)),
		shared("y", 5000, readingLines(0.58, 0.70, 0.5, 1.2)), shared("y", 5000, readingLines(0.59, 0.70, 0.5, 1.2)))
	if err != nil || sum.Named == nil || *sum.Named != "y" {
		t.Fatalf("named = %v, err %v, want y: at one price its highest CPU p95, 0.59, is below x's 0.62", sum.Named, err)
	}
}

func TestShapesReportPostsWhatItsNamedShapeIsWorkedOutFrom(t *testing.T) {
	void := withLine(readingLines(0.64, 0.70, 0.5, 1.2), voidLine("void.embed.query.p95", measureFail))
	lone := testRun{shape: "lone", c: shapeAlone, regional: 4500, measures: readingLines(0.40, 0.60, 0.5, 1.2)}
	root := t.TempDir()
	sum, err := runShapesReportIn(t, root, nil,
		shared("cheap", 4000, readingLines(0.50, 0.70, 0.5, 1.2)), shared("cheap", 4000, readingLines(0.70, 0.90, 0.5, 1.2)),
		shared("x", 5000, readingLines(0.50, 0.70, 0.5, 1.2)), shared("x", 5000, readingLines(0.62, 0.70, 0.5, 1.2)),
		shared("y", 5000, readingLines(0.58, 0.70, 0.5, 1.2)), shared("y", 5000, void), shared("y", 5000, readingLines(0.59, 0.70, 0.5, 1.2)),
		lone, lone)
	if err != nil || sum.Named == nil || *sum.Named != "y" {
		t.Fatalf("named = %v, err %v, want y: at x's price its highest counted CPU p95, 0.59, is below x's 0.62, and lone with the neighbours' instance costs 5500", sum.Named, err)
	}
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportFile))
	if err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for from, post := range map[string]shapesPost{shapesReportFile: postedInJSON(t, b), shapesReportMarkdownFile: postedInMarkdown(t, string(md))} {
		if named := post.workOut(t, from); named != *sum.Named {
			t.Errorf("%s: its posted table works out %q as the named shape, and the harness named %s", from, named, *sum.Named)
		}
	}
}

func TestShapesReportOwesTheOtherCopysRunsAgainOnTheCommitAfterAMiss(t *testing.T) {
	onCommit := func(r testRun, commit string) testRun {
		r.serverCommit = commit
		return r
	}
	sum, _ := runShapesReportOn(t,
		withRecall(onCommit(on(shared("a", 3000, passingLines()), testDump1, "copy-1", "first", 1), "c0ffee1"), recallMissed),
		onCommit(on(shared("b", 3500, passingLines()), testDump1, "copy-aprime-1", "first", 1), "c0ffee1"),
		onCommit(on(shared("b", 3500, passingLines()), testDump1, "copy-aprime-1", "second", 2), "c0ffee1"),
		onCommit(on(shared("a", 3000, passingLines()), testDump2, "copy-2", "first", 1), "c0ffee2"),
	)
	if s := shapeNamed(t, sum, "b"); s.Eligible || s.CountedPasses != 0 || !slices.Contains(sum.Rerun, "b") {
		t.Fatalf("b: eligible=%v counted passes %d, rerun %v, want b owed both its runs again: they passed on c0ffee1, and the campaign now runs c0ffee2", s.Eligible, s.CountedPasses, sum.Rerun)
	}
}

func TestShapesReportJudgesTheControlsAndCountsThemInNoShape(t *testing.T) {
	embedder := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	coldGraph := withLine(passingLines(), voidLine("void.search.graph_not_walkable", measureFail))
	sum, _ := runShapesReportOn(t,
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "second", 2),
		on(shared("delay", 4060, embedder), testDump1, testCopy, "control-delay", 2),
		on(shared("base", 4060, coldGraph), testDump1, testCopy, "control", 2),
	)
	controls := map[string]shapeControl{}
	for _, c := range sum.Controls {
		controls[c.Name] = c
	}
	if c := controls["delay"]; !c.Void || c.VoidClass != voidEmbedder {
		t.Fatalf("the head's control with a delay: void=%v class=%q, want void for the embedder, judged as any run", c.Void, c.VoidClass)
	}
	if c := controls["base"]; c.Void || !c.Passes {
		t.Fatalf("the base's control: void=%v passes=%v (%q), want a pass: the base's build serves no meaning graph", c.Void, c.Passes, c.VoidReasons)
	}
	if len(sum.Shapes) != 1 || len(sum.Shapes[0].Runs) != 1 {
		t.Fatalf("shapes = %+v, want prod-32 alone with its one run: a control counts in no shape", sum.Shapes)
	}
}

func TestShapesReportCarriesTheFleetEachRunUsed(t *testing.T) {
	larger := shared("a", 3000, passingLines())
	larger.fleet = map[string]any{"name": "larger", "api_replicas": 6}
	sum, _ := runShapesReportOn(t, larger)
	var fleet map[string]any
	if err := json.Unmarshal(shapeNamed(t, sum, "a").Runs[0].Record.Fleet, &fleet); err != nil || fleet["name"] != "larger" || fleet["api_replicas"] != 6.0 {
		t.Fatalf("a's run's fleet = %v (%v), want run.json's fleet as written", fleet, err)
	}
}

func TestShapesReportCarriesEachRunsScheduleAndMixHashAsWritten(t *testing.T) {
	root := t.TempDir()
	unscheduled := shared("b", 3500, passingLines())
	unscheduled.files = map[string]any{summaryFileName: nil}
	_, _ = runShapesReportIn(t, root, nil, withReplay(t, shared("a", 3000, passingLines()), func(s *mixScheduleRecord) { s.Minutes[36].Sent, s.Minutes[36].Dropped = 19900, 100 }), unscheduled)
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportFile))
	if err != nil {
		t.Fatal(err)
	}
	var posted struct {
		Shapes []struct {
			Name string                       `json:"name"`
			Runs []map[string]json.RawMessage `json:"runs"`
		} `json:"shapes"`
	}
	if err := json.Unmarshal(b, &posted); err != nil {
		t.Fatal(err)
	}
	runs := map[string]map[string]json.RawMessage{}
	for _, s := range posted.Shapes {
		runs[s.Name] = s.Runs[0]
	}
	var dir string
	if err := json.Unmarshal(runs["a"]["dir"], &dir); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(dir, summaryFileName))
	if err != nil {
		t.Fatal(err)
	}
	var replay struct {
		Mix struct {
			Schedule json.RawMessage `json:"schedule"`
		} `json:"mix"`
	}
	if err := json.Unmarshal(written, &replay); err != nil {
		t.Fatal(err)
	}
	var want, got any
	if err := json.Unmarshal(replay.Mix.Schedule, &want); err != nil || want == nil {
		t.Fatalf("a's summary.json holds no schedule (%v): %s", err, written)
	}
	if err := json.Unmarshal(runs["a"]["schedule"], &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("a's run's schedule = %s (%v), want summary.json's mix.schedule as written: %s", runs["a"]["schedule"], err, replay.Mix.Schedule)
	}
	if h := string(runs["a"]["mix_sha256"]); h != `"5ca1ab1e"` {
		t.Errorf("a's run's mix_sha256 = %s, want summary.json's mix hash \"5ca1ab1e\"", h)
	}
	if s, ok := runs["b"]["schedule"]; !ok || string(s) != "null" {
		t.Errorf("b's run's schedule = %s (posted: %v), want null: its replay wrote none", s, ok)
	}
	if h, ok := runs["b"]["mix_sha256"]; ok {
		t.Errorf("b's run posts mix_sha256 %s, want none: its directory holds no summary.json", h)
	}
}

func TestShapesReportJudgesTheStoredReadingsAgainUnderGivenLimits(t *testing.T) {
	runs := []testRun{shared("a", 3000, readingLines(0.60, 0.70, 0.5, 1.2)), shared("a", 3000, readingLines(0.60, 0.70, 0.5, 1.2))}
	sum, err := runShapesReportIn(t, t.TempDir(), nil, runs...)
	if err != nil || sum.Named == nil {
		t.Fatalf("named = %v, err %v, want a named at the stored limit of 0.65", sum.Named, err)
	}
	sum, _ = runShapesReportIn(t, t.TempDir(), []string{"-cpu-p95-limit", "0.59"}, runs...)
	if s := shapeNamed(t, sum, "a"); sum.Named != nil || s.CountedFails != 2 || sum.Limits[measureDBCPUP95] != 0.59 {
		t.Fatalf("named=%v counted fails %d limits %v, want both runs failing a CPU p95 of 0.60 at a limit of 0.59, the limit given", sum.Named, s.CountedFails, sum.Limits)
	}
}

func TestShapesReportShowsEachRunsNeighbourLoadAndPrewarmSteps(t *testing.T) {
	r := shared("a", 3000, passingLines())
	back := 240.0
	p95At, peakAt := at(t, "2026-12-01T16:17:00Z"), at(t, "2026-12-01T16:42:00Z")
	r.files = map[string]any{
		neighbourCPUFileName: neighbourCPUFile{Groups: []neighbourCPUGroup{{Name: "daemons", CPUHourOfTarget: 0.4}}, Load: neighbourCPUGroup{Name: neighbourLoadName, CPUHourOfTarget: 1.04, CPUHourWithin: true,
			CPUP95Minute: 17, CPUP95MinuteAt: p95At, CPUP95ReplayedAt: p95At.Add(-7 * 24 * time.Hour), CPUP95OfTarget: 0.97,
			CPUPeakMinute: 42, CPUPeakMinuteAt: peakAt, CPUPeakReplayedAt: peakAt.Add(-7 * 24 * time.Hour), CPUPeakOfTarget: 1.08, CPUPeakWithin: true,
			BlocksHourOfTarget: 1.48}},
		"prewarm-restart.json": map[string]any{"restart_to_ready_s": 45, "ready_to_back_within_limit_s": back, "graphs_still_cold": []any{map[string]any{"graph": "g"}}},
		"prewarm-stop-2.json": map[string]any{"restart_to_ready_s": 90, "ready_to_back_within_limit_s": nil, "graphs_still_cold": []any{},
			"database_starts": 2, "first_accepting_at": "2026-12-01T17:29:54Z", "accepting_at": "2026-12-01T17:30:52Z", "between_starts_count_5xx": 11},
		"prewarm-rate.json":         map[string]any{"took_s": 900},
		"prewarm-arm-restart.json":  map[string]any{"kind": "restart", "graphs_walkable_wait_s": 30, "graphs_walkable_exit": 0},
		"prewarm-rate-restart.json": map[string]any{"took_s": 600},
	}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, r)
	run := shapeNamed(t, sum, "a").Runs[0]
	if len(run.Neighbour) != 2 || run.Neighbour[1].Group != "daemons" || run.Neighbour[1].Judged {
		t.Fatalf("neighbour = %+v, want every neighbour database together, then the daemons, not judged", run.Neighbour)
	}
	if n := run.Neighbour[0]; n.Group != neighbourLoadName || !n.Judged || n.CPUHourOfTarget != 1.04 || n.CPUP95OfTarget != 0.97 || !n.CPUP95MinuteAt.Equal(p95At) ||
		n.CPUPeakOfTarget != 1.08 || !n.CPUPeakMinuteAt.Equal(peakAt) || n.BlocksHourOfTarget != 1.48 || n.CPUP95Within || !n.CPUPeakWithin {
		t.Fatalf("neighbour = %+v, want every neighbour database at 1.04 of its CPU target over the hour, 0.97 in the target's p95 minute at %s (short of it), 1.08 in its highest at %s, its blocks at 1.48",
			n, p95At, peakAt)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{p95At.Format(time.RFC3339), peakAt.Format(time.RFC3339), "0.97", "1.08", "| 1.48 | no: in the p95 minute |", "| daemons | 0.4 |", "| not judged |"} {
		if !strings.Contains(string(md), v) {
			t.Errorf("%s does not post %s, a reading of the neighbour load's p95 or highest minute, or its blocks beside a verdict that reads its CPU alone:\n%s", shapesReportMarkdownFile, v, md)
		}
	}
	const twice = "Google started the database 2 times within the step stop-2"
	if strings.Count(string(md), "Google started the database") != 1 || !strings.Contains(string(md), twice) || !strings.Contains(string(md), "the 11 search answers 5xx between") {
		t.Errorf("%s does not say once that %s, with the 11 answers between:\n%s", shapesReportMarkdownFile, twice, md)
	}
	if len(run.Prewarm) != 2 || run.Prewarm[0].Step != "restart" || run.Prewarm[0].RestartToReadyS != 45 ||
		run.Prewarm[0].ReadyToBackWithinLimitS == nil || *run.Prewarm[0].ReadyToBackWithinLimitS != back || run.Prewarm[0].GraphsStillCold != 1 ||
		run.Prewarm[1].Step != "stop-2" || run.Prewarm[1].RestartToReadyS != 90 {
		t.Fatalf("prewarm = %+v, want the restart step (ready 45 s after it, back within the limit 240 s later, one graph still cold) and stop-2, and no arm record or rate file", run.Prewarm)
	}
}

// A neighbour load whose tables lie in memory reads less from the disk than production's databases do at the multiple. The
// report adds what they left out to the disk's own reads, minute by minute, beside the disk's limits, and lets no verdict
// rest on it: minute 1 of a passing run is past the limit on operations only with them, minute 2's load read more than its
// target and adds nothing, and minute 3 has no reading of the disk.
func TestShapesReportAddsTheDiskReadsTheNeighboursLeftOut(t *testing.T) {
	start := at(t, "2026-12-01T16:00:00Z")
	points := func(values ...float64) (out []cloudsqlGaugePoint) {
		for i, v := range values {
			out = append(out, cloudsqlGaugePoint{At: start.Add(time.Duration(i+1) * time.Minute), Value: v})
		}
		return out
	}
	r := shared("a", 3000, passingLines())
	load := neighbourCPUGroup{Name: neighbourLoadName, CPUHourOfTarget: 1.04, CPUHourWithin: true, CPUP95Within: true, CPUPeakWithin: true}
	for i, v := range [][2]float64{{100, 1100}, {100, 1100}, {500, 300}, {0, 9000}} {
		load.Disk[10+i], load.DiskTarget[10+i] = v[0], v[1]
	}
	rep := report{Schema: reportSchema, Measures: withJudgeTimes(t, r), Readings: &reportReadings{DiskLimits: diskLimits{ReadIOPS: 60000, ReadMiBps: 1000},
		Limiting: []limitingMinute{}, Series: []readingSeries{
			{ID: measureDiskReadIOPS, Unit: unitReadsPerSecond, Points: points(20000, 59500, 30000)},
			{ID: measureDiskReadBytes, Unit: unitBytesPerSecond, Points: points(200*mibBytes, 300*mibBytes, 250*mibBytes)}}}}
	r.files = map[string]any{reportFile: rep, neighbourCPUFileName: neighbourCPUFile{WindowStart: start, StartMinute: 10, Minutes: 4, Load: load}}
	unread := shared("b", 4000, passingLines())
	unread.files = map[string]any{neighbourCPUFileName: neighbourCPUFile{WindowStart: start, Load: load}}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, r, unread, testRun{shape: "c", c: shapeAlone, regional: 5000, measures: passingLines()})
	run := shapeNamed(t, sum, "a").Runs[0]
	if run.DiskReads == nil || len(run.DiskReads.Minutes) != 3 || run.DiskReads.MinutesOver != 1 || !run.Passes {
		t.Fatalf("disk_reads = %+v, passes %t, want the three minutes that hold a reading, one of them past a limit, in a run that still passes", run.DiskReads, run.Passes)
	}
	for i, want := range []struct{ operations, bytes, ofLimit float64 }{
		{21000, 200*mibBytes + 1000*8192, 0.35}, {60500, 300*mibBytes + 1000*8192, 60500.0 / 60000}, {30000, 250 * mibBytes, 0.5},
	} {
		m := run.DiskReads.Minutes[i]
		if !m.Minute.Equal(start.Add(time.Duration(i)*time.Minute)) || m.WithMissingIOPS != want.operations || m.WithMissingBytes != want.bytes || math.Abs(m.IOPSOfLimit-want.ofLimit) > 1e-9 {
			t.Errorf("minute %d = %+v, want %.0f operations and %.0f bytes a second, %.3f of the limit on operations", i, m, want.operations, want.bytes, want.ofLimit)
		}
	}
	if d := shapeNamed(t, sum, "b").Runs[0].DiskReads; d == nil || d.Unread == "" {
		t.Errorf("disk_reads of a shared run whose report holds no readings = %+v, want why it was not read", d)
	}
	if d := shapeNamed(t, sum, "c").Runs[0].DiskReads; d != nil {
		t.Errorf("disk_reads of a run with no neighbour load = %+v, want none", d)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"| 3 | 1 | 2026-12-01T16:01:00Z | 60500 of 60000 (1.01) | 308 of 1000 (0.31) |", "| 16:02 | 30000 | 30000 | 0.50 | 250.0 | 250.0 | 0.25 | 500 of 300 |"} {
		if !strings.Contains(string(md), v) {
			t.Errorf("%s does not post %q:\n%s", shapesReportMarkdownFile, v, md)
		}
	}
}

// A block that PostgreSQL read may have come from Linux's cache, so the report sets the instance's own disk reads and the
// time of the reads beside the tables, and judges nothing by them.
func TestShapesReportPostsTheBlocksThatEachRelationAndStatementRead(t *testing.T) {
	start := at(t, "2026-12-01T16:00:00Z")
	relation := func(table, of, part, index, method string, read, hits, size int64) relationBlocks {
		return relationBlocks{Table: table, Of: of, Part: part, Index: index, Method: method, ReadBytes: read << 20, Hits: hits, SizeBytes: size << 20}
	}
	rebuilt := relation("meaning_vectors_p_b", "meaning_vectors", blocksPartIndex, "b_graph", "hnsw", 0, 0, 30)
	rebuilt.Unread = "rebuilt in the window"
	relations := []relationBlocks{relation("search_items", "", blocksPartLongTexts, "", "", 900, 7, 5000), relation("meaning_vectors_p_a", "meaning_vectors", blocksPartIndex, "a_graph", "hnsw", 500, 8, 700),
		relation("meaning_vectors_default", "meaning_vectors", blocksPartIndex, "d_graph", "hnsw", 40, 2, 100)}
	for i := range 30 {
		relations = append(relations, relation(fmt.Sprintf("other_%02d", i), "", blocksPartTable, "", "", int64(30-i), 1, 1))
	}
	relations = append(relations, rebuilt, relation("search_items", "", blocksPartIndex, "words", "gin", 0, 3, 60))
	r := shared("a", 3000, passingLines())
	measures := append(withJudgeTimes(t, r), diagnostic(measureDBIOReadTime, 90000, unitMilliseconds))
	r.files = map[string]any{reportFile: report{Schema: reportSchema, Measures: measures, Readings: &reportReadings{Limiting: []limitingMinute{},
		Series: []readingSeries{{ID: measureDiskReadBytes, Unit: unitBytesPerSecond, Points: []cloudsqlGaugePoint{{At: start, Value: mibBytes}, {At: start.Add(time.Minute), Value: 2 * mibBytes}}}},
		BlocksRead: &pgBlocksRead{Relations: relations, Statements: []statementBlocks{
			{QueryID: 77, Name: "search: keyword-read", Calls: 12, BlocksRead: 3000, MsEachBlock: new(0.4321)}, {QueryID: -5, Calls: 1, BlocksRead: 2}}}}}}
	reset := shared("b", 4000, passingLines())
	reset.files = map[string]any{reportFile: report{Schema: reportSchema, Measures: withJudgeTimes(t, reset), Readings: &reportReadings{Limiting: []limitingMinute{}, Series: []readingSeries{},
		BlocksRead: &pgBlocksRead{Unread: "the counts began anew", StatementsUnread: "the statements began anew"}}}}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, r, reset, shared("c", 5000, passingLines()))
	if run := shapeNamed(t, sum, "a").Runs[0]; !run.Passes || run.BlocksRead == nil || run.BlocksRead.InstanceDiskBytes == nil || *run.BlocksRead.InstanceDiskBytes != 180*mibBytes {
		t.Fatalf("blocks_read = %+v, passes %t, want 180 MiB of the instance's disk reads in a run that still passes", run.BlocksRead, run.Passes)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	text := string(md)
	for _, v := range []string{"it is no proof of a read from the disk", "the whole instance read 180 MiB from its disk", "waited 90 s for its reads",
		"| search_items | long texts | 900.0 | 7 | 5000 | - |", "| meaning_vectors_p_a | index a_graph (hnsw) | 500.0 | 8 | 700 | - |", "| other_16 | table | 14.0 | 1 | 1 | - |",
		"| search_items | index words (gin) | 0.0 | 3 | 60 | - |", "| meaning_vectors | 3 hnsw indexes | 540.0 | 10 | 830 | 1 not read: rebuilt in the window |", "| graph_nodes | - | - | - | - | the reading names no such table |",
		"| 77 | search: keyword-read | 12 | 3000 | 0.432 |", "| -5 | - | 1 | 2 | - |",
		"not read: the counts began anew", "not read: the statements began anew", "not read: " + reportFile + " holds no blocks read"} {
		if !strings.Contains(text, v) {
			t.Errorf("%s does not post %q:\n%s", shapesReportMarkdownFile, v, text[max(0, strings.Index(text, "## Blocks")):])
		}
	}
	if strings.Contains(text, "| other_17 |") {
		t.Errorf("%s posts other_17, which is not among the twenty that read the most", shapesReportMarkdownFile)
	}
}

func TestShapesReportGivesTheSecondRunAtOnePriceToTheLowerCPU(t *testing.T) {
	sum, _ := runShapesReportOn(t, shared("x", 4000, readingLines(0.60, 0.70, 0.5, 1.2)), shared("y", 4000, readingLines(0.50, 0.70, 0.5, 1.2)))
	if !slices.Equal(sum.SecondRuns, []string{"y"}) {
		t.Fatalf("second_runs = %v, want y: at x's price, its first run's CPU p95 of 0.50 is below x's 0.60", sum.SecondRuns)
	}
}

func TestShapesReportTakesTheRecallHostAtTheHeadsBuildNeverTheBaseControl(t *testing.T) {
	root := t.TempDir()
	var runs []string
	args := map[string]string{}
	for i, r := range []testRun{
		on(shared("base", 4060, passingLines()), testDump1, testCopy, "control", 2),
		on(shared("delay", 4060, passingLines()), testDump1, testCopy, "control-delay", 2),
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "second", 2),
	} {
		args[r.shape] = writeTestRun(t, root, i, r)
		runs = append(runs, "-run", args[r.shape])
	}
	report := func(host string) (shapesSummary, error) {
		arg := args[host]
		out := filepath.Join(root, "out-"+host)
		recall := writeRecall(t, root, "scratch-"+filepath.Base(arg[strings.LastIndex(arg, ":")+1:]), testCommit, true)
		err := runShapesReport(append(append(testReportFlags(t, root), "-out", out, "-alone-extra", writeAloneExtra(t, root), "-recall", testCopy+"="+recall), runs...))
		if err != nil && strings.Contains(err.Error(), "-recall") {
			return shapesSummary{}, err
		}
		return readShapesSummary(t, out), nil
	}
	if _, err := report("base"); err == nil || !strings.Contains(err.Error(), "base's control") {
		t.Fatalf("err = %v, want the base's control refused as the recall's host: it runs main's build", err)
	}
	for _, host := range []string{"delay", "a"} {
		sum, err := report(host)
		if err != nil {
			t.Fatalf("%s hosting: %v, want the check taken: a dump of second runs and controls hosts it at the head's build", host, err)
		}
		if a := shapeNamed(t, sum, "a"); a.CountedPasses != 1 || a.Runs[0].Pending != "" {
			t.Fatalf("%s hosting: a counted passes %d, pending %q, want its second run counted on the passed check", host, a.CountedPasses, a.Runs[0].Pending)
		}
	}
	for _, test := range []struct {
		name, kind, check string
		shared, refused   bool
	}{
		{name: "derived first hosts prepared", kind: "first", check: testCopy, shared: true},
		{name: "derived own check", kind: "first", check: "copy-hd"},
		{name: "own check cannot host prepared", kind: "first", check: testCopy, refused: true},
		{name: "derived control cannot host", kind: "control", check: testCopy, shared: true, refused: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			arg := writeTestRun(t, root, 0, on(shared("derived", 3000, passingLines()), testDump1, "copy-hd", test.kind, 1))
			_, dir, _ := strings.Cut(arg, ":")
			_, dir, _ = strings.Cut(dir, ":")
			recall := writeRecall(t, root, "scratch-"+filepath.Base(dir), testCommit, true)
			out := filepath.Join(root, "out")
			flags := append(testReportFlags(t, root), "-out", out, "-alone-extra", writeAloneExtra(t, root),
				"-run", arg, "-recall", test.check+"="+recall)
			if test.shared {
				flags = append(flags, "-clone-of", "copy-hd="+testCopy)
			}
			err := runShapesReport(flags)
			if test.refused {
				if err == nil || !strings.Contains(err.Error(), "-recall "+test.check+"=") {
					t.Fatalf("ended with %v, want the check refused under %s", err, test.check)
				}
				if test.kind != "control" && !strings.Contains(err.Error(), "-clone-of copy-hd="+testCopy) {
					t.Errorf("wrong-copy host refusal %v does not explain the conditional clone mapping", err)
				}
				return
			}
			if err != nil && strings.Contains(err.Error(), "-recall") {
				t.Fatal(err)
			}
			sum := readShapesSummary(t, out)
			if len(sum.Recalls) != 1 || sum.Recalls[0].Host != dir || sum.Recalls[0].Copy != test.check {
				t.Errorf("recalls %+v, want the host %s of %s", sum.Recalls, dir, test.check)
			}
		})
	}
}

func TestShapesReportJudgesTheBasesControlWhateverItsCopysRecallCheckGave(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		withRecall(on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1), recallMissed),
		on(shared("delay", 4060, passingLines()), testDump1, testCopy, "control-delay", 1),
		on(shared("base", 4060, passingLines()), testDump1, testCopy, "control", 1),
	)
	controls := map[string]shapeControl{}
	for _, c := range sum.Controls {
		controls[c.Name] = c
	}
	if base := controls["base"]; base.Pending != "" || base.Void || !base.Passes {
		t.Fatalf("the base's control: pending %q, void %v, passes %v, want its verdict, a pass, though its copy's recall check missed: it runs main's build", base.Pending, base.Void, base.Passes)
	}
	if !controls["delay"].Void || !shapeNamed(t, sum, "a").Runs[0].Void {
		t.Fatalf("the head's control void %v, a's run void %v, want both void for the miss", controls["delay"].Void, shapeNamed(t, sum, "a").Runs[0].Void)
	}
}

func TestShapesReportMarksTheShapeTheDatabaseOwnerTakes(t *testing.T) {
	runs := []testRun{shared("a", 3000, passingLines()), shared("a", 3000, passingLines()), shared("b", 3500, passingLines())}
	sum, err := runShapesReportOn(t, runs...)
	if err != nil || sum.Taken == nil || *sum.Taken != "a" || !shapeNamed(t, sum, "a").Taken || shapeNamed(t, sum, "b").Taken {
		t.Fatalf("taken = %v, err %v, want a, the named shape, its runs the layout and search-load runs", sum.Taken, err)
	}
	root := t.TempDir()
	sum, _ = runShapesReportIn(t, root, []string{"-taken", "b"}, runs...)
	if sum.Taken == nil || *sum.Taken != "b" || !shapeNamed(t, sum, "b").Taken || shapeNamed(t, sum, "a").Taken {
		t.Fatalf("taken = %v, want b, which -taken names in place of the named a", sum.Taken)
	}
	b, readErr := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if readErr != nil || !strings.Contains(string(b), "search-load runs are b's") {
		t.Fatalf("SHAPES.md (%v) does not give the shape taken:\n%s", readErr, b)
	}
	args := append([]string{"-out", filepath.Join(root, "out2"), "-alone-extra", writeAloneExtra(t, root), "-taken", "nowhere"}, runArgs(t, root, runs)...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("err = %v, want a refusal naming the shape no run gives", err)
	}
}

func TestShapesReportMarksARehearsalInShapesJSONAndTheOpeningLineOfSHAPESMD(t *testing.T) {
	const why = "a harness fix tried on the seed before the dry run"
	runs := []testRun{shared("a", 3000, passingLines())}
	for _, flags := range [][]string{nil, {"-rehearsal", why}} {
		root := t.TempDir()
		_, _ = runShapesReportIn(t, root, flags, runs...)
		b, err := os.ReadFile(filepath.Join(root, "out", shapesReportFile))
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]json.RawMessage
		if err := json.Unmarshal(b, &top); err != nil {
			t.Fatal(err)
		}
		md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
		if err != nil {
			t.Fatal(err)
		}
		raw, posted := top["rehearsal"]
		first, _, _ := strings.Cut(string(md), "\n")
		if flags == nil {
			if posted || strings.Contains(strings.ToLower(first), "rehearsal") {
				t.Errorf("a report given no -rehearsal posts rehearsal %s in shapes.json or opens SHAPES.md with %q", raw, first)
			}
			continue
		}
		var rehearsal string
		if err := json.Unmarshal(raw, &rehearsal); err != nil || rehearsal != why {
			t.Errorf("shapes.json's rehearsal = %s (%v), want %q as -rehearsal gave it", raw, err, why)
		}
		if !strings.Contains(first, why) || !strings.Contains(strings.ToLower(first), "rehearsal") {
			t.Errorf("SHAPES.md opens with %q, want a line saying it is of a rehearsal, %q", first, why)
		}
	}
	for _, bad := range []string{" ", "a rehearsal\nof two lines"} {
		if err := runShapesReport(append([]string{"-out", filepath.Join(t.TempDir(), "out"), "-rehearsal", bad}, runArgs(t, t.TempDir(), runs)...)); err == nil || !strings.Contains(err.Error(), "-rehearsal") {
			t.Errorf("-rehearsal %q: err = %v, want it refused, naming -rehearsal: a rehearsal says why it is one, on the report's one opening line", bad, err)
		}
	}
}

func TestShapesReportMovesTheRunsOfAVoidCopyAndOfACopyThatDiedWithNoStopOrHold(t *testing.T) {
	builtLate := func(dump string) testRun {
		r := on(shared("a", 3000, passingLines()), dump, testCopy, "first", 1)
		build := at(t, dump).Add(25 * time.Hour)
		r.files = map[string]any{shapeRecordFile: map[string]any{"copy_build_started_at": build.Format(time.RFC3339), "copy_ready_at": build.Add(2 * time.Hour).Format(time.RFC3339),
			"run_started_at": build.Add(4 * time.Hour).Format(time.RFC3339)}}
		return r
	}
	forPlace := func(dump string) testRun {
		r := late(on(shared("c", 4000, nil), dump, testCopy, "first", 1))
		r.files = map[string]any{shapeRecordFile: map[string]any{"late": map[string]any{"cause": runLateForPlace}}}
		return r
	}
	root := t.TempDir()
	plan := writePlan(t, root, testDump2, campaignRun{Name: "b", CopyFits: true, CloneFits: true, CloneStart: at(t, testDump2).Add(time.Hour)})
	sum, _ := runShapesReportIn(t, root, []string{"-plan", plan, "-copy-died", "prepared@" + testDump2, "-prepared", writePrepared(t, root, testDump1, testCopy, 25*time.Hour)},
		builtLate(testDump1), builtLate(testDump2), on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1), forPlace(testDump1), forPlace(testDump2))
	for _, name := range []string{"a", "b", "c"} {
		if s := shapeNamed(t, sum, name); s.Held || s.Stopped != "" || s.CountedPasses+s.CountedFails > 1 {
			t.Fatalf("%s: held=%v stopped=%q counted %d, want no hold, no stop and no run of a void copy counted", name, s.Held, s.Stopped, s.CountedPasses+s.CountedFails)
		}
	}
	if owed := owedNextDump(sum); sum.CampaignStopped != nil || !slices.Equal(owed, []string{"a:first", "c:first", "b:"}) {
		t.Fatalf("campaign_stopped=%v next_dump=%v, want no stop, and a's run of a void copy, c's late run and b's run of a dead copy owed", sum.CampaignStopped, owed)
	}
}

const (
	testUpkeepAcme      = "public.meaning_vectors_p_acme"
	testUpkeepAcmeGraph = "public.meaning_vectors_p_acme_issue_hnsw"
	testUpkeepZeta      = "public.meaning_vectors_p_zeta"
	testUpkeepZetaGraph = "public.meaning_vectors_p_zeta_document_hnsw"
	testUpkeepR20       = "at a chosen multiple of today's"
)

func withMeasuredUpkeep(t *testing.T, r testRun, from, to string, upkeep any) testRun {
	t.Helper()
	snapshot := at(t, testDump1)
	shape := map[string]any{"copy_build_started_at": testDump1, "copy_ready_at": testDump1, "run_started_at": snapshot.Add(10 * time.Hour).Format(time.RFC3339)}
	if upkeep != nil {
		shape["index_upkeep"] = upkeep
	}
	r.files = map[string]any{shapeRecordFile: shape}
	r.files[reportFile] = report{Schema: reportSchema, Run: reportRun{Window: reportWindow{From: at(t, from), To: at(t, to)}}, Measures: withJudgeTimes(t, r)}
	return r
}

type postedRunUpkeep struct {
	MeasuredHour *struct {
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	} `json:"measured_hour"`
	Rebuilds []struct {
		At    time.Time `json:"at"`
		Pod   string    `json:"pod"`
		Table string    `json:"table"`
		Index string    `json:"index"`
		Ended *struct {
			At      time.Time `json:"at"`
			Outcome string    `json:"outcome"`
		} `json:"ended"`
	} `json:"rebuilds"`
	Says string `json:"says"`
}

func (u *postedRunUpkeep) rebuilds() []string {
	out := []string{}
	for _, r := range u.Rebuilds {
		s := fmt.Sprintf("%s %s %s %s", r.At.UTC().Format(time.RFC3339), r.Pod, r.Table, r.Index)
		if r.Ended != nil {
			s += fmt.Sprintf(" ended %s at %s", r.Ended.Outcome, r.Ended.At.UTC().Format(time.RFC3339))
		}
		out = append(out, s)
	}
	return out
}

func postedUpkeep(t *testing.T, root string) (byRun map[string]*postedRunUpkeep, md string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportFile))
	if err != nil {
		t.Fatal(err)
	}
	var posted struct {
		Shapes []struct {
			Runs []struct {
				Dir         string           `json:"dir"`
				IndexUpkeep *postedRunUpkeep `json:"index_upkeep"`
			} `json:"runs"`
		} `json:"shapes"`
	}
	if err := json.Unmarshal(b, &posted); err != nil {
		t.Fatal(err)
	}
	byRun = map[string]*postedRunUpkeep{}
	for _, s := range posted.Shapes {
		for _, r := range s.Runs {
			byRun[filepath.Base(r.Dir)] = r.IndexUpkeep
		}
	}
	text, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	return byRun, string(text)
}

func postsUpkeepRow(md, dir, says string) bool {
	return slices.ContainsFunc(strings.Split(md, "\n"), func(l string) bool { return strings.Contains(l, dir+" ") && strings.Contains(l, says) })
}

func shapesJSONLessUpkeep(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportFile))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Shapes   []map[string]any `json:"shapes"`
		Controls []map[string]any `json:"controls"`
	}
	var whole map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &whole); err != nil {
		t.Fatal(err)
	}
	for _, s := range doc.Shapes {
		runs, _ := s["runs"].([]any)
		for _, r := range runs {
			delete(r.(map[string]any), "index_upkeep")
		}
	}
	for _, c := range doc.Controls {
		delete(c, "index_upkeep")
	}
	whole["shapes"], whole["controls"] = doc.Shapes, doc.Controls
	out, err := json.Marshal(whole)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(out), root, "ROOT")
}

func TestShapesReportNamesEachIndexRebuildStartedInARunsMeasuredHourBesideItsLines(t *testing.T) {
	statement := func(when, pod, table, kind, index string) map[string]any {
		s := map[string]any{"at": when, "pod": pod, "table": table, "statement": kind}
		if index != "" {
			s["index"] = index
		}
		return s
	}
	rebuild := func(when, pod, table, index string) map[string]any {
		return map[string]any{"at": when, "pod": pod, "table": table, "index": index, "outcome": "completed"}
	}
	record := map[string]any{"in_build": true, "tables_set": true, "gauge_set": true, "logs": 6,
		"pods": []string{"dispatch-a", "dispatch-b", "dispatch-c"}, "loop_started_pods": []string{"dispatch-a", "dispatch-b", "dispatch-c"}, "rebuilder_started": true,
		"started": []any{
			statement("2026-12-01T16:50:00Z", "dispatch-a", testUpkeepAcme, "rebuild", testUpkeepAcmeGraph),
			statement("2026-12-01T17:10:00Z", "dispatch-a", testUpkeepAcme, "cleanup", ""),
			statement("2026-12-01T17:50:00Z", "dispatch-c", testUpkeepZeta, "rebuild", testUpkeepZetaGraph),
			statement("2026-12-01T18:10:00Z", "dispatch-b", testUpkeepZeta, "rebuild", testUpkeepZetaGraph),
			statement("2026-12-01T18:30:00Z", "dispatch-c", testUpkeepZeta, "rebuild", testUpkeepZetaGraph),
			statement("2026-12-01T18:45:00Z", "dispatch-c", testUpkeepZeta, "rebuild", testUpkeepZetaGraph),
		},
		"rebuilds": []any{
			rebuild("2026-12-01T17:05:00Z", "dispatch-a", testUpkeepAcme, testUpkeepAcmeGraph),
			rebuild("2026-12-01T18:20:00Z", "dispatch-c", testUpkeepZeta, testUpkeepZetaGraph),
			rebuild("2026-12-01T19:20:00Z", "dispatch-c", testUpkeepZeta, testUpkeepZetaGraph),
		},
		"refused": map[string]any{}, "no_gauge_pods": []string{},
		"gauge": map[string]any{"state": "read", "at": "2026-12-01T18:45:00Z", "reading": map[string]string{"busy_cores": "3", "current_cores": "32"}}}
	runs := func(upkeep any) []testRun {
		return []testRun{
			withMeasuredUpkeep(t, shared("a", 3000, passingLines()), "2026-12-01T16:30:00Z", "2026-12-01T17:30:00Z", upkeep),
			withMeasuredUpkeep(t, shared("a", 3000, passingLines()), "2026-12-01T18:00:00Z", "2026-12-01T19:00:00Z", upkeep),
		}
	}
	root, bare := t.TempDir(), t.TempDir()
	limit := []string{"-search-p95-limit", "0.75"}
	_, _ = runShapesReportIn(t, root, limit, runs(record)...)
	_, _ = runShapesReportIn(t, bare, limit, runs(nil)...)
	posted, md := postedUpkeep(t, root)
	for _, c := range []struct {
		dir            string
		rebuilds       []string
		named, unnamed []string
	}{
		{"a-0", []string{"2026-12-01T16:50:00Z dispatch-a " + testUpkeepAcme + " " + testUpkeepAcmeGraph + " ended completed at 2026-12-01T17:05:00Z"},
			[]string{testUpkeepAcmeGraph, testUpkeepAcme, "2026-12-01T16:50:00Z", "completed", "2026-12-01T17:05:00Z"}, []string{testUpkeepZetaGraph, "cleanup"}},
		{"a-1", []string{"2026-12-01T18:10:00Z dispatch-b " + testUpkeepZeta + " " + testUpkeepZetaGraph,
			"2026-12-01T18:30:00Z dispatch-c " + testUpkeepZeta + " " + testUpkeepZetaGraph,
			"2026-12-01T18:45:00Z dispatch-c " + testUpkeepZeta + " " + testUpkeepZetaGraph + " ended completed at 2026-12-01T19:20:00Z"},
			[]string{testUpkeepZetaGraph, testUpkeepZeta, "2026-12-01T18:10:00Z", "dispatch-b", "no end", "2026-12-01T18:30:00Z", "2026-12-01T18:45:00Z", "2026-12-01T19:20:00Z"},
			[]string{testUpkeepAcmeGraph, "2026-12-01T17:50:00Z", "2026-12-01T18:20:00Z"}},
	} {
		u := posted[c.dir]
		if u == nil {
			t.Errorf("run %s posts no index_upkeep in shapes.json, want the rebuilds %q that started in its measured hour", c.dir, c.rebuilds)
			continue
		}
		if got := u.rebuilds(); !slices.Equal(got, c.rebuilds) {
			t.Errorf("run %s's index_upkeep.rebuilds are %q, want only those that started in its measured hour, each with its own pod's end: %q", c.dir, got, c.rebuilds)
		}
		for _, s := range c.named {
			if !strings.Contains(u.Says, s) {
				t.Errorf("run %s's index_upkeep.says %q does not name %q", c.dir, u.Says, s)
			}
		}
		for _, s := range c.unnamed {
			if strings.Contains(u.Says, s) {
				t.Errorf("run %s's index_upkeep.says %q names %q, which started outside its measured hour or is no rebuild", c.dir, u.Says, s)
			}
		}
		if !strings.Contains(u.Says, testUpkeepR20) || !strings.Contains(u.Says, "pg_stat") {
			t.Errorf("run %s kept the upkeep's tables, but its index_upkeep.says %q does not say the check does not show R20's %q for the index upkeep", c.dir, u.Says, testUpkeepR20)
		}
		if !postsUpkeepRow(md, filepath.Join(root, c.dir), u.Says) {
			t.Errorf("%s has no row of run %s with its index upkeep %q:\n%s", shapesReportMarkdownFile, c.dir, u.Says, md)
		}
	}
	if with, without := shapesJSONLessUpkeep(t, root), shapesJSONLessUpkeep(t, bare); with != without {
		t.Errorf("shapes.json, its index_upkeep aside, differs with the upkeep's record:\n%s\nwithout it:\n%s", with, without)
	}
}

func TestShapesReportSaysWhyARunNamesNoIndexRebuildInItsMeasuredHour(t *testing.T) {
	const (
		unbuilt = "the build lists no DISPATCH_INDEX_UPKEEP_TABLES among its envoy-dispatch settings, so none of its processes keeps an index up"
		lost    = "loadgen upkeep-lines wrote no summary of the pods logs; the Job log says why"
	)
	summary := func(tables bool, started, rebuilds []any) map[string]any {
		return map[string]any{"in_build": true, "tables_set": tables, "gauge_set": tables, "logs": 2, "pods": []string{"dispatch-a"},
			"loop_started_pods": []string{"dispatch-a"}, "rebuilder_started": len(started) > 0, "started": started, "rebuilds": rebuilds,
			"refused": map[string]any{}, "no_gauge_pods": []string{}, "gauge": map[string]any{"state": "never_read"}}
	}
	before := summary(true,
		[]any{map[string]any{"at": "2026-12-01T16:10:00Z", "pod": "dispatch-a", "table": testUpkeepAcme, "statement": "rebuild", "index": testUpkeepAcmeGraph}},
		[]any{map[string]any{"at": "2026-12-01T16:40:00Z", "pod": "dispatch-a", "table": testUpkeepAcme, "index": testUpkeepAcmeGraph, "outcome": "completed"}})
	untabled := summary(false, []any{}, []any{})
	untabled["gauge_not_set"] = "the build lists no DISPATCH_DATABASE_GAUGE"
	cases := []struct {
		shape      string
		upkeep     any
		says       string
		r20        bool
		unwindowed bool
	}{
		{"quiet", before, "no rebuild", true, false},
		{"unwindowed", before, "no measured window", true, true},
		{"unbuilt", map[string]any{"in_build": false, "why": unbuilt}, unbuilt, false, false},
		{"untabled", untabled, "DISPATCH_INDEX_UPKEEP_TABLES", false, false},
		{"lost", map[string]any{"in_build": true, "lost": lost}, lost, false, false},
		{"unrecorded", nil, "index_upkeep", false, false},
	}
	var runs []testRun
	for i, c := range cases {
		r := withMeasuredUpkeep(t, shared(c.shape, 3000+float64(i), passingLines()), "2026-12-01T16:30:00Z", "2026-12-01T17:30:00Z", c.upkeep)
		if c.unwindowed {
			delete(r.files, reportFile)
		}
		runs = append(runs, r)
	}
	root := t.TempDir()
	_, _ = runShapesReportIn(t, root, nil, runs...)
	posted, md := postedUpkeep(t, root)
	said := map[string]string{}
	for i, c := range cases {
		dir := fmt.Sprintf("%s-%d", c.shape, i)
		u := posted[dir]
		switch {
		case u == nil:
			t.Errorf("run %s posts no index_upkeep in shapes.json, want it to say %q", dir, c.says)
			continue
		case len(u.Rebuilds) != 0 || (u.MeasuredHour == nil) != c.unwindowed ||
			(u.MeasuredHour != nil && (!u.MeasuredHour.From.Equal(at(t, "2026-12-01T16:30:00Z")) || !u.MeasuredHour.To.Equal(at(t, "2026-12-01T17:30:00Z")))):
			t.Errorf("run %s's index_upkeep names rebuilds %q in the measured hour %+v, want none, in 16:30 to 17:30 or, where the report gives no window (%v), in none", dir, u.rebuilds(), u.MeasuredHour, c.unwindowed)
		case !strings.Contains(u.Says, c.says) || strings.Contains(u.Says, testUpkeepAcmeGraph):
			t.Errorf("run %s's index_upkeep.says %q, want a sentence of its own saying %q and naming no rebuild from before its hour", dir, u.Says, c.says)
		case strings.Contains(u.Says, testUpkeepR20) != c.r20:
			t.Errorf("run %s's index_upkeep.says %q, want R20's %q said only where the run kept the upkeep's tables (%v)", dir, u.Says, testUpkeepR20, c.r20)
		case said[u.Says] != "":
			t.Errorf("runs %s and %s both say %q, want a sentence of each case's own", said[u.Says], dir, u.Says)
		case !postsUpkeepRow(md, filepath.Join(root, dir), u.Says):
			t.Errorf("%s has no row of run %s with its index upkeep %q:\n%s", shapesReportMarkdownFile, dir, u.Says, md)
		}
		said[u.Says] = dir
	}
}

func TestShapesReportPostsEachRunsFlagsBesideProductions(t *testing.T) {
	read := map[string]any{"instance": "example-production", "read_at": "2026-12-01T05:00:00Z", "tier": "db-custom-32-212992", "edition": "ENTERPRISE",
		"database_version": "POSTGRES_18", "flags": map[string]any{"max_wal_size": "8192", "wal_compression": "lz4"}}
	same := map[string]any{"reading": read, "not_compared": nil, "differences": []any{}}
	run := func(name string, regional float64, flags any) testRun {
		r := shared(name, regional, passingLines())
		r.files = map[string]any{shapeRecordFile: map[string]any{"copy_build_started_at": testDump1, "copy_ready_at": testDump1,
			"run_started_at": at(t, testDump1).Add(10 * time.Hour).Format(time.RFC3339), "settings": map[string]any{"production_flags": flags}}}
		return r
	}
	runs := []testRun{
		run("same", 3000, same),
		run("apart", 3001, map[string]any{"reading": read, "not_compared": nil, "differences": []any{
			map[string]any{"name": "wal_compression", "production": "lz4", "instance": "off", "reason": "this run writes little"},
			map[string]any{"name": "work_mem", "production": nil, "instance": "4096", "reason": "a larger sort memory is on trial"}}}),
		run("dry", 3002, map[string]any{"reading": nil, "not_compared": "a rehearsal of the steps", "differences": []any{}}),
		run("unrecorded", 3003, nil),
		on(run("base", 3000, same), testDump1, testCopy, "control", 1),
	}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, runs...)
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(b), "\n## Each run's database flags")
	section, _, _ = strings.Cut(section, "\n## ")
	for i, says := range []string{"2026-12-01T05:00:00Z", "2026-12-01T05:00:00Z", "a rehearsal of the steps", shapeRecordFile, "2026-12-01T05:00:00Z"} {
		dir := filepath.Join(root, fmt.Sprintf("%s-%d", runs[i].shape, i))
		var lines []string
		for line := range strings.Lines(section) {
			if strings.Contains(line, dir) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || !strings.Contains(lines[0], says) {
			t.Errorf("%s says %q of the flags of %s, want one line that holds %q", shapesReportMarkdownFile, lines, dir, says)
		}
	}
	rows := markdownRows(t, section, "Flag")
	if len(rows) != 2 || !maps.Equal(rows[0], map[string]string{"Flag": "wal_compression", "Production": "lz4", "The instance": "off", "Why": "this run writes little"}) ||
		!maps.Equal(rows[1], map[string]string{"Flag": "work_mem", "Production": "none", "The instance": "4096", "Why": "a larger sort memory is on trial"}) || strings.Count(section, "| Flag |") != 1 {
		t.Errorf("%s posts the admitted differences as %v, want the two of the one run that has them:\n%s", shapesReportMarkdownFile, rows, section)
	}
	if p := shapeNamed(t, sum, "apart").Runs[0].ProductionFlags; p == nil || p.Reading == nil || p.Reading.Flags["max_wal_size"] != "8192" || len(p.Differences) != 2 {
		t.Errorf("shapes.json gives the run apart %+v, want its reading and its two differences", p)
	}
}

// TestShapesReportPostsEachRunsListenerAndTheWorkItsLoopsOwed: SHAPES.md and shapes.json give the size of each
// run's listener, what each loop owed before and after the hour, a loop that ends far behind among
// them, and how late the CI record watch was, and none of it changes the run's verdict. A run that
// recorded none of them says so.
func TestShapesReportPostsEachRunsListenerAndTheWorkItsLoopsOwed(t *testing.T) {
	t.Parallel()
	counts := func(phase string, reconcile, publisher int64, intake backgroundLoop) *backgroundFile {
		intake.Loop, intake.Unit = "CI intake", "messages"
		return &backgroundFile{Phase: phase, Multiple: 10, Loops: []backgroundLoop{
			{Loop: "CI reconcile", Owed: reconcile, Unit: "heads"}, {Loop: "outbox publisher", Owed: publisher, Unit: "events"}, intake}}
	}
	told := func(r testRun, listener layoutListener, bg reportBackground) testRun {
		r.files = map[string]any{reportFile: report{Schema: reportSchema, Measures: withJudgeTimes(t, r), Background: bg,
			Layout: &stepLayout{Layout: layoutAll, Deployments: []layoutDeployment{}, Listener: &listener, Pods: []layoutPod{}}}}
		return r
	}
	inactive := backgroundLoop{Inactive: "the CI lane serves no event evidence"}
	hour := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	watch := &ciRecordsRecord{Start: &ciRecordsEdge{At: hour, Watch: &ciRecordWatchWork{Statements: 1}},
		End: &ciRecordsEdge{At: hour.Add(time.Hour), Versions: 90, Behind: 20, Late: []ciRecordLate{{LateS: 1800}}, Watch: &ciRecordWatchWork{Statements: 1, Calls: 60, ExecMS: 3420000}}}
	behind := told(shared("behind", 3000, passingLines()), layoutListener{CPU: "4", Memory: "12Gi"},
		reportBackground{Start: counts(backgroundPhaseStart, 7, 40, inactive), End: counts(backgroundPhaseEnd, 9100, 38, backgroundLoop{Unmeasured: "its stream was gone"}), CIRecords: watch})
	control := told(on(shared("base", 3000, passingLines()), testDump1, testCopy, "control", 1), layoutListener{CPU: "1", Memory: "3Gi"},
		reportBackground{Start: counts(backgroundPhaseStart, 5, 6, inactive)})
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, behind, shared("silent", 3001, passingLines()), control)
	run := shapeNamed(t, sum, "behind").Runs[0]
	if run.Void || !run.Passes {
		t.Errorf("the run whose CI reconcile ends 9100 heads behind is void %t (%q) and passes %t, want its owed work printed and no verdict changed", run.Void, run.VoidReasons, run.Passes)
	}
	if run.Listener == nil || *run.Listener != (layoutListener{CPU: "4", Memory: "12Gi"}) {
		t.Errorf("shapes.json gives the run the listener %+v, want its 4 CPU and 12Gi", run.Listener)
	}
	if i := slices.IndexFunc(run.Background, func(l owedLoop) bool { return l.Loop == "CI intake" }); i < 0 || !strings.Contains(run.Background[i].How, "its stream was gone") {
		t.Errorf("shapes.json gives the run's loops as %+v, want the CI intake's with why its last count is missing", run.Background)
	}
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for first, want := range map[string][]string{
		"CPU": {"behind behind-0 4 12Gi", "silent silent-1 not recorded not recorded", "base base-2 1 3Gi"},
		"Loop": {"behind behind-0 CI reconcile heads 7 9100", "behind behind-0 outbox publisher events 40 38", "behind behind-0 CI intake messages inactive unmeasured",
			"silent silent-1 not counted - - -", "base base-2 CI reconcile heads 5 —", "base base-2 outbox publisher events 6 —", "base base-2 CI intake messages inactive —"},
		"Heads behind before": {"behind behind-0 0 none 20 1800 s 95.0 % 10", "silent silent-1" + strings.Repeat(" not read", 6), "base base-2" + strings.Repeat(" not read", 6)},
	} {
		columns := map[string][]string{"CPU": {"CPU", "Memory"}, "Loop": {"Loop", "Unit", "Owed before", "Owed after"},
			"Heads behind before": {"Heads behind before", "Oldest late before", "Heads behind after", "Oldest late after", "Busy", "Versions replaced, about"}}[first]
		var got []string
		for _, row := range markdownRows(t, string(b), "Shape", "Run", first) {
			cells := []string{row["Shape"], filepath.Base(row["Run"])}
			for _, c := range columns {
				cells = append(cells, row[c])
			}
			got = append(got, strings.Join(cells, " "))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s's table by %s posts\n%s\nwant\n%s", shapesReportMarkdownFile, first, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestShapesReportNamesTopUpRatesOfferedAndSent(t *testing.T) {
	t.Parallel()
	top := &mixTopUpRecord{Name: "top-up.json", SHA256: "hash", Source: mixTopUpSource{Day: "2026-12-26", Hour: time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC), Multiple: 10, CountSource: "request-counter"},
		Routes: []mixTopUpRate{{Method: "GET", Route: "/api/v1/search", MixPerSecond: 3.9, GivenPerSecond: 8.6, PerSecond: 8.6, Offered: 860, Sent: 850}}}
	in, _ := testCampaignSchedule(t)
	r := shared("prod-32", 4000, passingLines())
	r.files = map[string]any{summaryFileName: summary{Mix: &mixRecord{TopUp: top, Schedule: testReplay(in, 0, time.Hour)}}}
	sum, err := runShapesReportOn(t, r, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Shapes) != 1 || len(sum.Shapes[0].Runs) != 2 || sum.Shapes[0].Runs[0].TopUp == nil || sum.Shapes[0].Runs[1].TopUp == nil {
		t.Fatalf("shape JSON lost top-up: %+v", sum)
	}
	md := renderShapesMarkdown(sum)
	for _, want := range []string{"GET /api/v1/search", "3.9", "8.6", "860", "850"} {
		if !strings.Contains(md, want) {
			t.Fatalf("shapes report lacks %q", want)
		}
	}
}

func TestShapeReportShowsHarnessImageAndWarmupForEveryShape(t *testing.T) {
	image := "example.invalid/loadtest@sha256:" + strings.Repeat("a", 64)
	commit := strings.Repeat("b", 40)
	r := specRun(t, "alone-32", 4000, passingLines())
	r.record = map[string]any{"dump_snapshot": testDump1, "copy": testCopy, "wave": 1, "kind": "first", "layout": layoutA,
		"replay_start": "2026-12-01T16:00:00Z", "server_commit": testCommit, "harness_commit": commit, "harness_image_ref": image,
		"warmup": map[string]any{"ended_at": "2026-12-01T16:30:00Z", "ended_by": "limit"}}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, r)
	b, err := json.Marshal(sum)
	if err != nil || !strings.Contains(string(b), image) || !strings.Contains(string(b), commit) {
		t.Fatalf("shape report loses harness identity: %s (%v)", b, err)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil || !strings.Contains(string(md), image) || !strings.Contains(string(md), commit) || !strings.Contains(string(md), "not settled") {
		t.Fatalf("SHAPES.md loses identity or plain shape's warm-up: %s (%v)", md, err)
	}
}

func TestScheduleOverFivePercentIsReportedWithoutVoidingTheRun(t *testing.T) {
	for _, source := range []string{"replay", "neighbour"} {
		for _, sent := range []int64{104, 106} {
			t.Run(fmt.Sprintf("%s/%d", source, sent), func(t *testing.T) {
				r := specRun(t, "prod-32", 4000, passingLines())
				if source == "replay" {
					r = withReplay(t, r, func(s *mixScheduleRecord) { s.Minutes[7].Sent = 200 * sent })
				} else {
					r.neighbour = &neighbourFile{ScheduleLowestMinuteShare: 1, ScheduleSentShare: 1,
						ScheduleMinutes: []neighbourScheduleMinute{{Minute: 7, Scheduled: 100, Sent: sent, SentShare: float64(sent) / 100}}}
				}
				root := t.TempDir()
				sum, _ := runShapesReportIn(t, root, nil, r)
				run := shapeNamed(t, sum, "prod-32").Runs[0]
				if run.Void || !run.Counted {
					t.Fatalf("overscheduled minute changed the run's counting: %+v", run)
				}
				md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
				if err != nil {
					t.Fatal(err)
				}
				posted := strings.Contains(string(md), "1.060")
				if posted != (sent == 106) {
					t.Fatalf("report over-105%% minute=%t, sent=%d: %s", posted, sent, md)
				}
			})
		}
	}
}
