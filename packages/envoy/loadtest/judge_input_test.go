package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestJudgeInputAssemblesEveryField(t *testing.T) {
	t.Parallel()
	j := readAssembledInput(t, judgeInputFixture(t))

	if j.Window.Unmeasured {
		t.Fatalf("the window is unmeasured: %s", j.Window.Reason)
	}
	h := aggregateHistogram(j.Window.Delta, httpDurationMetric, keepClass(routeClass{familyIssueRead, kindRead}))
	if h.Count != 100 {
		t.Errorf("the window holds %g issue-read observations, want the 100 of the delta", h.Count)
	}
	if len(j.Families) != 1 || j.Families[0] != (routeClass{familyIssueRead, kindRead}) {
		t.Errorf("families = %+v, want the one (issue-read, read) the mix drove", j.Families)
	}
	if j.RouteDaily["GET /api/v1/issues/{key}"] != 5000 {
		t.Errorf("route_daily = %+v, want GET /api/v1/issues/{key} at 5000", j.RouteDaily)
	}
	if _, has := j.RouteDaily["GET /healthz"]; has {
		t.Errorf("route_daily holds the none-family /healthz: %+v", j.RouteDaily)
	}
	if j.CPUMinutesExpected != 30 {
		t.Errorf("cpu_minutes_expected = %d, want 30 for a 30-minute window", j.CPUMinutesExpected)
	}
	if j.Restarts == nil || j.Restarts.Restarts != 0 {
		t.Errorf("restarts = %+v, want 0 from two listings of the same restart count", j.Restarts)
	}
	if len(j.Probe) != len(probeFamilies()) {
		t.Errorf("probe = %+v, want one line per probe family", j.Probe)
	}
	if len(j.Statements) != 1 || j.Statements[0].QueryID != 1003 || !j.StatementsPartial {
		t.Errorf("statements = %+v, partial = %t, want the one statement and partial true", j.Statements, j.StatementsPartial)
	}
	if j.OutboxOldestUnsentMax == nil || *j.OutboxOldestUnsentMax != 3 {
		t.Errorf("outbox_oldest_unsent_max = %v, want 3", j.OutboxOldestUnsentMax)
	}
	if j.LockWaits == nil || *j.LockWaits != 3 {
		t.Errorf("lock_waits = %v, want the 3 groups the file held", shown(j.LockWaits))
	}
	if len(j.Entries) != 1 || j.Entries[0] != (replayEntryCounts{Entry: issueReadPlanned.Name, Method: "GET", Route: "/api/v1/issues/{key}", Offered: 100, Sent: 98, Answered: 97, Dropped: 2}) {
		t.Errorf("entries = %+v, want the one replay entry", j.Entries)
	}
	if _, has := j.RequestLineP95[familyIssueRead]; !has {
		t.Errorf("request_line_p95 = %+v, want an issue-read p95 from the pod logs", j.RequestLineP95)
	}
	if j.Run.RunID != "tenfold" || j.Run.ServerCommit != "servercommit" || j.Run.HarnessCommit != "harnesscommit" || j.Run.MixSHA256 != "mixsha" || j.Run.Multiples.Corpus != 10 {
		t.Errorf("run identity = %+v, want it from meta.json and summary.json's mix block", j.Run)
	}
	if len(j.Run.MixChanges) != 1 || !strings.HasPrefix(j.Run.MixChanges[0], "move 0.5 GET /api/v1/issues/{key}") {
		t.Errorf("run mix_changes = %+v, want the one -mix-change from summary.json's mix block", j.Run.MixChanges)
	}
	if !j.Run.Window.From.Equal(winStart) || !j.Run.Window.To.Equal(winStart.Add(30*time.Minute)) {
		t.Errorf("run window = %+v, want the step's window", j.Run.Window)
	}
}

