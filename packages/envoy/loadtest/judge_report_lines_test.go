package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type judgedStep struct {
	Run      reportRun `json:"run"`
	Measures []measure `json:"measures"`
}

func judgeStep(t *testing.T, dir string) (judgedStep, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code, _ := runLoadgen([]string{"judge", "-step", dir}, &stdout, &stderr)
	if code == exitJudgeInputError || code == exitJudgeUsage {
		t.Fatalf("loadgen judge exits %d, having judged nothing: %s", code, &stderr)
	}
	b, err := os.ReadFile(filepath.Join(dir, reportFile))
	if err != nil {
		t.Fatal(err)
	}
	var rep judgedStep
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile(filepath.Join(dir, reportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	return rep, string(md), code
}

func writeStepMeta(t *testing.T, dir, version, copyMeta string) {
	t.Helper()
	meta := metaFile{Step: "tenfold", WindowStart: winStart, WindowEnd: winStart.Add(30 * time.Minute),
		DispatchCommit: "servercommit", BuildCommit: "servercommit", HarnessCommit: "harnesscommit", DispatchBinarySHA256: "sha256:digest",
		PostgresVersion: version}
	if copyMeta != "" {
		meta.Copy = json.RawMessage(copyMeta)
	}
	writeJudgeStepJSON(t, dir, "meta.json", meta)
}

// TestTheReportHeaderNamesThePostgresVersions: the line after REPORT.md's title gives the server's
// PostgreSQL version from meta.json's postgres_version and, for a step whose copy was restored from
// a dump, the dump's and the copy's from meta.json's copy.postgres; report.json's run holds all
// three. A step with no copy restore names the server's version alone.
func TestTheReportHeaderNamesThePostgresVersions(t *testing.T) {
	t.Parallel()
	const server = "PostgreSQL 18.7 (Debian 18.7-1.pgdg13+5) on x86_64-pc-linux-gnu, compiled by gcc (Debian 14.2.0-19) 14.2.0, 64-bit"
	const dumped, copied = "18.7 (Ubuntu 18.7-1.pgdg24.04+1)", "18.7 (Debian 18.7-1.pgdg13+5)"

	restored := judgeInputFixture(t)
	writeStepMeta(t, restored, server, `{"phase":"soak","postgres":{"version":"`+server+`","dump_server_version":"`+dumped+
		`","copy_server_version":"`+copied+`","settings":{"max_connections":"2000"}}}`)
	readAssembledInput(t, restored)
	rep, md, _ := judgeStep(t, restored)
	if r := rep.Run; r.PostgresVersion != server || r.DumpServerVersion != dumped || r.CopyServerVersion != copied {
		t.Errorf("report.json's run holds postgres_version %q, dump_server_version %q and copy_server_version %q; want %q, %q and %q",
			r.PostgresVersion, r.DumpServerVersion, r.CopyServerVersion, server, dumped, copied)
	}
	want := "# Load test report\n\nPostgreSQL: the server's `" + server + "` (meta.json postgres_version); the dump's `" + dumped +
		"` and the copy's `" + copied + "` (meta.json copy.postgres.dump_server_version and copy_server_version).\n\nRun tenfold,"
	if !strings.HasPrefix(md, want) {
		t.Errorf("REPORT.md of a restored copy does not open with\n%s\nit opens:\n%s", want, md[:min(len(md), len(want)+200)])
	}

	local := judgeInputFixture(t)
	writeStepMeta(t, local, server, "")
	readAssembledInput(t, local)
	rep, md, _ = judgeStep(t, local)
	if r := rep.Run; r.PostgresVersion != server || r.DumpServerVersion != "" || r.CopyServerVersion != "" {
		t.Errorf("report.json's run of a step with no copy holds postgres_version %q, dump_server_version %q and copy_server_version %q; want %q alone",
			r.PostgresVersion, r.DumpServerVersion, r.CopyServerVersion, server)
	}
	want = "# Load test report\n\nPostgreSQL: the server's `" + server + "` (meta.json postgres_version).\n\nRun tenfold,"
	if !strings.HasPrefix(md, want) || strings.Contains(md, "the dump's") {
		t.Errorf("REPORT.md of a step with no copy does not open with the server's version alone:\n%s\nit opens:\n%s", want, md[:min(len(md), len(want)+200)])
	}
}

// TestTheNodesDiskWritesAreReportedForEachDeviceAndNeverDecideTheExit: a step whose db-cpu.json
// holds the Postgres pod's node's disks, sda and nvme0n1 read and sdb left out, reports four lines
// for each disk read, its writes and bytes a second and their highest between two samples, each
// naming the node's disk, the times and db-cpu.json, and one unmeasured line for sdb with its
// reason; a reading with only a reason gives one unmeasured db.disk.writes_per_s. No line of them is
// gated, so a run whose gated lines pass exits 0 with them as without them.
func TestTheNodesDiskWritesAreReportedForEachDeviceAndNeverDecideTheExit(t *testing.T) {
	t.Parallel()
	final := map[string]float64{}
	httpObs(final, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 1000)...)
	client := liveClientFrames{MsFromCreatedAt: stat{N: 10, P50: 50, P90: 90, P95: 95, P99: 99, Max: 100}}
	in := judgeInputJSON{Window: windowSeries{Delta: final}, Families: []routeClass{{familyIssueRead, kindRead}}, CPUMinutesExpected: 30,
		Restarts: &podRestarts{}, ResultsMix: true, DeployMix: true, Copy: openChecks(10, 120, 1200),
		GitHubFake: &githubFakeWindow{Error: "connection refused"}, LiveClient: &client}
	cpu := cloudsqlCPUFile{Source: podCPUSource, Instance: "postgres-0", Metric: "cgroup cpu.stat usage_usec", UtilizationP95: 0.3, UtilizationMax: 0.4, Samples: 30}
	from, to := winStart.Add(2*time.Second), winStart.Add(30*time.Minute-3*time.Second)
	const leftOut = "the window's first sample, at 2026-12-01T12:00:02Z, holds no line of it"
	read := &podDiskReading{From: &from, To: &to,
		Devices: map[string]podDiskRates{
			"sda":     {WritesPerS: 6, BytesPerS: 51200, WritesPerSPeak5s: 9, BytesPerSPeak5s: 81920},
			"nvme0n1": {WritesPerS: 120, BytesPerS: 4096000, WritesPerSPeak5s: 300, BytesPerSPeak5s: 10240000},
		},
		LeftOut: map[string]string{"sdb": leftOut}}
	const noRate = "the window holds 1 good samples and no two apart in time, which a disk's rate needs"
	step := func(disk *podDiskReading) string {
		dir := t.TempDir()
		writeJudgeStepJSON(t, dir, judgeInputFile, in)
		writeJudgeStepJSON(t, dir, podCPUFileName, podCPUFile{cloudsqlCPUFile: cpu, Disk: disk})
		return dir
	}
	diskLines := func(ms []measure) map[string]measure {
		out := map[string]measure{}
		for _, m := range ms {
			if strings.HasPrefix(m.ID, "db.disk.") && m.ID != "db.disk.read_ops" && m.ID != "db.disk.write_ops" {
				out[m.ID] = m
			}
		}
		return out
	}

	without, _, code := judgeStep(t, step(nil))
	if code != exitAllPass {
		t.Fatalf("a run whose gated lines pass, with no disk reading, exits %d; want 0", code)
	}
	if got := diskLines(without.Measures); len(got) != 0 {
		t.Errorf("a db-cpu.json with no disk reading gives the disk lines %+v, want none", got)
	}

	rep, md, code := judgeStep(t, step(read))
	if code != exitAllPass {
		t.Errorf("a run whose gated lines pass exits %d with the node's disk lines, one of them unmeasured; want 0 as without them", code)
	}
	got := diskLines(rep.Measures)
	for _, c := range []struct {
		id, unit string
		value    float64
	}{
		{"db.disk.sda.writes_per_s", unitWritesPerSecond, 6},
		{"db.disk.sda.bytes_per_s", unitBytesPerSecond, 51200},
		{"db.disk.sda.writes_per_s_peak_5s", unitWritesPerSecond, 9},
		{"db.disk.sda.bytes_per_s_peak_5s", unitBytesPerSecond, 81920},
		{"db.disk.nvme0n1.writes_per_s", unitWritesPerSecond, 120},
		{"db.disk.nvme0n1.bytes_per_s", unitBytesPerSecond, 4096000},
		{"db.disk.nvme0n1.writes_per_s_peak_5s", unitWritesPerSecond, 300},
		{"db.disk.nvme0n1.bytes_per_s_peak_5s", unitBytesPerSecond, 10240000},
	} {
		m, ok := got[c.id]
		delete(got, c.id)
		dev := strings.Split(c.id, ".")[2]
		switch {
		case !ok:
			t.Errorf("no line %s", c.id)
		case m.Gated || m.State != measurePass || m.Value == nil || *m.Value != c.value || m.Unit != c.unit:
			t.Errorf("%s is %+v (value %v), want a reported %g %s", c.id, m, shown(m.Value), c.value, c.unit)
		case !strings.Contains(m.Reason, "the disk of the Postgres pod's node "+dev+", from 2026-12-01T12:00:02Z to 2026-12-01T12:29:57Z ("+podCPUFileName+")") ||
			!strings.Contains(m.Reason, "every process on the node writes to it, so it is reported, not gated"):
			t.Errorf("%s's reason %q does not name the node's disk, the times and %s, and why it is not gated", c.id, m.Reason, podCPUFileName)
		}
	}
	m, ok := got["db.disk.sdb.writes_per_s"]
	delete(got, "db.disk.sdb.writes_per_s")
	if !ok || m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, leftOut) ||
		!strings.Contains(m.Reason, "the disk of the Postgres pod's node sdb") {
		t.Errorf("the left-out disk's line is %+v (present %t), want reported, unmeasured, naming sdb and %q", m, ok, leftOut)
	}
	if len(got) != 0 {
		t.Errorf("the disk reading gives lines beyond each read disk's four and the left-out disk's one: %+v", got)
	}
	if !strings.Contains(md, "| db.disk.sdb.writes_per_s | unmeasured (reported) |") || !strings.Contains(md, "| db.disk.sda.writes_per_s | pass (reported) | 6 writes/s |") {
		t.Errorf("REPORT.md does not show the disk lines as reported:\n%s", md)
	}

	rep, _, code = judgeStep(t, step(&podDiskReading{Devices: map[string]podDiskRates{}, LeftOut: map[string]string{}, Reason: noRate}))
	if code != exitAllPass {
		t.Errorf("a run whose gated lines pass exits %d with a disk reading of only a reason; want 0", code)
	}
	got = diskLines(rep.Measures)
	if m, ok := got["db.disk.writes_per_s"]; len(got) != 1 || !ok || m.Gated || m.State != measureUnmeasured || !strings.Contains(m.Reason, noRate) ||
		!strings.Contains(m.Reason, podCPUFileName) {
		t.Errorf("a disk reading of only a reason gives %+v, want one reported, unmeasured db.disk.writes_per_s naming %s and %q", got, podCPUFileName, noRate)
	}
}

