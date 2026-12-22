package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// testRun is one judged run of a shape for shapes-report.
type testRun struct {
	shape      string
	c          shapeCase
	tier       string
	regional   float64
	measures   []measure
	neighbours bool
	// coldGraphs, where not nil, is a run whose graph-walkable wait gave up (gaveUp, "stalled"
	// where empty) with these graphs still cold, so it replayed nothing and holds no report.
	coldGraphs []string
	gaveUp     string
	// dump, copyID, kind and wave are the run's run.json, where empty a first-wave first run of
	// testCopy on testDump1; record, where not nil, is written as run.json in their place, and
	// noRecord writes no run.json.
	dump, copyID, kind string
	wave               int
	record             map[string]any
	noRecord           bool
	// prewarmLog, where not empty, is written as the run's prewarm-log.txt.
	prewarmLog string
}

// The dumps a test's runs are made from, oldest first, and the copy a run is of where it names none.
const (
	testDump1 = "2026-12-01T06:00:00Z"
	testDump2 = "2026-12-08T06:00:00Z"
	testDump3 = "2026-12-15T06:00:00Z"
	testCopy  = "copy-1"
)

// on is r as a run of the copy copyID made from dump, of kind, in the copy's wave.
func on(r testRun, dump, copyID, kind string, wave int) testRun {
	r.dump, r.copyID, r.kind, r.wave = dump, copyID, kind, wave
	return r
}

// late is r with its graph wait given up past its deadline: it replayed nothing and holds no report.
func late(r testRun) testRun {
	r.coldGraphs, r.gaveUp, r.measures = []string{"meaning_vectors_p_big_hnsw"}, shapeGraphsWaitLate, nil
	return r
}

func gatedLine(id string, state measureState) measure {
	v, l := 0.5, 1.0
	if state == measureUnmeasured {
		return measure{ID: id, Limit: &l, Gated: true, State: state}
	}
	return measure{ID: id, Value: &v, Limit: &l, Gated: true, State: state}
}

func voidLine(id string, state measureState) measure {
	m := gatedLine(id, state)
	m.Gated = false
	return m
}

// passingLines are the lines of a counted run at ten times whose CPU and search pass.
func passingLines() []measure {
	return []measure{
		gatedLine("run.dump_age_hours", measurePass),
		gatedLine("load.rate_multiple", measurePass),
		gatedLine(measureDBCPUP95, measurePass),
		gatedLine(measureDBCPUMax, measurePass),
		gatedLine("family.search.read.p95", measurePass),
		gatedLine("family.search.read.p99", measurePass),
		gatedLine("route.GET /api/v1/search.p95", measurePass),
		voidLine("void.embed.query.p95", measurePass),
	}
}

func withLine(lines []measure, m measure) []measure {
	out := make([]measure, 0, len(lines)+1)
	replaced := false
	for _, l := range lines {
		if l.ID == m.ID {
			l, replaced = m, true
		}
		out = append(out, l)
	}
	if !replaced {
		out = append(out, m)
	}
	return out
}

func withoutLine(lines []measure, id string) []measure {
	var out []measure
	for _, l := range lines {
		if l.ID != id {
			out = append(out, l)
		}
	}
	return out
}

