package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	// texts are text files of the run by name, written as given: its prewarm logs.
	texts map[string]string
	// replayAfter is when the run started (shape.json's run_started_at) after its copy was ready, at
	// its dump's snapshot here, 10 h where 0; neighbour, where not nil, is a shared run's
	// neighbour.json, else one that sent every minute's schedule; serverCommit (testCommit where
	// empty), layout (A where empty) and fleet go to run.json; instance replaces fields of
	// instance.json; env, where not nil, is shape.json's dispatch_env; files are more JSON files of
	// the run by name; recall is the copy's recall check on the run's dump where the run hosts it,
	// passing where empty.
	replayAfter  time.Duration
	neighbour    *neighbourFile
	serverCommit string
	layout       string
	fleet        any
	instance     map[string]any
	env          map[string]string
	files        map[string]any
	recall       string
	// prewarmRan, where above 0, is how long a run that gave up its graph wait had prewarmed, from
	// the server's start to the last reading.
	prewarmRan time.Duration
}

// The recall checks a test run hosts: passed where empty, missed, or none given.
const (
	recallMissed = "missed"
	recallNone   = "none"
)

// testCommit is the server commit of a test run that names none.
const testCommit = "c0ffee0"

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
		warm := map[string]any{"walkable_at": nil, "gave_up": cmp.Or(r.gaveUp, "stalled"), "graphs": graphs}
		if r.prewarmRan > 0 {
			started := at(t, cmp.Or(r.dump, testDump1)).Add(time.Hour)
			warm["server_started"], warm["read_at"] = started.Format(time.RFC3339), started.Add(r.prewarmRan).Format(time.RFC3339)
		}
		write(shapeGraphsWarmFile, warm)
	} else {
		write(shapeGraphsWarmFile, map[string]any{"walkable_at": "2026-12-22T10:00:00Z", "graphs": []any{}})
		write(reportFile, report{Schema: reportSchema, Measures: withJudgeTimes(t, r)})
	}
	// The scratch tool may write the disk size as a string, as Cloud SQL's API does, or as a number.
	var disk any = "6426"
	if i%2 == 1 {
		disk = 6426
	}
	instance := map[string]any{"name": "scratch-" + filepath.Base(dir), "tier": tier,
		"edition": "ENTERPRISE", "dataDiskType": "PD_SSD", "dataDiskSizeGb": disk, "dataCacheEnabled": false}
	for k, v := range r.instance {
		instance[k] = v
	}
	write(shapeInstanceFile, instance)
	write(shapePriceFile, map[string]any{"monthly_usd": map[string]any{
		"zonal": map[string]any{"total": r.regional / 2}, "regional": map[string]any{"total": r.regional}}})
	if r.neighbours {
		write(shapeNeighbourFile, cmp.Or(r.neighbour, &neighbourFile{ScheduleLowestMinuteShare: 1, ScheduleSentShare: 1}))
	}
	snapshot := at(t, cmp.Or(r.dump, testDump1))
	settings := map[string]any{"copy_build_started_at": snapshot.Format(time.RFC3339), "copy_ready_at": snapshot.Format(time.RFC3339)}
	if r.coldGraphs == nil {
		settings["run_started_at"] = snapshot.Add(cmp.Or(r.replayAfter, 10*time.Hour)).Format(time.RFC3339)
	}
	if r.env != nil {
		settings["dispatch_env"] = r.env
	}
	write(shapeRecordFile, settings)
	for name, v := range r.files {
		write(name, v)
	}
	record := r.record
	if record == nil {
		dump := cmp.Or(r.dump, testDump1)
		var replayStart any = at(t, dump).Add(cmp.Or(r.replayAfter, 10*time.Hour)).Format(time.RFC3339)
		if r.coldGraphs != nil {
			replayStart = nil
		}
		record = map[string]any{"dump_snapshot": dump, "copy": cmp.Or(r.copyID, testCopy), "wave": cmp.Or(r.wave, 1), "kind": cmp.Or(r.kind, "first"),
			"layout": cmp.Or(r.layout, layoutA), "replay_start": replayStart, "server_commit": cmp.Or(r.serverCommit, testCommit)}
		if r.fleet != nil {
			record["fleet"] = r.fleet
		}
	}
	if !r.noRecord {
		write(shapeRunRecordFile, record)
	}
	for name, text := range r.texts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return r.shape + ":" + string(r.c) + ":" + dir
}