// TestThePeakConnectionsAreReportedBesideDispatchsShareOfProductionsMaxConnections: db.connections.max
// gives the run's peak of Postgres connections, from summary.json's resources.pg_conns_total.max,
// against Dispatch's share of production's max_connections, 2,000 less the other databases' 544 and
// PostgreSQL's 3: 1,453. Its reason names the peak, the share, production's 2,000 and the copy's own
// max_connections from copy-meta.json, says whether the copy's is production's and how many
// connections it lets Dispatch open beyond its share, and, for a peak above the share, says plainly
// that the run used connections production does not give Dispatch. The line is reported for a step
// with no layout, and never gated: a peak above the share leaves the exit as a peak within it.
func TestThePeakConnectionsAreReportedBesideDispatchsShareOfProductionsMaxConnections(t *testing.T) {
	t.Parallel()
	const share = "Dispatch's share, 1453 (production's max_connections 2000 less the other databases' 544 and PostgreSQL's 3 reserved)"
	const usedBeyond = "the run used"
	codes := map[float64]int{}
	for _, c := range []struct {
		name, copySetting string
		peak              float64
		state             measureState
		want              []string
	}{
		{"a peak above the share on a copy at production's 2000", "2000", 1600, measureFail, []string{
			"the run used 147 connections that production does not give Dispatch: the run's peak of Postgres connections to database dispatch, 1600 (summary.json resources.pg_conns_total.max), is above " + share,
			"the copy's max_connections is 2000 (copy-meta.json's postgres.settings.max_connections, which meta.json holds as copy), production's own, " +
				"and the copy holds Dispatch alone, so it lets Dispatch open 547 connections that production does not give it"}},
		{"a peak within the share on a copy at 800", "800", 600, measurePass, []string{
			"the run's peak of Postgres connections to database dispatch, 600 (summary.json resources.pg_conns_total.max), is within " + share,
			"the copy's max_connections is 800 (copy-meta.json's postgres.settings.max_connections, which meta.json holds as copy), not production's 2000, " +
				"at most Dispatch's share, so the copy gives Dispatch no connection that production does not"}},
		{"a peak within the share on a copy at 1600", "1600", 1453, measurePass, []string{
			"1453 (summary.json resources.pg_conns_total.max), is within " + share,
			"the copy's max_connections is 1600 (copy-meta.json's postgres.settings.max_connections, which meta.json holds as copy), not production's 2000, " +
				"and the copy holds Dispatch alone, so it lets Dispatch open 147 connections that production does not give it"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := judgeInputFixture(t)
			writeStepMeta(t, dir, "PostgreSQL 18.7", `{"phase":"soak","postgres":{"settings":{"max_connections":"`+c.copySetting+`"}}}`)
			writeJudgeStepJSON(t, dir, summaryFileName, summary{Resources: &resourcesSummary{PGConnsTotal: stat{N: 10, Max: c.peak}}})
			readAssembledInput(t, dir)
			rep, md, code := judgeStep(t, dir)
			codes[c.peak] = code
			m := measureByID(t, rep.Measures, measureDBConnectionsMax)
			if m.Gated || m.State != c.state || m.Value == nil || *m.Value != c.peak || m.Unit != unitCount || m.Limit == nil || *m.Limit != 1453 || m.Comparison != compareAtMost {
				t.Errorf("db.connections.max is %+v (value %v), want reported, %s, %g against at most 1453", m, shown(m.Value), c.state, c.peak)
			}
			for _, want := range c.want {
				if !strings.Contains(m.Reason, want) {
					t.Errorf("db.connections.max's reason lacks %q:\n%s", want, m.Reason)
				}
			}
			if above := c.peak > 1453; strings.HasPrefix(m.Reason, usedBeyond) != above {
				t.Errorf("a peak of %g: the reason says the run used connections production does not give Dispatch %t, want %t:\n%s",
					c.peak, strings.HasPrefix(m.Reason, usedBeyond), above, m.Reason)
			}
			if !strings.Contains(md, "| "+measureDBConnectionsMax+" | "+string(c.state)+" (reported) |") {
				t.Errorf("REPORT.md does not show db.connections.max as reported %s:\n%s", c.state, md)
			}
			if _, named := reportExit(rep.Measures); slices.Contains(named, measureDBConnectionsMax) {
				t.Errorf("the exit (%d) names db.connections.max among %v", code, named)
			}
		})
	}

	if codes[1600] != codes[600] || codes[1600] != codes[1453] {
		t.Errorf("a peak above Dispatch's share exits %d, peaks within it %d and %d; want the same exit", codes[1600], codes[600], codes[1453])
	}

	bare := judgeInputFixture(t)
	readAssembledInput(t, bare)
	rep, _, _ := judgeStep(t, bare)
	m := measureByID(t, rep.Measures, measureDBConnectionsMax)
	if m.Gated || m.State != measureUnmeasured || m.Value != nil ||
		!strings.Contains(m.Reason, "summary.json holds no resources.pg_conns_total reading, so the run's peak is not known beside "+share) ||
		!strings.Contains(m.Reason, `the copy's max_connections is not known: copy-meta.json's postgres.settings.max_connections, which meta.json holds as copy, is ""`) {
		t.Errorf("a step with no connections reading and no copy gives db.connections.max %+v, want reported, unmeasured, saying neither was read", m)
	}
}

