package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// judgeInputFixture writes a whole step directory loadgen judge-input can assemble: a measured
// window of one pre-existing process, the mix the run drove, its summary, meta, statements,
// restarts, probe lines and the copy's request lines. It returns the directory.
func judgeInputFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	windowEnd := winStart.Add(30 * time.Minute)

	write := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write("meta.json", metaFile{
		Step: "tenfold", WindowStart: winStart, WindowEnd: windowEnd,
		DispatchCommit: "servercommit", BuildCommit: "harnesscommit", DispatchBinarySHA256: "sha256:digest",
	})

	// One pre-existing Dispatch process: 100 issue-read observations in the window, and a 3 s
	// outbox-oldest-unsent gauge on its last scrape.
	first := map[string]float64{}
	httpObs(first, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	last := map[string]float64{}
	httpObs(last, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 200)...)
	last["envoy_dispatch_outbox_oldest_unsent_seconds"] = 3
	rec := judgeProcessRecord{Address: "10.0.0.1:8080", Scrapes: []processScrape{
		{At: winStart, Series: first},
		{At: winStart.Add(judgeScrapeInterval), Series: last},
	}}
	line, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	write("mix-2026-11-30.json", mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		{Method: "GET", Route: "/api/v1/issues/{key}", Family: familyIssueRead, Kind: kindRead, RequestsPerDay: 5000},
		{Method: "GET", Route: "/healthz", Family: familyNone, Kind: kindRead, RequestsPerDay: 9999},
	}})

	write("summary.json", summary{Mix: &mixRecord{
		MixSHA256: "mixsha", CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
		Changes: []mixChange{{Text: "move 0.5 GET /api/v1/issues/{key} -> GET /api/v2/issues/{key}?exclude=artifacts callers=session"}},
		Entries: []mixEntryRecord{issueReadPlanned},
	}})

	write(pgStatementsFileName, pgStatementsOut{
		Statements:        []rankedStatement{{QueryID: 1003, TotalExecTimeIncrease: 89950, SharedBlksReadIncrease: 58, SharedBlkReadTimeIncrease: 29}},
		StatementsPartial: true,
		LockWaits:         make([]pgLockWaitGroup, 3),
		IO: &pgIOWindow{TrackIOTiming: true, ReadBytesSource: pgIOReadBytes,
			Rows:          []pgIODelta{{BackendType: "client backend", Object: "relation", Context: "normal", Reads: 3000, ReadTimeMs: 1500, ReadBytes: new(int64(3000 * 8192))}},
			Totals:        pgIOTotals{Reads: 3000, ReadTimeMs: 1500, ReadBytes: new(int64(3000 * 8192))},
			ClientBackend: pgIOTotals{Reads: 3000, ReadTimeMs: 1500, ReadBytes: new(int64(3000 * 8192))}},
		HotSet: &pgHotSet{At: winStart, TotalBytes: 1000 << 20, Missing: []string{},
			Relations: []pgRelationSize{{Name: "public.embeddings", Bytes: 100 << 20, TotalBytes: 1000 << 20}}},
	})
	listing := json.RawMessage(`{"items":[{"metadata":{"name":"dispatch-a"},"status":{"containerStatuses":[{"name":"envoy-dispatch","restartCount":2}]}}]}`)
	write(podsWindowStartFile, listing)
	write(podsWindowEndFile, listing)

	leaks := 0.0
	limit := 0.0
	write(probeFile, []measure{{ID: "probe.events.leaks", Value: &leaks, Unit: unitCount, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measurePass}})

	logLine := `time=2026-11-30T12:00:04.498Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} path=/api/v1/issues/FIXT-1 caller_kind=shared-token caller="" host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent="x" status=200 elapsed_ms=%d bytes=10954 db_ms=21 db_calls=13 db_wait_ms=0 roster_wait_ms=0`
	var log strings.Builder
	for _, ms := range []int{10, 20, 22, 25, 30} {
		fmt.Fprintf(&log, logLine+"\n", ms)
	}
	if err := os.WriteFile(filepath.Join(dir, "final-metrics-pod.log"), []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// readAssembledInput runs judge-input over dir and reads back judge-input.json.
func readAssembledInput(t *testing.T, dir string) judgeInputJSON {
	t.Helper()
	if err := runJudgeInput([]string{"-step", dir}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, judgeInputFile))
	if err != nil {
		t.Fatalf("judge-input wrote no %s: %v", judgeInputFile, err)
	}
	var j judgeInputJSON
	if err := json.Unmarshal(b, &j); err != nil {
		t.Fatalf("%s is not a judge input: %v", judgeInputFile, err)
	}
	return j
}

