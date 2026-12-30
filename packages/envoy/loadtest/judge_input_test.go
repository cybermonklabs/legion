package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
	without := in
	without.DisturbedPods = nil
	got, err := json.Marshal(runJudgeMeasures(in))
	if err != nil {
		t.Fatal(err)
	}
	if bare, err := json.Marshal(runJudgeMeasures(without)); err != nil || string(got) != string(bare) {
		t.Errorf("the disturbed pods change the run's measures (%v):\n%s\nwithout them:\n%s", err, got, bare)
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
