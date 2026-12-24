package main

import (
	"cmp"
	"encoding/json"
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

// scheduleMinute is source minute n of the peak hour as the replay ran it: offered requests, of
// which it sent sent and dropped the rest.
func scheduleMinute(n int, offered, sent int64) mixScheduleMinute {
	return mixScheduleMinute{Minute: n, At: time.Date(2026, 12, 1, 16, n, 0, 0, time.UTC), Factor: 1.25, Seconds: 60,
		Offered: offered, Dropped: offered - sent, Sent: sent}
}

// withSchedule is r holding its measured replay's summary.json, whose mix of hash mixSHA ran the
// peak hour's schedule from the first of minutes on; with no minutes, the mix wrote no schedule.
func withSchedule(r testRun, mixSHA string, minutes ...mixScheduleMinute) testRun {
	mix := &mixRecord{MixSHA256: mixSHA, CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 10, SessionMultiple: 10}
	if len(minutes) > 0 {
		mix.Schedule = &mixScheduleRecord{Name: "peak-hour.json", SHA256: "5c4ed01e", Hour: time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC),
			StartMinute: minutes[0].Minute, BusiestMinute: minutes[0].Minute, BusiestCount: minutes[0].Offered, BusiestFactor: minutes[0].Factor, Minutes: minutes}
	}
	files := map[string]any{summaryFileName: summary{Mix: mix}}
	maps.Copy(files, r.files)
	r.files = files
	return r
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

// shapesPost is what a reader reads of shapes-report's post: each case with its shapes and, where
// the post states them (decided), its named shape and that shape's price; and each shape with its
// case, its price for that case, the highest CPU p95 it posts, its state, whether its stop has a
// posted resolution, and its runs.
type shapesPost struct {
	cases  []postedCase
	shapes map[string]postedShape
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