func TestJudgeInputReadsTheVoidReadings(t *testing.T) {
	dir := judgeInputFixture(t)
	at := func(d time.Duration) string { return winStart.Add(d).UTC().Format(logTimeLayout) }
	var stub strings.Builder
	fmt.Fprintf(&stub, "%s loadgen stub-embed: POST /openai/deployments/e/embeddings: query 1 texts, 9 bytes, HTTP 200, query delay 999999us\n", at(-time.Minute))
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&stub, "%s loadgen stub-embed: POST /openai/deployments/e/embeddings: query 1 texts, 9 bytes, HTTP 200, query delay %dus\n", at(time.Duration(i)*time.Minute), i*1000)
	}
	fmt.Fprintf(&stub, "%s loadgen stub-embed: POST /openai/deployments/e/embeddings: 4 texts, 90 bytes, HTTP 200\n", at(2*time.Minute))
	fmt.Fprintf(&stub, "%s loadgen stub-embed: POST /openai/deployments/e/embeddings: query 1 texts, 9 bytes, HTTP 200, query delay 888888us\n", at(31*time.Minute))
	if err := os.WriteFile(filepath.Join(dir, stubEmbedLogFile), []byte(stub.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var samples strings.Builder
	for s := -10; s <= 31*60+10; s += 5 {
		for _, p := range []struct{ pod, cpuMax string }{{"dispatch-a", "200000 100000"}, {"dispatch-b", "max 100000"}} {
			fmt.Fprintf(&samples, `{"at":%q,"role":"dispatch","pod":%q,"container":"envoy-dispatch","usage_usec":%d,"throttled_usec":0,"cpu_max":%q,"memory_current":1000,"inactive_file":0,"error":""}`+"\n",
				winStart.Add(time.Duration(s)*time.Second).Format(time.RFC3339Nano), p.pod, int64(s+100)*1_000_000, p.cpuMax)
		}
		fmt.Fprintf(&samples, `{"at":%q,"role":"postgres","pod":"postgres-0","container":"postgres","usage_usec":%d,"throttled_usec":0,"cpu_max":"100000 100000","memory_current":1000,"inactive_file":0,"error":""}`+"\n",
			winStart.Add(time.Duration(s)*time.Second).Format(time.RFC3339Nano), int64(s+100)*1_000_000)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.jsonl"), []byte(samples.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	delays := credentialFileAt(t, "query-delays", "1000\n2000\n3000\n4000\n5000\n6000\n7000\n8000\n9000\n10000\n")

	if err := runJudgeInput([]string{"-step", dir, "-embed-query-delays", delays}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	j := readAssembledInputFile(t, dir)
	if j.Void == nil {
		t.Fatal("judge-input.json holds no void block")
	}
	e := j.Void.EmbedQuery
	if e.Unmeasured != "" || e.Production == nil || e.Drawn == nil {
		t.Fatalf("the embed reading is %+v, want both times", e)
	}
	if e.Pairs {
		t.Error("the times of single calls are recorded as those of pairs")
	}
	if *e.Production != (delayQuantiles{Count: 10, P50Us: 5000, P95Us: 10000, P99Us: 10000}) {
		t.Errorf("production is %+v, want 10 times at 5000, 10000, 10000 µs", *e.Production)
	}
	if *e.Drawn != (delayQuantiles{Count: 20, P50Us: 10000, P95Us: 19000, P99Us: 20000}) {
		t.Errorf("drawn is %+v, want the window's 20 draws at 10000, 19000, 20000 µs", *e.Drawn)
	}
	pods := j.Void.DispatchCPU
	if len(pods) != 2 || pods[0].Pod != "dispatch-a" || pods[1].Pod != "dispatch-b" {
		t.Fatalf("the pods are %+v, want dispatch-a and dispatch-b and no postgres", pods)
	}
	if a := pods[0]; a.Unmeasured != "" || a.CoresP95 == nil || math.Abs(*a.CoresP95-1) > 1e-9 || a.LimitCores == nil || *a.LimitCores != 2 || a.Minutes != 30 {
		t.Errorf("dispatch-a is %+v (p95 %v, limit %v), want 1 core of 2 over 30 minutes", a, shown(a.CoresP95), shown(a.LimitCores))
	}
	if b := pods[1]; !strings.Contains(b.Unmeasured, "CPU limit") {
		t.Errorf("dispatch-b is %+v, want unmeasured for its missing CPU limit", b)
	}

	pairs := credentialFileAt(t, "pairs", queryDelaysOfPairs+"\n"+strings.Repeat("5000\n", queryDelaysPairsLeast))
	if err := runJudgeInput([]string{"-step", dir, "-embed-query-delays", pairs}); err != nil {
		t.Fatalf("judge-input with the times of pairs: %v", err)
	}
	if e := readAssembledInputFile(t, dir).Void.EmbedQuery; !e.Pairs || e.Production == nil || e.Production.Count != queryDelaysPairsLeast {
		t.Errorf("the times of pairs read as %+v, want them recorded as those of pairs", e)
	}

	if err := runJudgeInput([]string{"-step", dir}); err != nil {
		t.Fatalf("judge-input without -embed-query-delays: %v", err)
	}
	if e := readAssembledInputFile(t, dir).Void.EmbedQuery; !strings.Contains(e.Unmeasured, "-embed-query-delays") || e.Drawn != nil {
		t.Errorf("without a delays file the embed reading is %+v, want it unmeasured naming the flag", e)
	}
	if err := os.WriteFile(filepath.Join(dir, stubEmbedLogFile), []byte(strings.SplitAfter(stub.String(), "\n")[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runJudgeInput([]string{"-step", dir, "-embed-query-delays", delays}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	if e := readAssembledInputFile(t, dir).Void.EmbedQuery; !strings.Contains(e.Unmeasured, "in the window") || e.Drawn != nil || e.Production == nil {
		t.Errorf("with no draw in the window the embed reading is %+v, want it unmeasured, production's times kept", e)
	}
	if err := runJudgeInput([]string{"-step", dir, "-embed-query-delays", credentialFileAt(t, "bad-delays", "1000\n2ms\n")}); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("a delays file holding 2ms was not refused by its line: %v", err)
	}
}

func TestTheReportPostsBothListenersCPUWithoutVoidingTheRun(t *testing.T) {
	dir := judgeInputFixture(t)
	var samples strings.Builder
	for s := -5; s <= 30*60+5; s += 5 {
		for _, p := range []struct {
			role, limit string
			cores       float64
		}{{"listener", "100000 100000", 0.2}, {"dispatch-listener", "50000 100000", 0.5}} {
			fmt.Fprintf(&samples, `{"at":%q,"role":%q,"pod":%q,"container":"envoy-listener","usage_usec":%d,"throttled_usec":0,"cpu_max":%q,"memory_current":1000,"inactive_file":0,"error":""}`+"\n",
				winStart.Add(time.Duration(s)*time.Second).Format(time.RFC3339Nano), p.role, p.role+"-a", int64(float64(s+100)*p.cores*1e6), p.limit)
		}
	}
	path := filepath.Join(dir, "cgroup.jsonl")
	if err := os.WriteFile(path, []byte(samples.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runJudgeInput([]string{"-step", dir}); err != nil {
		t.Fatal(err)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	measures := runJudgeMeasures(in)
	for id, want := range map[string]float64{
		"listener.listener.cores.mean": 0.2, "listener.listener.cores.limit": 1, "listener.listener.limit_share": 0.2,
		"listener.dispatch-listener.cores.mean": 0.5, "listener.dispatch-listener.cores.limit": 0.5, "listener.dispatch-listener.limit_share": 1,
	} {
		m := measureByID(t, measures, id)
		if m.Gated || m.State != measurePass || m.Value == nil || math.Abs(*m.Value-want) > 1e-9 {
			t.Errorf("%s = %+v, want ungated pass at %g", id, m, want)
		}
	}
	md := renderReportMarkdown(report{Measures: measures})
	for _, want := range []string{"| listener.listener.limit_share | pass (reported) | 0.2 ratio |", "| listener.dispatch-listener.limit_share | pass (reported) | 1 ratio |"} {
		if !strings.Contains(md, want) {
			t.Errorf("REPORT.md lacks %q", want)
		}
	}
	if strings.Contains(md, "void.listener") {
		t.Error("listener saturation adds a void rule")
	}
	if err := os.WriteFile(path, []byte("not JSON\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runJudgeInput([]string{"-step", dir}); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Errorf("a malformed cgroup sample was not refused by its line: %v", err)
	}
}

// The Auth Proxies of the servers and of the driver, each its own pod's container in cgroup.jsonl,
// reach the run's report: minute i of the 30 uses i/10 cores, and the last ten are throttled for 3 s
// each. One whose image has no shell, so that no read of it is good, is posted with why.
func TestTheReportPostsEachAuthProxysCPU(t *testing.T) {
	dir := judgeInputFixture(t)
	var samples strings.Builder
	usage, throttled := int64(1e6), int64(0)
	for s := -5; s <= 30*60+5; s += 5 {
		if minute := (s - 5) / 60; s > 0 {
			usage += int64(minute) * 5 * 100_000
			if minute >= 20 {
				throttled += 250_000
			}
		}
		at := winStart.Add(time.Duration(s) * time.Second).Format(time.RFC3339Nano)
		for _, p := range []struct{ role, pod, container, cpuMax string }{
			{"dispatch-sql-proxy", "dispatch-a", "cloud-sql-proxy", "1200000 100000"},
			{"runner-sql-proxy", "runner-x", "cloud-sql-proxy", "1600000 100000"},
			{"dispatch", "dispatch-a", "envoy-dispatch", "800000 100000"},
		} {
			fmt.Fprintf(&samples, `{"at":%q,"role":%q,"pod":%q,"container":%q,"usage_usec":%d,"throttled_usec":%d,"cpu_max":%q,"memory_current":1000,"inactive_file":0,"error":""}`+"\n",
				at, p.role, p.pod, p.container, usage, throttled, p.cpuMax)
		}
		fmt.Fprintf(&samples, `{"at":%q,"role":"dispatch-sql-proxy","pod":"dispatch-b","container":"cloud-sql-proxy","usage_usec":null,"throttled_usec":null,"cpu_max":"","memory_current":null,"inactive_file":null,"error":"exec: \"sh\": executable file not found in $PATH"}`+"\n", at)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.jsonl"), []byte(samples.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runJudgeInput([]string{"-step", dir}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	measures := judgeDiagnostics(in)
	for pod, limit := range map[string]float64{"dispatch-a": 12, "runner-x": 16} {
		for line, want := range map[string]float64{"cores.mean": 1.45, "cores.p95_1m": 2.8, "cores.max_1m": 2.9, "cores.limit": limit, "throttled_s": 30} {
			m := measureByID(t, measures, "sql_proxy."+pod+"."+line)
			if m.Value == nil || math.Abs(*m.Value-want) > 1e-6 || m.Gated {
				t.Errorf("%s is %v (gated %v), want %g and no gate", m.ID, shown(m.Value), m.Gated, want)
			}
		}
	}
	if m := measureByID(t, measures, "sql_proxy.dispatch-b.cores.p95_1m"); m.Value != nil || m.State != measureUnmeasured || !strings.Contains(m.Reason, "executable file not found") {
		t.Errorf("the proxy no read was good of is posted as %+v, want it unmeasured with why", m)
	}
}

func readAssembledInputFile(t *testing.T, dir string) judgeInputJSON {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, judgeInputFile))
	if err != nil {
		t.Fatal(err)
	}
	var j judgeInputJSON
	if err := json.Unmarshal(b, &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestJudgeInputCarriesTheDatabasesReadsToTheJudge(t *testing.T) {
	dir := judgeInputFixture(t)
	j := readAssembledInput(t, dir)
	if j.IO == nil || !j.IO.TrackIOTiming || j.IO.Totals.Reads != 3000 || j.IO.ClientBackend.ReadTimeMs != 1500 || len(j.IO.Rows) != 1 {
		t.Errorf("io = %+v, want pg-statements.json's", j.IO)
	}
	if j.HotSet == nil || j.HotSet.TotalBytes != 1000<<20 || len(j.HotSet.Relations) != 1 || j.HotSet.Relations[0].Name != "public.embeddings" {
		t.Errorf("hot_set = %+v, want pg-statements.json's", j.HotSet)
	}
	if len(j.Statements) != 1 || j.Statements[0].SharedBlkReadTimeIncrease != 29 || j.Statements[0].SharedBlksReadIncrease != 58 {
		t.Errorf("statements = %+v, want the statement's 58 blocks read in 29 ms", j.Statements)
	}

	cio := cloudsqlIOFile{DatabaseID: "example-project:example-scratch-b", ReadOps: cloudsqlRate{Samples: 2, PerSMean: new(150.0)},
		DataCache: cloudsqlDataCache{Absent: "the instance has no data cache"}}
	b, err := json.Marshal(cio)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, cloudsqlIOFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.IO == nil || in.IO.Totals.Reads != 3000 || in.HotSet == nil || in.HotSet.TotalBytes != 1000<<20 {
		t.Errorf("the judge read io %+v and hot_set %+v, want judge-input.json's", in.IO, in.HotSet)
	}
	if in.CloudSQLIO == nil || in.CloudSQLIO.DatabaseID != cio.DatabaseID || in.CloudSQLIO.DataCache.Absent == "" {
		t.Errorf("the judge read %+v from %s, want the instance's reads", in.CloudSQLIO, cloudsqlIOFileName)
	}
	if m := measureByID(t, runJudgeMeasures(in), "db.statement.1003.read_ms_per_block"); m.Value == nil || *m.Value != 0.5 {
		t.Errorf("db.statement.1003.read_ms_per_block is %+v, want 29 ms over 58 blocks", m)
	}
}

// The mix record counts each entry's answers whose status is a 5xx, and judge-input's entries carry
// that count with the entry's method and route, which the judge maps to the route's family. The
// answers 503 RUM_DISABLED of the RUM route alone are counted apart, by summary.json's codes.
func TestJudgeInputCarriesEachReplayEntrysRouteAndAnswered5xx(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events", hour: "22"})
	entry := s.entries[0]
	rum, rumByGet := *entry, *entry
	rum.Name, rum.Method, rum.Route = "POST /api/v2/rum/forward?ddforward={target}", http.MethodPost, "/api/v2/rum/forward"
	rumByGet.Name, rumByGet.Route = "GET /api/v2/rum/forward", rum.Route
	s.entries = append(s.entries, &rum, &rumByGet)
	var recs []reqRec
	for _, e := range s.entries {
		for _, answer := range []struct {
			status int
			code   string
		}{{http.StatusOK, ""}, {http.StatusServiceUnavailable, "RUM_DISABLED"}, {http.StatusServiceUnavailable, "OVERLOADED"},
			{http.StatusBadGateway, "RUM_DISABLED"}, {http.StatusNotFound, ""}, {0, ""}} {
			recs = append(recs, reqRec{route: e.Name, status: answer.status, code: answer.code, transport: answer.status == 0})
		}
	}
	got := replayEntries(summary{Mix: newMixRun(s, newLogger("test", io.Discard)).record(recs, nil, nil, mixSocketCounts{}),
		Requests: summarizeRequests(recs, requestSendSnapshot{}, 0, nil, 0, 0)})
	want := []replayEntryCounts{
		{Entry: entry.Name, Method: entry.Method, Route: entry.Route, Answered: 5, FiveXX: 3},
		{Entry: rum.Name, Method: rum.Method, Route: rum.Route, Answered: 5, FiveXX: 2, RUMDisabled: 1},
		{Entry: rumByGet.Name, Method: rumByGet.Method, Route: rumByGet.Route, Answered: 5, FiveXX: 3},
	}
	if !slices.Equal(got, want) {
		t.Errorf("judge-input's entries = %+v, want %+v", got, want)
	}
}

func TestJudgeInputNamesAMissingFile(t *testing.T) {
	t.Parallel()
	for missing, want := range map[string]string{
		judgeProcessesFile:    judgeProcessesFile,
		"meta.json":           "meta.json",
		"summary.json":        "summary.json",
		"mix-2026-11-30.json": "mix",
	} {
		dir := judgeInputFixture(t)
		if err := os.Remove(filepath.Join(dir, missing)); err != nil {
			t.Fatal(err)
		}
		err := runJudgeInput([]string{"-step", dir})
		if err == nil {
			t.Fatalf("a step without %s assembled without error", missing)
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("a step without %s was refused with %q, which does not name the missing file", missing, err)
		}
	}
}

func TestReadJudgeInputReadsTheWrittenRequestLineP95(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	j := judgeInputJSON{
		Window:         windowSeries{Delta: map[string]float64{}},
		RequestLineP95: map[routeFamily]float64{familySearch: 1.25},
	}
	b, _ := json.Marshal(j)
	if err := os.WriteFile(filepath.Join(dir, judgeInputFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.RequestLineP95[familySearch] != 1.25 || len(in.RequestLineP95) != 1 {
		t.Errorf("request_line_p95 = %+v, want the written search p95 alone", in.RequestLineP95)
	}
}

func TestJudgeInputMarksAMixThatHoldsAResultsRoute(t *testing.T) {
	t.Parallel()
	if j := readAssembledInput(t, judgeInputFixture(t)); j.ResultsMix {
		t.Error("a mix of the issue read alone is marked as holding a results route")
	}
	dir := judgeInputFixture(t)
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		{Method: "GET", Route: "/api/v1/issues/{key}", Family: familyIssueRead, Kind: kindRead, RequestsPerDay: 5000},
		{Method: "GET", Route: "/api/v1/issues/{key}/results", Family: familyOther, Kind: kindRead, RequestsPerDay: 14877},
	}}
	results := mixEntryRecord{Name: "GET /api/v1/issues/{key}/results", Method: "GET", Route: "/api/v1/issues/{key}/results",
		Family: familyOther, Kind: kindRead, PerSecond: 14877.0 / 86400, RequestsPerDay: 14877}
	writeJudgeStepJSON(t, dir, "mix-2026-11-30.json", doc)
	writeJudgeStepJSON(t, dir, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned, results}}})
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !in.ResultsMix || !hasMeasure(runJudgeMeasures(in), "results.p95") {
		t.Errorf("a mix holding GET /api/v1/issues/{key}/results gives results_mix %t and no results.p95 line", in.ResultsMix)
	}

	moved := judgeInputFixture(t)
	checks := mixEntryRecord{Name: "GET /api/v2/issues/{key}/checks", Method: "GET", Route: "/api/v2/issues/{key}/checks",
		Family: familyOther, Kind: kindRead, PerSecond: 0.01, RequestsPerDay: 864, Offered: 10}
	writeJudgeStepJSON(t, moved, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned, checks}}})
	if j := readAssembledInput(t, moved); !j.ResultsMix {
		t.Error("a run that replayed GET /api/v2/issues/{key}/checks through a mix change is not marked")
	}

	emptied := judgeInputFixture(t)
	results.PerSecond = 0
	writeJudgeStepJSON(t, emptied, "mix-2026-11-30.json", doc)
	writeJudgeStepJSON(t, emptied, "summary.json", summary{Mix: &mixRecord{Entries: []mixEntryRecord{issueReadPlanned, results}}})
	if j := readAssembledInput(t, emptied); j.ResultsMix {
		t.Error("a run whose -mix-change moved all of GET /api/v1/issues/{key}/results away is marked as holding a results route")
	}
}

func TestQuietDailyRoutesRemainNamedUnmeasured(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	quiet := []mixEntryRecord{
		{Name: "GET /api/v1/issues/{key}/handoffs/{phase}", Method: "GET", Route: "/api/v1/issues/{key}/handoffs/{phase}", Family: familyOther, Kind: kindRead, RequestsPerDay: 1214},
		{Name: "GET /api/v1/projects/{key}/artifacts?summary=true", Method: "GET", Route: "/api/v1/projects/{key}/artifacts", Family: familyOther, Kind: kindRead, RequestsPerDay: 3240},
		{Name: "GET /api/v2/issues/{key}", Method: "GET", Route: "/api/v2/issues/{key}", Family: familyIssueRead, Kind: kindRead, RequestsPerDay: 1522},
	}
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{Entries: append(quiet, issueReadPlanned)}})
	j := readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	measures := runJudgeMeasures(in)
	for _, entry := range quiet {
		key := entry.Method + " " + entry.Route
		if j.RouteDaily[key] != int64(entry.RequestsPerDay) {
			t.Errorf("%s: daily count %d, want %.0f", key, j.RouteDaily[key], entry.RequestsPerDay)
		}
		id := fmt.Sprintf(measureRouteIDFormat, entry.Method, entry.Route, "p95")
		if isArtifactsRoute(entry.Method, entry.Route) {
			id = "family." + string(entry.Family) + "." + string(entry.Kind) + ".p95"
		}
		found := false
		for _, m := range measures {
			if m.ID == id {
				found = true
				if m.State != measureUnmeasured {
					t.Errorf("%s = %s, want unmeasured with no hourly samples", id, m.State)
				}
			}
		}
		if !found {
			t.Errorf("%s has no named judgment", key)
		}
	}
}

func TestJudgeInputCarriesTheGitHubFakesCountsToTheJudge(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	fake := githubFakeWindow{URL: "http://github-fake:9022", From: budgetCounts(0, 0, 0, 0, 0, 0), To: budgetCounts(1800, 0, 0, 0, 0, 0)}
	b, err := json.Marshal(fake)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, githubFakeFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	readAssembledInput(t, dir)
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.GitHubFake == nil || in.GitHubFake.URL != fake.URL || in.GitHubFake.To.Installations["inst-1"].Core.Charged != 1800 {
		t.Fatalf("the judge's input holds the fake %+v, want the run's github-fake.json", in.GitHubFake)
	}
	if !in.Measured.From.Equal(winStart) || !in.Measured.To.Equal(winStart.Add(30*time.Minute)) {
		t.Errorf("the measured window is %+v, want the step's 30 minutes", in.Measured)
	}
	if v := measureValueOf(t, runJudgeMeasures(in), "github.inst-1.core.calls_per_hour"); v != 3600 {
		t.Errorf("1,800 calls in the 30-minute window are %g an hour, want 3,600", v)
	}

	bare := judgeInputFixture(t)
	readAssembledInput(t, bare)
	in, _, err = readJudgeInput(bare)
	if err != nil {
		t.Fatal(err)
	}
	if in.GitHubFake != nil || hasMeasure(runJudgeMeasures(in), measureFakeUnhandled) {
		t.Errorf("a step without %s judged a fake: %+v", githubFakeFile, in.GitHubFake)
	}
}

func TestJudgeInputCarriesTheCopysSectionsIntoTheReport(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	write := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(layoutFileName, stepLayout{Layout: layoutAll,
		Deployments: []layoutDeployment{{Name: "dispatch", Roles: []string{"all"}, Replicas: 2, CPU: "16", Memory: "32Gi"}},
		Pods:        []layoutPod{{Pod: "dispatch-7f9c-abcde", Deployment: "dispatch", Roles: []string{"all"}}}})
	start := winStart
	write(backgroundStartFile, backgroundFile{Phase: backgroundPhaseStart, Multiple: 10, At: start, Loops: []backgroundLoop{
		{Loop: "embedding queue", Owed: 1370, Unit: "embeddings", How: "cleared the embedded hash of 1233 embedded rows"},
		{Loop: "outbox publisher", Owed: 4, Unit: "events", How: "left at its count: published events stay published"},
		{Loop: "delivery intakes", Unit: "messages", Unmeasured: "no -nats was given", How: "unmeasured: no -nats was given"},
		{Loop: "check states settler", Owed: 3, Unit: "issues", How: "raised to 3 issues"},
		{Loop: "CI intake", Unit: "messages", Inactive: "the CI lane serves no event evidence", How: "inactive: the CI lane serves no event evidence"},
		{Loop: "CI verify", Owed: 1, Unit: "requests", How: "the keys verify.*.*.*.* and read.*.*.*.* of bucket ENVOY_CI_STATE"},
	}, Out: []backgroundOut{{Loop: "registry prune", Reason: "it deletes rows of processes that ended, which the copy's load does not make"}}})
	write(backgroundEndFile, backgroundFile{Phase: backgroundPhaseEnd, Multiple: 10, At: start.Add(30 * time.Minute), Loops: []backgroundLoop{
		{Loop: "embedding queue", Owed: 12, Unit: "embeddings", How: "counted at the window's end"},
		{Loop: "outbox publisher", Owed: 0, Unit: "events", How: "counted at the window's end"},
		{Loop: "delivery intakes", Unit: "messages", Unmeasured: "no -nats was given", How: "unmeasured: no -nats was given"},
		{Loop: "check states settler", Unit: "issues", Unmeasured: "its table was locked", How: "unmeasured: its table was locked"},
		{Loop: "CI intake", Unit: "messages", Inactive: "the CI lane serves no event evidence", How: "inactive: the CI lane serves no event evidence"},
		{Loop: "CI verify", Unit: "requests", Inactive: "the CI lane serves event evidence", How: "inactive: the CI lane serves event evidence"},
	}})
	ready := start.Add(15*time.Minute + 40*time.Second)
	write(rolloutFileName, stepRollout{MigrateJob: &rolloutMigrateJob{Name: "migrate-dispatch-loadtest", CompletedAt: start.Add(15 * time.Minute)},
		Pods: []rolloutPod{{Pod: "dispatch-8a1b-fghij", Deployment: "dispatch", Build: "tobuild", StartedAt: start.Add(15*time.Minute + 10*time.Second), ReadyAt: &ready}}})
	write("summary.json", summary{Minutes: []minuteFailures{
		{Minute: start, Requests: 41},
		{Minute: start.Add(time.Minute), Requests: 40, FiveXX: 3, Resets: 2, Aborted: 1},
	}})
	mixFrom := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	from, to := mixFrom.Format(time.RFC3339), mixFrom.Add(24*time.Hour).Format(time.RFC3339)
	write("mix-2026-11-30.json", mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Source: mixSource{From: mixFrom, To: mixFrom.Add(24 * time.Hour)},
		Routes: []mixRoute{{Method: "GET", Route: "/api/v1/issues/{key}", Family: familyIssueRead, Kind: kindRead, RequestsPerDay: 5000}}})
	write(standInsFileName, stepStandIns{
		"merge_window": &standIn{AnswerTime: standInSample, Day: "2026-11-30", From: from, To: to, Source: "the merge-window worker's request lines", Answers: 1204, P50Seconds: 0.84, P95Seconds: 2.1,
			Served: &standInServed{Alive: true, Answered: 310}},
		"identity": &standIn{AnswerTime: standInSample, Day: "2026-11-30", From: from, To: to, Source: "Dispatch's /auth/callback request lines", Answers: 37, P50Seconds: 0.31, P95Seconds: 0.62,
			Served: &standInServed{Alive: true, Answered: 37}},
		"embed": &standIn{AnswerTime: standInFallback, Latency: "300ms", Why: "no record of production's embedding calls holds the day",
			Served: &standInServed{Alive: true, Answered: 40, Refused: 2}},
		"embed_documents": &standIn{AnswerTime: standInFallback, Latency: "250ms", Why: "production logs no line for each embedding call",
			Served: &standInServed{Alive: true, Answered: 12}},
		"secrets_broker": &standIn{AnswerTime: standInFallback, Latency: "1s", Why: "the broker's log holds no line of the day",
			Served: &standInServed{Alive: false}},
		"chat": &standIn{AnswerTime: standInFallback, Latency: "1s", Why: "the answerer's log holds no line of the day"},
	})
	write(copyRecordFile, copyRecord{Schema: copySchema, Multiple: 10,
		OneSourceSeed: &copyOneSourceSeed{Inside: true, Kind: "comment", TailRead: 1234, Multiple: 10}})

	readAssembledInput(t, dir)
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.MixDay == nil || !in.MixDay.From.Equal(mixFrom) || !in.MixDay.To.Equal(mixFrom.Add(24*time.Hour)) {
		t.Errorf("the judge's input holds the mix's day %+v, want %s to the next day's 04:00Z", in.MixDay, from)
	}
	md := renderReportMarkdown(judgeReport(in, run, runJudgeMeasures(in)))
	section := func(md, heading string) string {
		t.Helper()
		i := strings.Index(md, "## "+heading+"\n")
		if i < 0 {
			t.Fatalf("REPORT.md has no %s section:\n%s", heading, md)
		}
		rest := md[i+len(heading)+4:]
		if j := strings.Index(rest, "\n## "); j >= 0 {
			rest = rest[:j]
		}
		return rest
	}
	for heading, rows := range map[string][]string{
		"Layout": {"Layout `all`.", "| dispatch | all | 2 | 16 | 32Gi | the defaults |", "| dispatch-7f9c-abcde | dispatch | all |"},
		"Background work": {"Multiple 10;", "| embedding queue | embeddings | 1370 | 12 | cleared the embedded hash of 1233 embedded rows |", "| outbox publisher | events | 4 | 0 |",
			"| delivery intakes | messages | unmeasured | unmeasured | unmeasured: no -nats was given |",
			"| check states settler | issues | 3 | unmeasured | raised to 3 issues; at the window's end, unmeasured: its table was locked |",
			"| CI intake | messages | inactive | inactive | inactive: the CI lane serves no event evidence |",
			"| CI verify | requests | 1 | inactive | the keys verify.*.*.*.* and read.*.*.*.* of bucket ENVOY_CI_STATE; at the window's end, inactive: the CI lane serves event evidence |",
			"Not counted, as out of R20:", "| registry prune | it deletes rows of processes that ended, which the copy's load does not make |",
			"One-source seed: stopped inside comment at the copy's snapshot; the copy ran it to its end over the snapshot's sources, 1234 of them, before the multiply to 10, reading work the run's seed did not do."},
		"5xx and resets by minute": {"| 2026-12-01T12:00:00Z | 41 | 0 | 0 | 0 |", "| 2026-12-01T12:01:00Z | 40 | 3 | 2 | 1 |"},
		"Rollout":                  {"Migrate Job migrate-dispatch-loadtest completed at 2026-12-01T12:15:00Z.", "| dispatch-8a1b-fghij | dispatch | tobuild | 2026-12-01T12:15:10Z | 2026-12-01T12:15:40Z | — |"},
		"Stand-ins": {"| merge_window | drawn from a sample: p50 0.84 s, p95 2.1 s | 1204 answers of 2026-11-30, from the merge-window worker's request lines | pass: ",
			"| chat | the fallback, 1s | the answerer's log holds no line of the day | unmeasured: ",
			"| identity | drawn from a sample: p50 0.31 s, p95 0.62 s | 37 answers of 2026-11-30, from Dispatch's /auth/callback request lines | pass: ",
			"| embed | the fallback, 300ms | no record of production's embedding calls holds the day | unmeasured: ",
			"| embed_documents | the fallback, 250ms | production logs no line for each embedding call | pass: ",
			"| secrets_broker | the fallback, 1s | the broker's log holds no line of the day | unmeasured: "},
	} {
		got := section(md, heading)
		for _, row := range rows {
			if !strings.Contains(got, row) {
				t.Errorf("the %s section lacks %q:\n%s", heading, row, got)
			}
		}
	}

	bare := judgeInputFixture(t)
	if err := os.WriteFile(filepath.Join(bare, copyRecordFile), []byte(`{"schema": 1, "multiple": 10}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if j := readAssembledInput(t, bare); j.Copy == nil || j.Copy.OneSourceSeed != nil || j.Background.OneSourceSeed != nil {
		t.Errorf("an older %s with no one-source seed reads as copy facts %+v and background %+v, want the seed unknown", copyRecordFile, j.Copy, j.Background)
	}
	in, run, err = readJudgeInput(bare)
	if err != nil {
		t.Fatal(err)
	}
	md = renderReportMarkdown(judgeReport(in, run, runJudgeMeasures(in)))
	for heading, file := range map[string]string{
		"Layout": layoutFileName, "Background work": backgroundStartFile, "5xx and resets by minute": "summary.json", "Rollout": rolloutFileName, "Sizing": layoutFileName, "Stand-ins": standInsFileName,
	} {
		if got := section(md, heading); !strings.HasPrefix(got, "\nSkipped: ") || !strings.Contains(got, file) {
			t.Errorf("the %s section of a step without %s gives no reason naming it:\n%s", heading, file, got)
		}
	}
	if got := section(md, "Background work"); !strings.Contains(got, "One-source seed at the copy's snapshot: unknown, since the step's "+copyRecordFile+" records no reading of it.") {
		t.Errorf("the Background work section of a step whose %s records no one-source seed does not call it unknown:\n%s", copyRecordFile, got)
	}

	for name, bad := range map[string]stepStandIns{
		"an answer time that is neither kind": {"chat": &standIn{AnswerTime: "measured", Latency: "1s", Why: "x"}},
		"a sample with no answers":            {"chat": &standIn{AnswerTime: standInSample, Day: "2026-12-01", Source: "the access log", P50Seconds: 1, P95Seconds: 2}},
		"a fallback with no reason":           {"chat": &standIn{AnswerTime: standInFallback, Latency: "1s"}},
	} {
		dir = judgeInputFixture(t)
		write(standInsFileName, bad)
		j := readAssembledInput(t, dir)
		m := measureByID(t, standInMeasures(judgeInput{StandIns: j.StandIns, MixDay: j.MixDay}), "standin.chat.served")
		if m.State != measureUnmeasured || !strings.Contains(m.Reason, standInsFileName) {
			t.Errorf("%s: the stand-in chat has line %+v; want unmeasured naming %s", name, m, standInsFileName)
		}
	}
}

func TestReadEnvoyProcessesSplitsARestartAtOneAddress(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	scrape := func(count int) processScrape {
		d := map[string]float64{}
		httpObs(d, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, count)...)
		return processScrape{At: winStart, Series: d}
	}
	rec := judgeProcessRecord{Address: "10.0.0.1:8080", Scrapes: []processScrape{scrape(10), scrape(20), scrape(5), scrape(8)}}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	procs, err := readEnvoyProcesses(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 2 {
		t.Fatalf("a counter that dropped gave %d processes, want 2", len(procs))
	}
}

func TestReadEnvoyProcessesReadsALineOverTheScannerCap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := map[string]float64{}
	for k := range 500000 {
		d[fmt.Sprintf("envoy_dispatch_filler_%06d_count", k)] = float64(k % 7)
	}
	rec := judgeProcessRecord{Address: "10.0.0.1:8080", Scrapes: []processScrape{{At: winStart, Series: d}}}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(line) <= 1<<24 {
		t.Fatalf("the record's line is %d bytes, want over the 16 MiB cap", len(line))
	}
	if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	procs, err := readEnvoyProcesses(dir)
	if err != nil {
		t.Fatalf("readEnvoyProcesses over the cap: %v", err)
	}
	if len(procs) != 1 {
		t.Fatalf("got %d processes, want 1", len(procs))
	}
}

func TestJudgeInputCarriesTheMeaningGraphsReadings(t *testing.T) {
	dir := judgeInputFixture(t)
	path := filepath.Join(dir, pgStatementsFileName)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stmts map[string]any
	if err := json.Unmarshal(b, &stmts); err != nil {
		t.Fatal(err)
	}
	reading := func(walkable bool) map[string]any {
		return map[string]any{
			"read_at": winStart, "server_started": winStart.Add(-time.Hour), "all_large_walkable": walkable, "all_valid_resident": false,
			"bounds": map[string]any{"issue": map[string]any{"bound": 52000, "large_when": ">="}, "comment_block": map[string]any{"bound": 10000, "large_when": ">"}},
			"graphs": []map[string]any{
				{"partition": "public.meaning_vectors_p_infra", "graph": "public.meaning_vectors_p_infra_hnsw", "copies": map[string]any{"issue": 52000, "comment_block": 3},
					"copies_from": "statistics", "large": true, "valid": true, "ready": true, "live": true, "resident": walkable, "walkable": walkable},
				{"partition": "public.meaning_vectors_p_small", "graph": "public.meaning_vectors_p_small_hnsw", "copies": map[string]any{"comment_block": 10000},
					"copies_from": "statistics", "large": false, "valid": true, "ready": true, "live": true, "resident": false, "walkable": false},
			},
		}
	}
	stmts["meaning_graphs"] = map[string]any{"start": reading(true), "end": reading(false)}
	if b, err = json.Marshal(stmts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, dir)
	if g := j.MeaningGraphs; g == nil || g.Start == nil || g.End == nil || len(g.End.Graphs) != 2 || g.End.Graphs[0].Walkable || g.End.Graphs[0].Copies["issue"] != 52000 ||
		g.End.Bounds["issue"] != (meaningBound{Bound: 52000, LargeWhen: ">="}) || g.End.Bounds["comment_block"] != (meaningBound{Bound: 10000, LargeWhen: ">"}) {
		t.Fatalf("judge-input.json's meaning_graphs is %+v, want pg-statements.json's two edges with their bounds", j.MeaningGraphs)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), "void.search.graph_not_walkable"); m.State != measureFail || m.Value == nil || *m.Value != 1 ||
		!strings.Contains(m.Reason, "public.meaning_vectors_p_infra_hnsw") || strings.Contains(m.Reason, "public.meaning_vectors_p_small_hnsw") {
		t.Errorf("void.search.graph_not_walkable is %+v, want it failing at the end edge alone, naming the large graph and not the small one", m)
	}

	bare := judgeInputFixture(t)
	if j := readAssembledInput(t, bare); j.MeaningGraphs != nil {
		t.Errorf("a step whose pg-statements.json holds no meaning_graphs carries %+v", j.MeaningGraphs)
	}
	in, _, err = readJudgeInput(bare)
	if err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), "void.search.graph_not_walkable"); m.State != measureUnmeasured || m.Reason == "" {
		t.Errorf("void.search.graph_not_walkable with no reading is %+v, want it unmeasured with why", m)
	}
}

func TestJudgeInputKeepsEachGraphKindAndBound(t *testing.T) {
	dir := judgeInputFixture(t)
	path := filepath.Join(dir, pgStatementsFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var statements map[string]any
	if err := json.Unmarshal(raw, &statements); err != nil {
		t.Fatal(err)
	}
	reading := map[string]any{
		"bounds": map[string]any{"issue": map[string]any{"bound": 5, "large_when": ">="}, "ask_part": map[string]any{"bound": 9, "large_when": ">="}},
		"graphs": []map[string]any{
			{"graph": "public.shared_issue", "kind": "issue", "kind_key": "issue", "bound": map[string]any{"bound": 5, "large_when": ">="},
				"predicate": "(kind = 'issue'::text)", "column": "embedding_prefix", "copies": map[string]int64{"issue": 6}, "walkable": true},
			{"graph": "public.shared_ask", "kind": "ask_part", "kind_key": "ask", "bound": map[string]any{"bound": 9, "large_when": ">="},
				"predicate": "(kind = 'ask_part'::text)", "column": "embedding_prefix", "copies": map[string]int64{"issue": 6, "ask_part": 6}, "walkable": false},
		},
	}
	statements["meaning_graphs"] = map[string]any{"start": reading, "end": reading}
	writeJudgeStepJSON(t, dir, pgStatementsFileName, statements)
	j := readAssembledInput(t, dir)
	out, err := json.Marshal(j.MeaningGraphs)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte(`"kind":"ask_part"`)) || !bytes.Contains(out, []byte(`"kind_key":"ask"`)) ||
		j.MeaningGraphs.End.Graphs[1].Bound == nil || *j.MeaningGraphs.End.Graphs[1].Bound != (meaningBound{Bound: 9, LargeWhen: ">="}) {
		t.Fatalf("judge input lost graph identity or bound: %s", out)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := graphNotWalkableMeasure(in.MeaningGraphs, ""); m.State != measurePass {
		t.Fatalf("the small ask graph inherited issue's large count: %+v", m)
	}
	reading["graphs"].([]map[string]any)[1]["kind"] = "unknown"
	reading["graphs"].([]map[string]any)[1]["unmeasured"] = "predicate matches no kind"
	statements["meaning_graphs"] = map[string]any{"start": reading, "end": reading}
	writeJudgeStepJSON(t, dir, pgStatementsFileName, statements)
	_ = readAssembledInput(t, dir)
	in, _, err = readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := graphNotWalkableMeasure(in.MeaningGraphs, ""); m.State != measureUnmeasured || !strings.Contains(m.Reason, "unknown") {
		t.Fatalf("an unknown kind was guessed: %+v", m)
	}
}

func TestJudgeHoldsTheMeaningGraphsUnmeasuredWithTheReplaysReason(t *testing.T) {
	const why = "replay-mix was given no --graph-bound, the server build's exact-read bound of each kind"
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, meaningGraphsNoteFile, map[string]any{"meaning_graphs": nil, "meaning_graphs_unmeasured": why})
	if j := readAssembledInput(t, dir); j.MeaningGraphs != nil || j.MeaningGraphsUnmeasured != why {
		t.Fatalf("judge-input.json holds meaning_graphs %+v and meaning_graphs_unmeasured %q, want none and the replay's reason", j.MeaningGraphs, j.MeaningGraphsUnmeasured)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m := measureByID(t, runJudgeMeasures(in), "void.search.graph_not_walkable"); m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, why) {
		t.Errorf("void.search.graph_not_walkable is %+v, want it unmeasured with the replay's reason", m)
	}
}

func TestJudgeInputCarriesTheShapesReadings(t *testing.T) {
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, pgStatementsFileName, pgStatementsOut{
		Statements: []rankedStatement{}, LockWaits: []pgLockWaitGroup{},
		DatabaseBytes: new(int64(700 << 30)), SharedBuffersBytes: new(int64(14 << 30)),
		Extensions: []pgExtension{{Name: "vector", Version: "0.8.1"}},
		Activity:   &pgActivityWindow{IntervalS: 60, Samples: []pgActivitySample{{At: winStart.Add(time.Minute), Active: 5, Waiting: map[string]int{"IO": 3}}}},
		SearchStatements: &pgSearchStatements{Patterns: []string{"from search_items"},
			Statements: []rankedStatement{{QueryID: 41, SharedBlksReadIncrease: 100, SharedBlkReadTimeIncrease: 40}}},
		QueueCount: &pgQueueCount{Table: "search_items_queue", IntervalS: 1, Seconds: []queueCountSecond{{At: winStart.Add(time.Second), Count: 6}},
			Missed: []time.Time{winStart.Add(2 * time.Second)}},
		QueueCountStatements: []rankedStatement{{QueryID: 9, CallsIncrease: 2}},
		RecountStatements:    &recountStatements{Coverage: []rankedStatement{{QueryID: 10}}, Upkeep: []rankedStatement{{QueryID: 11}, {QueryID: 12}}},
	})
	search := mixEntryRecord{Name: "GET /api/v1/search", Method: "GET", Route: "/api/v1/search", Family: familySearch, Kind: kindRead,
		PerSecond: 1, RequestsPerDay: 86400, Offered: 10, Sent: 10, Answered: 10, SearchAnswers: 9, SearchFound: 6, SearchUnlisted: 1}
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: "mixsha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
		Entries: []mixEntryRecord{issueReadPlanned, search}}})
	lines := slices.Concat(searchAnswers(winStart.Add(time.Minute), 3, ""), searchAnswers(winStart.Add(2*time.Minute), 2, markMeaningTimeout))
	if err := os.WriteFile(filepath.Join(dir, "final-metrics-search.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, dir)
	if j.DatabaseBytes == nil || *j.DatabaseBytes != 700<<30 || j.SharedBuffersBytes == nil || *j.SharedBuffersBytes != 14<<30 || len(j.Extensions) != 1 {
		t.Errorf("judge-input holds database_bytes %v, shared_buffers_bytes %v and extensions %+v, want pg-statements.json's",
			shown(j.DatabaseBytes), shown(j.SharedBuffersBytes), j.Extensions)
	}
	if j.Activity == nil || len(j.Activity.Samples) != 1 || j.SearchStatements == nil || len(j.SearchStatements.Statements) != 1 {
		t.Errorf("judge-input holds activity %+v and search_statements %+v, want pg-statements.json's", j.Activity, j.SearchStatements)
	}
	if q := j.QueueCount; q == nil || q.Lost != "" || len(q.Seconds) != 1 || q.Seconds[0].Count != 6 || len(q.Missed) != 1 || len(j.QueueCountStatements) != 1 {
		t.Errorf("judge-input holds queue_count %+v and queue_count_statements %+v, want pg-statements.json's", q, j.QueueCountStatements)
	}
	if f := j.SearchFound; f == nil || *f != (searchFoundReading{Answers: 9, Found: 6, Unlisted: 1}) {
		t.Errorf("search_found is %+v, want the search entry's 9 answers, 6 found and 1 unlisted", f)
	}
	if len(j.SearchMinutes) != 2 || j.SearchMinutes[0].Answers != 3 || j.SearchMinutes[1].Degraded != 2 || !j.SearchMinutes[0].Minute.Equal(winStart.Add(time.Minute)) {
		t.Errorf("search_minutes are %+v, want 3 answers in the window's second minute and 2 degraded in its third", j.SearchMinutes)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	if in.DatabaseBytes == nil || in.Activity == nil || in.SearchStatements == nil || in.SearchFound == nil || len(in.SearchMinutes) != 2 || len(in.Extensions) != 1 ||
		in.QueueCount == nil || len(in.QueueCountStatements) != 1 || in.RecountStatements == nil || len(in.RecountStatements.Coverage) != 1 || len(in.RecountStatements.Upkeep) != 2 {
		t.Errorf("the judge read %+v, want each of judge-input.json's readings", in)
	}
}

// TestJudgePostsLostQueueCountsAndLeavesTheRunAsItIs: the count of search_items_queue owes the run
// nothing. Where its readings are lost (the sampler lost them, pg-statements.json holds no
// queue_count, its queue_count is unreadable, or the step ended before any second's count) the
// judge posts the largest count as lost, naming why, and every other line, the run's verdict and
// its other readings are those of the same step with its counts; a step without pg-statements.json
// has its counts posted as lost too, and neither judge-input nor the judge fails for any of them.
func TestJudgePostsLostQueueCountsAndLeavesTheRunAsItIs(t *testing.T) {
	t.Parallel()
	judge := func(t *testing.T, queueCount string, file bool) ([]measure, report) {
		t.Helper()
		dir := judgeInputFixture(t)
		path := filepath.Join(dir, pgStatementsFileName)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var f map[string]json.RawMessage
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatal(err)
		}
		delete(f, "queue_count")
		f["activity"] = json.RawMessage(fmt.Sprintf(`{"interval_s":60,"samples":[{"at":%q,"active":4,"waiting":{"IO":1}}],"failures":0}`, winStart.Add(time.Minute).Format(time.RFC3339)))
		if queueCount != "" {
			f["queue_count"] = json.RawMessage(queueCount)
		}
		writeJudgeStepJSON(t, dir, pgStatementsFileName, f)
		if !file {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := runJudgeInput([]string{"-step", dir}); err != nil {
			t.Fatalf("judge-input: %v", err)
		}
		in, run, err := readJudgeInput(dir)
		if err != nil {
			t.Fatalf("the judge: %v", err)
		}
		ms := runJudgeMeasures(in)
		return ms, judgeReport(in, run, ms)
	}
	counted := fmt.Sprintf(`{"table":"search_items_queue","interval_s":1,"seconds":[{"at":%q,"count":5}],"missed":[],"failures":0}`, winStart.Add(time.Second).Format(time.RFC3339))
	control, controlReport := judge(t, counted, true)
	ungatedValue(t, control, "db.search_items_queue.count.max", 5)
	controlCode, controlNamed := reportExit(control)
	otherSeries := func(r report) []readingSeries {
		kept := []readingSeries{}
		if r.Readings != nil {
			for _, s := range r.Readings.Series {
				if s.ID != "db.search_items_queue.count" {
					kept = append(kept, s)
				}
			}
		}
		return kept
	}
	if len(otherSeries(controlReport)) == 0 {
		t.Fatal("the step with its counts holds no other reading's series to compare")
	}
	queueLine := func(id string) bool {
		return id == "db.search_items_queue.count.max" || id == "db.search_items_queue.count.missed_seconds"
	}
	for _, c := range []struct {
		name, queueCount, why string
	}{
		{"the sampler lost them", `{"table":"search_items_queue","lost":"the count of search_items_queue: its connection failed: dial tcp: connection refused","seconds":[],"missed":[]}`,
			"lost: the count of search_items_queue: its connection failed"},
		{"pg-statements.json holds no queue_count", "", "lost: " + pgStatementsFileName + " holds no queue_count"},
		{"its queue_count is unreadable", `{"seconds":"every second"}`, "lost: " + pgStatementsFileName + "'s queue_count is unreadable"},
		{"the step ended before any second's count", `{"table":"search_items_queue","interval_s":1,"seconds":[],"missed":[],"failures":0}`,
			"lost: the count of search_items_queue ended for no second"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ms, rep := judge(t, c.queueCount, true)
			ungatedUnmeasured(t, ms, "db.search_items_queue.count.max", c.why)
			if code, named := reportExit(ms); code != controlCode || !slices.Equal(named, controlNamed) {
				t.Errorf("the run exits %d naming %v, want %d naming %v as with its counts", code, named, controlCode, controlNamed)
			}
			for _, m := range control {
				if queueLine(m.ID) {
					continue
				}
				if got := measureByID(t, ms, m.ID); !reflect.DeepEqual(got, m) {
					t.Errorf("%s is %+v, want %+v as with its counts", m.ID, got, m)
				}
			}
			if got, want := otherSeries(rep), otherSeries(controlReport); !reflect.DeepEqual(got, want) {
				t.Errorf("the readings' series are %+v, want %+v as with its counts", got, want)
			}
		})
	}
	ms, _ := judge(t, counted, false)
	ungatedUnmeasured(t, ms, "db.search_items_queue.count.max", "lost: the step holds no "+pgStatementsFileName)
	ungatedUnmeasured(t, ms, "db.search_items_queue.count.missed_seconds", "lost: the step holds no "+pgStatementsFileName)
}

func disturbedPodsSection(t *testing.T, dir string) string {
	t.Helper()
	readAssembledInput(t, dir)
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	md := renderReportMarkdown(judgeReport(in, run, runJudgeMeasures(in)))
	i := strings.Index(md, "\n## Disturbed pods\n")
	if i < 0 {
		t.Fatalf("REPORT.md has no Disturbed pods section:\n%s", md)
	}
	section := md[i+len("\n## Disturbed pods\n"):]
	if j := strings.Index(section, "\n## "); j >= 0 {
		section = section[:j]
	}
	return section
}

func TestJudgeInputPlacesEachDisturbedPodInItsStep(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	windowEnd := winStart.Add(30 * time.Minute)
	writeJudgeStepJSON(t, dir, "meta.json", metaFile{
		Step: "tenfold", Start: winStart.Add(-30 * time.Second), WindowStart: winStart, WindowEnd: windowEnd,
		DispatchCommit: "servercommit", BuildCommit: "servercommit", HarnessCommit: "harnesscommit", DispatchBinarySHA256: "sha256:digest",
	})
	at := func(d time.Duration) *time.Time {
		v := winStart.Add(d)
		return &v
	}
	const preempted = "Preempted in order to admit critical pod"
	writeJudgeStepJSON(t, dir, disturbedPodsFileName, disturbedPodsRecord{ReadAt: windowEnd.Add(2 * time.Minute), Pods: []disturbedPod{
		{Pod: "dispatch-worker-7c9d-x2b7q", Deployment: "dispatch-worker", Node: "gke-pool-b-1", Reason: "Preempting", Message: preempted, At: at(5*time.Minute + 12*time.Second), From: "event"},
		{Pod: "postgres-0", Deployment: "postgres", Node: "gke-pool-c-1", Reason: "Terminated", Message: "Pod was terminated in response to imminent node shutdown.", From: "status"},
		{Pod: "listener-6b8f-k3p9z", Deployment: "listener", Node: "gke-pool-a-2", Reason: "Evicted", Message: "The node was low on resource: memory.", At: at(-10 * time.Minute), From: "status"},
		{Pod: "dispatch-5d9c-q8w2e", Deployment: "dispatch", Node: "gke-pool-b-1", Reason: "Preempting", Message: preempted, At: at(31 * time.Minute), From: "event"},
		{Pod: "nats-1", Deployment: "nats", Reason: "TaintManagerEviction", Message: "Marking for deletion Pod dispatch-scratch/nats-1", At: at(-10 * time.Second), From: "event"},
	}})
	j := readAssembledInput(t, dir)
	d := j.DisturbedPods
	if d == nil || d.Unmeasured != "" || d.ReadAt == nil || !d.ReadAt.Equal(windowEnd.Add(2*time.Minute)) || len(d.Pods) != 5 {
		t.Fatalf("judge-input read the disturbed pods as %+v, want the record's five read at the window's end and 2 min", d)
	}
	type place struct {
		place, span string
		seconds     float64
	}
	want := map[string]place{
		"dispatch-worker-7c9d-x2b7q": {disturbedWindow, "", 312},
		"postgres-0":                 {"", "", 0},
		"listener-6b8f-k3p9z":        {disturbedBefore, "the step's setup, or before it", 600},
		"dispatch-5d9c-q8w2e":        {disturbedAfter, "", 60},
		"nats-1":                     {disturbedBefore, "the warm-up", 10},
	}
	for _, p := range d.Pods {
		if got := (place{p.Place, p.Span, p.Seconds}); got != want[p.Pod] {
			t.Errorf("%s is placed %+v, want %+v", p.Pod, got, want[p.Pod])
		}
	}
	section := disturbedPodsSection(t, dir)
	rows := []string{
		"| listener-6b8f-k3p9z | listener | gke-pool-a-2 | Evicted | The node was low on resource: memory. | 2026-12-01T11:50:00Z (status) | before the window, 600 s before its start, in the step's setup, or before it |",
		"| nats-1 | nats | unknown | TaintManagerEviction | Marking for deletion Pod dispatch-scratch/nats-1 | 2026-12-01T11:59:50Z (event) | before the window, 10 s before its start, in the warm-up |",
		"| dispatch-worker-7c9d-x2b7q | dispatch-worker | gke-pool-b-1 | Preempting | " + preempted + " | 2026-12-01T12:05:12Z (event) | in the window, at +312 s |",
		"| dispatch-5d9c-q8w2e | dispatch | gke-pool-b-1 | Preempting | " + preempted + " | 2026-12-01T12:31:00Z (event) | after the window, 60 s past its end |",
		"| postgres-0 | postgres | gke-pool-c-1 | Terminated | Pod was terminated in response to imminent node shutdown. | — | unplaced: the record gives it no time |",
	}
	last := -1
	for _, row := range rows {
		i := strings.Index(section, row)
		if i <= last {
			t.Errorf("the section lacks %q after the row before it, in time order:\n%s", row, section)
		}
		last = i
	}
	if !strings.Contains(section, "as the run's pods and their events read at 2026-12-01T12:32:00Z show") || strings.Contains(section, "unmeasured") {
		t.Errorf("the section does not say when the run's pods and events were read, or calls something unmeasured:\n%s", section)
	}

	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	measures := runJudgeMeasures(in)
	lost := measureByID(t, measures, measurePodsDisturbed)
	if lost.State != measureFail || !lost.Gated || lost.Value == nil || *lost.Value != 1 || lost.Reason != "dispatch-worker-7c9d-x2b7q at 2026-12-01T12:05:12Z, +312 s (Preempting: "+preempted+")" {
		t.Errorf("the one pod lost in the window gives %+v, want %s failed by it alone, with its time and reason", lost, measurePodsDisturbed)
	}
	without := in
	without.DisturbedPods = nil
	got, err := json.Marshal(slices.DeleteFunc(measures, func(m measure) bool { return m.ID == measurePodsDisturbed }))
	if err != nil {
		t.Fatal(err)
	}
	if bare, err := json.Marshal(runJudgeMeasures(without)); err != nil || string(got) != string(bare) {
		t.Errorf("the disturbed pods change the run's other measures (%v):\n%s\nwithout them:\n%s", err, got, bare)
	}
}

// TestAPodOfAFixedNameReplacedInTheWindowFailsTheRun: an evicted postgres-0 comes back under its name
// with no restart, and its DELETED event completes the restart count, so that measure alone passes.
func TestAPodOfAFixedNameReplacedInTheWindowFailsTheRun(t *testing.T) {
	t.Parallel()
	ws, we := winStart, winStart.Add(time.Hour)
	at := ws.Add(51 * time.Minute)
	first, second := restartPod("postgres-0", "first", 0), restartPod("postgres-0", "second", 0)
	killed := restartPod("dispatch-a", "killed", 0)
	start := kubePodList{Items: []kubePod{first, killed}}
	start.Metadata.ResourceVersion = "100"
	step := t.TempDir()
	writeJudgeStepJSON(t, step, podsWindowStartFile, start)
	writeJudgeStepJSON(t, step, podsWindowEndFile, kubePodList{Items: []kubePod{second, restartPod("dispatch-b", "new", 0)}})
	writeJudgeStepJSON(t, step, podsWindowDeletedFile, podDeletionRecord{ResourceVersion: "100", Complete: true, Events: []podDeletionEvent{
		{At: at, Type: "DELETED", Object: first}, {At: at, Type: "DELETED", Object: killed},
	}})
	restarts, err := readStepPodRestarts(step, ws, we)
	if err != nil || restarts.measure().State != measurePass {
		t.Fatalf("the restarts of a run with a replaced postgres-0 read as %+v (%v), want a pass", restarts, err)
	}
	evicted := placeDisturbance(disturbedPod{Pod: "postgres-0", Reason: "Evicted", Message: `Usage of EmptyDir volume "private-log" exceeds the limit "1Gi".`, At: &at, From: "event"}, nil, ws, we)
	afterwards := ws.Add(61 * time.Minute)
	later := placeDisturbance(disturbedPod{Pod: "nats-1", Reason: "Evicted", At: &afterwards, From: "event"}, nil, ws, we)
	for _, c := range []struct {
		name      string
		restarts  *podRestarts
		disturbed *reportDisturbedPods
		state     measureState
		gated     bool
		reason    string
	}{
		{"with its event", restarts, &reportDisturbedPods{Pods: []placedDisturbance{evicted, later}}, measureFail, true,
			`postgres-0 at 2026-12-01T12:51:00Z, +3060 s (Evicted: Usage of EmptyDir volume "private-log" exceeds the limit "1Gi".)`},
		{"with no event", restarts, &reportDisturbedPods{EventsUnread: "forbidden"}, measureFail, true,
			"postgres-0 at 2026-12-01T12:51:00Z (another pod has its name at the window's end; no event that the run read gives the reason)"},
		{"no pod lost in the window", nil, &reportDisturbedPods{Pods: []placedDisturbance{later}}, measurePass, true, ""},
		{"events not read", nil, &reportDisturbedPods{EventsUnread: "forbidden"}, measureUnmeasured, false, "were not read: forbidden"},
		{"no record", nil, &reportDisturbedPods{Unmeasured: "the step holds no record"}, measureUnmeasured, false, "the step holds no record"},
		{"a loss with no time", nil, &reportDisturbedPods{Pods: []placedDisturbance{{disturbedPod: disturbedPod{Pod: "nats-0", Reason: "Terminated"}}}}, measureUnmeasured, true, "nats-0 (Terminated)"},
	} {
		got := judgeInput{Restarts: c.restarts, DisturbedPods: c.disturbed}.disturbedMeasures()
		if len(got) != 1 || got[0].State != c.state || got[0].Gated != c.gated || !strings.Contains(got[0].Reason, c.reason) {
			t.Errorf("%s: %+v, want %s, gated %t, for %q", c.name, got, c.state, c.gated, c.reason)
		}
	}
}

func TestDisturbedPodsBeforeTheWindowNameThePreWindowPhasesStep(t *testing.T) {
	t.Parallel()
	ws := winStart
	spans := stepSpansBefore(metaFile{Start: ws.Add(-30 * time.Second)}, &reportPrewindow{
		Before: &backgroundFile{At: ws.Add(-100 * time.Minute)}, Drain: &backgroundFile{At: ws.Add(-80 * time.Minute)},
		Held: &backgroundFile{At: ws.Add(-78 * time.Minute)}, LastWrite: ws.Add(-18 * time.Minute),
	}, &backgroundFile{At: ws.Add(-5 * time.Minute)}, ws)
	for _, c := range []struct {
		before time.Duration
		span   string
	}{
		{120 * time.Minute, "pre-window phase step 0, or before it"},
		{90 * time.Minute, "pre-window phase step 1"},
		{79 * time.Minute, "pre-window phase step 2"},
		{30 * time.Minute, "pre-window phase step 3"},
		{10 * time.Minute, "pre-window phase steps 4 to 6"},
		{2 * time.Minute, "pre-window phase step 7"},
		{10 * time.Second, "the warm-up"},
	} {
		at := ws.Add(-c.before)
		p := placeDisturbance(disturbedPod{Pod: "dispatch-worker-7c9d-x2b7q", At: &at}, spans, ws, ws.Add(time.Hour))
		if p.Place != disturbedBefore || p.Span != c.span || p.Seconds != c.before.Seconds() {
			t.Errorf("a loss %s before the window is placed %s %q %g s, want before %q %g s", c.before, p.Place, p.Span, p.Seconds, c.span, c.before.Seconds())
		}
	}
}

func TestDisturbedPodsSayWhatTheRunCouldNotRead(t *testing.T) {
	t.Parallel()
	missing := judgeInputFixture(t)
	if d := readAssembledInput(t, missing).DisturbedPods; d == nil || !strings.Contains(d.Unmeasured, disturbedPodsFileName) || len(d.Pods) != 0 {
		t.Errorf("a step without %s read the disturbed pods as %+v, want them unmeasured naming the file", disturbedPodsFileName, d)
	}
	if got := disturbedPodsSection(t, missing); !strings.HasPrefix(got, "\nUnmeasured: the step holds no "+disturbedPodsFileName) {
		t.Errorf("the section of a step without %s does not say it is unmeasured:\n%s", disturbedPodsFileName, got)
	}

	const refusal = `Error from server (Forbidden): events is forbidden: User "system:serviceaccount:dispatch-scratch:dispatch-scratch-runner" cannot list resource "events"`
	const unread = "A pod deleted outright, as a taint manager's eviction or a scheduler's preemption deletes it, is unmeasured: the namespace's pod events, which alone name it, were not read (" + refusal + ")."
	readAt := winStart.Add(40 * time.Minute)
	failedAt := winStart.Add(time.Minute)
	statuses := judgeInputFixture(t)
	writeJudgeStepJSON(t, statuses, disturbedPodsFileName, disturbedPodsRecord{ReadAt: readAt, EventsError: refusal, Pods: []disturbedPod{
		{Pod: "dispatch-worker-7c9d-x2b7q", Deployment: "dispatch-worker", Node: "gke-pool-b-1", Reason: "Preempting", Message: "Preempted in order to admit critical pod", At: &failedAt, From: "status"},
	}})
	got := disturbedPodsSection(t, statuses)
	for _, want := range []string{"as the run's pods read at 2026-12-01T12:40:00Z show", unread,
		"| dispatch-worker-7c9d-x2b7q | dispatch-worker | gke-pool-b-1 | Preempting | Preempted in order to admit critical pod | 2026-12-01T12:01:00Z (status) | in the window, at +60 s |"} {
		if !strings.Contains(got, want) {
			t.Errorf("the section of a record whose events were refused lacks %q:\n%s", want, got)
		}
	}

	none := judgeInputFixture(t)
	writeJudgeStepJSON(t, none, disturbedPodsFileName, disturbedPodsRecord{ReadAt: readAt, EventsError: refusal, Pods: []disturbedPod{}})
	if got, want := disturbedPodsSection(t, none), "\nNone: no pod of the run ended Failed or was preempted or evicted, as the run's pods read at 2026-12-01T12:40:00Z show. "+unread; !strings.HasPrefix(got, want) {
		t.Errorf("the section of an empty record whose events were refused is:\n%s\nwant it to begin:\n%s", got, want)
	}
	writeJudgeStepJSON(t, none, disturbedPodsFileName, disturbedPodsRecord{ReadAt: readAt, Pods: []disturbedPod{}})
	if got, want := disturbedPodsSection(t, none), "\nNone: no pod of the run ended Failed or was preempted or evicted, as the run's pods and their events read at 2026-12-01T12:40:00Z show.\n"; got != want {
		t.Errorf("the section of an empty record is %q, want %q", got, want)
	}
}

func TestStoredRunNeverCallsTheServersCommitTheHarnessCommit(t *testing.T) {
	dir := t.TempDir()
	meta := metaFile{BuildCommit: strings.Repeat("a", 40)}
	r := runIdentity(dir, meta, summary{}, winStart, winEnd)
	if r.HarnessCommit != "" {
		t.Fatalf("old run reports harness commit %q from the server's build_commit", r.HarnessCommit)
	}
	metaJSON, err := json.Marshal(r)
	if err != nil || !strings.Contains(string(metaJSON), "harness_identity_unread") {
		t.Fatalf("absent harness identity is not reported as absent: %s (%v)", metaJSON, err)
	}
	var m metaFile
	image := "example.invalid/loadtest@sha256:" + strings.Repeat("c", 64)
	commit := strings.Repeat("b", 40)
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"build_commit":%q,"harness_commit":%q,"harness_image_ref":%q}`, meta.BuildCommit, commit, image)), &m); err != nil {
		t.Fatal(err)
	}
	r = runIdentity(dir, m, summary{}, winStart, winEnd)
	b, err := json.Marshal(r)
	if err != nil || r.HarnessCommit != commit || !strings.Contains(string(b), image) {
		t.Fatalf("recorded harness identity is lost: %s (%v)", b, err)
	}
	if md := renderReportMarkdown(report{Run: r}); !strings.Contains(md, image) || !strings.Contains(md, commit) {
		t.Fatalf("REPORT.md omits the harness identity: %s", md)
	}
}

// The copy's migrate Job and rank Job, as cluster.sh records them in migrate-jobs.json, reach the
// judge's input and give two reported lines each: the Job's duration, and the time and rows of its
// task-run-starts-fill pass. A pass with no line is skipped and a Job that did not end has no
// duration, each unmeasured with its reason; none of the lines is gated.
func TestTheCopysMigrateJobsGiveReportedLines(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "migrate-jobs.json"), []byte(`{"jobs": [
		{"job": "migrate-dispatch", "deployment": "dispatch", "image": "ghcr.io/example/envoy@sha256:aa", "deadline_seconds": 21600,
		 "started_at": "2026-12-20T09:00:00Z", "ended_at": "2026-12-20T10:00:00Z", "end": "Complete", "seconds": 3600, "log": "copy-migrate-dispatch.log",
		 "task_run_starts_fill": {"state": "ran", "rows": 123456, "from": "2026-12-20T09:20:00.500Z",
		   "from_line": "dispatch: filled artifact_version_counts for the artifacts stored before this release", "at": "2026-12-20T09:57:30.750Z", "seconds": 2250.25}},
		{"job": "migrate-dispatch-rank", "deployment": "dispatch-rank", "image": "ghcr.io/example/envoy@sha256:aa", "deadline_seconds": 21600,
		 "started_at": "2026-12-20T08:00:00Z", "ended_at": null, "end": "unended", "seconds": null, "log": "copy-migrate-dispatch-rank.log",
		 "task_run_starts_fill": {"state": "skipped"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if j := readAssembledInput(t, dir); len(j.MigrateJobs) != 2 {
		t.Fatalf("judge-input holds %d migrate Jobs, want the 2 of migrate-jobs.json", len(j.MigrateJobs))
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	ms := runJudgeMeasures(in)
	for _, c := range []struct {
		id     string
		state  measureState
		value  float64
		reason []string
	}{
		{"copy.migrate_job.dispatch.duration", measurePass, 3600, []string{"migrate-dispatch", "2026-12-20T09:00:00Z", "2026-12-20T10:00:00Z", "Complete", "21600"}},
		{"copy.migrate_job.dispatch.task_run_starts_fill", measurePass, 2250.25, []string{"123456 rows", "artifact_version_counts", "2026-12-20T09:20:00.500Z", "2026-12-20T09:57:30.750Z", "copy-migrate-dispatch.log"}},
		{"copy.migrate_job.dispatch-rank.duration", measureUnmeasured, 0, []string{"migrate-dispatch-rank", "unended", "2026-12-20T08:00:00Z"}},
		{"copy.migrate_job.dispatch-rank.task_run_starts_fill", measureUnmeasured, 0, []string{"skipped", "copy-migrate-dispatch-rank.log"}},
	} {
		m := measureByID(t, ms, c.id)
		if m.Gated || m.State != c.state || m.Unit != unitSeconds {
			t.Errorf("%s is %+v, want %s, reported, in seconds", c.id, m, c.state)
		}
		if c.state == measurePass && (m.Value == nil || *m.Value != c.value) {
			t.Errorf("%s has value %v, want %g", c.id, m.Value, c.value)
		}
		if c.state == measureUnmeasured && m.Value != nil {
			t.Errorf("%s has value %g, want none", c.id, *m.Value)
		}
		for _, want := range c.reason {
			if !strings.Contains(m.Reason, want) {
				t.Errorf("%s's reason %q does not name %q", c.id, m.Reason, want)
			}
		}
	}
}
