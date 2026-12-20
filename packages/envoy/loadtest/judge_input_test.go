package main

import (
	"encoding/json"
	"fmt"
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
		Statements: []rankedStatement{{QueryID: 1003, TotalExecTimeIncrease: 89950}}, StatementsPartial: true,
		LockWaits: make([]pgLockWaitGroup, 3),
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