func writeTestRun(t *testing.T, root string, i int, r testRun) string {
	t.Helper()
	dir := filepath.Join(root, fmt.Sprintf("%s-%d", r.shape, i))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tier := r.tier
	if tier == "" {
		tier = "db-custom-32-212992"
	}
	if r.coldGraphs != nil {
		var graphs []map[string]any
		for _, g := range r.coldGraphs {
			graphs = append(graphs, map[string]any{"graph": g, "large": true, "walkable": false, "why": "residency below the bound"})
		}
		graphs = append(graphs, map[string]any{"graph": "meaning_vectors_p_small_hnsw", "large": false, "walkable": false})
		write(shapeGraphsWarmFile, map[string]any{"walkable_at": nil, "gave_up": cmp.Or(r.gaveUp, "stalled"), "graphs": graphs})
	} else {
		write(shapeGraphsWarmFile, map[string]any{"walkable_at": "2026-12-22T10:00:00Z", "graphs": []any{}})
		write(reportFile, report{Schema: reportSchema, Measures: r.measures})
	}
	// The scratch tool may write the disk size as a string, as Cloud SQL's API does, or as a number.
	var disk any = "6426"
	if i%2 == 1 {
		disk = 6426
	}
	write(shapeInstanceFile, map[string]any{"name": "scratch-" + r.shape, "tier": tier,
		"edition": "ENTERPRISE", "dataDiskType": "PD_SSD", "dataDiskSizeGb": disk, "dataCacheEnabled": false})
	write(shapePriceFile, map[string]any{"monthly_usd": map[string]any{
		"zonal": map[string]any{"total": r.regional / 2}, "regional": map[string]any{"total": r.regional}}})
	if r.neighbours {
		write(shapeNeighbourFile, map[string]any{"databases": []any{}})
	}
	record := r.record
	if record == nil {
		var replayStart any = "2026-12-22T10:00:00Z"
		if r.coldGraphs != nil {
			replayStart = nil
		}
		record = map[string]any{"dump_snapshot": cmp.Or(r.dump, testDump1), "copy": cmp.Or(r.copyID, testCopy),
			"wave": cmp.Or(r.wave, 1), "kind": cmp.Or(r.kind, "first"), "replay_start": replayStart}
	}
	if !r.noRecord {
		write(shapeRunRecordFile, record)
	}
	if r.prewarmLog != "" {
		if err := os.WriteFile(filepath.Join(dir, shapePrewarmLogFile), []byte(r.prewarmLog), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return r.shape + ":" + string(r.c) + ":" + dir
}

// testAloneExtraRegional is the regional price of the one neighbour instance every test run of
// shapes-report is given, which a shape alone adds to its own.
const testAloneExtraRegional = 1000.0

func writeAloneExtra(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(root, "alone-extra.json")
	b, err := json.Marshal(map[string]any{"monthly_usd": map[string]any{
		"zonal": map[string]any{"total": testAloneExtraRegional / 2}, "regional": map[string]any{"total": testAloneExtraRegional}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func runShapesReportOn(t *testing.T, runs ...testRun) (shapesSummary, error) {
	t.Helper()
	return runShapesReportIn(t, t.TempDir(), nil, runs...)
}

// runShapesReportIn runs shapes-report with flags on runs written under root, with -out root/out.
func runShapesReportIn(t *testing.T, root string, flags []string, runs ...testRun) (shapesSummary, error) {
	t.Helper()
	out := filepath.Join(root, "out")
	args := append([]string{"-out", out, "-alone-extra", writeAloneExtra(t, root)}, flags...)
	for i, r := range runs {
		args = append(args, "-run", writeTestRun(t, root, i, r))
	}
	runErr := runShapesReport(args)
	b, err := os.ReadFile(filepath.Join(out, shapesReportFile))
	if err != nil {
		t.Fatalf("shapes.json was not written (run error %v): %v", runErr, err)
	}
	var sum shapesSummary
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	return sum, runErr
}

func shapeNamed(t *testing.T, sum shapesSummary, name string) shapeResult {
	t.Helper()
	for _, s := range sum.Shapes {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("shapes.json holds no shape %s", name)
	return shapeResult{}
}

func shared(shape string, regional float64, lines []measure) testRun {
	return testRun{shape: shape, c: shapeShared, regional: regional, measures: lines, neighbours: true}
}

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
	if sum.Named != nil || len(sum.SecondRuns) != 2 || sum.SecondRuns[0] != "prod-32" || sum.LadderNext {
		t.Fatalf("named=%v second_runs=%v ladder_next=%v, want prod-32's and larger-48's second runs, cheapest first", sum.Named, sum.SecondRuns, sum.LadderNext)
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

func TestShapesReportCountsAnUnmeasuredLineAsNoPass(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		shared("a", 3000, withLine(passingLines(), gatedLine("family.search.read.p99", measureUnmeasured))),
	)
	s := shapeNamed(t, sum, "a")
	if s.Runs[0].Search || s.Runs[0].Passes || s.CountedFails != 1 {
		t.Fatalf("a: search=%v passes=%v counted_fails=%d, want an unmeasured search line to fail the run", s.Runs[0].Search, s.Runs[0].Passes, s.CountedFails)
	}
	if !sum.LadderNext {
		t.Fatal("ladder_next is false though no shape has a counted pass")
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
	)
	for _, name := range []string{"shared-without", "alone-with"} {
		r := shapeNamed(t, sum, name).Runs[0]
		if r.Passes || !strings.Contains(strings.Join(r.Reasons, ";"), shapeNeighbourFile) {
			t.Fatalf("%s: passes=%v reasons=%q, want refused naming %s", name, r.Passes, r.Reasons, shapeNeighbourFile)
		}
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
		args := []string{"-out", filepath.Join(root, "out")}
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
	if err := runShapesReport([]string{"-out", t.TempDir(), "-run", "x:shared:/a", "-run", "x:alone:/b"}); err == nil {
		t.Fatal("one shape given as shared and as alone was accepted")
	}
}

func TestShapesReportRefusesARunWithoutItsRunRecord(t *testing.T) {
	for name, r := range map[string]testRun{
		"no run.json":      {noRecord: true},
		"an unknown kind":  {kind: "warmup"},
		"no dump snapshot": {record: map[string]any{"copy": testCopy, "wave": 1, "kind": "first", "replay_start": nil}},
		"no copy":          {record: map[string]any{"dump_snapshot": testDump1, "wave": 1, "kind": "first", "replay_start": nil}},
		"no wave":          {record: map[string]any{"dump_snapshot": testDump1, "copy": testCopy, "kind": "first", "replay_start": nil}},
	} {
		r.shape, r.c, r.regional, r.measures, r.neighbours = "x", shapeShared, 3000, passingLines(), true
		root := t.TempDir()
		arg := writeTestRun(t, root, 0, r)
		_, dir, _ := strings.Cut(arg, ":"+string(shapeShared)+":")
		if err := runShapesReport([]string{"-out", filepath.Join(root, "out"), "-run", arg}); err == nil || !strings.Contains(err.Error(), dir) {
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
	if !sum.LadderNext || len(sum.SecondRuns) != 0 {
		t.Fatalf("ladder_next=%v second_runs=%v, want the ladder: every shape has a failing counted run", sum.LadderNext, sum.SecondRuns)
	}
	sum, _ = runShapesReportOn(t,
		shared("failed", 3000, cpuFails),
		shared("all-void", 3500, void),
	)
	if sum.LadderNext || len(sum.Rerun) != 1 || sum.Rerun[0] != "all-void" {
		t.Fatalf("ladder_next=%v rerun=%v, want all-void to run again before the ladder", sum.LadderNext, sum.Rerun)
	}
}

func TestShapesReportFailsAShortRunThatAlreadyMissesALimit(t *testing.T) {
	short := withLine(passingLines(), gatedLine("load.sent_over_offered", measureFail))
	sum, _ := runShapesReportOn(t,
		shared("short-and-slow", 3000, withLine(short, gatedLine("family.search.read.p95", measureFail))),
		shared("short-only", 3500, short),
	)
	if s := shapeNamed(t, sum, "short-and-slow"); s.CountedFails != 1 || s.Runs[0].Void {
		t.Fatalf("short-and-slow: counted_fails=%d void=%v, want a counted fail: more load only worsens a missed limit", s.CountedFails, s.Runs[0].Void)
	}
	if s := shapeNamed(t, sum, "short-only"); !s.Runs[0].Void || s.CountedFails != 0 {
		t.Fatalf("short-only: void=%v counted_fails=%d, want void: a short run that misses nothing says nothing", s.Runs[0].Void, s.CountedFails)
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
	args := []string{"-out", filepath.Join(root, "out"), "-second-run", "dear-96"}
	for i, r := range []testRun{
		shared("prod-32", 4060, passingLines()), shared("prod-32", 4060, passingLines()),
		shared("dear-64", 8000, void),
		shared("dear-48", 6000, passingLines()),
		shared("dear-96", 12000, passingLines()),
	} {
		args = append(args, "-run", writeTestRun(t, root, i, r))
	}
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
	args := []string{"-out", filepath.Join(root, "out"), "-stopped", "n4-48=its copy was ready too late for its first run"}
	for i, r := range []testRun{shared("n4-48", 3000, passingLines()), shared("prod-32", 4060, passingLines()), shared("prod-32", 4060, passingLines())} {
		args = append(args, "-run", writeTestRun(t, root, i, r))
	}
	if err := runShapesReport(args); err != nil {
		t.Fatalf("err = %v, want prod-32 named once n4-48 is stopped", err)
	}
	if err := runShapesReport(append(args, "-stopped", "nowhere=no such shape")); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("err = %v, want a refusal naming the stop of a shape no run gives", err)
	}
}

func TestShapesReportStopsTheCampaignWhereAStopLeftNothingToName(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	embedder := withLine(passingLines(), voidLine("void.embed.query.p95", measureFail))
	sum, err := runShapesReportOn(t,
		shared("failed", 3000, cpuFails),
		shared("void-twice", 3500, embedder), shared("void-twice", 3500, embedder),
	)
	if sum.LadderNext || len(sum.StoppedOut) != 1 || sum.StoppedOut[0] != "void-twice" {
		t.Fatalf("ladder_next=%v stopped_out=%v, want no tier and void-twice named as stopped", sum.LadderNext, sum.StoppedOut)
	}
	if err == nil || !strings.Contains(err.Error(), "adds no tier and stops") {
		t.Fatalf("err = %v, want the campaign's stop", err)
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

// owedNextDump is next_dump as SHAPE:KIND, in its order.
func owedNextDump(sum shapesSummary) []string {
	var owed []string
	for _, n := range sum.NextDump {
		owed = append(owed, n.Shape+":"+string(n.Kind))
	}
	return owed
}

// writePrepared writes prepare's prepare.json for copy, prepared from dump and frozen and counted
// after past the snapshot, and returns its path.
func writePrepared(t *testing.T, root, dump, copyID string, after time.Duration) string {
	t.Helper()
	path := filepath.Join(root, fmt.Sprintf("prepare-%s-%s-%s.json", copyID, dump, after))
	b, err := json.Marshal(map[string]any{"instance": map[string]any{"name": copyID, "tier": "db-custom-32-212992"},
		"snapshot": dump, "frozen_at": at(t, dump).Add(after).Format(time.RFC3339), "steps": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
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

func TestShapesReportStopsAShapeLateOnTwoDumpsInARow(t *testing.T) {
	sum, err := runShapesReportOn(t,
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("a", 3000, nil), testDump1, testCopy, "second", 2)),
		on(shared("b", 3500, passingLines()), testDump2, testCopy, "first", 1),
		late(on(shared("a", 3000, nil), testDump2, testCopy, "second", 1)),
	)
	if s := shapeNamed(t, sum, "a"); !s.Out || s.Stopped == "" {
		t.Fatalf("a: out=%v stopped=%q, want a stop: its second run was late on dump 1 and again on dump 2", s.Out, s.Stopped)
	}
	if owed := owedNextDump(sum); len(owed) != 0 {
		t.Fatalf("next_dump = %v, want none: dump 1's late run ran again on dump 2, where a stopped", owed)
	}
	if err != nil || sum.Named == nil || *sum.Named != "b" {
		t.Fatalf("named = %v, err %v, want b once a is stopped", sum.Named, err)
	}
}

func TestShapesReportDoesNotStopForAFirstWaveWithNoPrewarmWait(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		on(shared("base", 4060, passingLines()), testDump1, testCopy, "control", 1),
		late(on(shared("a", 3000, nil), testDump1, testCopy, "first", 2)),
	)
	if sum.CampaignStopped != nil || len(sum.WindowsLate) != 0 {
		t.Fatalf("campaign_stopped=%v windows_late=%+v, want neither: the first wave held only a control, which waits for no prewarm", sum.CampaignStopped, sum.WindowsLate)
	}
	if owed := owedNextDump(sum); !slices.Equal(owed, []string{"a:first"}) {
		t.Fatalf("next_dump = %v, want a's first run", owed)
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

func TestShapesReportStopsTheCampaignWhenTheFirstDumpsFirstWaveIsLate(t *testing.T) {
	root := t.TempDir()
	sum, err := runShapesReportIn(t, root, nil,
		late(on(shared("a", 3000, nil), testDump1, "copy-pd", "first", 1)),
		late(on(shared("b", 3500, nil), testDump1, "copy-hd", "first", 1)),
		on(shared("base", 4060, passingLines()), testDump1, "copy-pd", "control", 1),
	)
	if sum.CampaignStopped == nil || !strings.Contains(*sum.CampaignStopped, "2026-12-01") {
		t.Fatalf("campaign_stopped = %v, want a stop naming the dump: every first-wave run that waits for a prewarm was late on the campaign's first dump", sum.CampaignStopped)
	}
	if len(sum.WindowsLate) != 1 || sum.WindowsLate[0].Outcome != shapeWindowStopsCampaign {
		t.Fatalf("windows_late = %+v, want the first dump's, stopping the campaign", sum.WindowsLate)
	}
	var status exitStatusError
	if sum.Named != nil || !errors.As(err, &status) || status.status != 1 {
		t.Fatalf("named = %v, err %v, want nothing named and exit 1", sum.Named, err)
	}
	b, readErr := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if readErr != nil || !strings.Contains(string(b), *sum.CampaignStopped) {
		t.Fatalf("SHAPES.md (%v) does not give the campaign's stop:\n%s", readErr, b)
	}
}

func TestShapesReportStopsTheCampaignWhenTheFirstDumpsCopyIsLate(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-prepared", writePrepared(t, root, testDump1, testCopy, 25*time.Hour)},
		late(on(shared("a", 3000, nil), testDump1, testCopy, "first", 1)),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
	)
	if sum.CampaignStopped == nil || !strings.Contains(*sum.CampaignStopped, testCopy) {
		t.Fatalf("campaign_stopped = %v, want a stop naming %s: it was frozen and counted 25 h after the first dump's snapshot", sum.CampaignStopped, testCopy)
	}
	if len(sum.CopiesLate) != 1 || sum.CopiesLate[0].Copy != testCopy {
		t.Fatalf("copies_late = %+v, want %s", sum.CopiesLate, testCopy)
	}
}

func TestShapesReportSendsALateCopysDumpToTheNextDumpAfterAnInTimeOne(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-prepared", writePrepared(t, root, testDump1, testCopy, 6*time.Hour),
		"-prepared", writePrepared(t, root, testDump2, testCopy, 25*time.Hour)},
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("a", 3000, nil), testDump2, testCopy, "first", 1)),
		on(shared("b", 3500, passingLines()), testDump2, testCopy, "first", 1),
		on(shared("base", 4060, passingLines()), testDump2, testCopy, "control", 1),
	)
	if sum.CampaignStopped != nil {
		t.Fatalf("campaign_stopped = %q, want none: the copy was in time on the dump before", *sum.CampaignStopped)
	}
	if len(sum.WindowsLate) != 1 || !sum.WindowsLate[0].DumpSnapshot.Equal(at(t, testDump2)) || sum.WindowsLate[0].Outcome != shapeWindowMoves {
		t.Fatalf("windows_late = %+v, want dump 2's, going to the next dump: its copy, serving a and b, was frozen late", sum.WindowsLate)
	}
	if owed := owedNextDump(sum); !slices.Equal(owed, []string{"a:first", "b:first", "base:control"}) {
		t.Fatalf("next_dump = %v, want every run of dump 2, those in time included", owed)
	}
	if s := shapeNamed(t, sum, "b"); s.CountedPasses != 0 {
		t.Fatalf("b: counted passes %d, want 0: its run goes to the next dump", s.CountedPasses)
	}
}

func TestShapesReportStopsTheCampaignWhenAWindowIsLateOnTwoDumpsInARow(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("a", 3000, nil), testDump2, testCopy, "first", 1)),
		late(on(shared("a", 3000, nil), testDump3, testCopy, "first", 1)),
	)
	if sum.CampaignStopped == nil || !strings.Contains(*sum.CampaignStopped, "2026-12-15") {
		t.Fatalf("campaign_stopped = %v, want a stop naming dump 3: its window was late, and dump 2's before it", sum.CampaignStopped)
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

// writeDerive writes derive's record of a move onto diskType of a copy of dump, finished after
// past the snapshot, serving shapes, and returns its path.
func writeDerive(t *testing.T, root, dump string, after time.Duration, diskType string, shapes ...string) string {
	t.Helper()
	path := filepath.Join(root, fmt.Sprintf("derive-%s-%s-%s.json", diskType, dump, after))
	b, err := json.Marshal(map[string]any{"dump_snapshot": dump, "finished_at": at(t, dump).Add(after).Format(time.RFC3339),
		"disk_type": diskType, "shapes": shapes})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestShapesReportRoutesALateMoveToARestoreOntoItsDiskType(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-derived", writeDerive(t, root, testDump1, 25*time.Hour, "HYPERDISK_BALANCED", "n4-48")},
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1),
	)
	if len(sum.NextDumpRoutes) != 1 || sum.NextDumpRoutes[0].Shape != "n4-48" || sum.NextDumpRoutes[0].Route != shapeRouteRestore ||
		sum.NextDumpRoutes[0].DiskType != "HYPERDISK_BALANCED" {
		t.Fatalf("next_dump_routes = %+v, want n4-48 restored straight onto HYPERDISK_BALANCED: its move finished 25 h after the snapshot", sum.NextDumpRoutes)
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

// writePlan writes campaign-plan's output for dump with one wave of runs, and returns its path.
func writePlan(t *testing.T, root, dump string, runs ...campaignRun) string {
	t.Helper()
	path := filepath.Join(root, "plan-"+dump+".json")
	b, err := json.Marshal(campaignPlan{DumpSnapshot: at(t, dump), Waves: []campaignWave{{Wave: 1, Runs: runs}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestShapesReportPostsTheColdGraphsAndPassLinesOfEachVoidOrLateRun(t *testing.T) {
	start := `dispatch-0: {"time":"2026-12-01T07:00:00Z","level":"INFO","msg":"` + prewarmStartMessage + `"}`
	done := `dispatch-0: {"time":"2026-12-01T07:10:00Z","level":"INFO","msg":"` + prewarmDoneMessage + `","took":"10m0s"}`
	lateRun := late(on(shared("a", 3000, nil), testDump1, testCopy, "first", 1))
	lateRun.prewarmLog = start + "\ndispatch-0: an unrelated line\n" + done + "\n"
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

func TestShapesReportCountsNoWantOfAPlaceAgainstAShape(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{
		"-plan", writePlan(t, root, testDump2, campaignRun{Name: "a"}, campaignRun{Name: "b", ReplayFits: true}),
		"-plan", writePlan(t, root, testDump3, campaignRun{Name: "a"}, campaignRun{Name: "b", ReplayFits: true})},
		on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump2, testCopy, "first", 1),
		on(shared("b", 3500, passingLines()), testDump3, testCopy, "first", 1),
	)
	if s := shapeNamed(t, sum, "a"); s.Stopped != "" {
		t.Fatalf("a: stopped=%q, want no stop: it had no place on dumps 2 and 3, which counts against no shape", s.Stopped)
	}
	if len(sum.NextDump) != 1 || sum.NextDump[0].Shape != "a" || sum.NextDump[0].Dir != "" || !sum.NextDump[0].WaitingSince.Equal(at(t, testDump2)) {
		t.Fatalf("next_dump = %+v, want a's planned run alone, with no directory, waiting since dump 2", sum.NextDump)
	}
}

func TestShapesReportHoldsTheWindowOnAShapesSecondLateDump(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		late(on(shared("a", 3000, nil), testDump1, testCopy, "first", 1)),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("a", 3000, nil), testDump2, testCopy, "first", 1)),
		on(shared("base", 4060, passingLines()), testDump2, testCopy, "control", 1),
		on(shared("b", 3500, passingLines()), testDump2, testCopy, "first", 2),
	)
	if sum.CampaignStopped != nil || len(sum.WindowsLate) != 0 {
		t.Fatalf("campaign_stopped=%v windows_late=%+v, want neither: dump 2's wave-1 runs that wait for a prewarm were a's alone, late on the dump before", sum.CampaignStopped, sum.WindowsLate)
	}
	if s := shapeNamed(t, sum, "a"); !s.Out || s.Stopped == "" {
		t.Fatalf("a: out=%v stopped=%q, want a stop: it was late from its own prewarm on dumps 1 and 2", s.Out, s.Stopped)
	}
}

func TestShapesReportCountsALateCopyOfOneShapeAgainstThatShape(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-prepared", writePrepared(t, root, testDump1, "copy-a2", 25*time.Hour),
		"-prepared", writePrepared(t, root, testDump2, "copy-a2", 25*time.Hour)},
		late(on(shared("a2", 3000, nil), testDump1, "copy-a2", "first", 1)),
		on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1),
		late(on(shared("a2", 3000, nil), testDump2, "copy-a2", "first", 1)),
		on(shared("b", 3500, passingLines()), testDump2, testCopy, "first", 1),
	)
	if sum.CampaignStopped != nil || len(sum.WindowsLate) != 0 {
		t.Fatalf("campaign_stopped=%v windows_late=%+v, want neither: copy-a2 serves a2 alone, so its lateness is a2's", sum.CampaignStopped, sum.WindowsLate)
	}
	if s := shapeNamed(t, sum, "a2"); !s.Out || s.Stopped == "" {
		t.Fatalf("a2: out=%v stopped=%q, want a stop: its copy was late on dumps 1 and 2", s.Out, s.Stopped)
	}
}

func TestShapesReportCountsALateMoveOfOneShapeAgainstThatShape(t *testing.T) {
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, []string{"-derived", writeDerive(t, root, testDump1, 25*time.Hour, "HYPERDISK_BALANCED", "n4-48")},
		on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1),
		on(shared("prod-32", 4060, passingLines()), testDump2, testCopy, "first", 1),
		late(on(shared("n4-48", 3000, nil), testDump2, "copy-hd", "first", 1)),
	)
	if s := shapeNamed(t, sum, "n4-48"); !s.Out || s.Stopped == "" {
		t.Fatalf("n4-48: out=%v stopped=%q, want a stop: its move alone was late on dump 1, and its own prewarm on dump 2", s.Out, s.Stopped)
	}
}