// withJudgeTimes are r's measures with the judge's two time lines, copy.snapshot_to_build_hours and
// run.ready_to_start_hours, read from the times r's shape.json gives (its own record in r.files, else
// the build and ready time at its dump's snapshot and the start replayAfter later), where r's
// measures give neither line itself and shape.json gives both times of it.
func withJudgeTimes(t *testing.T, r testRun) []measure {
	t.Helper()
	snapshot := at(t, cmp.Or(r.dump, testDump1))
	build, ready, start := snapshot, snapshot, snapshot.Add(cmp.Or(r.replayAfter, 10*time.Hour))
	given := map[string]bool{"copy_build_started_at": true, "copy_ready_at": true, "run_started_at": true}
	if rec, ok := r.files[shapeRecordFile].(map[string]any); ok {
		read := func(key string, into *time.Time) {
			s, ok := rec[key].(string)
			if given[key] = ok; ok {
				*into = at(t, s)
			}
		}
		read("copy_build_started_at", &build)
		read("copy_ready_at", &ready)
		read("run_started_at", &start)
	}
	out := slices.Clone(r.measures)
	has := func(id string) bool { return slices.ContainsFunc(out, func(m measure) bool { return m.ID == id }) }
	if !has(measureCopySnapshotToBuild) && given["copy_build_started_at"] {
		out = append(out, lineAt(measureCopySnapshotToBuild, build.Sub(snapshot).Hours(), tenfoldBoundHours))
	}
	if !has(measureRunReadyToStart) && given["copy_ready_at"] && given["run_started_at"] {
		out = append(out, lineAt(measureRunReadyToStart, start.Sub(ready).Hours(), tenfoldBoundHours))
	}
	return out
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

// writeRecall writes a recall check on instance, run on commit, that passed or missed with its
// readings, and returns its path.
func writeRecall(t *testing.T, root, instance, commit string, passed bool) string {
	t.Helper()
	exit, outcome, mean := 0, shapeRecallPass, 0.995
	if !passed {
		exit, outcome, mean = 1, shapeRecallMiss, 0.97
	}
	path := filepath.Join(root, "recall-"+instance+"-"+commit+".json")
	b, err := json.Marshal(map[string]any{"instance": instance, "command_sha256": "5eed", "started_at": "2026-12-01T20:00:00Z",
		"ended_at": "2026-12-01T20:30:00Z", "took_s": 1800, "exit_status": exit, "outcome": outcome, "output_tail": []string{"recall verdict"},
		"readings": []map[string]any{{"kind": "issue", "case": "related", "form": "hnsw", "mean": mean, "min": mean - 0.01}},
		"controls": []map[string]any{{"kind": "issue", "mean": 0.5}}, "server_commit": commit, "depths": map[string]int{"L": 64, "D": 3}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// runArgs writes runs under root and returns their -run flags, with a -recall for each copy's check
// on each dump, which the copy's first run there on the head's build that replayed hosts, on its
// commit, as its recall says.
func runArgs(t *testing.T, root string, runs []testRun) []string {
	t.Helper()
	var args []string
	hosted := map[string]bool{}
	for i, r := range runs {
		arg := writeTestRun(t, root, i, r)
		args = append(args, "-run", arg)
		copyID, dump := cmp.Or(r.copyID, testCopy), cmp.Or(r.dump, testDump1)
		if r.coldGraphs != nil || r.kind == string(shapeKindControl) || hosted[copyID+" "+dump] {
			continue
		}
		hosted[copyID+" "+dump] = true
		if r.recall != recallNone {
			instance := "scratch-" + filepath.Base(arg[strings.LastIndex(arg, ":")+1:])
			args = append(args, "-recall", copyID+"="+writeRecall(t, root, instance, cmp.Or(r.serverCommit, testCommit), r.recall != recallMissed))
		}
	}
	return args
}

// runShapesReportIn runs shapes-report with flags on runs written under root, with -out root/out.
func runShapesReportIn(t *testing.T, root string, flags []string, runs ...testRun) (shapesSummary, error) {
	t.Helper()
	out := filepath.Join(root, "out")
	args := append(append([]string{"-out", out, "-alone-extra", writeAloneExtra(t, root)}, flags...), runArgs(t, root, runs)...)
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

// caseOf is case c's decision in sum.
func caseOf(t *testing.T, sum shapesSummary, c shapeCase) shapeCaseResult {
	t.Helper()
	i := slices.IndexFunc(sum.Cases, func(r shapeCaseResult) bool { return r.Case == c })
	if i < 0 {
		t.Fatalf("shapes.json holds no %s case: %+v", c, sum.Cases)
	}
	return sum.Cases[i]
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

func TestShapesReportCountsAnUnmeasuredLineAsNoPass(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		shared("a", 3000, withLine(passingLines(), gatedLine("family.search.read.p99", measureUnmeasured))),
	)
	s := shapeNamed(t, sum, "a")
	if s.Runs[0].Search || s.Runs[0].Passes || s.CountedFails != 1 {
		t.Fatalf("a: search=%v passes=%v counted_fails=%d, want an unmeasured search line to fail the run", s.Runs[0].Search, s.Runs[0].Passes, s.CountedFails)
	}
	if !caseOf(t, sum, shapeShared).LadderNext {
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
	// a, the shared case's cheapest first-run pass, is held: its second run was late on dumps 1 and 2.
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
	// a's second run was late on dumps 1 and 2, so a is held; steady passed twice at a higher
	// price, its second run in a later wave.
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
	// The owner's spec text (-stop-resolution) does not answer a window sent to the window's ruling.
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
	// a's second run was late on dumps 1 and 2, held, ruled first by the database owner or by the
	// window's ruling the owner sent its window to, and late again on dumps 3 and 4.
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

// lostTable writes the spec's shape table, prod-32's restarts a stop and two restarts, which
// cluster.sh names stop, restart and restart-2, and returns its path.
func lostTable(t *testing.T, root string) string {
	t.Helper()
	shapes := specTableShapes()
	for _, s := range shapes {
		if s["name"] == "prod-32" {
			s["restarts"] = []string{"stop", "restart", "restart:" + shapeScopeSetting + "=rerank"}
		}
	}
	return writeTable(t, root, specLadders, shapes)
}

// shipping is r holding the step files named, prewarm-<id>.json a prewarm-report output and any
// other a related-checks.json.
func shipping(r testRun, files ...string) testRun {
	r.files = map[string]any{}
	for _, name := range files {
		r.files[name] = map[string]any{"columns": []string{}, "rows": []any{}}
		if strings.HasPrefix(name, "prewarm-") {
			r.files[name] = map[string]any{"restart_to_ready_s": 60, "graphs_still_cold": []any{}}
		}
	}
	return r
}

func TestShapesReportKeepsTheVerdictOfARunWhoseJobEndedAfterIt(t *testing.T) {
	// prod-32's first run and alone-32's second run passed, then their Jobs ended: prod-32's after
	// its stop step, alone-32's before its related checks shipped. prod-32, the cheaper, is named
	// and so taken.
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

func TestShapesReportTakesTheVerdictOfARunWhoseJobEndedBeforeItsCopysCheckOnceTheCheckIsIn(t *testing.T) {
	// prod-32's Job failed after its step 2, before its copy's recall check, which large-48's run
	// on that copy hosted.
	runs := []testRun{withRecall(specRun(t, "prod-32", 7176.50, passingLines()), recallNone), specRun(t, "large-48", 9204.14, passingLines())}
	report := func(recall bool) shapeResult {
		root := t.TempDir()
		flags := []string{"-table", writeTable(t, root, specLadders, specTableShapes()), "-job-ended", filepath.Join(root, "prod-32-0") + "=failed after its step 2"}
		if recall {
			flags = append(flags, "-recall", testCopy+"="+writeRecall(t, root, "scratch-large-48-1", testCommit, true))
		}
		sum, _ := runShapesReportIn(t, root, flags, runs...)
		if p := shapeNamed(t, sum, "prod-32"); !recall && !slices.Contains(sum.Pending, "prod-32") {
			t.Fatalf("pending = %v, prod-32's run pending %q, want prod-32 pending on its copy's check", sum.Pending, p.Runs[0].Pending)
		}
		return shapeNamed(t, sum, "prod-32")
	}
	if p := report(false); p.CountedPasses != 0 || p.Stopped != "" || p.Out || len(p.Runs[0].Lost) == 0 {
		t.Fatalf("before the check: prod-32 counted passes %d stopped %q out %v lost %v, want its verdict waiting on the check, no stop and its lost readings posted",
			p.CountedPasses, p.Stopped, p.Out, p.Runs[0].Lost)
	}
	if p := report(true); p.CountedPasses != 1 || p.Stopped != "" || p.Runs[0].Pending != "" {
		t.Fatalf("after the check: prod-32 counted passes %d stopped %q pending %q, want its step-2 readings' verdict taken: a pass", p.CountedPasses, p.Stopped, p.Runs[0].Pending)
	}
}

func TestShapesReportOwesTheTakenShapesLostReadingsOneRunOfTheLostRunsKind(t *testing.T) {
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUMax, measureFail))
	prod, alone := specRun(t, "prod-32", 7176.50, passingLines()), specRun(t, "alone-32", 7176.50, passingLines())
	// prod-32's first run lost its two restarts' and its related checks' readings when its Job ended
	// after its stop step; alone-32's, of a shape not taken, lost its restart's and related checks'.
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
	// The owed run's Job ended too, before restart-2 shipped: a second loss of those readings.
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
	// a's runs on the A' copy have no recall check result, with no run of the copy left to host it;
	// b's copy's check passed.
	aOn := func(dump, copyID string) testRun {
		return withRecall(on(shared("a", 3000, passingLines()), dump, copyID, "first", 1), recallNone)
	}
	b := on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1)
	lost := func(copyID, dump string) []string { return []string{"-host-lost", copyID + "@" + dump} }
	sum, _ := runShapesReportIn(t, t.TempDir(), lost("copy-aprime", testDump1), aOn(testDump1, "copy-aprime"), b)
	if a := shapeNamed(t, sum, "a"); !a.Runs[0].NextDump || a.Runs[0].Pending != "" || a.CountedPasses != 0 || slices.Contains(sum.Pending, "a") || !slices.Equal(owedNextDump(sum), []string{"a:first"}) {
		t.Fatalf("a's run next_dump=%v pending=%q, pending %v, next_dump %v, want a's run late to the next dump, pending on nothing", a.Runs[0].NextDump, a.Runs[0].Pending, sum.Pending, owedNextDump(sum))
	}
	// On dump 1 the check exited 1 with no readings, no result; on dump 2 it left no record.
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
	// s's second run and its controls ran on dump 2's copy, whose check lost its host: the base's
	// control, which waits on no check, goes with them.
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
	// The A' copy's check on dump 1, which a's run hosted: its control never fell below the floor.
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
	// a's copy's check on dump 1 was invalid and on dump 2 it missed: two dumps with no pass.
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
	// invalid on dump 1 with no later record for it, and on dump 2 a control that never fell: whatever
	// its end, no pass on two dumps in a row stops the copy's runs, each dump's runs still held.
	root = t.TempDir()
	invalid = record(root, "invalid.json", "scratch-a-0", shapeRecallInvalid, "2026-12-01T20:30:00Z", 2)
	sum, _ = runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + invalid, "-recall", "copy-aprime-2=" + record(root, "noproof.json", "scratch-a-2", shapeRecallControlNeverFalls, "2026-12-08T20:30:00Z", 0)},
		aOn(testDump1, "copy-aprime"), b, aOn(testDump2, "copy-aprime-2"))
	if len(sum.CopiesStopped) != 1 || sum.CopiesStopped[0].Copy != "copy-aprime-2" || len(sum.CopiesHeldCheck) != 2 {
		t.Fatalf("copies_stopped %+v, copies_held_check %+v, want copy-aprime-2's runs stopped and both dumps' runs held", sum.CopiesStopped, sum.CopiesHeldCheck)
	}
	// The check run again on dump 1 passed; its later record, given first, replaces the invalid one.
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
	// The dry run's checks on the seed: a's copy left none, b's was invalid.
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
	args := append([]string{"-out", filepath.Join(t.TempDir(), "out"), "-recall-not-gating", "-host-lost", testCopy + "@" + testDump1}, runArgs(t, t.TempDir(), runs[:1])...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "-recall-not-gating") {
		t.Fatalf("err = %v, want -host-lost refused beside -recall-not-gating", err)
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
	// On dump 1 the check exited 3 naming one of the campaign's inputs; on dump 2 it missed.
	root := t.TempDir()
	fault := write(root, "fault.json", `"instance": "scratch-a-0", "ended_at": "2026-12-01T20:30:00Z", "exit_status": 3, "outcome": "no_result", "fault": "campaign_input"`)
	sum, _ := runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + fault, "-recall", "copy-aprime-2=" + write(root, "miss.json", missOn2)}, runs...)
	if a := shapeNamed(t, sum, "a"); len(sum.CopiesHeldCheck) != 1 || sum.CopiesHeldCheck[0].Copy != "copy-aprime" || !strings.Contains(sum.CopiesHeldCheck[0].Reason, "campaign's inputs") ||
		a.Runs[0].NextDump || a.Runs[0].Pending == "" || len(sum.CopiesStopped) != 0 {
		t.Fatalf("copies_held_check %+v, a's dump-1 run next_dump=%v pending=%q, copies_stopped %+v, want copy-aprime's runs held for the architect, nothing moved, and no stop: the fault is the campaign's",
			sum.CopiesHeldCheck, a.Runs[0].NextDump, a.Runs[0].Pending, sum.CopiesStopped)
	}
	// On dump 1 the check's no_proof was ruled a pass by its owner; on dump 2 it missed.
	root = t.TempDir()
	ruled := write(root, "ruled.json", `"instance": "scratch-a-0", "ended_at": "2026-12-01T20:30:00Z", "exit_status": 0, "outcome": "pass", "verdict": "no_proof", "decided_by": "ruling-a"`)
	sum, _ = runShapesReportIn(t, root, []string{"-recall", "copy-aprime=" + ruled, "-recall", "copy-aprime-2=" + write(root, "miss.json", missOn2)}, runs...)
	i := slices.IndexFunc(sum.Recalls, func(r shapeRecall) bool { return r.Copy == "copy-aprime" })
	if a := shapeNamed(t, sum, "a"); len(sum.CopiesHeldCheck) != 0 || len(sum.CopiesStopped) != 0 || a.Runs[0].Pending != "" || a.CountedPasses != 1 || i < 0 || sum.Recalls[i].DecidedBy != "ruling-a" {
		t.Fatalf("copies_held_check %+v, copies_stopped %+v, a's dump-1 run pending %q, counted passes %d, want the ruled no_proof a pass posted with its ruling, holding nothing and stopping nothing",
			sum.CopiesHeldCheck, sum.CopiesStopped, a.Runs[0].Pending, a.CountedPasses)
	}
	root = t.TempDir()
	unruled := write(root, "unruled.json", `"instance": "scratch-a-0", "ended_at": "2026-12-01T20:30:00Z", "exit_status": 0, "outcome": "pass", "verdict": "no_proof"`)
	args := append([]string{"-out", filepath.Join(root, "out"), "-recall", "copy-aprime=" + unruled}, runArgs(t, root, runs[:1])...)
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "decided_by") {
		t.Fatalf("err = %v, want a no_proof pass with no ruling refused, naming decided_by", err)
	}
}

func TestShapesReportPassesOverADumpWhoseRecallCheckCountsTowardNoStop(t *testing.T) {
	missOn := func(dump, copyID string) testRun {
		return withRecall(on(shared("a", 3000, passingLines()), dump, copyID, "first", 1), recallMissed)
	}
	b := on(shared("b", 3500, passingLines()), testDump1, "copy-b", "first", 1)
	waitsOn2 := withRecall(on(shared("a", 3000, passingLines()), testDump2, "copy-2", "first", 1), recallNone)
	for _, c := range []struct{ fault, outcome, pending string }{
		{"campaign_input", "no_result", "held:"}, {"awaiting_dry_run", "no_result", "pending:"}, {"awaiting_dry_run", "invalid", "pending:"},
	} {
		// A miss on dump 1, a check on dump 2 whose fault counts toward no stop, a miss on dump 3.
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

// writeRecallForm writes a recall record of the form before outcome, exit_status and passed alone,
// and returns its path.
func writeRecallForm(t *testing.T, root string) string {
	t.Helper()
	path := filepath.Join(root, "recall-old.json")
	if err := os.WriteFile(path, []byte(`{"instance": "scratch-a-0", "server_commit": "`+testCommit+`", "exit_status": 0, "passed": true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestShapesReportGivesTheSecondRunToTheCheapestPassWithAVerdictAndALaterPassItsOwn(t *testing.T) {
	// b passed its first run; a, the cheaper, waits on its A' copy's recall check.
	pendingA := withRecall(on(shared("a", 3000, passingLines()), testDump1, "copy-aprime", "first", 1), recallNone)
	b := on(shared("b", 3500, passingLines()), testDump1, testCopy, "first", 1)
	if sum, _ := runShapesReportOn(t, pendingA, b); !slices.Equal(sum.SecondRuns, []string{"b"}) || !slices.Contains(sum.Pending, "a") {
		t.Fatalf("second_runs=%v pending=%v, want b's second run: a, waiting on its check, holds none back", sum.SecondRuns, sum.Pending)
	}
	alone := func(name string, regional float64, lines []measure, dump, copyID, kind string, wave int) testRun {
		r := on(testRun{shape: name, c: shapeAlone, regional: regional, measures: lines}, dump, copyID, kind, wave)
		if strings.HasPrefix(copyID, "copy-aprime") {
			r.layout = layoutAPrime
		}
		return r
	}
	// n4-48 passed its first run on dump 1, and n4-48-inrow, at its price, was late there.
	n448 := alone("n4-48", 7600, passingLines(), testDump1, testCopy, "first", 1)
	n448Second := alone("n4-48", 7600, passingLines(), testDump1, testCopy, "second", 2)
	inrowLate := late(alone("n4-48-inrow", 7600, nil, testDump1, "copy-aprime", "first", 1))
	sum, _ := runShapesReportOn(t, n448, inrowLate)
	if !slices.Equal(sum.SecondRuns, []string{"n4-48"}) || !slices.Equal(owedNextDump(sum), []string{"n4-48-inrow:first"}) {
		t.Fatalf("second_runs=%v next_dump=%v, want n4-48's second run and n4-48-inrow's first owed to the next dump", sum.SecondRuns, owedNextDump(sum))
	}
	// n4-48-inrow passes on dump 2, after n4-48's second run was given: it gets its own.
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
	// e passed twice below n4-48's price: neither n4-48 nor n4-48-inrow, whose pass came later,
	// gets a second run, both dearer than e.
	cheap := []testRun{alone("e", 7000, passingLines(), testDump1, testCopy, "first", 1), alone("e", 7000, passingLines(), testDump1, testCopy, "second", 2)}
	if sum, _ := runShapesReportOn(t, append(cheap, n448, inrowLate, inrow)...); len(sum.SecondRuns) != 0 {
		t.Fatalf("second_runs = %v, want none: e, with two passing runs, costs less than n4-48 and n4-48-inrow", sum.SecondRuns)
	}
	// c, of the A' copy at b's price, waited on its check, which a later wave's run of that copy
	// hosted, so its verdict came after b's second run was given.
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
	// a, the cheaper, passed its first run, then two runs in a row were void: it is stopped.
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
	// Wave 2 runs each case's second run beside its two controls; the alone case's are all in time.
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
	// b's runs are given first, before those of a, the cheaper.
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
	// The A' copy was not ready in time for n4-48-inrow's second run on dumps 2 and 3: on dump 2 a
	// place was free when the copy came, on dump 3 every place was taken till later.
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
	// The A' copy was not ready in time for n4-48-inrow's planned run on dumps 2 and 3, so it was
	// held, and ruled first; on dumps 4 and 5 its copy was late again.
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
	// n4-48-inrow's A' copy fell below its graphs' growth floor, so it made no clone and the shape
	// never ran; every other alone shape failed.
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
	if err := runShapesReport([]string{"-out", t.TempDir(), "-run", "x:shared:/x", "-case-none", "both=spec"}); err == nil || !strings.Contains(err.Error(), "both") {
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
	// The prepared copy was ready 10 h after the snapshot, so n4-48's runs start by 34 h after it;
	// the plan gives each clone and patch 30 minutes and n4-48's prewarm an hour after the move.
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
	args := []string{"-out", filepath.Join(root, "out"), "-derived", writeDerive(t, root, testDump1, 2*time.Hour, "HYPERDISK_BALANCED", "n4-48"),
		"-run", writeTestRun(t, root, 0, on(shared("prod-32", 4060, passingLines()), testDump1, testCopy, "first", 1))}
	if err := runShapesReport(args); err == nil || !strings.Contains(err.Error(), "-derived") {
		t.Errorf("a move with no run of its shapes and no -prepared: err = %v, want it refused, naming -derived: nothing gives its runs' ready time", err)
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

func TestShapesReportPostsTheColdGraphsAndPrewarmLogOfTheStepThatWasVoidOrLate(t *testing.T) {
	line := func(at string) string {
		return `dispatch-0: {"time":"` + at + `","level":"INFO","msg":"` + prewarmStartMessage + `"}`
	}
	stepWarm := func(graph string) map[string]any {
		return map[string]any{"walkable_at": nil, "gave_up": "stalled", "graphs": []any{map[string]any{"graph": graph, "large": true, "walkable": false, "why": "stalled"}}}
	}
	// The measured step's plain files sit beside each later step's own.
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
	// a's and b's second runs were not made on dumps 2 and 3, late from their own steps: a's only
	// because its case's verdicts waited on a recall check that counts toward no hold (recall_wait),
	// b's not.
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

func TestShapesReportHoldsAShapeWhoseMoveDiedOnTwoDumpsInARow(t *testing.T) {
	// n4-48's Hyperdisk copy died before n4-48's planned clone on dumps 2 and 3: the move is part of
	// its runs' start, so each is late from its own steps, and n4-48 is held.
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

// lineAt is a gated line of value v against limit, passing at or under it.
func lineAt(id string, v, limit float64) measure {
	state := measureFail
	if v <= limit {
		state = measurePass
	}
	return measure{ID: id, Value: &v, Limit: &limit, Comparison: compareAtMost, Gated: true, State: state}
}

// readingLines are a run's stored lines at ten times: its database CPU's p95 and highest minute
// and its search family's p95 and p99 in seconds, against the spec's limits, with an ungated
// reading of the disk beside them.
func readingLines(cpuP95, cpuMax, searchP95, searchP99 float64) []measure {
	iops := 41000.0
	return []measure{
		gatedLine("load.rate_multiple", measurePass),
		lineAt(measureDBCPUP95, cpuP95, 0.65),
		lineAt(measureDBCPUMax, cpuMax, 0.85),
		lineAt("family.search.read.p95", searchP95, 1),
		lineAt("family.search.read.p99", searchP99, 2.5),
		voidLine("void.embed.query.p95", measurePass),
		{ID: "db.disk.read_iops.max_1m", Value: &iops},
	}
}

// testDiskLimits are disk limits the shape table requires of every shape and ladder tier.
func testDiskLimits() map[string]any {
	return map[string]any{"read_limit_iops": 60000, "read_limit_mibps": 1200, "write_limit_iops": 15000, "write_limit_mibps": 800,
		"disk_limits_source": "https://docs.cloud.google.com/sql/docs/postgres/storage-options-overview"}
}

// specTableShapes are the spec's seven shapes as the campaign's shape table holds them: the shared
// case's prod-32, large-48 and shared-64, and the alone case's alone-32 and storage variants.
func specTableShapes() []map[string]any {
	shape := func(name, c, layout, copyFrom, tier, edition, disk string) map[string]any {
		s := map[string]any{"name": name, "case": c, "layout": layout, "copy": copyFrom, "tier": tier, "edition": edition,
			"disk_type": disk, "storage_gb": 6426, "scope": "graphs", "dispatch_env": map[string]string{}, "restarts": []string{"restart"}}
		maps.Copy(s, testDiskLimits())
		return s
	}
	hyperdisk := func(s map[string]any) map[string]any {
		s["iops"], s["throughput_mibps"] = 70000, 1200
		return s
	}
	n448 := hyperdisk(shape("n4-48", "alone", "A", "derived", "db-custom-N4-48-393216", "ENTERPRISE", "HYPERDISK_BALANCED"))
	n448["derive"] = map[string]any{"tier": "db-custom-N4-48-393216", "disk_type": "HYPERDISK_BALANCED", "iops": 70000, "throughput_mibps": 1200}
	ep32 := shape("ep-32-cache", "alone", "A", "prepared", "db-perf-optimized-N-32", "ENTERPRISE_PLUS", "PD_SSD")
	ep32["data_cache_gb"], ep32["scope"] = 1500, "rerank"
	return []map[string]any{
		shape("prod-32", "shared", "A", "prepared", "db-custom-32-212992", "ENTERPRISE", "PD_SSD"),
		shape("large-48", "shared", "A", "prepared", "db-custom-48-319488", "ENTERPRISE", "PD_SSD"),
		shape("shared-64", "shared", "A", "prepared", "db-custom-64-425984", "ENTERPRISE", "PD_SSD"),
		shape("alone-32", "alone", "A", "prepared", "db-custom-32-212992", "ENTERPRISE", "PD_SSD"),
		n448,
		hyperdisk(shape("n4-48-inrow", "alone", "A'", "aprime", "db-custom-N4-48-393216", "ENTERPRISE", "HYPERDISK_BALANCED")),
		ep32,
	}
}

// specLadders are the spec's ladders of production's series, one for each case.
var specLadders = map[shapeCase][]string{shapeShared: {"db-custom-96-638976"}, shapeAlone: {"db-custom-64-425984", "db-custom-96-638976"}}

// writeTable writes the shape table of shapes and ladders, and returns its path.
func writeTable(t *testing.T, root string, ladders map[shapeCase][]string, shapes []map[string]any) string {
	t.Helper()
	path := filepath.Join(root, "table.json")
	ladderLimits := map[string]any{}
	for _, ladder := range ladders {
		for _, tier := range ladder {
			ladderLimits[tier] = testDiskLimits()
		}
	}
	b, err := json.Marshal(map[string]any{"shapes": shapes, "ladders": ladders, "ladder_disk_limits": ladderLimits,
		"fleet": map[string]any{"name": "standard", "args": []string{}, "places": 6, "larger": map[string]any{"name": "larger", "args": []string{}, "places": 3}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// instanceOf is the scratch tool's instance line of a clone set to the table's shape s.
func instanceOf(s map[string]any) map[string]any {
	inst := map[string]any{"tier": s["tier"], "edition": s["edition"], "dataDiskType": s["disk_type"], "dataDiskSizeGb": s["storage_gb"],
		"dataCacheEnabled": s["data_cache_gb"] != nil}
	if s["iops"] != nil {
		inst["dataDiskProvisionedIops"], inst["dataDiskProvisionedThroughput"] = s["iops"], s["throughput_mibps"]
	}
	return inst
}

// specRun is a run of the spec's shape name in its case and layout, its instance set as the table
// holds it.
func specRun(t *testing.T, name string, regional float64, lines []measure) testRun {
	t.Helper()
	i := slices.IndexFunc(specTableShapes(), func(s map[string]any) bool { return s["name"] == name })
	if i < 0 {
		t.Fatalf("the spec has no shape %s", name)
	}
	s := specTableShapes()[i]
	r := shared(name, regional, lines)
	r.instance, r.layout = instanceOf(s), s["layout"].(string)
	if s["case"] == string(shapeAlone) {
		r.c, r.neighbours = shapeAlone, false
	}
	return r
}

// ladderRun is case c's run of its ladder's tier, named as the campaign names it, its instance set
// as the case's first prepared PD-SSD shape's with that tier.
func ladderRun(t *testing.T, c shapeCase, tier string, regional float64, lines []measure) testRun {
	t.Helper()
	base := map[shapeCase]string{shapeShared: "prod-32", shapeAlone: "alone-32"}[c]
	r := specRun(t, base, regional, lines)
	vcpus, _ := tierVCPUs(tier)
	r.shape, r.kind, r.wave = ladderName(c, vcpus), "ladder", 2
	r.instance["tier"] = tier
	return r
}

// specFixedSet is the spec's seven shapes' stored runs on the prepared copy, the derived copy on
// Hyperdisk and the A′ copy. Shared: prod-32's CPU p95 fails within a tenth of its limit, large-48
// passes twice beside a run void for its neighbour load, shared-64 passes once. Alone: alone-32
// passes twice, ep-32-cache once, and n4-48 and n4-48-inrow are void for their instance and their
// dump's age. The prepared copy's recall check, which prod-32's run hosts, is prepared. The base's
// control answers search fast from its exact fallback, yet its own times fail the search limits.
func specFixedSet(t *testing.T, prepared string) []testRun {
	t.Helper()
	prod32 := specRun(t, "prod-32", 7176.50, readingLines(0.70, 0.80, 0.8, 2.0))
	prod32.recall = prepared
	neighbourShort := specRun(t, "large-48", 9204.14, readingLines(0.45, 0.60, 0.5, 1.2))
	neighbourShort.neighbour = &neighbourFile{ScheduleLowestMinuteShare: 0.90, ScheduleSentShare: 0.98}
	n448 := specRun(t, "n4-48", 11779.78, readingLines(0.40, 0.60, 0.5, 1.2))
	n448.instance["dataDiskProvisionedIops"] = 16000
	n448.copyID = "copy-hd"
	inrow := specRun(t, "n4-48-inrow", 11779.78, readingLines(0.40, 0.60, 0.5, 1.2))
	inrow.replayAfter = 25 * time.Hour
	inrow.copyID = "copy-aprime"
	return []testRun{prod32,
		specRun(t, "large-48", 9204.14, readingLines(0.45, 0.60, 0.5, 1.2)), neighbourShort,
		specRun(t, "large-48", 9204.14, readingLines(0.47, 0.62, 0.5, 1.2)),
		specRun(t, "shared-64", 11000, readingLines(0.35, 0.50, 0.5, 1.2)),
		specRun(t, "alone-32", 7176.50, readingLines(0.55, 0.70, 0.6, 1.5)),
		specRun(t, "alone-32", 7176.50, readingLines(0.58, 0.72, 0.6, 1.5)),
		specRun(t, "ep-32-cache", 9511.28, readingLines(0.40, 0.60, 0.5, 1.2)),
		n448, inrow,
		on(shared("base", 7176.50, readingLines(0.30, 0.45, 2.0, 3.0)), testDump1, testCopy, "control", 1),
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
	// shared-96 joins and passes its first run: the cheapest shape not failed whose first run passed,
	// it holds the case's second run.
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
	// late-start's copy was ready 25 h before its replay's warm-up began, in-time's 23 h, and the
	// judge's run.ready_to_start_hours says the same.
	cpuFails := withLine(passingLines(), gatedLine(measureDBCPUP95, measureFail))
	startedAfter := func(name string, ready time.Duration) testRun {
		r := shared(name, 3000, cpuFails)
		start := at(t, testDump1).Add(30 * time.Hour)
		r.files = map[string]any{shapeRecordFile: map[string]any{"copy_build_started_at": testDump1, "copy_ready_at": start.Add(-ready).Format(time.RFC3339),
			"run_started_at": start.Format(time.RFC3339)}}
		return r
	}
	sum, _ := runShapesReportOn(t, startedAfter("late-start", 25*time.Hour), startedAfter("in-time", 23*time.Hour))
	if r := shapeNamed(t, sum, "late-start").Runs[0]; !r.Void || r.VoidClass != voidRunStart {
		t.Fatalf("late-start: void=%v class=%q, want void: it started 25 h after its copy was ready", r.Void, r.VoidClass)
	}
	if s := shapeNamed(t, sum, "in-time"); s.Runs[0].Void || s.CountedFails != 1 {
		t.Fatalf("in-time: void=%v counted_fails=%d, want its CPU miss counted: it started 23 h after its copy was ready", s.Runs[0].Void, s.CountedFails)
	}
}

func TestShapesReportJudgesTheWindowOnTheJudgesLinesWhereShapeJsonAgrees(t *testing.T) {
	// Each run's copy was ready 2 h after the snapshot; shape.json and the judge give its start.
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
		// shape.json's start is 30 s past 24 h, the judge's 18 s short of it: 48 s apart, they agree.
		run("judge-in-time", 24*time.Hour+30*time.Second, lineAt(measureRunReadyToStart, (24*time.Hour-18*time.Second).Hours(), tenfoldBoundHours)),
		// shape.json records no start; the judge's is 25 h after the copy was ready.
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
	// A seed's run.json names the manifest's window end as its dump's snapshot, and the judge leaves
	// both lines unmeasured on a seed.
	const manifestEnd = "2026-10-01T00:00:00Z"
	seed := func(name string, start time.Duration) testRun {
		r := on(shared(name, 3000, passingLines()), manifestEnd, testCopy, "first", 1)
		r.measures = append(r.measures, gatedLine(measureRunReadyToStart, measureUnmeasured), gatedLine(measureCopySnapshotToBuild, measureUnmeasured))
		built := at(t, "2026-12-01T06:00:00Z")
		r.files = map[string]any{shapeRecordFile: map[string]any{"copy_source_kind": copySourceSeed, "copy_build_started_at": built.Format(time.RFC3339),
			"copy_ready_at": built.Add(4 * time.Hour).Format(time.RFC3339), "run_started_at": built.Add(4*time.Hour + start).Format(time.RFC3339)}}
		return r
	}
	sum, _ := runShapesReportOn(t, seed("in-time", 3*time.Hour), seed("started-late", 25*time.Hour))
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
	sum, _ := runShapesReportIn(t, root, []string{"-table", writeTable(t, root, specLadders, specTableShapes())},
		slow, specRun(t, "n4-48", 7000, passingLines()), rerank, specRun(t, "prod-32", 4060, passingLines()))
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
	// fell-short's load sent 0.99 of its hour's schedule but 0.94 of its lowest minute's; held's
	// lowest minute sent 0.96.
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

func TestShapesReportRefusesNeighbourFilesInFieldsTheirWritersDoNotWrite(t *testing.T) {
	for name, files := range map[string]map[string]any{
		shapeNeighbourFile:   {shapeNeighbourFile: map[string]any{"databases": []any{}, "sent_share": 1}},
		neighbourCPUFileName: {neighbourCPUFileName: map[string]any{"groups": []any{map[string]any{"name": "monitoring", "of_target": 1.0}}}},
	} {
		r := shared("a", 3000, passingLines())
		r.files = files
		root := t.TempDir()
		if err := runShapesReport([]string{"-out", filepath.Join(root, "out"), "-run", writeTestRun(t, root, 0, r)}); err == nil || !strings.Contains(err.Error(), name) {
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
		args := []string{"-out", filepath.Join(root, "out")}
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

func TestShapesReportHoldsARunsVerdictUntilItsCopysCheckOnItsDumpPassed(t *testing.T) {
	runs := []testRun{shared("a", 3000, passingLines()), shared("a", 3000, passingLines())}
	b := on(shared("b", 3500, passingLines()), testDump1, "copy-aprime", "first", 1)
	for name, c := range map[string]struct {
		more   func(root string) []string
		passes int
	}{
		"no check": {func(string) []string { return nil }, 0},
		"the copy's check on the next dump alone": {func(root string) []string {
			return []string{"-run", writeTestRun(t, root, 3, on(shared("a", 3000, passingLines()), testDump2, testCopy, "second", 1)),
				"-recall", testCopy + "=" + writeRecall(t, root, "scratch-a-3", testCommit, true)}
		}, 1},
	} {
		root := t.TempDir()
		args := []string{"-out", filepath.Join(root, "out"), "-run", writeTestRun(t, root, 0, runs[0]), "-run", writeTestRun(t, root, 1, runs[1]),
			"-run", writeTestRun(t, root, 2, b), "-recall", "copy-aprime=" + writeRecall(t, root, "scratch-b-2", testCommit, true)}
		args = append(args, c.more(root)...)
		if err := runShapesReport(args); err == nil {
			t.Fatalf("%s: a shape was named though a's copy's recall check on dump 1 is not in", name)
		}
		sum := readShapesSummary(t, filepath.Join(root, "out"))
		a := shapeNamed(t, sum, "a")
		if a.CountedPasses != c.passes || a.Runs[0].Pending == "" || a.Runs[1].Pending == "" || a.Runs[0].Void || !slices.Equal(sum.Pending, []string{"a"}) || slices.Contains(sum.Rerun, "a") {
			t.Fatalf("%s: a counted passes %d, pending %q, void %v, pending shapes %v, rerun %v, want a's dump-1 runs pending, neither counted nor void, a waiting on the check, and %d counted",
				name, a.CountedPasses, a.Runs[0].Pending, a.Runs[0].Void, sum.Pending, sum.Rerun, c.passes)
		}
		if s := shapeNamed(t, sum, "b"); s.CountedPasses != 1 {
			t.Fatalf("%s: b counted passes %d, want 1: its copy's check on its dump passed", name, s.CountedPasses)
		}
	}
	sum, err := runShapesReportOn(t, append(runs, b)...)
	if err != nil || sum.Named == nil || *sum.Named != "a" {
		t.Fatalf("named = %v, err %v, want a once its copy's check on its dump passed", sum.Named, err)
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
	// a's copy missed on dumps 1 and 2: its runs stop, and the campaign goes on.
	sum, _ := runShapesReportOn(t, missOn(testDump1, "copy-1"), b, missOn(testDump2, "copy-2"))
	if a := shapeNamed(t, sum, "a"); !stopped(sum, "copy-2") || sum.CampaignStopped != nil || a.Held || a.Stopped != "" || len(sum.NextDump) != 0 {
		t.Fatalf("copies_stopped %+v, campaign_stopped %v, a held %v stopped %q, next_dump %v, want copy-2's runs, a's, stopped, no shape stop and nothing owed",
			sum.CopiesStopped, sum.CampaignStopped, a.Held, a.Stopped, owedNextDump(sum))
	}
	// The prepared copy so stops the campaign.
	root := t.TempDir()
	prepared := []string{"-prepared", writePrepared(t, root, testDump1, "copy-1", 6*time.Hour), "-prepared", writePrepared(t, root, testDump2, "copy-2", 6*time.Hour)}
	if sum, _ := runShapesReportIn(t, root, prepared, missOn(testDump1, "copy-1"), b, missOn(testDump2, "copy-2")); sum.CampaignStopped == nil || !strings.Contains(*sum.CampaignStopped, "copy-2") {
		t.Fatalf("campaign_stopped = %v, want the prepared copy copy-2's stop to stop the campaign", sum.CampaignStopped)
	}
	// A miss on dump 1 and no result on dump 2 are two dumps in a row with no pass.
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
	// x's first run and its mean read the lower CPU p95, y's runs the lower highest.
	sum, err := runShapesReportOn(t,
		shared("x", 5000, readingLines(0.50, 0.70, 0.5, 1.2)), shared("x", 5000, readingLines(0.62, 0.70, 0.5, 1.2)),
		shared("y", 5000, readingLines(0.58, 0.70, 0.5, 1.2)), shared("y", 5000, readingLines(0.59, 0.70, 0.5, 1.2)))
	if err != nil || sum.Named == nil || *sum.Named != "y" {
		t.Fatalf("named = %v, err %v, want y: at one price its highest CPU p95, 0.59, is below x's 0.62", sum.Named, err)
	}
}

// A reader works the named shape out again from the posted table alone, shapes.json's and
// SHAPES.md's. Each posted part matters here: y's void run, counted, would give x the lower
// highest CPU p95; lone, priced without the neighbours' own instance, would be the cheaper case's
// shape; and x's first run and its mean read the lower CPU p95.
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

// shapesPost is what a reader reads of shapes-report's post: each case with its shapes and, where
// the post states them (decided), its named shape and that shape's price; and each shape with its
// case, its price for that case, the highest CPU p95 it posts, its state, whether its stop has a
// posted resolution, and its runs.
type shapesPost struct {
	cases  []postedCase
	shapes map[string]postedShape
}

type postedCase struct {
	name, named string
	shapes      []string
	price       *float64
	decided     bool
}

type postedShape struct {
	name, c, state string
	price          float64
	cpuP95         *float64
	resolved       bool
	runs           []postedRun
}

// stopped is whether the shape's posted state is a stop or a hold.
func (s postedShape) stopped() bool { return s.state == shapeStateStopped || s.state == shapeStateHeld }

// postedRun is one run of a shape as posted: whether it counted, whether it passed, and its CPU p95.
type postedRun struct {
	dir             string
	counted, passes bool
	cpuP95          *float64
}

// workOut is the named shape the spec's rule names from p alone: each case takes its shapes by
// price and then the lower highest CPU p95 of their counted runs, passes over each with a failing
// counted run or a resolved stop, waits for the architect at a stop or hold with none, and names
// the first that has at least two passing counted runs; the named shape is the cheaper of the
// cases' named shapes, on the same tie-break. It holds each shape's posted highest CPU p95 to its
// counted runs' and its state to their verdicts, and each decided case's named shape and price to
// the work.
func (p shapesPost) workOut(t *testing.T, from string) string {
	t.Helper()
	show := func(v *float64) string {
		if v == nil {
			return "none"
		}
		return fmt.Sprint(*v)
	}
	order := func(a, b postedShape) int {
		cpu := func(s postedShape) float64 {
			if s.cpuP95 == nil {
				return math.Inf(1)
			}
			return *s.cpuP95
		}
		return cmp.Or(cmp.Compare(a.price, b.price), cmp.Compare(cpu(a), cpu(b)))
	}
	listed := 0
	var named []postedShape
	for _, c := range p.cases {
		var shapes []postedShape
		passes, fails := map[string]int{}, map[string]int{}
		for _, name := range c.shapes {
			s, ok := p.shapes[name]
			if !ok || s.c != c.name {
				t.Fatalf("%s: the %s case lists %s, which it posts as no shape of that case", from, c.name, name)
			}
			var highest *float64
			for _, r := range s.runs {
				switch {
				case !r.counted:
					continue
				case r.passes:
					passes[name]++
				default:
					fails[name]++
				}
				if r.cpuP95 != nil && (highest == nil || *r.cpuP95 > *highest) {
					highest = r.cpuP95
				}
			}
			if show(highest) != show(s.cpuP95) {
				t.Errorf("%s: %s posts %s as its highest CPU p95, and its counted runs' highest is %s", from, name, show(s.cpuP95), show(highest))
			}
			want := ""
			switch {
			case s.stopped():
			case fails[name] > 0:
				want = shapeStateFailed
			case passes[name] >= shapePassingRuns:
				want = shapeStatePassed
			}
			if s.state == "" || want != "" && s.state != want {
				t.Errorf("%s: %s posts the state %q, and its counted runs (%d passing, %d failing) make it %s", from, name, s.state, passes[name], fails[name], cmp.Or(want, "neither failed nor passed"))
			}
			shapes = append(shapes, s)
		}
		listed += len(shapes)
		slices.SortStableFunc(shapes, order)
		work := ""
		for _, s := range shapes {
			if s.stopped() && !s.resolved {
				break
			}
			if fails[s.name] > 0 || s.stopped() {
				continue
			}
			if passes[s.name] >= shapePassingRuns {
				work = s.name
				named = append(named, s)
			}
			break
		}
		if !c.decided {
			continue
		}
		if work != c.named {
			t.Errorf("%s: the %s case posts %q as its named shape, and its posted shapes work out %q", from, c.name, c.named, work)
		}
		if price := p.shapes[work].price; work != "" && show(c.price) != show(&price) {
			t.Errorf("%s: the %s case posts its price as %s, and its named shape %s costs %v", from, c.name, show(c.price), work, price)
		}
	}
	if listed != len(p.shapes) {
		t.Errorf("%s: the cases list %d shapes, and it posts %d", from, listed, len(p.shapes))
	}
	if len(named) < len(p.cases) {
		return ""
	}
	slices.SortStableFunc(named, order)
	return named[0].name
}

// postedInJSON reads the post out of shapes.json by its fields' names, failing on each it lacks.
func postedInJSON(t *testing.T, b []byte) shapesPost {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	field := func(m map[string]any, key, of string) any {
		t.Helper()
		v, ok := m[key]
		if !ok {
			t.Fatalf("%s posts no %s of %s", shapesReportFile, key, of)
		}
		return v
	}
	objects := func(v any) []map[string]any {
		list, _ := v.([]any)
		out := make([]map[string]any, len(list))
		for i, o := range list {
			out[i] = o.(map[string]any)
		}
		return out
	}
	number := func(v any) *float64 {
		if v == nil {
			return nil
		}
		f := v.(float64)
		return &f
	}
	post := shapesPost{shapes: map[string]postedShape{}}
	for _, c := range objects(field(doc, "cases", "the summary")) {
		name := field(c, "case", "a case").(string)
		pc := postedCase{name: name, price: number(field(c, "price_regional_usd_month", "the "+name+" case")), decided: true}
		if n := field(c, "named", "the "+name+" case"); n != nil {
			pc.named = n.(string)
		}
		shapes, _ := field(c, "shapes", "the "+name+" case").([]any)
		for _, s := range shapes {
			pc.shapes = append(pc.shapes, s.(string))
		}
		post.cases = append(post.cases, pc)
	}
	for _, s := range objects(field(doc, "shapes", "the summary")) {
		name := field(s, "name", "a shape").(string)
		resolution, _ := s["stop_resolution"].(string)
		ps := postedShape{name: name, c: field(s, "case", name).(string), state: field(s, "state", name).(string), price: *number(field(s, "price_regional_usd_month", name)),
			cpuP95: number(field(s, "cpu_p95", name)), resolved: resolution != ""}
		for _, r := range objects(field(s, "runs", name)) {
			dir := field(r, "dir", "a run of "+name).(string)
			pr := postedRun{dir: dir, counted: field(r, "counted", "run "+dir).(bool), passes: field(r, "passes", "run "+dir).(bool)}
			for _, l := range objects(field(r, "lines", "run "+dir)) {
				if field(l, "id", "a line of run "+dir) == measureDBCPUP95 {
					pr.cpuP95 = number(field(l, "value", measureDBCPUP95+" of run "+dir))
				}
			}
			ps.runs = append(ps.runs, pr)
		}
		post.shapes[name] = ps
	}
	return post
}

// postedInMarkdown reads the post out of SHAPES.md's tables by their columns' names: the cases',
// the shapes', the runs' and the lines'.
func postedInMarkdown(t *testing.T, md string) shapesPost {
	t.Helper()
	post := shapesPost{shapes: map[string]postedShape{}}
	for _, c := range markdownRows(t, md, "Case", "Shapes") {
		pc := postedCase{name: markdownCell(t, c, "Case"), shapes: strings.Split(markdownCell(t, c, "Shapes"), ", "), price: markdownNumber(t, markdownCell(t, c, "Regional $/month")), decided: true}
		if named := markdownCell(t, c, "Named"); named != "-" {
			pc.named = named
		}
		post.cases = append(post.cases, pc)
	}
	cpu := map[string]*float64{}
	for _, l := range markdownRows(t, md, "Shape", "Run", "Line", "Value", "Limit", "State") {
		if markdownCell(t, l, "Line") == measureDBCPUP95 {
			cpu[markdownCell(t, l, "Run")] = markdownNumber(t, markdownCell(t, l, "Value"))
		}
	}
	for _, row := range markdownRows(t, md, "Shape", "Case") {
		s := postedShapeRow(t, row)
		post.shapes[s.name] = s
	}
	for _, r := range markdownRows(t, md, "Shape", "Run", "Copy") {
		s := post.shapes[markdownCell(t, r, "Shape")]
		dir := markdownCell(t, r, "Run")
		s.runs = append(s.runs, postedRun{dir: dir, counted: markdownCell(t, r, "Counted") == "yes", passes: markdownCell(t, r, "Passes") == "yes", cpuP95: cpu[dir]})
		post.shapes[s.name] = s
	}
	return post
}

// postedInShapeRows reads the post out of SHAPES.md's rows of the shapes alone: each row's case,
// price, highest CPU p95, state, resolution and counted runs, each run as "DIR: pass|fail, CPU p95
// V". The cases are the rows' cases, which state no named shape.
func postedInShapeRows(t *testing.T, md string) shapesPost {
	t.Helper()
	post := shapesPost{shapes: map[string]postedShape{}}
	for _, row := range markdownRows(t, md, "Shape", "Case") {
		s := postedShapeRow(t, row)
		if counted := markdownCell(t, row, "Counted runs"); counted != "-" {
			for _, run := range strings.Split(counted, "; ") {
				dir, rest, _ := strings.Cut(run, ": ")
				verdict, cpu, ok := strings.Cut(rest, ", CPU p95 ")
				if !ok || verdict != "pass" && verdict != "fail" {
					t.Fatalf("%s posts the counted run %q of %s with no verdict and CPU p95", shapesReportMarkdownFile, run, s.name)
				}
				s.runs = append(s.runs, postedRun{dir: dir, counted: true, passes: verdict == "pass", cpuP95: markdownNumber(t, cpu)})
			}
		}
		post.shapes[s.name] = s
		i := slices.IndexFunc(post.cases, func(c postedCase) bool { return c.name == s.c })
		if i < 0 {
			post.cases, i = append(post.cases, postedCase{name: s.c}), len(post.cases)
		}
		post.cases[i].shapes = append(post.cases[i].shapes, s.name)
	}
	return post
}

// postedShapeRow is a shape's row of SHAPES.md, without its runs: its case, regional price, highest
// CPU p95 of its counted runs, state and whether its stop has a posted resolution.
func postedShapeRow(t *testing.T, row map[string]string) postedShape {
	t.Helper()
	s := postedShape{name: markdownCell(t, row, "Shape"), c: markdownCell(t, row, "Case"), state: markdownCell(t, row, "State"),
		cpuP95: markdownNumber(t, markdownCell(t, row, "Highest CPU p95 of counted runs")), resolved: markdownCell(t, row, "Resolution") != "-"}
	if price := markdownNumber(t, markdownCell(t, row, "Regional $/month")); price != nil {
		s.price = *price
	}
	return s
}

// markdownCell is row's cell in column, failing where the table has no such column.
func markdownCell(t *testing.T, row map[string]string, column string) string {
	t.Helper()
	v, ok := row[column]
	if !ok {
		t.Fatalf("%s posts no column %s in its table of %v", shapesReportMarkdownFile, column, slices.Sorted(maps.Keys(row)))
	}
	return v
}

// markdownNumber is a cell's number, nil for "-".
func markdownNumber(t *testing.T, text string) *float64 {
	t.Helper()
	if text == "-" {
		return nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		t.Fatalf("%s posts %q where a number goes", shapesReportMarkdownFile, text)
	}
	return &f
}

// markdownRows are the rows of md's table whose columns start with first, each row by its
// table's column names.
func markdownRows(t *testing.T, md string, first ...string) []map[string]string {
	t.Helper()
	cells := func(line string) []string {
		parts := strings.Split(strings.Trim(line, "|"), "|")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return parts
	}
	lines := strings.Split(md, "\n")
	for i, line := range lines {
		header := cells(line)
		if !strings.HasPrefix(line, "|") || len(header) < len(first) || !slices.Equal(header[:len(first)], first) {
			continue
		}
		var rows []map[string]string
		for _, row := range lines[i+2:] {
			if !strings.HasPrefix(row, "|") {
				break
			}
			r := map[string]string{}
			for j, c := range cells(row) {
				if j < len(header) {
					r[header[j]] = c
				}
			}
			rows = append(rows, r)
		}
		return rows
	}
	t.Fatalf("%s holds no table whose columns start %s", shapesReportMarkdownFile, strings.Join(first, ", "))
	return nil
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

// withRecall is r hosting its copy's recall check on its dump, as recall says.
func withRecall(r testRun, recall string) testRun {
	r.recall = recall
	return r
}

// readShapesSummary reads the shapes.json written to out.
func readShapesSummary(t *testing.T, out string) shapesSummary {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, shapesReportFile))
	if err != nil {
		t.Fatal(err)
	}
	var sum shapesSummary
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	return sum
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
		neighbourCPUFileName: neighbourCPUFile{Groups: []neighbourCPUGroup{{Name: "monitoring", CPUHourOfTarget: 1.04, CPUHourWithin: true,
			CPUP95Minute: 17, CPUP95MinuteAt: p95At, CPUP95ReplayedAt: p95At.Add(-7 * 24 * time.Hour), CPUP95OfTarget: 0.97,
			CPUPeakMinute: 42, CPUPeakMinuteAt: peakAt, CPUPeakReplayedAt: peakAt.Add(-7 * 24 * time.Hour), CPUPeakOfTarget: 1.08, CPUPeakWithin: true,
			BlocksHourOfTarget: 1.02, BlocksHourWithin: true}}},
		"prewarm-restart.json": map[string]any{"restart_to_ready_s": 45, "ready_to_back_within_limit_s": back, "graphs_still_cold": []any{map[string]any{"graph": "g"}}},
		"prewarm-stop-2.json":  map[string]any{"restart_to_ready_s": 90, "ready_to_back_within_limit_s": nil, "graphs_still_cold": []any{}},
		"prewarm-rate.json":    map[string]any{"took_s": 900},
		// Each step's arm record and rate file sit beside its report, and are no step of their own.
		"prewarm-arm-restart.json":  map[string]any{"kind": "restart", "graphs_walkable_wait_s": 30, "graphs_walkable_exit": 0},
		"prewarm-rate-restart.json": map[string]any{"took_s": 600},
	}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, r)
	run := shapeNamed(t, sum, "a").Runs[0]
	if len(run.Neighbour) != 1 {
		t.Fatalf("neighbour = %+v, want the monitoring group", run.Neighbour)
	}
	if n := run.Neighbour[0]; n.Group != "monitoring" || n.CPUHourOfTarget != 1.04 || n.CPUP95OfTarget != 0.97 || !n.CPUP95MinuteAt.Equal(p95At) ||
		n.CPUPeakOfTarget != 1.08 || !n.CPUPeakMinuteAt.Equal(peakAt) || n.BlocksHourOfTarget != 1.02 || n.CPUP95Within || !n.CPUPeakWithin || !n.BlocksHourWithin {
		t.Fatalf("neighbour = %+v, want the monitoring group at 1.04 of its CPU target over the hour, 0.97 in the target's p95 minute at %s (short of it), 1.08 in its highest at %s, its blocks at 1.02",
			n, p95At, peakAt)
	}
	md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{p95At.Format(time.RFC3339), peakAt.Format(time.RFC3339), "0.97", "1.08"} {
		if !strings.Contains(string(md), v) {
			t.Errorf("%s does not post %s, a reading of the neighbour load's p95 or highest minute:\n%s", shapesReportMarkdownFile, v, md)
		}
	}
	if len(run.Prewarm) != 2 || run.Prewarm[0].Step != "restart" || run.Prewarm[0].RestartToReadyS != 45 ||
		run.Prewarm[0].ReadyToBackWithinLimitS == nil || *run.Prewarm[0].ReadyToBackWithinLimitS != back || run.Prewarm[0].GraphsStillCold != 1 ||
		run.Prewarm[1].Step != "stop-2" || run.Prewarm[1].RestartToReadyS != 90 {
		t.Fatalf("prewarm = %+v, want the restart step (ready 45 s after it, back within the limit 240 s later, one graph still cold) and stop-2, and no arm record or rate file", run.Prewarm)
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
		err := runShapesReport(append([]string{"-out", out, "-alone-extra", writeAloneExtra(t, root), "-recall", testCopy + "=" + recall}, runs...))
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
}

func TestShapesReportJudgesTheBasesControlWithoutWaitingForTheRecallCheck(t *testing.T) {
	sum, _ := runShapesReportOn(t,
		withRecall(on(shared("a", 3000, passingLines()), testDump1, testCopy, "first", 1), recallNone),
		on(shared("delay", 4060, passingLines()), testDump1, testCopy, "control-delay", 1),
		on(shared("base", 4060, passingLines()), testDump1, testCopy, "control", 1),
	)
	controls := map[string]shapeControl{}
	for _, c := range sum.Controls {
		controls[c.Name] = c
	}
	if base := controls["base"]; base.Pending != "" || base.Void || !base.Passes {
		t.Fatalf("the base's control: pending %q, void %v, passes %v, want its verdict, a pass, though its copy's recall check is not in: it runs main's build", base.Pending, base.Void, base.Passes)
	}
	if controls["delay"].Pending == "" || shapeNamed(t, sum, "a").Runs[0].Pending == "" {
		t.Fatalf("the head's control pending %q, a's run pending %q, want both waiting on the recall check", controls["delay"].Pending, shapeNamed(t, sum, "a").Runs[0].Pending)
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

func TestShapesReportMovesTheRunsOfAVoidCopyAndOfACopyThatDiedWithNoStopOrHold(t *testing.T) {
	// a's copy began its build 25 h after the snapshot on dumps 1 and 2; the prepared copy of dump
	// 2 died before b's planned clone; c could not start on dumps 1 and 2 for want of a place; dump
	// 1's prepared copy was frozen 25 h after its snapshot, which stops no campaign.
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
