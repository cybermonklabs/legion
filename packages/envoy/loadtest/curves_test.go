package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var curveWinStart = time.Date(2026, 10, 28, 14, 0, 0, 0, time.UTC)

func curveFixture(t *testing.T, root, name string, sum summary, cg *cgroupFile, reasons ...stepFailedReason) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sum.Config.Step = name
	end := curveWinStart.Add(time.Duration(sum.Config.DurationS * float64(time.Second)))
	files := map[string]any{"summary.json": sum, "meta.json": metaFile{Step: name, WindowStart: curveWinStart, WindowEnd: end}}
	if cg != nil {
		files["cgroup.json"] = cg
	}
	if len(reasons) > 0 {
		files["step-failed.json"] = map[string]any{"reasons": reasons}
	}
	for file, v := range files {
		writeFixtureJSON(t, filepath.Join(dir, file), v)
	}
	return dir
}

func withCopyMeta(t *testing.T, dir, phase string, readsOnly bool, pgCPUs string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m metaFile
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	m.Copy = json.RawMessage(fmt.Sprintf(`{"namespace":"loadtest","phase":%q,"reads_only":%t,"postgres":{"tier":"db-custom-%s","cpu":%q}}`,
		phase, readsOnly, pgCPUs, pgCPUs))
	writeFixtureJSON(t, filepath.Join(dir, "meta.json"), m)
	return dir
}

func withCopyMetaNoPhase(t *testing.T, dir, pgCPUs string) string {
	t.Helper()
	var m metaFile
	if err := json.Unmarshal([]byte(readText(t, filepath.Join(dir, "meta.json"))), &m); err != nil {
		t.Fatal(err)
	}
	m.Copy = json.RawMessage(fmt.Sprintf(`{"namespace":"loadtest","postgres":{"tier":"db-custom-%s","cpu":%q}}`, pgCPUs, pgCPUs))
	writeFixtureJSON(t, filepath.Join(dir, "meta.json"), m)
	return dir
}

func goodSummary(f float64) summary {
	const dur = 600.0
	ev, req := 4*f, 60*f
	sent := int(req * dur)
	committed := int(ev * dur)
	return summary{
		Config: summaryConfig{LoopFactor: f, EventsPerS: ev, RequestsPerS: req, DurationS: dur},
		Events: eventsSummary{
			Offered: committed, OfferedPerS: ev, Committed: committed, CommittedPerS: ev,
			DeliveryMsFromArrival: stat{N: committed * 4, P50: 40, P90: 90, P99: 180, Max: 400},
			DeliveryMsFromCommit:  stat{N: committed * 4, P50: 20, P90: 50, P99: 120, Max: 300},
			IssueTopicReceipts:    committed * 4, ExpectedIssueTopicReceipts: committed * 4,
		},
		Requests: requestsSummary{TargetPerS: req, Sent: sent, SentPerS: req, OK2xx: sent, LatencyMs: stat{N: sent, P50: 12, P99: 80, Max: 300}},
		Resources: &resourcesSummary{
			PoolAcquireGoroutines: stat{N: 120},
			HeapLiveMiB:           stat{N: 40, P50: 300, Max: 420},
			PGConnsTotal:          stat{N: 120, P50: 20, Max: 34},
			PGConnsByState: map[string]stat{
				"active|":      {N: 120, P50: 3, Max: 9},
				"active|Lock":  {N: 120, P50: 1, Max: 4},
				"idle|Client":  {N: 120, P50: 15, Max: 25},
				"idle in tx|x": {N: 120, P50: 1, Max: 2},
			},
		},
		CommitOrderLock: lockSummary{Samples: 25000, Waiters: stat{N: 25000, P50: 1, Max: 6}, HeldFraction: 0.12},
	}
}

func collapsed(f float64) summary {
	s := goodSummary(f)
	s.Events.CommittedPerS = s.Events.OfferedPerS / 10
	s.Events.Committed = s.Events.Offered / 10
	return s
}

func fixtureCgroup(dispatchCores float64) *cgroupFile {
	role := func(cores, limit float64) cgroupRole {
		peak, ws, wsMax := cores*1.5, float64(3<<30), int64(4<<30)
		return cgroupRole{CoresMean: &cores, CoresPeak5s: &peak, LimitCores: &limit, WorkingSetBytesMean: &ws, WorkingSetBytesMax: &wsMax}
	}
	return &cgroupFile{WindowS: 600, Roles: map[string]cgroupRole{
		"dispatch": role(dispatchCores, 16), "postgres": role(2, 16), "listener": role(0.1, 0.5), "dispatch-listener": role(0.2, 0.5),
		"nats-0": role(0.2, 2), "nats-1": role(0.25, 2), "nats-2": role(0.2, 2), "runner": role(1, 8), "pprof": role(0.001, 0.05),
	}}
}