// TestJudgeInputAssemblesEveryField: the assembled input of a fixture step holds each field the
// judge reads, each from its own file.
func TestJudgeInputAssemblesEveryField(t *testing.T) {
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
	if len(j.Probe) != 1 || j.Probe[0].ID != "probe.events.leaks" {
		t.Errorf("probe = %+v, want the one probe line", j.Probe)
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
	if len(j.Entries) != 1 || j.Entries[0] != (replayEntryCounts{Entry: issueReadPlanned.Name, Offered: 100, Sent: 98, Answered: 97, Dropped: 2}) {
		t.Errorf("entries = %+v, want the one replay entry", j.Entries)
	}
	if _, has := j.RequestLineP95[familyIssueRead]; !has {
		t.Errorf("request_line_p95 = %+v, want an issue-read p95 from the pod logs", j.RequestLineP95)
	}
	if j.Run.RunID != "tenfold" || j.Run.ServerCommit != "servercommit" || j.Run.MixSHA256 != "mixsha" || j.Run.Multiples.Corpus != 10 {
		t.Errorf("run identity = %+v, want it from meta.json and summary.json's mix block", j.Run)
	}
	if len(j.Run.MixChanges) != 1 || !strings.HasPrefix(j.Run.MixChanges[0], "move 0.5 GET /api/v1/issues/{key}") {
		t.Errorf("run mix_changes = %+v, want the one -mix-change from summary.json's mix block", j.Run.MixChanges)
	}
	if !j.Run.Window.From.Equal(winStart) || !j.Run.Window.To.Equal(winStart.Add(30*time.Minute)) {
		t.Errorf("run window = %+v, want the step's window", j.Run.Window)
	}
}

// TestJudgeInputReadsTheVoidReadings: judge-input holds the stub embedder's query delays drawn in
// the window (its log's lines ending ", query delay <n>us", none before or after the window, and
// no other call) beside -embed-query-delays' production times, each p50, p95 and p99 by nearest
// rank; and each Dispatch pod's p95 minute of CPU and its limit from cgroup.jsonl, a pod with no
// limit unmeasured. Without the delays file, or with no draw in the window, the embed reading is
// unmeasured; a delays file that is not one number a line is refused.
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
	// Pod a uses one core of its two over the whole window; pod b states no limit (cpu.max max).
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
	// Production: 10 times, ranks 5, 10, 10. Drawn: the 20 in the window, ranks 10, 19, 20.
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

// TestJudgeInputCarriesTheDatabasesReadsToTheJudge: judge-input carries pg-statements.json's io,
// hot_set and each statement's read time into judge-input.json, and the judge in the issue pod
// reads them back, with the Cloud SQL instance's reads from cloudsql-io.json beside it.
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

// TestJudgeInputReadsRequestLinesFromPodLogs: judge-input computes request_line_p95 from the
// Dispatch pods' logs the run followed (final-metrics-<pod>.log), the files that actually hold the
// request lines; nothing writes dispatch-requests.log. Seen failing first: head read only
// dispatch-requests.log, so request_line_p95 was empty.
func TestJudgeInputReadsRequestLinesFromPodLogs(t *testing.T) {
	j := readAssembledInput(t, judgeInputFixture(t))
	if _, has := j.RequestLineP95[familyIssueRead]; !has {
		t.Errorf("request_line_p95 = %+v, want an issue-read p95 read from the pod logs", j.RequestLineP95)
	}
}

// TestJudgeInputNamesAMissingFile: a step missing one file it needs is refused by that file's name.
func TestJudgeInputNamesAMissingFile(t *testing.T) {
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

// TestReadJudgeInputReadsTheWrittenRequestLineP95: readJudgeInput in the issue pod takes
// request_line_p95 from judge-input.json, which judge-input wrote from the pods' logs, so the Job
// need not ship those logs.
func TestReadJudgeInputReadsTheWrittenRequestLineP95(t *testing.T) {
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

// TestJudgeInputMarksAMixThatHoldsAResultsRoute: judge-input reads from the run's planned entries
// whether it replays a results route, either the saved mix's own or one a -mix-change moved traffic
// to, and the judge then judges the results family; a plan of neither route, or one whose change
// moved all of the results route away, is not marked.
func TestJudgeInputMarksAMixThatHoldsAResultsRoute(t *testing.T) {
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

// issueReadPlanned is the planned entry a run of the fixture's mix writes for its issue read.
var issueReadPlanned = mixEntryRecord{Name: "GET /api/v1/issues/{key}", Method: "GET", Route: "/api/v1/issues/{key}",
	Family: familyIssueRead, Kind: kindRead, PerSecond: 5000.0 / 86400, RequestsPerDay: 5000,
	Offered: 100, Sent: 98, Answered: 97, Dropped: 2}

// writeJudgeStepJSON writes v as JSON to the step directory's file name.
func writeJudgeStepJSON(t *testing.T, dir, name string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestJudgeInputCarriesTheGitHubFakesCountsToTheJudge: the run's github-fake.json reaches the judge
// through judge-input.json with the measured window, and its budgets are judged over that window;
// a step without the file holds no fake, and so no budget line.
func TestJudgeInputCarriesTheGitHubFakesCountsToTheJudge(t *testing.T) {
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

// TestJudgeInputCarriesTheCopysSectionsIntoTheReport: a step's layout.json, background-start.json,
// background-end.json, rollout.json, stand-ins.json and summary.json's minutes reach the judge
// through judge-input.json, and REPORT.md renders each from them: the Deployment and the pod with
// their roles, each loop's owed work at the window's start and at its end ("unmeasured", never a
// count, for a loop no count measured) and each loop out of R20 with its reason, each minute's 5xx
// and resets, the rollout's migrate Job and pods, and each stand-in's answer time. A step without
// those files renders each section with the reason it has none, naming the file it lacks, and
// judge-input refuses a stand-in whose answer time states no time a run applied, naming it.
func TestJudgeInputCarriesTheCopysSectionsIntoTheReport(t *testing.T) {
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
	}, Out: []backgroundOut{{Loop: "registry prune", Reason: "it deletes rows of processes that ended, which the copy's load does not make"}}})
	write(backgroundEndFile, backgroundFile{Phase: backgroundPhaseEnd, Multiple: 10, At: start.Add(30 * time.Minute), Loops: []backgroundLoop{
		{Loop: "embedding queue", Owed: 12, Unit: "embeddings", How: "counted at the window's end"},
		{Loop: "outbox publisher", Owed: 0, Unit: "events", How: "counted at the window's end"},
		{Loop: "delivery intakes", Unit: "messages", Unmeasured: "no -nats was given", How: "unmeasured: no -nats was given"},
		{Loop: "check states settler", Unit: "issues", Unmeasured: "its table was locked", How: "unmeasured: its table was locked"},
	}})
	ready := start.Add(15*time.Minute + 40*time.Second)
	write(rolloutFileName, stepRollout{MigrateJob: &rolloutMigrateJob{Name: "migrate-dispatch-loadtest", CompletedAt: start.Add(15 * time.Minute)},
		Pods: []rolloutPod{{Pod: "dispatch-8a1b-fghij", Deployment: "dispatch", Build: "tobuild", StartedAt: start.Add(15*time.Minute + 10*time.Second), ReadyAt: &ready}}})
	write("summary.json", summary{Minutes: []minuteFailures{
		{Minute: start, Requests: 41},
		{Minute: start.Add(time.Minute), Requests: 40, FiveXX: 3, Resets: 2, Aborted: 1},
	}})
	write(standInsFileName, stepStandIns{
		MergeWindow: &standIn{AnswerTime: standInSample, Day: "2026-12-01", Source: "the merge-window worker's request lines", Answers: 1204, P50Seconds: 0.84, P95Seconds: 2.1,
			Served: &standInServed{Alive: true, Answered: 310}},
		Identity: &standIn{AnswerTime: standInSample, Day: "2026-12-01", Source: "Dispatch's /auth/callback request lines", Answers: 37, P50Seconds: 0.31, P95Seconds: 0.62,
			Served: &standInServed{Alive: true, Answered: 37}},
		Embed: &standIn{AnswerTime: standInFallback, Latency: "300ms", Why: "no record of production's embedding calls holds the day",
			Served: &standInServed{Alive: true, Answered: 40, Refused: 2}},
		SecretsBroker: &standIn{AnswerTime: standInFallback, Latency: "1s", Why: "the broker's log holds no line of the day",
			Served: &standInServed{Alive: false}},
		Chat: &standIn{AnswerTime: standInFallback, Latency: "1s", Why: "the answerer's log holds no line of the day"},
	})

	readAssembledInput(t, dir)
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	md := renderReportMarkdown(reportOf(in, run, runJudgeMeasures(in)))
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
			"Not counted, as out of R20:", "| registry prune | it deletes rows of processes that ended, which the copy's load does not make |"},
		"5xx and resets by minute": {"| 2026-12-01T12:00:00Z | 41 | 0 | 0 | 0 |", "| 2026-12-01T12:01:00Z | 40 | 3 | 2 | 1 |"},
		"Rollout":                  {"Migrate Job migrate-dispatch-loadtest completed at 2026-12-01T12:15:00Z.", "| dispatch-8a1b-fghij | dispatch | tobuild | 2026-12-01T12:15:10Z | 2026-12-01T12:15:40Z | — |"},
		"Stand-ins": {"| merge window | drawn from a sample: p50 0.84 s, p95 2.1 s | 1204 answers of 2026-12-01, from the merge-window worker's request lines | 310 answers, no refusal |",
			"| chat | the fallback, 1s | the answerer's log holds no line of the day | unmeasured: the step read nothing it served |",
			"| model gateway | not run | — | — |",
			"| Google sign-in | drawn from a sample: p50 0.31 s, p95 0.62 s | 37 answers of 2026-12-01, from Dispatch's /auth/callback request lines | 37 answers, no refusal |",
			"| embed | the fallback, 300ms | no record of production's embedding calls holds the day | unmeasured: it refused 2 requests, beside 40 answers |",
			"| secrets broker | the fallback, 1s | the broker's log holds no line of the day | unmeasured: the stand-in did not answer at the window's start or end |",
			"| Legion daemons | not run | — | — |"},
	} {
		got := section(md, heading)
		for _, row := range rows {
			if !strings.Contains(got, row) {
				t.Errorf("the %s section lacks %q:\n%s", heading, row, got)
			}
		}
	}

	bare := judgeInputFixture(t)
	readAssembledInput(t, bare)
	in, run, err = readJudgeInput(bare)
	if err != nil {
		t.Fatal(err)
	}
	md = renderReportMarkdown(reportOf(in, run, runJudgeMeasures(in)))
	for heading, file := range map[string]string{
		"Layout": layoutFileName, "Background work": backgroundStartFile, "5xx and resets by minute": "summary.json", "Rollout": rolloutFileName, "Sizing": layoutFileName, "Stand-ins": standInsFileName,
	} {
		if got := section(md, heading); !strings.HasPrefix(got, "\nSkipped: ") || !strings.Contains(got, file) {
			t.Errorf("the %s section of a step without %s gives no reason naming it:\n%s", heading, file, got)
		}
	}

	for name, bad := range map[string]stepStandIns{
		"an answer time that is neither kind": {Chat: &standIn{AnswerTime: "measured", Latency: "1s", Why: "x"}},
		"a sample with no answers":            {Chat: &standIn{AnswerTime: standInSample, Day: "2026-12-01", Source: "the access log", P50Seconds: 1, P95Seconds: 2}},
		"a fallback with no reason":           {Chat: &standIn{AnswerTime: standInFallback, Latency: "1s"}},
	} {
		dir = judgeInputFixture(t)
		write(standInsFileName, bad)
		if err := runJudgeInput([]string{"-step", dir}); err == nil || !strings.Contains(err.Error(), standInsFileName) || !strings.Contains(err.Error(), "chat") {
			t.Errorf("%s: judge-input answered %v; want a refusal naming %s and the stand-in chat", name, err, standInsFileName)
		}
	}
}

// TestReadEnvoyProcessesSplitsARestartAtOneAddress: envoy-processes.jsonl holds one record whose
// counter drops partway, a container that restarted at the same address; readEnvoyProcesses reads it
// as two processes, not one summed process. Seen failing first: head returned one process.
func TestReadEnvoyProcessesSplitsARestartAtOneAddress(t *testing.T) {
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

// TestReadEnvoyProcessesReadsALineOverTheScannerCap: a process record whose JSON line is larger than
// the old 16 MiB bufio.Scanner cap is read whole by the json.Decoder. Seen failing first: head
// returned "bufio.Scanner: token too long".
func TestReadEnvoyProcessesReadsALineOverTheScannerCap(t *testing.T) {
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

// judge-input carries pg-statements.json's meaning_graphs, graph-walkable's reading at each edge of
// the window with each kind's bound and comparison, into judge-input.json, and the judge holds the
// run to it: a graph large by its kind's bound (52000 issue copies at a bound of >=52000) and not
// walkable at the end edge fails void.search.graph_not_walkable, naming it, while one at a bound of
// >10000 with 10000 copies is not large. A step whose pg-statements.json holds no meaning_graphs
// carries none, and the line is unmeasured.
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

// A replay that read no meaning graph writes meaning-graphs.json with why: judge-input carries the
// reason into judge-input.json, and the judge holds void.search.graph_not_walkable unmeasured with
// it, in place of the reason of a step that says nothing.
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

// TestJudgeInputCarriesTheShapesReadings: judge-input carries pg-statements.json's database size,
// shared_buffers, extensions, activity and search route's statements, the window's search answers by
// minute from the pods' request lines, and the replay's search answers that found an item from
// summary.json's search entries, and the judge reads each back.
func TestJudgeInputCarriesTheShapesReadings(t *testing.T) {
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, pgStatementsFileName, pgStatementsOut{
		Statements: []rankedStatement{}, LockWaits: []pgLockWaitGroup{},
		DatabaseBytes: new(int64(700 << 30)), SharedBuffersBytes: new(int64(14 << 30)),
		Extensions: []pgExtension{{Name: "vector", Version: "0.8.1"}},
		Activity:   &pgActivityWindow{IntervalS: 60, Samples: []pgActivitySample{{At: winStart.Add(time.Minute), Active: 5, Waiting: map[string]int{"IO": 3}}}},
		SearchStatements: &pgSearchStatements{Patterns: []string{"from search_items"},
			Statements: []rankedStatement{{QueryID: 41, SharedBlksReadIncrease: 100, SharedBlkReadTimeIncrease: 40}}},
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
	if in.DatabaseBytes == nil || in.Activity == nil || in.SearchStatements == nil || in.SearchFound == nil || len(in.SearchMinutes) != 2 || len(in.Extensions) != 1 {
		t.Errorf("the judge read %+v, want each of judge-input.json's readings", in)
	}
}
