package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

type judgedStep struct {
	Run        reportRun        `json:"run"`
	Measures   []measure        `json:"measures"`
	Production reportProduction `json:"production"`
}

func judgeStep(t *testing.T, dir string, flags ...string) (judgedStep, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code, _ := runLoadgen(append([]string{"judge", "-step", dir}, flags...), &stdout, &stderr)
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
	otherLines := []string{"db.disk.read_ops", "db.disk.write_ops", measureDiskCopyBytes, measureDiskProjectionBytes, measureDiskTenfoldGiB}
	diskLines := func(ms []measure) map[string]measure {
		out := map[string]measure{}
		for _, m := range ms {
			if strings.HasPrefix(m.ID, "db.disk.") && !slices.Contains(otherLines, m.ID) {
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

// TestTheReportSharesTheWindowsDatabaseTimeByStatement: the 10 statements with the most execution
// time in the window are each reported, not gated, with their share of every statement's time in
// the window, read from pg-statements.json's whole readings at both edges and not from its top list
// alone, and with the start of their query on one line. Of 10,000 ms in the window, statement 101
// ran 3,000 ms (0.3), statement 102 1,000 ms (0.1) and statements 103 to 112 500 ms each (0.05); ten
// statements the top list leaves out ran the other 1,000 ms. Statements 111 and 112, ranked after
// the first ten, get no line. A dealloc rise marks each line partial, and a file with no readings at
// the edges leaves each line unmeasured.
func TestTheReportSharesTheWindowsDatabaseTimeByStatement(t *testing.T) {
	t.Parallel()
	const longQuery = "select i.key, i.title, i.status, i.priority, i.assignee, i.rank from issues i\n  where i.project = $1 order by i.rank limit $2"
	const longStart = "select i.key, i.title, i.status, i.priority, i.assignee, i.rank from issues i wh"
	query := func(q int64) string {
		if q == 101 {
			return longQuery
		}
		return fmt.Sprintf("select * from table_%d where id = $1", q)
	}
	increases := map[int64]float64{101: 3000, 102: 1000}
	for q := int64(103); q <= 112; q++ {
		increases[q] = 500
	}
	var start, end []pgStatementReading
	var top []rankedStatement
	for q := int64(101); q <= 112; q++ {
		start = append(start, pgStatementReading{QueryID: q, Calls: 10, TotalExecTime: 7000, Query: query(q)})
		end = append(end, pgStatementReading{QueryID: q, Calls: 20, TotalExecTime: 7000 + increases[q], Query: query(q)})
		top = append(top, rankedStatement{QueryID: q, Query: query(q), CallsIncrease: 10, TotalExecTimeIncrease: increases[q]})
	}
	for q := int64(201); q <= 210; q++ {
		end = append(end, pgStatementReading{QueryID: q, Calls: 1, TotalExecTime: 100, Query: query(q)})
	}
	judged := func(partial bool, start, end []pgStatementReading) []measure {
		dir := judgeInputFixture(t)
		writeJudgeStepJSON(t, dir, pgStatementsFileName, pgStatementsOut{Statements: top, StatementsPartial: partial,
			StatementsStart: start, StatementsEnd: end, LockWaits: []pgLockWaitGroup{}})
		readAssembledInput(t, dir)
		rep, _, _ := judgeStep(t, dir)
		return rep.Measures
	}
	want := []struct {
		query int64
		share float64
	}{{101, 0.3}, {102, 0.1}, {103, 0.05}, {104, 0.05}, {105, 0.05}, {106, 0.05}, {107, 0.05}, {108, 0.05}, {109, 0.05}, {110, 0.05}}

	whole := judged(false, start, end)
	for _, w := range want {
		id := fmt.Sprintf("db.statement.%d.time_share", w.query)
		m := measureByID(t, whole, id)
		if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != w.share || m.Unit != unitRatio {
			t.Errorf("%s is %+v (value %v), want a reported share of %g", id, m, shown(m.Value), w.share)
		}
		if strings.Contains(m.Reason, "partial") {
			t.Errorf("%s is marked partial with no dealloc rise: %s", id, m.Reason)
		}
		text := query(w.query)
		if w.query == 101 {
			text = longStart
		}
		if !strings.Contains(m.Reason, text) || strings.Contains(m.Reason, "\n") || strings.Contains(m.Reason, "limit $2") {
			t.Errorf("%s's reason does not give the start of its query, about 80 characters on one line, %q:\n%s", id, text, m.Reason)
		}
	}
	bareText := t.TempDir()
	step := judgeInputFixture(t)
	writeJudgeStepJSON(t, step, pgStatementsFileName, pgStatementsOut{Statements: top, StatementsStart: start, StatementsEnd: end, LockWaits: []pgLockWaitGroup{}})
	if err := runJudgeInput([]string{"-step", step, "-out", bareText, "-no-statement-text"}); err != nil {
		t.Fatalf("judge-input -no-statement-text: %v", err)
	}
	shipped, err := os.ReadFile(filepath.Join(bareText, judgeInputFile))
	if err != nil {
		t.Fatal(err)
	}
	in, _, err := readJudgeInput(bareText)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Statements) != len(top) || bytes.Contains(shipped, []byte("where id = $1")) || bytes.Contains(shipped, []byte("from issues i")) {
		t.Errorf("judge-input -no-statement-text kept %d of %d statements, or the text of one:\n%s", len(in.Statements), len(top), shipped)
	}
	for i, s := range in.Statements {
		if s.QueryID != top[i].QueryID || s.TotalExecTimeIncrease != top[i].TotalExecTimeIncrease {
			t.Errorf("judge-input -no-statement-text gives statement %d as %+v, want queryid %d and its times", i, s, top[i].QueryID)
		}
	}
	for _, id := range []string{"db.statement.111.time_share", "db.statement.112.time_share", "db.statement.201.time_share"} {
		if hasMeasure(whole, id) {
			t.Errorf("%s is reported beside the window's 10 statements of most time", id)
		}
	}

	for _, w := range want {
		id := fmt.Sprintf("db.statement.%d.time_share", w.query)
		if m := measureByID(t, judged(true, start, end), id); m.Value == nil || *m.Value != w.share || !strings.Contains(m.Reason, "partial") {
			t.Errorf("after a dealloc rise %s is %+v (value %v), want %g marked partial", id, m, shown(m.Value), w.share)
		}
	}

	bare := judged(false, nil, nil)
	for _, w := range want {
		id := fmt.Sprintf("db.statement.%d.time_share", w.query)
		if m := measureByID(t, bare, id); m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, pgStatementsFileName) {
			t.Errorf("with no readings at the edges %s is %+v, want reported, unmeasured, naming %s", id, m, pgStatementsFileName)
		}
	}
}

// TestTheReportSharesTheWindowsDatabaseTimeOfTheIssueList: route.GET /api/v1/issues.db_ms_share is
// GET /api/v1/issues's share of the db_ms of every request line in the window, over every Dispatch
// pod's log, reported and not gated. Two pods log 1,000 ms in the window, 250 of them on the list's
// two lines; a list line before the window does not count. A line in the window with no db_ms
// leaves the share unmeasured.
func TestTheReportSharesTheWindowsDatabaseTimeOfTheIssueList(t *testing.T) {
	t.Parallel()
	line := func(at time.Time, route string, dbMs int) string {
		s := "time=" + at.Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: request" method=GET route=` + route +
			" path=" + strings.ReplaceAll(route, "{key}", "FIXT-1") + ` caller_kind=shared-token caller="" status=200 elapsed_ms=40 bytes=1200`
		if dbMs >= 0 {
			s += fmt.Sprintf(" db_ms=%d db_calls=2", dbMs)
		}
		return s + "\n"
	}
	in := winStart.Add(time.Minute)
	logs := map[string]string{
		"final-metrics-a.log": line(in, "/api/v1/issues", 100) + line(in, "/api/v1/issues/{key}", 250) + line(in, "/api/v1/issues/{key}", 250) +
			line(winStart.Add(-time.Second), "/api/v1/issues", 9000),
		"final-metrics-b.log": line(in, "/api/v1/issues", 150) + line(in, "/api/v1/issues/{key}", 250),
	}
	judged := func() []measure {
		dir := judgeInputFixture(t)
		if err := os.Remove(filepath.Join(dir, "final-metrics-pod.log")); err != nil {
			t.Fatal(err)
		}
		for name, text := range logs {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		readAssembledInput(t, dir)
		rep, _, _ := judgeStep(t, dir)
		return rep.Measures
	}
	const id = "route.GET /api/v1/issues.db_ms_share"
	m := measureByID(t, judged(), id)
	if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != 0.25 || m.Unit != unitRatio ||
		m.Basis == nil || *m.Basis != (measureBasis{AtOrBelow: 250, Total: 1000}) {
		t.Errorf("%s is %+v (value %v, basis %+v), want a reported 0.25 of 250 in 1000 ms", id, m, shown(m.Value), m.Basis)
	}

	logs["final-metrics-b.log"] += line(in, "/api/v1/priorities", -1)
	if m := measureByID(t, judged(), id); m.Gated || m.State != measureUnmeasured || m.Value != nil {
		t.Errorf("with a request line in the window that gives no db_ms %s is %+v, want reported and unmeasured", id, m)
	}
}

// TestTheReportSaysHowListProjectsAreDrawn: a mix run's REPORT.md mix line names the routes whose
// query the replay fills with a project, and gives the three largest projects' shares of their
// draws, each project's issues at the copy over all of them (copy.json's spans of at least one
// issue); report.json's run holds the same.
func TestTheReportSaysHowListProjectsAreDrawn(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	b, err := os.ReadFile(filepath.Join(dir, summaryFileName))
	if err != nil {
		t.Fatal(err)
	}
	var sum summary
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	sum.Mix.MixMode = mixModeOriginal
	writeJudgeStepJSON(t, dir, summaryFileName, sum)
	writeJudgeStepJSON(t, dir, copyRecordFile, copyRecord{Schema: copySchema, Multiple: 10, ProjectSpans: []copyProjectSpan{
		{Project: "OPS", Issues: 120}, {Project: "INFRA", Issues: 337}, {Project: "EMPTY", Issues: 0}, {Project: "LINUX", Issues: 139},
		{Project: "DOCS", Issues: 100}, {Project: "VLX", Issues: 224}, {Project: "MISC", Issues: 80},
	}})
	readAssembledInput(t, dir)
	rep, md, _ := judgeStep(t, dir)
	routes := []string{"GET /api/v1/asks/open", "GET /api/v1/issues", "GET /api/v1/near-copy-checks", "GET /api/v2/issues"}
	largest := []reportProjectShare{{Project: "INFRA", Issues: 337, Share: 0.337}, {Project: "VLX", Issues: 224, Share: 0.224}, {Project: "LINUX", Issues: 139, Share: 0.139}}
	if d := rep.Run.ListDraws; d == nil || !slices.Equal(d.Routes, routes) || !slices.Equal(d.Largest, largest) {
		t.Errorf("report.json's run gives the list draws %+v, want the routes %q and the largest %+v", d, routes, largest)
	}
	var line string
	for l := range strings.SplitSeq(md, "\n") {
		if strings.HasPrefix(l, "Mix mode ") {
			line = l
		}
	}
	var named []string
	for _, m := range regexp.MustCompile("`(GET [^`]+)`").FindAllStringSubmatch(line, -1) {
		named = append(named, m[1])
	}
	if !slices.Equal(named, routes) {
		t.Errorf("REPORT.md's mix line names the routes %q, want %q: %s", named, routes, line)
	}
	for _, share := range []string{"`INFRA` 33.7%", "`VLX` 22.4%", "`LINUX` 13.9%"} {
		if !strings.Contains(line, share) {
			t.Errorf("REPORT.md's mix line does not give %s: %s", share, line)
		}
	}
}

func judgedMixLine(t *testing.T, change func(*mixRecord)) (judgedStep, string) {
	t.Helper()
	dir := judgeInputFixture(t)
	b, err := os.ReadFile(filepath.Join(dir, summaryFileName))
	if err != nil {
		t.Fatal(err)
	}
	var sum summary
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	sum.Mix.MixMode = mixModeOriginal
	change(sum.Mix)
	writeJudgeStepJSON(t, dir, summaryFileName, sum)
	readAssembledInput(t, dir)
	rep, md, _ := judgeStep(t, dir)
	for l := range strings.SplitSeq(md, "\n") {
		if strings.HasPrefix(l, "Mix mode ") {
			return rep, l
		}
	}
	t.Fatalf("REPORT.md has no mix line:\n%s", md)
	return rep, ""
}

// TestTheMixLineNamesTheDayTheUploadSizesAreOf: REPORT.md's mix line and report.json's run name
// how many uploads the run's upload sizes are drawn from, the window they are dated in on the copy
// and the reason for that day. A summary from before the reason was recorded still names the
// window, and one that read no upload names nothing.
func TestTheMixLineNamesTheDayTheUploadSizesAreOf(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
	uploads := mixUploadCounts{Of: mixUploadsOfLastFullDay, DayFrom: from, DayTo: from.Add(24 * time.Hour), DayFiles: 417, DayBytes: 5190,
		Why: "the last full day of the copy is 2026-11-30"}
	window := []string{"417 uploads", "2026-12-01T06:00:00Z", "2026-12-02T06:00:00Z"}
	rep, line := judgedMixLine(t, func(m *mixRecord) { m.Uploads = uploads })
	if rep.Run.Uploads == nil || *rep.Run.Uploads != uploads {
		t.Errorf("report.json's run names the uploads %+v, want %+v", rep.Run.Uploads, uploads)
	}
	for _, want := range append(slices.Clone(window), uploads.Why) {
		if !strings.Contains(line, want) {
			t.Errorf("REPORT.md's mix line does not say %q: %s", want, line)
		}
	}
	old := uploads
	old.Of, old.Why = mixUploadsOfDay, ""
	_, line = judgedMixLine(t, func(m *mixRecord) { m.Uploads = old })
	for _, want := range window {
		if !strings.Contains(line, want) {
			t.Errorf("for a summary that gives no reason, REPORT.md's mix line does not say %q: %s", want, line)
		}
	}
	none := uploads
	none.DayFiles, none.DayBytes = 0, 0
	if rep, line := judgedMixLine(t, func(m *mixRecord) { m.Uploads = none }); rep.Run.Uploads != nil || strings.Contains(line, "upload") {
		t.Errorf("a summary that read no upload gives report.json's %+v and the mix line %q, want neither naming a day", rep.Run.Uploads, line)
	}
}

// TestTheMixLineNamesWhoTheRunActsAs: REPORT.md's mix line names the run's sessions' source (the
// copy's sessions that wrote an event in census.live_sessions' copy window, how many at each
// replica, how many replicas and the run's sessions they were cycled to) and its people's source
// (the copy's logins with an inbox, how many and how a route's person requests are spread over
// them), and report.json's run holds the same; a summary that records neither names neither.
func TestTheMixLineNamesWhoTheRunActsAs(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 1, 4, 37, 0, 0, time.UTC)
	callers := &mixCallers{Sessions: mixSessionsDrawn{From: from, To: from.Add(24 * time.Hour), PerReplica: 1234, Replicas: 10, RunSessions: 22890},
		People: mixPeopleDrawn{Logins: 412}}
	judged := func(callers *mixCallers) (judgedStep, string) {
		return judgedMixLine(t, func(m *mixRecord) { m.Callers = callers })
	}
	rep, line := judged(callers)
	if !reflect.DeepEqual(rep.Run.Callers, callers) {
		t.Errorf("report.json's run names the callers %+v, want %+v", rep.Run.Callers, callers)
	}
	for _, want := range []string{"1234 sessions", "2026-12-01T04:37:00Z", "2026-12-02T04:37:00Z", "10 replicas", "12340 ids cycled to the run's 22890",
		"412 logins with an inbox", "peers.caller_kinds.user.callers"} {
		if !strings.Contains(line, want) {
			t.Errorf("REPORT.md's mix line does not say %q: %s", want, line)
		}
	}
	roster := &mixCallers{Sessions: mixSessionsDrawn{Roster: true, RunSessions: 22890}, People: mixPeopleDrawn{Logins: 412}}
	if _, line := judged(roster); !strings.Contains(line, "the 22890 sessions of its roster-sessions.json") || strings.Contains(line, "cycled") || !strings.Contains(line, "412 logins with an inbox") {
		t.Errorf("for a run with a roster, REPORT.md's mix line does not name it: %s", line)
	}
	if rep, line := judged(nil); rep.Run.Callers != nil || strings.Contains(line, "sessions") || strings.Contains(line, "logins") {
		t.Errorf("a summary that records no callers gives report.json's %+v and the mix line %q, want neither naming them", rep.Run.Callers, line)
	}
}

// TestTheReportGivesEachMixChangeOnALine: REPORT.md gives each change of report.json's
// run.mix_changes on a line of its own, in order, with the same numbers; each entry gives its
// record's numbers: a move's or an add's share and callers, a redraw's N and whether it was given or
// measured, a measured N's B, project, bytes, issues and read time, and an unmeasured one's reason.
// A run with no change has no such line.
func TestTheReportGivesEachMixChangeOnALine(t *testing.T) {
	t.Parallel()
	judged := func(changes []mixChange) (judgedStep, []string) {
		dir := judgeInputFixture(t)
		b, err := os.ReadFile(filepath.Join(dir, summaryFileName))
		if err != nil {
			t.Fatal(err)
		}
		var sum summary
		if err := json.Unmarshal(b, &sum); err != nil {
			t.Fatal(err)
		}
		sum.Mix.Changes = changes
		writeJudgeStepJSON(t, dir, summaryFileName, sum)
		readAssembledInput(t, dir)
		rep, md, _ := judgeStep(t, dir)
		var lines []string
		for l := range strings.SplitSeq(md, "\n") {
			if strings.HasPrefix(l, "Mix change: ") {
				lines = append(lines, l)
			}
		}
		return rep, lines
	}
	readAt := time.Date(2026, 12, 28, 4, 2, 40, 0, time.UTC)
	const reason = "a dry plan lists no project of the copy"
	cases := []struct {
		change mixChange
		want   []string
	}{
		{mixChange{Text: "move 0.5 GET /api/v1/issues/{key} -> GET /api/v2/issues/{key} callers=session", Op: "move", Share: 0.5,
			Source: "GET /api/v1/issues/{key}", Target: "GET /api/v2/issues/{key}", Callers: "session"}, []string{"0.5", "session"}},
		{mixChange{Text: "add GET /api/v2/issues/{key}?exclude=artifacts like GET /api/v1/issues/{key} share=0.25", Op: "add", Share: 0.25,
			Source: "GET /api/v1/issues/{key}", Target: "GET /api/v2/issues/{key}?exclude=artifacts"}, []string{"0.25"}},
		{mixChange{Text: "redraw GET /api/v2/issues max-issues=2000", Op: mixRedrawOp, Target: "GET /api/v2/issues", MaxIssues: 2000,
			Redraw: &mixRedraw{N: 2000, Source: mixRedrawGiven}}, []string{"2000", mixRedrawGiven}},
		{mixChange{Text: "redraw GET /api/v1/issues max-bytes=5000000", Op: mixRedrawOp, Target: "GET /api/v1/issues", MaxBytes: 5000000,
			Redraw: &mixRedraw{N: 19607, Source: mixRedrawMeasured, Project: "CHARLIE", Bytes: 1530000, Issues: 6000, BytesPerIssue: 255, ReadAt: readAt}},
			[]string{"19607", mixRedrawMeasured, "255", "CHARLIE", "1530000", "6000", readAt.Format(time.RFC3339)}},
		{mixChange{Text: "redraw GET /api/v1/asks/open max-bytes=100000", Op: mixRedrawOp, Target: "GET /api/v1/asks/open", MaxBytes: 100000,
			Redraw: &mixRedraw{Source: mixRedrawUnmeasured, Reason: reason}}, []string{mixRedrawUnmeasured, reason}},
		{mixChange{Text: "add PATCH /api/v1/issues/{key} like PATCH /api/v1/issues/{key} callers=user one-project per-hour=2020", Op: "add", PerHour: 2020,
			Source: "PATCH /api/v1/issues/{key}", Target: "PATCH /api/v1/issues/{key} board-move", Callers: "user",
			OneProject: &mixOneProject{Project: "FIXT", Source: mixOneProjectMostCreates, Creates: 90, OpenIssues: new(41)}},
			[]string{"2020", "user", "FIXT", "90", "41"}},
	}
	changes := make([]mixChange, len(cases))
	for i, c := range cases {
		changes[i] = c.change
	}
	numbers := regexp.MustCompile(`\d+(?:\.\d+)?`)
	number := regexp.MustCompile(`^\d+(?:\.\d+)?$`)
	rep, lines := judged(changes)
	if len(rep.Run.MixChanges) != len(cases) {
		t.Fatalf("report.json's run.mix_changes holds %q, want the %d changes of summary.json", rep.Run.MixChanges, len(cases))
	}
	for i, c := range cases {
		entry := rep.Run.MixChanges[i]
		given, ok := strings.CutPrefix(entry, c.change.Text)
		if !ok {
			t.Errorf("report.json's change %d is %q, want it to open with %q", i, entry, c.change.Text)
			continue
		}
		for _, w := range c.want {
			if number.MatchString(w) && !slices.Contains(numbers.FindAllString(given, -1), w) || !number.MatchString(w) && !strings.Contains(given, w) {
				t.Errorf("report.json's change %q does not give its record's %s", entry, w)
			}
		}
	}
	if len(lines) != len(rep.Run.MixChanges) {
		t.Fatalf("REPORT.md gives the changes on %d lines, want one for each of report.json's %d: %q", len(lines), len(rep.Run.MixChanges), lines)
	}
	for i, line := range lines {
		entry := rep.Run.MixChanges[i]
		if got, want := numbers.FindAllString(line, -1), numbers.FindAllString(entry, -1); !strings.Contains(line, cases[i].change.Text) || !slices.Equal(got, want) {
			t.Errorf("REPORT.md's line %d is %q, numbers %q; want report.json's change %q, numbers %q", i, line, got, entry, want)
		}
	}
	if rep, lines := judged(nil); len(rep.Run.MixChanges) != 0 || len(lines) != 0 {
		t.Errorf("a run with no change gives report.json %q and REPORT.md %q, want neither a change", rep.Run.MixChanges, lines)
	}
}

// TestTheReportGivesEachOneProjectLineItsOwnTimes: report.json gives each one-project line its count,
// its p50, p95 and p99 against the writes' 500 ms and 2 s, its 5xx answers and its refusals, beside
// the mix's entries, and names the project; REPORT.md says above its lines that the run decides
// nothing about the load at ten times. A line that the replay sent short has no times. A summary.json
// of a run with no such line, as an older run wrote it, has none of these.
func TestTheReportGivesEachOneProjectLineItsOwnTimes(t *testing.T) {
	t.Parallel()
	const creates, moves = "POST /api/v1/issues one-project", "PATCH /api/v1/issues/{key} board-move"
	judged := func(edit func(*summary)) (judgedStep, string) {
		dir := judgeInputFixture(t)
		b, err := os.ReadFile(filepath.Join(dir, summaryFileName))
		if err != nil {
			t.Fatal(err)
		}
		var sum summary
		if err := json.Unmarshal(b, &sum); err != nil {
			t.Fatal(err)
		}
		edit(&sum)
		writeJudgeStepJSON(t, dir, summaryFileName, sum)
		readAssembledInput(t, dir)
		rep, md, _ := judgeStep(t, dir)
		return rep, md
	}
	lined := func(sum *summary) {
		one := &mixOneProject{Project: "FIXT", Source: mixOneProjectMostCreates, Creates: 90, OpenIssues: new(41)}
		sum.Mix.OneProject = one
		sum.Mix.Changes = []mixChange{{Text: "add POST /api/v1/issues like POST /api/v1/issues one-project per-hour=2570", Op: "add", PerHour: 2570, Source: "POST /api/v1/issues", Target: creates, OneProject: one},
			{Text: "add PATCH /api/v1/issues/{key} like PATCH /api/v1/issues/{key} one-project per-hour=2020", Op: "add", PerHour: 2020, Source: "PATCH /api/v1/issues/{key}", Target: moves, OneProject: one}}
		sum.Mix.Entries = append(sum.Mix.Entries,
			mixEntryRecord{Name: creates, Project: "FIXT", Method: "POST", Route: "/api/v1/issues", PerSecond: 0.7, RequestsPerDay: 500, Offered: 1285, Sent: 1285, Answered: 1285,
				LatencyMs: stat{N: 1285, P50: 120, P95: 400, P99: 2500, Max: 2600}},
			mixEntryRecord{Name: moves, Project: "FIXT", Method: "PATCH", Route: "/api/v1/issues/{key}", PerSecond: 0.6, RequestsPerDay: 500, Offered: 1010, Sent: 1010, Answered: 1009, FiveXX: 1,
				LatencyMs: stat{N: 1010, P50: 90, P95: 600, P99: 1900, Max: 1950}})
		sum.Requests.Routes = map[string]routeSummary{moves: {Codes: map[string]int{"409 RANK_CONTENDED": 3, "503 OVERLOADED": 1}}}
	}
	rep, md := judged(lined)
	for _, c := range []struct {
		id    string
		value float64
		state measureState
	}{
		{"replay." + creates + ".p50", 0.12, ""}, {"replay." + creates + ".p95", 0.4, measurePass}, {"replay." + creates + ".p99", 2.5, measureFail},
		{"replay." + creates + ".answered", 1285, ""}, {"replay." + creates + ".refused", 0, ""},
		{"replay." + moves + ".p50", 0.09, ""}, {"replay." + moves + ".p95", 0.6, measureFail}, {"replay." + moves + ".p99", 1.9, measurePass},
		{"replay." + moves + ".answered", 1009, ""}, {"replay." + moves + ".5xx", 1, ""}, {"replay." + moves + ".refused", 3, ""},
	} {
		m := measureByID(t, rep.Measures, c.id)
		if m.Value == nil || math.Abs(*m.Value-c.value) > 1e-9 || m.Gated != (c.state != "") || c.state != "" && m.State != c.state {
			t.Errorf("%s is %+v, want %g and the state %q", c.id, m, c.value, c.state)
		}
	}
	for _, route := range []string{"POST /api/v1/issues", "PATCH /api/v1/issues/{key}"} {
		measureByID(t, rep.Measures, "route."+route+".p95")
	}
	if m := measureByID(t, rep.Measures, measureLoadOneProject); m.State != measureUnmeasured || !m.Gated {
		t.Errorf("the run's line is %+v, want no verdict", m)
	}
	if one := rep.Run.OneProject; one == nil || one.Project != "FIXT" || one.Creates != 90 || one.OpenIssues == nil || *one.OpenIssues != 41 {
		t.Errorf("report.json's run.one_project is %+v, want FIXT", one)
	}
	if !strings.Contains(md, oneProjectVerdict("FIXT")) {
		t.Error("REPORT.md does not say that the extra requests to FIXT decide nothing at ten times")
	}
	short, _ := judged(func(sum *summary) {
		lined(sum)
		sum.Mix.Entries[len(sum.Mix.Entries)-1].Sent = 500
		sum.Mix.Unmeasured, sum.Mix.UnmeasuredEntries = true, []string{moves}
	})
	for _, quantile := range []string{".p50", ".p95", ".p99"} {
		if m := measureByID(t, short.Measures, "replay."+moves+quantile); m.State != measureUnmeasured || m.Value != nil {
			t.Errorf("of a line sent short, %s is %+v, want it unmeasured", m.ID, m)
		}
		if m := measureByID(t, short.Measures, "replay."+creates+quantile); m.Value == nil {
			t.Errorf("beside a line sent short, %s is %+v, want its value", m.ID, m)
		}
	}
	older, md := judged(func(*summary) {})
	for _, m := range older.Measures {
		if m.ID == measureLoadOneProject || m.ID == "replay."+issueReadPlanned.Name+".p95" || m.ID == "replay."+issueReadPlanned.Name+".refused" {
			t.Errorf("a run with no one-project line reports %+v", m)
		}
	}
	if older.Run.OneProject != nil || strings.Contains(md, "extra requests to the one project") {
		t.Errorf("a run with no one-project line names the project %+v", older.Run.OneProject)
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

func TestEachNATSServersMemoryIsReportedOverTheWindow(t *testing.T) {
	t.Parallel()
	const mebi = int64(1) << 20
	good := func(at time.Time, role, container string, current, inactive int64) string {
		return fmt.Sprintf(`{"at":"%s","role":"%s","deployment":"","pod":"%s","container":"%s","usage_usec":5000000,"throttled_usec":0,"cpu_max":"max 100000","memory_current":%d,"inactive_file":%d,"memory_max":"max","diskstats":[],"error":""}`,
			at.Format(time.RFC3339Nano), role, role, container, current, inactive)
	}
	failed := func(at time.Time, role string) string {
		return fmt.Sprintf(`{"at":"%s","role":"%s","deployment":"","pod":"%s","container":"nats","usage_usec":null,"throttled_usec":null,"cpu_max":"","memory_current":null,"inactive_file":null,"memory_max":"","error":"the kubectl exec stream ended or went silent for 30 s: "}`,
			at.Format(time.RFC3339Nano), role, role)
	}
	judged := func(t *testing.T, lines ...string) judgedStep {
		dir := judgeInputFixture(t)
		if len(lines) > 0 {
			if err := os.WriteFile(filepath.Join(dir, "cgroup.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		readAssembledInput(t, dir)
		rep, _, _ := judgeStep(t, dir)
		return rep
	}

	rep := judged(t,
		good(winStart.Add(-time.Minute), "nats-0", "nats", 9000*mebi, 0),
		good(winStart.Add(10*time.Minute), "nats-0", "nats", 300*mebi, 100*mebi),
		good(winStart.Add(15*time.Minute), "nats-0", "nats", 900*mebi, 150*mebi),
		good(winStart.Add(20*time.Minute), "nats-0", "reloader", 8000*mebi, 0),
		good(winStart.Add(25*time.Minute), "nats-0", "nats", 500*mebi, 0),
		failed(winStart.Add(26*time.Minute), "nats-0"),
		good(winStart.Add(10*time.Minute), "nats-1", "nats", 64*mebi, 0))
	for id, want := range map[string]struct {
		peak   float64
		reason []string
	}{
		"nats.memory.nats-0.peak": {750, []string{"first 200 MiB at 2026-12-01T12:10:00Z", "last 500 MiB at 2026-12-01T12:25:00Z", "largest 750 MiB at 2026-12-01T12:15:00Z", "growth +1200 MiB an hour"}},
		"nats.memory.nats-1.peak": {64, []string{"first 64 MiB", "one good sample gives no growth"}},
	} {
		m := measureByID(t, rep.Measures, id)
		if m.Gated || m.Value == nil || *m.Value != want.peak || m.Unit != unitMiB {
			t.Errorf("%s is %+v (value %v), want reported, %g MiB", id, m, shown(m.Value), want.peak)
		}
		for _, w := range want.reason {
			if !strings.Contains(m.Reason, w) {
				t.Errorf("%s's reason lacks %q:\n%s", id, w, m.Reason)
			}
		}
	}

	for name, lines := range map[string][]string{
		"no cgroup.jsonl":                     nil,
		"no sample of a server in the window": {good(winStart.Add(-time.Minute), "nats-0", "nats", 64*mebi, 0), good(winStart.Add(time.Minute), "runner", "runner", 64*mebi, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			m := measureByID(t, judged(t, lines...).Measures, "nats.memory.peak")
			if m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, "cgroup.jsonl") {
				t.Errorf("nats.memory.peak is %+v, want reported, unmeasured, naming cgroup.jsonl", m)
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

// TestTheReportSetsProductionAtTheSnapshotBesideTheCopy: REPORT.md's line after the run's gives the
// source's issues, events and live sessions at the dump's snapshot (copy.json's
// source.snapshot_time), the copy's count and its multiple of each to two significant digits, and
// says what a live session is and that one that only polls is not counted; report.json's
// production.at_snapshot holds the same and no measure comes of it. A copy.json from before the
// sessions were counted, which names no source either, gives its clone's recovery point, the other
// two counts and the sessions not counted. A seed's copy and a step with no copy.json each give a
// line saying why there is no number.
func TestTheReportSetsProductionAtTheSnapshotBesideTheCopy(t *testing.T) {
	t.Parallel()
	snapshot := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	started := time.Date(2026, 12, 19, 9, 30, 0, 0, time.UTC)
	kinds := []copyKindCount{{Kind: copyKindIssues, Clone: 41_230, Copy: 412_300}, {Kind: copyKindComments, Clone: 7, Copy: 70},
		{Kind: copyKindEvents, Clone: 3_100_000, Copy: 30_450_000}}
	sessions := &copyLiveSessions{
		Clone: copyLiveSessionCount{From: snapshot.Add(-24 * time.Hour), To: snapshot, Count: 1234},
		Copy:  copyLiveSessionCount{From: started.Add(-24 * time.Hour), To: started, Count: 1250},
	}
	judged := func(t *testing.T, rec *copyRecord) (reportAtSnapshot, string, []measure) {
		t.Helper()
		dir := judgeInputFixture(t)
		if rec != nil {
			writeJudgeStepJSON(t, dir, copyRecordFile, rec)
		}
		readAssembledInput(t, dir)
		rep, md, _ := judgeStep(t, dir)
		var line string
		for l := range strings.SplitSeq(md, "\n") {
			if strings.HasPrefix(l, "Production at the snapshot") {
				if line != "" {
					t.Errorf("REPORT.md gives production at the snapshot twice:\n%s", md)
				}
				line = l
			}
		}
		return rep.Production.AtSnapshot, line, rep.Measures
	}
	const definition = " A live session is a session that wrote an event in the 24 hours before the snapshot (a distinct actor id of the events whose actor is a session;" +
		" on the copy, those 24 hours moved by its time shift); a session that only polls and writes no event is not counted."

	got, line, measures := judged(t, &copyRecord{Schema: copySchema, Multiple: 10, Kinds: kinds,
		Clone:  copyClone{RecoveryPoint: snapshot},
		Source: copySource{Kind: copySourceDump, SnapshotTime: snapshot, BuildStartedAt: snapshot.Add(time.Hour)},
		Census: copyCensus{LiveSessions: sessions}})
	want := reportAtSnapshot{Snapshot: new(snapshot), SnapshotField: "source.snapshot_time",
		Issues: &reportSnapshotCount{Source: new(int64(41_230)), Copy: new(int64(412_300)), Multiple: new(10.0)},
		Events: &reportSnapshotCount{Source: new(int64(3_100_000)), Copy: new(int64(30_450_000)), Multiple: new(9.8)},
		LiveSessions: &reportSnapshotCount{Source: new(int64(1234)), Copy: new(int64(1250)), Multiple: new(1.0),
			Window: &reportWindow{From: snapshot.Add(-24 * time.Hour), To: snapshot}, CopyWindow: &reportWindow{From: started.Add(-24 * time.Hour), To: started},
			Definition: liveSessionsDefinition}}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		t.Errorf("report.json's production.at_snapshot is\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	if want := "Production at the snapshot (2026-12-19T03:00:00Z, copy.json source.snapshot_time), reported and deciding nothing:" +
		" issues 41230, the copy 412300 (10×); events 3100000, the copy 30450000 (9.8×); live sessions 1234, the copy 1250 (1.0×)." + definition; line != want {
		t.Errorf("REPORT.md's production line is\n%s\nwant\n%s", line, want)
	}
	for _, m := range measures {
		if strings.HasPrefix(m.ID, "production") {
			t.Errorf("production at the snapshot gives the measure %+v, want none", m)
		}
	}

	got, line, _ = judged(t, &copyRecord{Schema: copySchema, Multiple: 10, Kinds: kinds, Clone: copyClone{RecoveryPoint: snapshot}})
	if got.LiveSessions == nil || got.LiveSessions.Unread != "copy.json from before the count" || got.LiveSessions.Source != nil || got.SnapshotField != "clone.recovery_point" {
		t.Errorf("a copy.json from before the count gives production.at_snapshot %+v, want the live sessions unread and the clone's recovery point", got)
	}
	if want := "Production at the snapshot (2026-12-19T03:00:00Z, copy.json clone.recovery_point), reported and deciding nothing:" +
		" issues 41230, the copy 412300 (10×); events 3100000, the copy 30450000 (9.8×); live sessions not counted (copy.json from before the count)." + definition; line != want {
		t.Errorf("REPORT.md's production line of a copy.json from before the count is\n%s\nwant\n%s", line, want)
	}

	for _, c := range []struct {
		name, line string
		rec        *copyRecord
	}{
		{"a seed", "Production at the snapshot: none; the copy is of a seed, which holds no dump of production.", &copyRecord{Schema: copySchema, Multiple: 1, Kinds: kinds,
			Source: copySource{Kind: copySourceSeed, SnapshotTime: snapshot, BuildStartedAt: snapshot}, Census: copyCensus{LiveSessions: sessions}}},
		{"no copy.json", "Production at the snapshot: none; the step holds no copy.json.", nil},
	} {
		got, line, _ := judged(t, c.rec)
		if line != c.line || got.Issues != nil || got.LiveSessions != nil {
			t.Errorf("%s gives REPORT.md's production line %q and report.json's %+v, want %q and no count", c.name, line, got, c.line)
		}
	}
}

// TestTheReportSetsProductionsBusiestHourBesideTheRun: with production-peak.json in the step,
// REPORT.md's line after production at the snapshot gives production's busiest hour, its source and
// its requests a second, the run's own rate, summary.json's sent requests over the 1800 s window,
// and its multiple of production's; then the listener's peak and mean live sessions with their
// definition, beside the sessions that wrote an event at the snapshot, and the run's listener's
// live sessions at the window's end with their multiple. report.json's production.peak holds the
// same and no measure comes of it. A step with no production-peak.json says production's rate was
// not given.
func TestTheReportSetsProductionsBusiestHourBesideTheRun(t *testing.T) {
	t.Parallel()
	busiest := time.Date(2026, 11, 30, 15, 0, 0, 0, time.UTC)
	judged := func(t *testing.T, peak *productionPeak) (reportPeak, string, []measure) {
		t.Helper()
		dir := judgeInputFixture(t)
		b, err := os.ReadFile(filepath.Join(dir, summaryFileName))
		if err != nil {
			t.Fatal(err)
		}
		var sum summary
		if err := json.Unmarshal(b, &sum); err != nil {
			t.Fatal(err)
		}
		entry := issueReadPlanned
		entry.Offered, entry.Sent = 6_000_000, 5_940_000
		sum.Mix.Entries = []mixEntryRecord{entry}
		sum.Sessions.ActiveAtWindowEnd = new(int64(22_890))
		writeJudgeStepJSON(t, dir, summaryFileName, sum)
		snapshot := time.Date(2026, 12, 1, 4, 37, 0, 0, time.UTC)
		writeJudgeStepJSON(t, dir, copyRecordFile, copyRecord{Schema: copySchema, Multiple: 10,
			Source: copySource{Kind: copySourceDump, SnapshotTime: snapshot, BuildStartedAt: snapshot.Add(time.Hour)},
			Census: copyCensus{LiveSessions: &copyLiveSessions{Clone: copyLiveSessionCount{From: snapshot.Add(-24 * time.Hour), To: snapshot, Count: 1234}}}})
		if peak != nil {
			writeJudgeStepJSON(t, dir, productionPeakFile, peak)
		}
		readAssembledInput(t, dir)
		rep, md, _ := judgeStep(t, dir)
		var line string
		for l := range strings.SplitSeq(md, "\n") {
			if strings.HasPrefix(l, "Production's busiest hour") {
				line = l
			}
		}
		return rep.Production.Peak, line, rep.Measures
	}

	got, line, measures := judged(t, &productionPeak{Schema: productionPeakSchema, Source: productionSourcePrometheus,
		Busiest:  productionBusiestHour{Hour: busiest, Requests: 1_036_800, PerSecond: 288, PickedBy: "the requests of each hour by Dispatch's request counter"},
		Sessions: productionListenerSessions{Query: mixTestSessionsQuery, Definition: listenerSessionsDefinition, Points: 1440, Peak: 1650, PeakAt: busiest, Mean: 121.0625}})
	want := reportPeak{Hour: new(busiest), Source: productionSourcePrometheus, PickedBy: "the requests of each hour by Dispatch's request counter",
		Requests: new(int64(1_036_800)), PerSecond: new(288.0), RunPerSecond: new(3300.0), RunWindowSeconds: new(1800.0), RateMultiple: new(11.0),
		ListenerPeak: new(1650.0), ListenerMean: new(121.0625), ListenerDefinition: listenerSessionsDefinition, RunSessions: new(int64(22_890)), SessionsMultiple: new(14.0)}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		t.Errorf("report.json's production.peak is\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	if want := "Production's busiest hour, reported and deciding nothing: 2026-11-30T15:00Z of the 24 hours before the snapshot, 288.0 requests a second" +
		" (source prometheus: the requests of each hour by Dispatch's request counter); the run sent 3300.0 a second over its 1800 s window, 11× that." +
		" The listener's peak live sessions over those hours: 1650 (mean 121.1), the listener's gauge of connected sessions, which counts sessions that only poll," +
		" beside the 1234 that wrote an event in the 24 hours before the snapshot; the run's listener held 22890 at the window's end" +
		" (summary.json sessions.active_at_window_end), 14× that."; line != want {
		t.Errorf("REPORT.md's busiest-hour line is\n%s\nwant\n%s", line, want)
	}
	for _, m := range measures {
		if strings.HasPrefix(m.ID, "production") {
			t.Errorf("production's busiest hour gives the measure %+v, want none", m)
		}
	}

	got, line, _ = judged(t, nil)
	if want := "Production's busiest hour: not given; the step holds no production-peak.json (loadgen production-peak, cluster.sh --production-peak)."; line != want || got.PerSecond != nil {
		t.Errorf("a step with no %s gives REPORT.md's line %q and report.json's %+v, want %q and no number", productionPeakFile, line, got, want)
	}
}