func curves(t *testing.T, dirs ...string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "curves")
	if err := runCurves(append([]string{"-out", out}, dirs...)); err != nil {
		t.Fatalf("curves: %v", err)
	}
	return out
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func curvesCSV(t *testing.T, out string) ([]string, map[string]map[string]string) {
	t.Helper()
	f, err := os.Open(filepath.Join(out, "curves.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	byStep := map[string]map[string]string{}
	for _, row := range rows[1:] {
		cells := map[string]string{}
		for i, h := range rows[0] {
			cells[h] = row[i]
		}
		order = append(order, row[0])
		byStep[row[0]] = cells
	}
	return order, byStep
}

func inspectCurve(t *testing.T, series *curveSeries, dir string) *curveStep {
	t.Helper()
	step, err := readCurveStep(series, dir)
	if err != nil {
		t.Fatal(err)
	}
	return step
}

func checkOneKnee(t *testing.T, steps []*curveStep, wantPass, wantFail *curveStep) {
	t.Helper()
	knees := findKnees(steps)
	if len(knees) != 1 || knees[0].pass != wantPass || knees[0].fail != wantFail {
		t.Errorf("knees = %+v, want one from %v to %v", knees, wantPass, wantFail)
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesNameTheKneeWhereCommitsCollapse(t *testing.T) {
	root := t.TempDir()
	pass := curveFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2))
	fail := curveFixture(t, root, "2x", collapsed(2), fixtureCgroup(3))
	passing := inspectCurve(t, clusterSeries, pass)
	failing := inspectCurve(t, clusterSeries, fail)
	checkOneKnee(t, []*curveStep{passing, failing}, passing, failing)
	out := curves(t, fail, pass)
	if refine := readText(t, filepath.Join(out, "refine.txt")); refine != "" {
		t.Errorf("refine.txt = %q, want empty for a bracket 1.0 wide", refine)
	}
	order, rows := curvesCSV(t, out)
	if strings.Join(order, ",") != "1x,2x" || rows["2x"]["events_committed_per_s"] != "0.8" || rows["1x"]["active_connections_max"] != "13" {
		t.Errorf("curves.csv: order %v, 2x committed %q, 1x active max %q; want 1x,2x, 0.8, 13", order, rows["2x"]["events_committed_per_s"], rows["1x"]["active_connections_max"])
	}
	if rows["2x"]["pass_a_commits"] != "FAIL" || rows["1x"]["passes"] != "true" {
		t.Errorf("commit verdict: 1x = %s, 2x = %s; want a passing 1x and failed commits at 2x",
			rows["1x"]["passes"], rows["2x"]["pass_a_commits"])
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesNameAKneeAtAFailingFirstStep(t *testing.T) {
	root := t.TempDir()
	bad := goodSummary(1)
	bad.Requests.OK2xx = bad.Requests.Sent / 2
	fail := inspectCurve(t, clusterSeries, curveFixture(t, root, "1x", bad, fixtureCgroup(2)))
	pass := inspectCurve(t, clusterSeries, curveFixture(t, root, "2x", goodSummary(2), fixtureCgroup(2)))
	checkOneKnee(t, []*curveStep{fail, pass}, nil, fail)
}

func TestCurvesShowAFailedRowWithoutNumbers(t *testing.T) {
	root := t.TempDir()
	out := curves(t,
		curveFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2)),
		curveFixture(t, root, "2x", goodSummary(2), fixtureCgroup(2),
			stepFailedReason{Kind: "restart", Role: "dispatch", Detail: "restartCount 0 -> 1 (OOMKilled)"}))
	md := readText(t, filepath.Join(out, "CURVES.md"))
	series, pass, _ := strings.Cut(md, "\n## Pass")
	const label = "2x (failed: restart)"
	rows := 0
	for line := range strings.Lines(series) {
		cells := markdownCurveCells(line)
		if len(cells) < 2 || cells[0] != label {
			continue
		}
		rows++
		for _, cell := range cells[2:] {
			if cell != "-" {
				t.Errorf("the failed row shows a number: %v", cells)
				break
			}
		}
	}
	if rows != len(curveTables) {
		t.Errorf("the failed row is in %d series tables, want %d", rows, len(curveTables))
	}
	var verdict []string
	for line := range strings.Lines(pass) {
		if cells := markdownCurveCells(line); len(cells) != 0 && cells[0] == label {
			verdict = cells[1:]
			break
		}
	}
	if !slices.Equal(verdict, []string{"2", "n/a", "n/a", "n/a", "n/a", "n/a", "FAIL", "no"}) {
		t.Errorf("failed step verdict = %v, want only criterion (f) to fail", verdict)
	}
	_, csvRows := curvesCSV(t, out)
	r := csvRows["2x"]
	if r["failed"] != "restart" || r["dispatch_cores_mean"] != "" || r["events_offered_per_s"] != "" || r["pass_f_no_failure"] != "FAIL" {
		t.Errorf("curves.csv 2x: failed %q, dispatch cores %q, offered %q, (f) %q; want restart, empty, empty, FAIL",
			r["failed"], r["dispatch_cores_mean"], r["events_offered_per_s"], r["pass_f_no_failure"])
	}
	if r := csvRows["1x"]; r["listener_cores_mean"] != "0.1" || r["dispatch_listener_cores_mean"] != "0.2" || r["dispatch_listener_limit_share"] != "0.4" {
		t.Errorf("curves.csv 1x: listener cores %q, dispatch-listener cores %q at share %q; want 0.1, 0.2, 0.4",
			r["listener_cores_mean"], r["dispatch_listener_cores_mean"], r["dispatch_listener_limit_share"])
	}
	knees := readText(t, filepath.Join(out, "KNEES.md"))
	if !lineReports(knees, "step 2x", "not judged", "restart") || lineReports(knees, "## Knee at") {
		t.Errorf("KNEES.md does not list the failed row as not judged, or makes it a knee:\n%s", knees)
	}
}

func markdownCurveCells(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") {
		return nil
	}
	cells := strings.Split(strings.Trim(line, "|"), "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

func lineReports(report string, fields ...string) bool {
	for line := range strings.Lines(report) {
		if !slices.ContainsFunc(fields, func(field string) bool { return !strings.Contains(line, field) }) {
			return true
		}
	}
	return false
}

// If this test fails because it is brittle, delete it.
func TestCurvesWalkTheKneesPastAFailedRow(t *testing.T) {
	root := t.TempDir()
	slow := goodSummary(7)
	slow.Events.DeliveryMsFromArrival.P99 = 5000
	dirs := []string{
		curveFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2)),
		curveFixture(t, root, "2x", goodSummary(2), fixtureCgroup(3)),
		curveFixture(t, root, "3x", goodSummary(3), fixtureCgroup(4)),
		curveFixture(t, root, "5x", goodSummary(5), fixtureCgroup(5),
			stepFailedReason{Kind: stepFailedKindSamplerGap, Role: "postgres", Detail: "no good sample for 45 s"}),
		curveFixture(t, root, "7x", slow, fixtureCgroup(6)),
	}
	out := curves(t, dirs...)
	steps := make([]*curveStep, 0, len(dirs))
	for _, dir := range dirs {
		steps = append(steps, inspectCurve(t, clusterSeries, dir))
	}
	checkOneKnee(t, steps, steps[2], steps[4])
	if got := readText(t, filepath.Join(out, "refine.txt")); got != "5.5\n" {
		t.Errorf("refine.txt = %q, want %q", got, "5.5\n")
	}
	_, rows := curvesCSV(t, out)
	if got := rows["5x"]; got["failed"] != "sampler_gap" || got["pass_f_no_failure"] != "FAIL" || got["pass_c_delivery"] != "n/a" {
		t.Errorf("sampler gap: failed=%q, failure verdict=%q, delivery verdict=%q; want sampler_gap, FAIL, n/a",
			got["failed"], got["pass_f_no_failure"], got["pass_c_delivery"])
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesTakeAStepsKindFromTheRun(t *testing.T) {
	root := t.TempDir()
	out := curves(t,
		withCopyMeta(t, curveFixture(t, root, "1x-other", goodSummary(1), fixtureCgroup(2)), "db4", false, "4"),
		withCopyMeta(t, curveFixture(t, root, "5x-db4", goodSummary(5), fixtureCgroup(2)), "series", false, "16"),
		withCopyMeta(t, curveFixture(t, root, "10x-long", goodSummary(10), fixtureCgroup(2)), "soak", false, "16"),
		withCopyMeta(t, curveFixture(t, root, "2x-quiet", goodSummary(2), fixtureCgroup(2)), "steps", true, "16"))
	_, rows := curvesCSV(t, out)
	for _, c := range []struct{ step, want string }{
		{"1x-other", "db4"}, {"5x-db4", "grid"}, {"10x-long", "hour"}, {"2x-quiet", "control"},
	} {
		if got := rows[c.step]["kind"]; got != c.want {
			t.Errorf("step %s: kind %q, want %q", c.step, got, c.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesNameTheKindOfACopyWithoutAPhase(t *testing.T) {
	root := t.TempDir()
	quickHour := goodSummary(10)
	quickHour.Config.DurationS = 300
	out := curves(t,
		withCopyMetaNoPhase(t, curveFixture(t, root, "10x-hour", quickHour, fixtureCgroup(2)), "16"),
		withCopyMetaNoPhase(t, curveFixture(t, root, "1x-db4", goodSummary(1), fixtureCgroup(2)), "16"),
		withCopyMetaNoPhase(t, curveFixture(t, root, "10x", goodSummary(10), fixtureCgroup(2)), "16"))
	_, rows := curvesCSV(t, out)
	if rows["10x-hour"]["kind"] != "hour" || rows["1x-db4"]["kind"] != "db4" || rows["10x"]["kind"] != "grid" {
		t.Errorf("kinds: 10x-hour %q, 1x-db4 %q, 10x %q; want hour, db4, grid",
			rows["10x-hour"]["kind"], rows["1x-db4"]["kind"], rows["10x"]["kind"])
	}
	if _, err := os.Stat(filepath.Join(out, "TREND.md")); err != nil {
		t.Errorf("the hour step left no TREND.md: %v", err)
	}
}

func TestCurvesFailARoleAtNinetyPercentOfItsLimit(t *testing.T) {
	root := t.TempDir()
	out := curves(t,
		curveFixture(t, root, "1x", goodSummary(1), fixtureCgroup(0.89*16)),
		curveFixture(t, root, "2x", goodSummary(2), fixtureCgroup(0.90*16)))
	_, rows := curvesCSV(t, out)
	if rows["1x"]["pass_d_cpu_limit"] != "ok" || rows["2x"]["pass_d_cpu_limit"] != "FAIL" || rows["2x"]["dispatch_limit_share"] != "0.9" {
		t.Errorf("(d): 1x %q, 2x %q at share %q; want ok, FAIL at 0.9", rows["1x"]["pass_d_cpu_limit"], rows["2x"]["pass_d_cpu_limit"], rows["2x"]["dispatch_limit_share"])
	}
	if knees := readText(t, filepath.Join(out, "KNEES.md")); !lineReports(knees, "(d)", "2x", "dispatch", "14.40", "16.00") {
		t.Errorf("KNEES.md lacks the role at its limit:\n%s", knees)
	}
}

func TestCurvesJudgeEachDispatchPodByItsOwnLimit(t *testing.T) {
	root := t.TempDir()
	onTwoPods := func(first, second float64) *cgroupFile {
		cg, limit := fixtureCgroup(first+second), 16.0
		d := cg.Roles["dispatch"]
		d.ByPod = map[string]cgroupPod{"dispatch-a": {LimitCores: &limit, CoresMean: &first}, "dispatch-b": {LimitCores: &limit, CoresMean: &second}}
		cg.Roles["dispatch"] = d
		return cg
	}
	out := curves(t,
		curveFixture(t, root, "1x", goodSummary(1), onTwoPods(8, 8)),
		curveFixture(t, root, "2x", goodSummary(2), onTwoPods(1, 15)))
	_, rows := curvesCSV(t, out)
	for step, want := range map[string][2]string{"1x": {"ok", "0.5"}, "2x": {"FAIL", "0.9375"}} {
		if got := rows[step]; got["pass_d_cpu_limit"] != want[0] || got["dispatch_limit_share"] != want[1] || got["dispatch_cores_mean"] != "16" {
			t.Errorf("%s: (d) %q at share %q of %q cores; want %q at %q of 16", step, got["pass_d_cpu_limit"], got["dispatch_limit_share"],
				got["dispatch_cores_mean"], want[0], want[1])
		}
	}
	if knees := readText(t, filepath.Join(out, "KNEES.md")); !lineReports(knees, "(d)", "2x", "dispatch pod dispatch-b", "15.00", "16.00") {
		t.Errorf("KNEES.md does not name the pod at its limit:\n%s", knees)
	}
}

func TestCurvesRefineAWideKneeAtMostTwice(t *testing.T) {
	for _, c := range []struct {
		name  string
		pass  []float64
		fail  []float64
		wantR string
	}{
		{"grid knee", []float64{5, 7}, []float64{10}, "8.5\n"},
		{"one refinement inside", []float64{7}, []float64{8.5, 10}, "8\n"},
		{"two refinements inside", []float64{7}, []float64{9, 9.5, 10}, ""},
	} {
		root := t.TempDir()
		var dirs []string
		for _, f := range c.pass {
			dirs = append(dirs, curveFixture(t, root, fmtFloat(f)+"x", goodSummary(f), fixtureCgroup(2)))
		}
		for _, f := range c.fail {
			dirs = append(dirs, curveFixture(t, root, fmtFloat(f)+"x", collapsed(f), fixtureCgroup(2)))
		}
		out := curves(t, dirs...)
		if got := readText(t, filepath.Join(out, "refine.txt")); got != c.wantR {
			t.Errorf("%s: refine.txt = %q, want %q", c.name, got, c.wantR)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesJudgeTheReadsOnlyControlAndOrderTheRows(t *testing.T) {
	root := t.TempDir()
	reads := goodSummary(10)
	reads.Config.EventsPerS, reads.Events = 0, eventsSummary{}
	reads.Requests.LatencyMs.P99 = 64
	hour := goodSummary(10)
	hour.Config.DurationS = 3600
	out := curves(t,
		curveFixture(t, root, "1x-db4", goodSummary(1), fixtureCgroup(2)),
		curveFixture(t, root, "10x-hour", hour, fixtureCgroup(2)),
		curveFixture(t, root, "10x-reads", reads, fixtureCgroup(2)),
		curveFixture(t, root, "10x", goodSummary(10), fixtureCgroup(2)),
		curveFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2)))
	_, rows := curvesCSV(t, out)
	r := rows["10x-reads"]
	if r["kind"] != "control" || r["factor"] != "10" || r["pass_a_commits"] != "n/a" || r["pass_c_delivery"] != "n/a" || r["passes"] != "true" {
		t.Errorf("10x-reads: kind %q factor %q (a) %q (c) %q passes %q; want control, 10, n/a, n/a, true",
			r["kind"], r["factor"], r["pass_a_commits"], r["pass_c_delivery"], r["passes"])
	}
	if rows["10x-hour"]["kind"] != "hour" || rows["1x-db4"]["kind"] != "db4" || rows["10x"]["kind"] != "grid" {
		t.Errorf("kinds: hour %q, db4 %q, 10x %q", rows["10x-hour"]["kind"], rows["1x-db4"]["kind"], rows["10x"]["kind"])
	}
}

func linearPoints(v func(h float64) float64) []trendPoint {
	var pts []trendPoint
	for m := trendFrom; m < trendTo; m++ {
		pts = append(pts, trendPoint{m, v(float64(m) / 60)})
	}
	return pts
}

func TestTrendRecoversALinearSlopeAndIgnoresFlatNoise(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	fit, ok := fitTrend(linearPoints(func(h float64) float64 { return 2 + 0.6*h + 0.002*rng.NormFloat64() }))
	if !ok || math.Abs(fit.slope-0.6) > 0.006 || !fit.upward() || fit.n != 55 {
		t.Errorf("linear: %+v ok %v; want slope 0.6 within 1%%, upward, 55 minutes", fit, ok)
	}
	fit, ok = fitTrend(linearPoints(func(float64) float64 { return 2 + 0.1*rng.NormFloat64() }))
	if !ok || fit.upward() {
		t.Errorf("flat noisy: %+v ok %v; want a fit that is not upward", fit, ok)
	}
	for df, want := range map[float64]float64{1: 12.7062, 10: 2.2281, 53: 2.0057} {
		if got := studentT975(df); math.Abs(got-want) > 5e-4 {
			t.Errorf("t(0.975, %v) = %v, want %v", df, got, want)
		}
	}
	if _, ok := fitTrend(linearPoints(func(float64) float64 { return 1 })[:2]); ok {
		t.Errorf("two points gave a fit")
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesWriteTheHoursTrend(t *testing.T) {
	root := t.TempDir()
	cg := fixtureCgroup(2)
	d := cg.Roles["dispatch"]
	for m := range 60 {
		h := float64(m) / 60
		d.Minutes = append(d.Minutes, &cgroupMinute{Cores: 2 + 1.2*h, WorkingSetBytesMean: float64(2<<30) + h*float64(1<<30)})
	}
	d.Minutes[20] = nil
	cg.Roles["dispatch"] = d
	hour := goodSummary(10)
	hour.Config.DurationS = 3600
	dir := curveFixture(t, root, "10x-hour", hour, cg)
	var ss []sample
	for s := range 3600 / 5 {
		at := curveWinStart.Add(time.Duration(s) * 5 * time.Second)
		smp := sample{At: at, InWindow: true}
		if s%3 == 0 {
			smp.HeapAt, smp.HeapInWindow = at, true
			smp.HeapLiveBytes = float64(300<<20) + at.Sub(curveWinStart).Hours()*float64(200<<20)
		}
		ss = append(ss, smp)
	}
	writeFixtureJSON(t, filepath.Join(dir, "samples.json"), ss)
	out := curves(t, dir)
	series := hourSeries(inspectCurve(t, clusterSeries, dir))
	if len(series) != 3 {
		t.Fatalf("hour has %d measured series, want 3", len(series))
	}
	for i, want := range []struct {
		name string
		n    int
		rate float64
	}{{"Dispatch cores", 54, 1.2}, {"Dispatch working set MiB", 54, 1024}, {"heap profile", 55, 200}} {
		fit, ok := fitTrend(series[i].points)
		if !ok || fit.n != want.n || !fit.upward() || math.Abs(fit.slope-want.rate) > 0.01 {
			t.Errorf("%s: fit %+v (available %t), want %d points and rise %.1f per hour", want.name, fit, ok, want.n, want.rate)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "TREND.md")); err != nil {
		t.Errorf("hour step wrote no trend: %v", err)
	}

	grid := curves(t, curveFixture(t, t.TempDir(), "1x", goodSummary(1), fixtureCgroup(2)))
	if _, err := os.Stat(filepath.Join(grid, "TREND.md")); err == nil {
		t.Errorf("a run with no hour step wrote TREND.md")
	}
}

func olderRunStep(t *testing.T, dir string, heap stat, ss map[time.Time]float64) {
	t.Helper()
	var sum map[string]any
	if err := json.Unmarshal([]byte(readText(t, filepath.Join(dir, "summary.json"))), &sum); err != nil {
		t.Fatal(err)
	}
	res := sum["resources"].(map[string]any)
	delete(res, "heap_live_mib")
	res["heap_inuse_mib"] = heap
	writeFixtureJSON(t, filepath.Join(dir, "summary.json"), sum)
	var samples []map[string]any
	for at, mibs := range ss {
		samples = append(samples, map[string]any{"at": at, "in_window": true, "heap_inuse": mibs * (1 << 20), "heap_alloc": mibs * (1 << 19), "heap_sys": mibs * (1 << 21)})
	}
	writeFixtureJSON(t, filepath.Join(dir, "samples.json"), samples)
}

// If this test fails because it is brittle, delete it.
func TestHeapOfAnOlderRunRendersUnderItsOwnLabel(t *testing.T) {
	root := t.TempDir()
	newDir := curveFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2))
	oldDir := curveFixture(t, root, "2x", goodSummary(2), fixtureCgroup(2))
	olderRunStep(t, oldDir, stat{N: 9, P50: 1165.4, P90: 1381.2, P99: 1381.2, Max: 1464.6}, map[time.Time]float64{curveWinStart: 1165.4})

	out := curves(t, newDir, oldDir)
	_, rows := curvesCSV(t, out)
	for step, want := range map[string][4]string{
		"1x": {"300", "420", "", ""},
		"2x": {"", "", "1165.4", "1464.6"},
	} {
		for i, col := range []string{"heap_live_mib_p50", "heap_live_mib_max", "memstats_heap_inuse_mib_p50", "memstats_heap_inuse_mib_max"} {
			if got := rows[step][col]; got != want[i] {
				t.Errorf("curves.csv %s %s = %q, want %q", step, col, got, want[i])
			}
		}
	}
	hour := goodSummary(10)
	hour.Config.DurationS = 3600
	hourDir := curveFixture(t, t.TempDir(), "10x-hour", hour, fixtureCgroup(2))
	ss := map[time.Time]float64{}
	for s := range 3600 / 15 {
		at := curveWinStart.Add(time.Duration(s) * 15 * time.Second)
		ss[at] = 300 + at.Sub(curveWinStart).Hours()*200
	}
	olderRunStep(t, hourDir, stat{N: 240, P50: 400, Max: 500}, ss)
	source := hourHeap(inspectCurve(t, clusterSeries, hourDir))
	if source.name != trendHeapMemStats || len(source.points) != 55 {
		t.Errorf("older run's trend is %q over %d minutes, want the MemStats series over 55", source.name, len(source.points))
	}
}

func TestCgroupMergeGivesEachMinute(t *testing.T) {
	cf, _ := mergeLines(t, defaultSeries("dispatch", 2).lines(nil, nil))
	mins := cf.Roles["dispatch"].Minutes
	if len(mins) != 10 {
		t.Fatalf("%d minutes, want 10", len(mins))
	}
	for i, m := range mins {
		if m == nil || math.Abs(m.Cores-2) > 1e-9 || m.WorkingSetBytesMean != 2<<30 {
			t.Errorf("minute %d: %+v, want 2 cores and 2 GiB", i, m)
		}
	}
	hole := func(at time.Time) bool {
		return at.After(curveCGStart.Add(180*time.Second)) && at.Before(curveCGStart.Add(225*time.Second))
	}
	cf, _ = mergeLines(t, defaultSeries("dispatch", 2).lines(hole, nil))
	mins = cf.Roles["dispatch"].Minutes
	for i, m := range mins {
		if (i == 2 || i == 3) != (m == nil) {
			t.Errorf("minute %d: %+v; want null exactly for minutes 2 and 3", i, m)
		}
	}
}

func loopCurves(t *testing.T, dirs ...string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "curves")
	if err := runCurves(append([]string{"-out", out, "-series", loopSeries.name}, dirs...)); err != nil {
		t.Fatalf("curves: %v", err)
	}
	return out
}

func withCloudSQLCPU(t *testing.T, dir string, coresMean, limitCores float64) string {
	t.Helper()
	writeFixtureJSON(t, filepath.Join(dir, "cloudsql-cpu.json"), cloudsqlCPUFile{
		Project: "dispatch-load", Instance: "loadtest", DatabaseID: "dispatch-load:loadtest", Metric: cloudsqlCPUMetric,
		WindowStart: curveWinStart, WindowEnd: curveWinStart.Add(600 * time.Second), WindowS: 600,
		AlignmentPeriodS: 60, Samples: 10,
		UtilizationMean: coresMean / limitCores, UtilizationMax: coresMean / limitCores,
		LimitCores: limitCores, CoresMean: coresMean, CoresPeak60s: coresMean,
	})
	return dir
}

func generatorCgroup(role string, share, processors float64) *cgroupFile {
	cg := fixtureCgroup(2)
	cores := share * processors
	cg.Roles[role] = cgroupRole{Container: "loadgen", Samples: 120, CoresMean: &cores, LimitCores: &processors}
	return cg
}

func generatorStep(t *testing.T, root, name string, f, share float64, role string) string {
	t.Helper()
	sum := goodSummary(f)
	sum.Config.GeneratorRole = role
	return curveFixture(t, root, name, sum, generatorCgroup(role, share, 8))
}

const loopGenerator = "generator"

func loopFixture(t *testing.T, root, name string, sum summary, cg *cgroupFile) string {
	t.Helper()
	sum.Config.GeneratorRole = loopGenerator
	cores, processors := 1.6, 8.0
	cg.Roles[loopGenerator] = cgroupRole{Container: "loadgen", Samples: 120, CoresMean: &cores, LimitCores: &processors}
	return curveFixture(t, root, name, sum, cg)
}

// If this test fails because it is brittle, delete it.
func TestCurvesTakeTheLoopFactorOfAStepThatCarriesOne(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  summaryConfig
		want float64
	}{
		{"the loop factor stands for the step's load", summaryConfig{LoopFactor: 1.5, RequestsPerS: 42, EventsPerS: 7}, 1.5},
		{"the loop factor of a step that offers events alone", summaryConfig{LoopFactor: 12, EventsPerS: 9}, 12},
		{"no loop factor: requests over the cluster baseline", summaryConfig{RequestsPerS: 180, EventsPerS: 12}, 3},
		{"no loop factor and no request: events over the cluster baseline", summaryConfig{EventsPerS: 28}, 7},
	} {
		if got := configFactor(c.cfg); got != c.want {
			t.Errorf("%s: factor %v, want %v", c.name, got, c.want)
		}
	}
	root := t.TempDir()
	loop := goodSummary(1)
	loop.Config.LoopFactor = 6
	out := loopCurves(t, curveFixture(t, root, "6x-loop", loop, fixtureCgroup(2)))
	_, rows := curvesCSV(t, out)
	if rows["6x-loop"]["factor"] != "6" || rows["6x-loop"]["kind"] != "grid" {
		t.Errorf("the loop step reads at factor %q as a %q step, want 6 and grid", rows["6x-loop"]["factor"], rows["6x-loop"]["kind"])
	}
	noLoop := summaryConfig{RequestsPerS: 60, EventsPerS: 4}
	if got := clusterSeries.stepFactor(noLoop); got != 1 {
		t.Errorf("the cluster series reads a step with no loop factor at %v, want 1: its steps are scaled against a 1x baseline of 60 requests a second", got)
	}
	if got := loopSeries.stepFactor(noLoop); got != 0 {
		t.Errorf("the loop series reads a baseline with no loop factor at %v, want 0: it drove no load of that series at all", got)
	}
	if got := loopSeries.stepFactor(summaryConfig{LoopFactor: 2, RequestsPerS: 60}); got != 2 {
		t.Errorf("the loop series reads a step carrying a loop factor at %v, want 2", got)
	}
	baseline := goodSummary(1)
	baseline.Config.LoopFactor = 0
	baseline.Config.RequestsPerS = 60
	baseline.Config.EventsPerS = 4
	outBaseline := loopCurves(t, curveFixture(t, root, "baseline", baseline, fixtureCgroup(2)))
	_, baseRows := curvesCSV(t, outBaseline)
	if baseRows["baseline"]["factor"] != "0" {
		t.Errorf("the loop series' baseline reads factor %q in curves.csv, want 0: it drove no loop load", baseRows["baseline"]["factor"])
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesLeaveAStepThatDroveNoLoopLoadOutOfTheKneeWalk(t *testing.T) {
	root := t.TempDir()
	baseline := goodSummary(1)
	baseline.Config.LoopFactor = 0
	baseline.Config.RequestsPerS = 60
	baseline.Config.EventsPerS = 4
	out := loopCurves(t,
		loopFixture(t, root, "baseline", baseline, fixtureCgroup(2)),
		loopFixture(t, root, "1x", collapsed(1), fixtureCgroup(3)))
	_, rows := curvesCSV(t, out)
	if got := rows["baseline"]["kind"]; got != "control" {
		t.Errorf("the baseline is a %q row at factor %q, want a control row: it drove none of the series' load", got, rows["baseline"]["factor"])
	}
	if rows["1x"]["kind"] != "grid" || rows["1x"]["passes"] != "false" {
		t.Errorf("the independently failing 1x row was not judged: %+v", rows["1x"])
	}
	if got := readText(t, filepath.Join(out, "refine.txt")); got != "" {
		t.Errorf("refine.txt asks the series to run %q: the baseline brackets no knee", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesFailAStepThatLostANotification(t *testing.T) {
	root := t.TempDir()
	kept := goodSummary(1)
	kept.Events.ByClass = map[string]classDelivery{
		"unit":   {Sessions: 500, Expected: 4000, Received: 4000, Boundary: 37},
		"driver": {Sessions: 1, Expected: 900, Received: 900},
	}
	lost := goodSummary(2)
	lost.Events.ByClass = map[string]classDelivery{
		"unit":   {Sessions: 1000, Expected: 8000, Received: 7988, Lost: 12, Boundary: 51},
		"driver": {Sessions: 1, Expected: 1800, Received: 1800},
	}
	out := loopCurves(t,
		loopFixture(t, root, "1x", kept, fixtureCgroup(2)),
		loopFixture(t, root, "2x", lost, fixtureCgroup(3)),
		loopFixture(t, root, "3x", goodSummary(3), fixtureCgroup(4)))
	_, rows := curvesCSV(t, out)
	for step, want := range map[string]string{"1x": "ok", "2x": "FAIL", "3x": "n/a"} {
		if got := rows[step]["pass_g_lost"]; got != want {
			t.Errorf("(g) at %s: %q, want %q", step, got, want)
		}
	}
	if rows["1x"]["passes"] != "true" || rows["2x"]["passes"] != "false" {
		t.Errorf("the step that kept every receipt reads %q and the one that lost twelve %q", rows["1x"]["passes"], rows["2x"]["passes"])
	}
}

func TestCurvesFailTheCloudSQLInstanceAtNineTenthsOfItsVCPUs(t *testing.T) {
	root := t.TempDir()
	const vcpus = 16.0
	dirs := []string{loopFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2))}
	for _, c := range []struct {
		name    string
		f       float64
		share   float64
		verdict string
	}{
		{"2x", 2, 0.89, "ok"}, {"3x", 3, 0.9, "FAIL"}, {"4x", 4, 0.91, "FAIL"},
	} {
		dirs = append(dirs, withCloudSQLCPU(t, loopFixture(t, root, c.name, goodSummary(c.f), fixtureCgroup(2)), vcpus*c.share, vcpus))
	}
	out := loopCurves(t, dirs...)
	_, rows := curvesCSV(t, out)
	for step, want := range map[string]string{"1x": "n/a", "2x": "ok", "3x": "FAIL", "4x": "FAIL"} {
		if got := rows[step]["pass_h_cloudsql_cpu"]; got != want {
			t.Errorf("(h) at %s: %q, want %q", step, got, want)
		}
	}
	if knees := readText(t, filepath.Join(out, "KNEES.md")); !lineReports(knees, "(h)", "Cloud SQL", "3x", "14.40", "16.00") {
		t.Errorf("KNEES.md does not give the instance's cores mean as (h)'s limit:\n%s", knees)
	}

	bad := loopFixture(t, root, "6x", goodSummary(6), fixtureCgroup(2))
	if err := os.WriteFile(filepath.Join(bad, "cloudsql-cpu.json"), []byte("{\"cores_mean\":"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runCurves([]string{"-out", filepath.Join(t.TempDir(), "curves"), "-series", loopSeries.name, bad})
	if err == nil || !strings.Contains(err.Error(), "cloudsql-cpu.json") {
		t.Errorf("a cloudsql-cpu.json that does not decode gave %v, want an error that names the file", err)
	}
	empty := loopFixture(t, root, "8x", goodSummary(8), fixtureCgroup(2))
	writeFixtureJSON(t, filepath.Join(empty, "cloudsql-cpu.json"), map[string]any{"cores_mean": 1.5, "limit_cores": 0})
	err = runCurves([]string{"-out", filepath.Join(t.TempDir(), "curves"), "-series", loopSeries.name, empty})
	if err == nil || !strings.Contains(err.Error(), "limit_cores") {
		t.Errorf("a cloudsql-cpu.json with no vCPU count gave %v, want an error that names limit_cores", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesVoidAStepWhoseGeneratorWasStarved(t *testing.T) {
	root := t.TempDir()
	const role = "generator-1"
	out := loopCurves(t,
		generatorStep(t, root, "1x", 1, 0.69, role),
		generatorStep(t, root, "2x", 2, 0.70, role),
		generatorStep(t, root, "3x", 3, 0.71, role))
	_, rows := curvesCSV(t, out)
	for _, c := range []struct{ step, void, passes string }{
		{"1x", "", "true"},
		{"2x", "generator-1 at 0.70 of its 8.00 processors", "void"},
		{"3x", "generator-1 at 0.71 of its 8.00 processors", "void"},
	} {
		if rows[c.step]["void"] != c.void || rows[c.step]["passes"] != c.passes {
			t.Errorf("curves.csv %s: void %q passes %q; want %q and %q", c.step, rows[c.step]["void"], rows[c.step]["passes"], c.void, c.passes)
		}
	}
	lost := goodSummary(1)
	lost.Config.GeneratorRole = "generator-9"
	err := runCurves([]string{"-out", filepath.Join(t.TempDir(), "curves"), "-series", loopSeries.name,
		curveFixture(t, t.TempDir(), "1x", lost, fixtureCgroup(2))})
	if err == nil || !strings.Contains(err.Error(), `config.generator_role is "generator-9"`) {
		t.Errorf("a generator role with no series gave %v, want an error that names it", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesTakeNoKneeFromAVoidStep(t *testing.T) {
	root := t.TempDir()
	const role = "generator-1"
	starved := collapsed(2)
	starved.Config.GeneratorRole = role
	pass := loopFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2))
	vo := curveFixture(t, root, "2x", starved, generatorCgroup(role, 0.8, 8))
	fail := loopFixture(t, root, "4x", collapsed(4), fixtureCgroup(3))
	passing := inspectCurve(t, loopSeries, pass)
	voided := inspectCurve(t, loopSeries, vo)
	failing := inspectCurve(t, loopSeries, fail)
	if !voided.void {
		t.Error("generator-starved step was judged")
	}
	checkOneKnee(t, []*curveStep{passing, voided, failing}, passing, failing)
	out := loopCurves(t, pass, vo, fail)
	if got := readText(t, filepath.Join(out, "refine.txt")); got != "2.5\n" {
		t.Errorf("refine.txt = %q, want the midpoint of the bracket the void step did not end", got)
	}

	first := collapsed(1)
	first.Config.GeneratorRole = role
	other := t.TempDir()
	firstVoid := inspectCurve(t, loopSeries, curveFixture(t, other, "1x", first, generatorCgroup(role, 0.8, 8)))
	nextPass := inspectCurve(t, loopSeries, loopFixture(t, other, "2x", goodSummary(2), fixtureCgroup(2)))
	if knees := findKnees([]*curveStep{firstVoid, nextPass}); len(knees) != 0 {
		t.Errorf("a void first step was counted as the first failure: %+v", knees)
	}
}

func TestCurvesJudgeEachSeriesByItsOwnGrid(t *testing.T) {
	root := t.TempDir()
	var dirs []string
	for _, f := range []float64{1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 16, 20} {
		dirs = append(dirs, curveFixture(t, root, fmtFloat(f)+"x", goodSummary(f), fixtureCgroup(2)))
	}
	_, loop := curvesCSV(t, loopCurves(t, dirs...))
	_, cluster := curvesCSV(t, curves(t, dirs...))
	for _, f := range []float64{1, 2, 3, 4, 6, 8, 12, 16, 20} {
		step := fmtFloat(f) + "x"
		if got := loop[step]["kind"]; got != "grid" {
			t.Errorf("the loop series reads %s as a %q step, want grid", step, got)
		}
	}
	for _, f := range []float64{5, 7, 10} {
		step := fmtFloat(f) + "x"
		if got := loop[step]["kind"]; got != "refinement" {
			t.Errorf("the loop series reads %s as a %q step, want refinement", step, got)
		}
		if got := cluster[step]["kind"]; got != "grid" {
			t.Errorf("the cluster series reads %s as a %q step, want grid", step, got)
		}
	}
	for _, f := range []float64{4, 6, 8, 12, 16, 20} {
		step := fmtFloat(f) + "x"
		if got := cluster[step]["kind"]; got != "refinement" {
			t.Errorf("the cluster series reads %s as a %q step, want refinement", step, got)
		}
	}
}

func TestCurvesRefineALoopKneeToHalfAStep(t *testing.T) {
	for _, c := range []struct {
		name               string
		pass, fail         float64
		wantLoop, wantGrid string
	}{
		{"a bracket 1.0 wide", 3, 4, "3.5\n", ""},
		{"a bracket 0.5 wide", 3, 3.5, "", ""},
	} {
		root := t.TempDir()
		dirs := []string{
			loopFixture(t, root, fmtFloat(c.pass)+"x", goodSummary(c.pass), fixtureCgroup(2)),
			loopFixture(t, root, fmtFloat(c.fail)+"x", collapsed(c.fail), fixtureCgroup(2)),
		}
		if got := readText(t, filepath.Join(loopCurves(t, dirs...), "refine.txt")); got != c.wantLoop {
			t.Errorf("%s under the loop series: refine.txt = %q, want %q", c.name, got, c.wantLoop)
		}
		if got := readText(t, filepath.Join(curves(t, dirs...), "refine.txt")); got != c.wantGrid {
			t.Errorf("%s under the cluster series: refine.txt = %q, want %q", c.name, got, c.wantGrid)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesKeepTheClusterSeriesPassRule(t *testing.T) {
	root := t.TempDir()
	dir := curveFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2))
	_, cluster := curvesCSV(t, curves(t, dir))
	for _, col := range []string{"pass_g_lost", "pass_h_cloudsql_cpu", "void"} {
		if _, ok := cluster["1x"][col]; ok {
			t.Errorf("the cluster series' curves.csv carries the column %q", col)
		}
	}
	for _, col := range []string{"pass_a_commits", "pass_f_no_failure"} {
		if _, ok := cluster["1x"][col]; !ok {
			t.Errorf("the cluster series' curves.csv lost the column %q", col)
		}
	}
	_, loop := curvesCSV(t, loopCurves(t, dir))
	for _, col := range []string{"pass_g_lost", "pass_h_cloudsql_cpu", "void"} {
		if _, ok := loop["1x"][col]; !ok {
			t.Errorf("the loop series' curves.csv lacks the column %q", col)
		}
	}
	lost := goodSummary(1)
	lost.Events.ByClass = map[string]classDelivery{"unit": {Expected: 2, Received: 1, Lost: 1}}
	lostDir := loopFixture(t, root, "1x-notification-lost", lost, fixtureCgroup(2))
	_, cluster = curvesCSV(t, curves(t, lostDir))
	_, loop = curvesCSV(t, loopCurves(t, lostDir))
	if cluster["1x-notification-lost"]["passes"] != "true" || loop["1x-notification-lost"]["passes"] != "false" {
		t.Errorf("lost loop notification should fail only the loop series: cluster=%q loop=%q",
			cluster["1x-notification-lost"]["passes"], loop["1x-notification-lost"]["passes"])
	}
	err := runCurves([]string{"-out", filepath.Join(t.TempDir(), "curves"), "-series", "spec-loop", dir})
	if err == nil || !strings.Contains(err.Error(), "cluster or loop") {
		t.Errorf("an unknown series gave %v, want an error that names the series there are", err)
	}
}

func TestCurvesFailAStepWhosePoolMadeRequestsWait(t *testing.T) {
	root := t.TempDir()
	dirs := []string{loopFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2))}
	for _, step := range []struct {
		name    string
		factor  float64
		waiting stat
	}{
		{"2x-half-the-samples-wait", 2, stat{N: 120, P50: 1, Max: 3}},
		{"3x-no-sample", 3, stat{}},
	} {
		sum := goodSummary(step.factor)
		sum.Resources.PoolAcquireGoroutines = step.waiting
		dirs = append(dirs, loopFixture(t, root, step.name, sum, fixtureCgroup(2)))
	}
	_, rows := curvesCSV(t, loopCurves(t, dirs...))
	for _, want := range []struct{ step, pool, passes string }{
		{"1x", "ok", "true"},
		{"2x-half-the-samples-wait", "FAIL", "false"},
		{"3x-no-sample", "FAIL", "false"},
	} {
		if got := rows[want.step]; got["pass_e_pool"] != want.pool || got["passes"] != want.passes {
			t.Errorf("curves.csv %s: criterion (e) %q, passes %q; want %q and %q", want.step, got["pass_e_pool"], got["passes"], want.pool, want.passes)
		}
	}
}

func TestCurvesFailACgroupJSONThatDidNotSampleDispatch(t *testing.T) {
	root := t.TempDir()
	noDispatch := fixtureCgroup(2)
	delete(noDispatch.Roles, "dispatch")
	_, loop := curvesCSV(t, loopCurves(t,
		loopFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2)),
		loopFixture(t, root, "2x", goodSummary(2), noDispatch)))
	for _, c := range []struct{ step, d, f, passes string }{
		{"1x", "ok", "ok", "true"},
		{"2x", "FAIL", "FAIL", "false"},
	} {
		if got := loop[c.step]; got["pass_d_cpu_limit"] != c.d || got["pass_f_no_failure"] != c.f || got["passes"] != c.passes {
			t.Errorf("%s: (d) %q, (f) %q, passes %q; want %q, %q and %q",
				c.step, got["pass_d_cpu_limit"], got["pass_f_no_failure"], got["passes"], c.d, c.f, c.passes)
		}
	}

	empty := fixtureCgroup(2)
	empty.Roles = map[string]cgroupRole{}
	_, cluster := curvesCSV(t, curves(t, curveFixture(t, t.TempDir(), "1x", goodSummary(1), empty)))
	if got := cluster["1x"]; got["pass_d_cpu_limit"] != "FAIL" || got["pass_f_no_failure"] != "FAIL" || got["passes"] != "false" {
		t.Errorf("a cgroup.json of no role: (d) %q, (f) %q, passes %q; want FAIL, FAIL and false",
			got["pass_d_cpu_limit"], got["pass_f_no_failure"], got["passes"])
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesVoidAStepThatRecordedNoGenerator(t *testing.T) {
	root := t.TempDir()
	out := loopCurves(t,
		curveFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2)),
		loopFixture(t, root, "2x", goodSummary(2), fixtureCgroup(2)))
	_, rows := curvesCSV(t, out)
	if got := rows["1x"]; got["passes"] != "void" || !strings.Contains(got["void"], "config.generator_role") {
		t.Errorf("the step that recorded no generator reads passes %q, void %q; want void and what it did not record",
			got["passes"], got["void"])
	}
	if got := rows["2x"]; got["passes"] != "true" || got["void"] != "" {
		t.Errorf("the step whose generator kept up reads passes %q, void %q; want true and no reason", got["passes"], got["void"])
	}
	_, cluster := curvesCSV(t, curves(t, curveFixture(t, t.TempDir(), "1x", goodSummary(1), fixtureCgroup(2))))
	if got := cluster["1x"]["passes"]; got != "true" {
		t.Errorf("the cluster series reads a step with no generator role as %q, want true", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestCurvesSetAsideAStepWhoseGeneratorBrokeItsSchedule(t *testing.T) {
	root := t.TempDir()
	stalled := goodSummary(2)
	_, stalled.SetAside = judgePacing(arrivalsFile{Window: []arrivalSecond{{Second: 95, RequestsScheduled: 120, RequestsSent: 1800}}}, paceTargets{requests: true})
	pass := curveFixture(t, root, "1x", goodSummary(1), fixtureCgroup(2))
	aside := curveFixture(t, root, "2x", stalled, fixtureCgroup(2))
	fail := curveFixture(t, root, "3x", collapsed(3), fixtureCgroup(2))
	out := curves(t, pass, aside, fail)
	_, rows := curvesCSV(t, out)
	if rows["2x"]["passes"] != setAsideWord || rows["1x"]["passes"] != "true" || rows["3x"]["passes"] != "false" {
		t.Errorf("curves.csv passes: 1x %q, 2x %q, 3x %q; want true, set aside, false", rows["1x"]["passes"], rows["2x"]["passes"], rows["3x"]["passes"])
	}
	passing := inspectCurve(t, clusterSeries, pass)
	excluded := inspectCurve(t, clusterSeries, aside)
	failing := inspectCurve(t, clusterSeries, fail)
	if excluded.sum.SetAside == nil || excluded.sum.SetAside.Why != stalled.SetAside.Why {
		t.Errorf("set-aside reason was lost: %+v", excluded.sum.SetAside)
	}
	checkOneKnee(t, []*curveStep{passing, excluded, failing}, passing, failing)
}

func splitCgroup(cg *cgroupFile, hotWorkerCores float64) *cgroupFile {
	pod := cg.Roles[dispatchRoleName]
	delete(cg.Roles, dispatchRoleName)
	for name, use := range map[string]struct{ cores, limit float64 }{
		"dispatch/dispatch/api-a": {1, 16}, "dispatch/dispatch/api-b": {2, 16},
		"dispatch/dispatch-worker/worker-a": {hotWorkerCores, 9}, "dispatch/dispatch-worker/worker-b": {0.5, 9},
	} {
		r := pod
		r.CoresMean, r.LimitCores = &use.cores, &use.limit
		cg.Roles[name] = r
	}
	return cg
}

// TestCurvesJudgeEachPodOfASplitStep: four Dispatch pods that ran at once pass (d) and (f) while
// each is under its own limit, and one worker at 8.7 of its 9 cores fails (d) by its own name though
// the four use 12.2 of 50. The cores are the four's sum and the share is the highest pod's.
func TestCurvesJudgeEachPodOfASplitStep(t *testing.T) {
	root := t.TempDir()
	out := curves(t,
		curveFixture(t, root, "1x", goodSummary(1), splitCgroup(fixtureCgroup(2), 4.5)),
		curveFixture(t, root, "2x", goodSummary(2), splitCgroup(fixtureCgroup(2), 8.7)))
	_, rows := curvesCSV(t, out)
	for _, c := range []struct {
		step, d      string
		cores, share float64
	}{{"1x", "ok", 8, 0.5}, {"2x", "FAIL", 12.2, 8.7 / 9}} {
		row := rows[c.step]
		var cores, share float64
		_, coresErr := fmt.Sscan(row["dispatch_cores_mean"], &cores)
		_, shareErr := fmt.Sscan(row["dispatch_limit_share"], &share)
		if row["pass_d_cpu_limit"] != c.d || row["pass_f_no_failure"] != "ok" || coresErr != nil || shareErr != nil ||
			math.Abs(cores-c.cores) > 0.01 || math.Abs(share-c.share) > 0.01 {
			t.Errorf("%s: (d) %q, (f) %q, cores %q, share %q; want %s, ok, %v and %.3f",
				c.step, row["pass_d_cpu_limit"], row["pass_f_no_failure"], row["dispatch_cores_mean"], row["dispatch_limit_share"], c.d, c.cores, c.share)
		}
		if row["dispatch_cores_peak_5s"] != "" || row["dispatch_working_set_mib_max"] != "" {
			t.Errorf("%s: a peak of %q cores and a working set of %q MiB stand for four pods, want both blank",
				c.step, row["dispatch_cores_peak_5s"], row["dispatch_working_set_mib_max"])
		}
	}
	if knees := readText(t, filepath.Join(out, "KNEES.md")); !lineReports(knees, "(d)", "2x", "dispatch/dispatch-worker/worker-a", "8.70", "9.00") {
		t.Errorf("KNEES.md does not name the worker at its limit:\n%s", knees)
	}
	for _, series := range hourSeries(&curveStep{cgroup: splitCgroup(fixtureCgroup(2), 4.5)})[:2] {
		if !strings.Contains(series.why, "4 Dispatch pods") {
			t.Errorf("the hour's %s is left out for %q, want the four pods named as the reason", series.name, series.why)
		}
	}
}