// TestTheRunnersPeakWorkingSetIsReportedBesideItsLimit: runner.memory.peak gives the highest working
// set (memory.current less inactive_file) of the runner container's good samples in the step's
// cgroup.jsonl, which the sampler writes every 5 s across the run, in GiB beside that sample's
// memory.max, with the time it was read. Another role's larger working set, a larger memory.current
// that is mostly inactive files and a failed read do not make it. The line is reported, never gated;
// with no cgroup.jsonl, or one holding no good sample of the runner, it is unmeasured with the reason.
func TestTheRunnersPeakWorkingSetIsReportedBesideItsLimit(t *testing.T) {
	t.Parallel()
	const id = "runner.memory.peak"
	const gib = int64(1) << 30
	good := func(at time.Time, role, deployment, container string, current, inactive int64, limit string) string {
		return fmt.Sprintf(`{"at":"%s","role":"%s","deployment":"%s","pod":"%s-7x9kq","container":"%s","usage_usec":5000000,"throttled_usec":0,"cpu_max":"800000 100000","memory_current":%d,"inactive_file":%d,"memory_max":"%s","diskstats":[],"error":""}`,
			at.Format(time.RFC3339Nano), role, deployment, role, container, current, inactive, limit)
	}
	failed := func(at time.Time) string {
		return fmt.Sprintf(`{"at":"%s","role":"runner","deployment":"","pod":"runner-7x9kq","container":"runner","usage_usec":null,"throttled_usec":null,"cpu_max":"","memory_current":null,"inactive_file":null,"memory_max":"","error":"the kubectl exec stream ended or went silent for 30 s: "}`,
			at.Format(time.RFC3339Nano))
	}
	limit := fmt.Sprint(16 * gib)
	writeSamples := func(dir string, lines ...string) {
		if err := os.WriteFile(filepath.Join(dir, "cgroup.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	dir := judgeInputFixture(t)
	writeSamples(dir,
		good(winStart.Add(-2*time.Hour), "runner", "", "runner", 6*gib, gib, limit),
		good(winStart.Add(10*time.Minute), "dispatch", "dispatch", "envoy-dispatch", 30*gib, 0, fmt.Sprint(32*gib)),
		good(winStart.Add(10*time.Minute), "runner", "", "runner", 12*gib, gib/2, limit),
		good(winStart.Add(20*time.Minute), "runner", "", "runner", 13*gib, 4*gib, limit),
		failed(winStart.Add(25*time.Minute)))
	readAssembledInput(t, dir)
	rep, md, _ := judgeStep(t, dir)
	m := measureByID(t, rep.Measures, id)
	if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != 11.5 || m.Unit != unitGiB ||
		m.Limit == nil || *m.Limit != 16 || m.Comparison != compareAtMost {
		t.Errorf("%s is %+v (value %v, limit %v), want reported, pass, 11.5 GiB at most 16", id, m, shown(m.Value), shown(m.Limit))
	}
	if !strings.Contains(m.Reason, "2026-12-01T12:10:00Z") {
		t.Errorf("%s's reason does not give the peak's time, 2026-12-01T12:10:00Z:\n%s", id, m.Reason)
	}
	if !strings.Contains(md, "| "+id+" | pass (reported) | 11.5 GiB | <= 16 |") {
		t.Errorf("REPORT.md does not show %s as reported, 11.5 GiB at most 16:\n%s", id, md)
	}
	if _, named := reportExit(rep.Measures); slices.Contains(named, id) {
		t.Errorf("the exit names %s among %v", id, named)
	}

	for _, c := range []struct {
		name  string
		lines []string
	}{
		{"no cgroup.jsonl", nil},
		{"no good sample of the runner", []string{
			good(winStart.Add(10*time.Minute), "dispatch", "dispatch", "envoy-dispatch", 30*gib, 0, fmt.Sprint(32*gib)),
			failed(winStart.Add(25 * time.Minute))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := judgeInputFixture(t)
			if c.lines != nil {
				writeSamples(dir, c.lines...)
			}
			readAssembledInput(t, dir)
			rep, _, _ := judgeStep(t, dir)
			m := measureByID(t, rep.Measures, id)
			if m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "cgroup.jsonl") {
				t.Errorf("with %s, %s is %+v, want reported, unmeasured, naming cgroup.jsonl", c.name, id, m)
			}
		})
	}
}

// TestTheTextTreeFillIsReportedAtTheWindowsStart: text_tree_fill.rows_left_at_start reads the
// display tree fill's lines in the Dispatch pods' logs: 0 when the fill's finished line comes before
// the window's start, else the rows left its last line before the start gives; its reason gives the
// fill's start, end and rate, and the wait before the window. text_trees.rows_at_window_start and
// _end give the rows of the fill's version that loadgen background read at each edge. The lines are
// reported, never gated; with no pod logs, the fill line is unmeasured with the reason.
func TestTheTextTreeFillIsReportedAtTheWindowsStart(t *testing.T) {
	t.Parallel()
	const id, startID, endID = "text_tree_fill.rows_left_at_start", "text_trees.rows_at_window_start", "text_trees.rows_at_window_end"
	fill := func(at time.Time, msg, rest string) string {
		return fmt.Sprintf("time=%s level=INFO msg=%q version=10 %s", at.Format(time.RFC3339Nano), msg, rest)
	}
	began := func(at time.Time, left int) string {
		return fill(at, "dispatch: display tree fill began", fmt.Sprintf("through=2026-11-30T00:00:00Z kind=comment rows_left=%d", left))
	}
	progress := func(at time.Time, rows, seconds, left int) string {
		return fill(at, "dispatch: display tree fill progress", fmt.Sprintf("rows=%d texts=%d batches=3 seconds=%d rows_per_second=%g rested_seconds=1 rows_left=%d left_seconds=9",
			rows, rows, seconds, float64(rows)/float64(seconds), left))
	}
	finished := func(at time.Time, rows, seconds int) string {
		return fill(at, "dispatch: display tree fill", fmt.Sprintf("rows=%d texts=%d batches=9 finished=true seconds=%d rested_seconds=1", rows, rows, seconds))
	}
	request := fmt.Sprintf(`time=%s level=INFO msg="http request" method=GET route="/api/v1/issues/{key}" status=200 elapsed_ms=12 bytes=10`, winStart.Add(time.Minute).Format(time.RFC3339Nano))
	edges := func(dir string, start, end int64) {
		for _, e := range []struct {
			file string
			at   time.Time
			rows int64
		}{{backgroundStartFile, winStart, start}, {backgroundEndFile, winStart.Add(30 * time.Minute), end}} {
			writeJudgeStepJSON(t, dir, e.file, backgroundFile{Phase: "x", Multiple: 1, At: e.at, Loops: []backgroundLoop{{Loop: "outbox", Unit: "events", How: "counted"}},
				TextTrees: &textTreeFillState{Version: 10, Rows: &e.rows, Done: e.rows >= 9000}})
		}
	}
	writeLog := func(dir string, lines ...string) {
		if err := os.WriteFile(filepath.Join(dir, "final-metrics-dispatch-7x9kq.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name    string
		lines   []string
		edges   [2]int64
		wait    *treeFillWait
		want    float64
		reasons []string
	}{
		{"finished before the window", []string{
			began(winStart.Add(-2*time.Hour), 9000),
			progress(winStart.Add(-110*time.Minute), 3000, 600, 6000),
			finished(winStart.Add(-90*time.Minute), 9000, 1800),
			request}, [2]int64{9000, 9000}, &treeFillWait{BoundSeconds: 3600, WaitedSeconds: 0, Ended: "finished"}, 0,
			[]string{"began 2026-12-01T10:00:00Z with 9000 rows left", "finished 2026-12-01T10:30:00Z: 9000 rows in 1800 s, 5 rows/s", "ended finished after 0 s of its 3600 s bound"}},
		{"rows left at the window's start", []string{
			began(winStart.Add(-time.Hour), 90000),
			progress(winStart.Add(-10*time.Minute), 15000, 3000, 75000),
			finished(winStart.Add(20*time.Minute), 90000, 4800),
			request}, [2]int64{15500, 90000}, &treeFillWait{BoundSeconds: 600, WaitedSeconds: 600, Ended: "bound", RowsLeft: new(int64(76000))}, 75000,
			[]string{"began 2026-12-01T11:00:00Z with 90000 rows left", "at 2026-12-01T11:50:00Z: 15000 rows in 3000 s, 5 rows/s, 75000 left",
				"finished 2026-12-01T12:20:00Z, in the window", "ended at its bound after 600 s of its 600 s bound with 76000 rows left"}},
		{"finished in under a second", []string{
			began(winStart.Add(-time.Hour), 4),
			finished(winStart.Add(-time.Hour), 4, 0),
			request}, [2]int64{9000, 9000}, &treeFillWait{BoundSeconds: 3600, WaitedSeconds: 0, Ended: "finished"}, 0,
			[]string{"began 2026-12-01T11:00:00Z with 4 rows left", "finished 2026-12-01T11:00:00Z: 4 rows in under a second"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := judgeInputFixture(t)
			writeLog(dir, c.lines...)
			edges(dir, c.edges[0], c.edges[1])
			if c.wait != nil {
				writeJudgeStepJSON(t, dir, treeFillWaitFile, c.wait)
			}
			readAssembledInput(t, dir)
			rep, md, _ := judgeStep(t, dir)
			m := measureByID(t, rep.Measures, id)
			if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != c.want || m.Unit != unitCount {
				t.Errorf("%s is %+v (value %v), want reported, %g rows", id, m, shown(m.Value), c.want)
			}
			for _, r := range c.reasons {
				if !strings.Contains(m.Reason, r) {
					t.Errorf("%s's reason lacks %q:\n%s", id, r, m.Reason)
				}
			}
			if strings.Contains(m.Reason, "Inf") || strings.Contains(m.Reason, "NaN") {
				t.Errorf("%s's reason gives a rate that is no number:\n%s", id, m.Reason)
			}
			for i, edge := range []string{startID, endID} {
				e := measureByID(t, rep.Measures, edge)
				if e.Gated || e.State != measurePass || e.Value == nil || *e.Value != float64(c.edges[i]) || !strings.Contains(e.Reason, "version 10") {
					t.Errorf("%s is %+v (value %v), want reported, %d rows of version 10", edge, e, shown(e.Value), c.edges[i])
				}
			}
			if !strings.Contains(md, "| "+id+" | pass (reported) | ") {
				t.Errorf("REPORT.md does not show %s as reported:\n%s", id, md)
			}
			if _, named := reportExit(rep.Measures); slices.Contains(named, id) || slices.Contains(named, startID) {
				t.Errorf("the exit names the text tree fill's lines among %v", named)
			}
		})
	}

	t.Run("no pod logs", func(t *testing.T) {
		dir := judgeInputFixture(t)
		if err := os.Remove(filepath.Join(dir, "final-metrics-pod.log")); err != nil {
			t.Fatal(err)
		}
		readAssembledInput(t, dir)
		rep, _, _ := judgeStep(t, dir)
		m := measureByID(t, rep.Measures, id)
		if m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "final-metrics-<pod>.log") {
			t.Errorf("with no pod logs, %s is %+v, want reported, unmeasured, naming final-metrics-<pod>.log", id, m)
		}
		if e := measureByID(t, rep.Measures, startID); e.State != measureUnmeasured || !strings.Contains(e.Reason, backgroundStartFile) {
			t.Errorf("with no background count, %s is %+v, want unmeasured naming %s", startID, e, backgroundStartFile)
		}
	})
}
