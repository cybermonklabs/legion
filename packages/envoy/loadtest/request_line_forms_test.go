package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func cloudLog(t *testing.T, entries []loggingEntry) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/query_range") {
			_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"values":[[%d,"0.25"]]}]}}`, winStart.Unix())
			return
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "{}")
			return
		}
		var req entriesListRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var page entriesListPage
		for _, e := range entries {
			holds, err := loggingFilterHolds(req.Filter, e)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if holds {
				page.Entries = append(page.Entries, e)
			}
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func cloudEntries(t *testing.T, lines []string) []loggingEntry {
	t.Helper()
	var out []loggingEntry
	for _, line := range lines {
		fields, ok := serverLineFields(line)
		if !ok {
			t.Fatalf("%s does not read", line)
		}
		at, err := time.Parse(time.RFC3339Nano, fields["time"])
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, cloudEntryOf(t, line, at))
	}
	return out
}

func searchTimesOf(t *testing.T, entries []loggingEntry) (string, error) {
	t.Helper()
	step := t.TempDir()
	writeJudgeStepJSON(t, step, reportFile, report{Run: reportRun{Window: reportWindow{From: winStart, To: winStart.Add(time.Hour)}}})
	writeJudgeStepJSON(t, step, judgeInputFile, judgeInputJSON{Void: &voidReadings{SearchDegraded: &searchDegradedReading{Answers: 1}}})
	var out strings.Builder
	err := searchTimesCommand(t.Context(), []string{"-step", step, "-project", "example-project", "-view", mixTestView, "-namespace", "example", "-pod-prefix", "example-run-",
		"-logging-api", cloudLog(t, entries)}, &out, cloudsqlTestTokens, loggingPacing{})
	b, readErr := os.ReadFile(filepath.Join(step, searchTimesFile))
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(b), err
}

func prodLatencyOf(t *testing.T, entries []loggingEntry) error {
	t.Helper()
	url := cloudLog(t, entries)
	return prodLatencyCommand([]string{"-family", string(familySearch), "-from", winStart.Format(time.RFC3339), "-to", winStart.Add(time.Hour).Format(time.RFC3339),
		"-view", mixTestView, "-prometheus-api", url, "-logging-api", url}, cloudsqlTestTokens)
}

// TestEachReaderOfARequestLineReadsBothFormsAlike: each reader gives one result of one set of
// requests, whether the server wrote their lines as text or as JSON.
//
//nolint:paralleltest // it sends on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes.
func TestEachReaderOfARequestLineReadsBothFormsAlike(t *testing.T) {
	window := reportWindow{From: winStart, To: winStart.Add(time.Hour)}
	const agent = ` user_agent="cli/1.0 (\"a\" <b&c>)"`
	lines := []string{
		requestLineAt(winStart.Add(time.Minute), "GET", "/api/v1/search", 200, 40) + agent + markGraphCold,
		requestLineAt(winStart.Add(2*time.Minute), "GET", "/api/v1/search", 200, 2700) + agent + " search_shape=meaning-every",
		requestLineAt(winStart.Add(3*time.Minute), "GET", "/api/v1/issues/{key}", 200, 120) + agent,
		requestLineAt(winStart.Add(4*time.Minute), "GET", artifactsRoutePattern, 200, 30) + agent,
		requestLineAt(winStart.Add(5*time.Minute), "POST", "/api/v1/issues", 201, 84) + agent + " near_copy_step=checked near_copy_ms=12",
	}
	day := make([]string, len(lines))
	for i, line := range lines {
		_, rest, _ := strings.Cut(line, " ")
		day[i] = "time=" + mixSampleStarts(mixTestFrom)[i].Add(10*time.Second).Format(time.RFC3339Nano) + " " + rest
	}
	sampled := []string{`time=2026-12-01T10:00:00Z msg="dispatch: request" method=GET route=/api/v1/credential-requests status=200 elapsed_ms=156 db_ms=2 db_wait_ms=76 roster_wait_ms=0`}
	logged := func(t *testing.T, lines []string) string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "final-metrics-dispatch-a.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	sampleOf := func(t *testing.T, lines []string) stubSample {
		s := stubSample{Day: "2026-12-01", Source: "a test"}
		for _, line := range lines {
			e := cloudEntryOf(t, line, winStart)
			raw := e.JSONPayload
			if raw == nil {
				var err error
				if raw, err = json.Marshal(e.TextPayload); err != nil {
					t.Fatal(err)
				}
			}
			s.Lines = append(s.Lines, raw)
		}
		return s
	}
	for _, c := range []struct {
		reader string
		lines  []string
		read   func(t *testing.T, lines []string) (any, error)
	}{
		{"judge-input", lines, func(t *testing.T, lines []string) (any, error) {
			logs, err := readStepPodLogs(logged(t, lines), window, "")
			rl := logs.requests
			return []any{rl.byFamily, rl.artifactsLargest, rl.searchDegraded(), rl.searchMinutes()}, err
		}},
		{"kept-lines", lines, func(t *testing.T, lines []string) (any, error) {
			dir := logged(t, lines)
			return keepLines(dir, []keptPeriod{{Name: "hour", From: window.From, To: window.To, Logs: finalLogPrefix, GapAfterS: 60}}, filepath.Join(dir, keptLinesGzFile))
		}},
		{"prewarm-report", lines, func(t *testing.T, lines []string) (any, error) {
			return readStepFamilyLines(logged(t, lines), familySearch, window)
		}},
		{"mix-fetch", day, func(t *testing.T, lines []string) (any, error) {
			run := runMixFetchAgainst(t, &fakeLogging{entries: cloudEntries(t, lines)}, "-schedule-hours", "all")
			schedules, err := filepath.Glob(filepath.Join(run.dir, "schedule-*.json"))
			if err != nil || len(schedules) == 0 {
				t.Errorf("mix-fetch wrote the schedules %v (%v), want one of each hour that holds a request", schedules, err)
			}
			read := []string{run.json}
			for _, path := range schedules {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				read = append(read, string(b))
			}
			return read, run.err
		}},
		{"route-census", day, func(t *testing.T, lines []string) (any, error) {
			return runRouteCensusAgainst(t, &fakeLogging{entries: cloudEntries(t, lines)}, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
		}},
		{"prod-latency", lines, func(t *testing.T, lines []string) (any, error) {
			return nil, prodLatencyOf(t, cloudEntries(t, lines))
		}},
		{"search-times", lines, func(t *testing.T, lines []string) (any, error) { return searchTimesOf(t, cloudEntries(t, lines)) }},
		{"the campaign's degraded evidence", lines, func(t *testing.T, lines []string) (any, error) {
			search, degraded, err := countDegradedSearchLines(filepath.Join(logged(t, lines), "final-metrics-dispatch-a.log"))
			return []int{search, degraded}, err
		}},
		{"a stand-in's sample", sampled, func(t *testing.T, lines []string) (any, error) { return stubRequestLines(sampleOf(t, lines)) }},
		{"sample-filter", []string{sampled[0] + " caller=private" + agent}, func(t *testing.T, lines []string) (any, error) {
			s, err := filterStandInSample("broker", sampleFilterFile(t, sampleOf(t, lines)))
			if err != nil {
				return nil, err
			}
			fields, err := s.textLine(0, "the filtered sample", stubRequestLineFields)
			return lineValues(fields), err
		}},
		{"mix-redact", []string{strings.Replace(lines[2], "caller=person-1", "caller=someone", 1)}, func(t *testing.T, lines []string) (any, error) {
			raw, err := json.Marshal(cloudEntries(t, lines))
			if err != nil {
				t.Fatal(err)
			}
			b, err := mixRedact(raw, false, 0)
			if err != nil {
				return nil, err
			}
			if strings.Contains(string(b), "someone") {
				t.Errorf("the redacted entry holds its caller: %s", b)
			}
			var page []loggingEntry
			if err := json.Unmarshal(b, &page); err != nil {
				t.Fatal(err)
			}
			text := page[0].TextPayload
			if text == "" {
				text = string(page[0].JSONPayload)
			}
			line, ok := parseRequestLine(time.Time{}, text)
			if !ok {
				t.Errorf("the redacted entry is no request line: %s", b)
			}
			return line, nil
		}},
	} {
		t.Run(c.reader, func(t *testing.T) {
			text, err := c.read(t, c.lines)
			if err != nil {
				t.Fatalf("the text lines: %v", err)
			}
			object, err := c.read(t, jsonForms(t, c.lines))
			if err != nil {
				t.Fatalf("the JSON lines: %v", err)
			}
			if !reflect.DeepEqual(object, text) {
				t.Errorf("the JSON lines read as\n%s\nwant the text lines' reading\n%s", shownReading(object), shownReading(text))
			}
		})
	}
}

func shownReading(v any) string {
	if b, err := json.Marshal(v); err == nil && string(b) != "{}" {
		return string(b)
	}
	return fmt.Sprintf("%+v", v)
}

func sampleFilterFile(t *testing.T, sample stubSample) string {
	t.Helper()
	dir := t.TempDir()
	writeJudgeStepJSON(t, dir, "sample.json", sample)
	return filepath.Join(dir, "sample.json")
}

// TestSearchTimesReadsAnEntryWhoseTimeTheAgentTook: a logging agent that sets an entry's timestamp
// from a JSON line's time leaves no time in its members, and the row has the entry's.
//
//nolint:paralleltest // it sends on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes.
func TestSearchTimesReadsAnEntryWhoseTimeTheAgentTook(t *testing.T) {
	line := requestLineAt(winStart.Add(time.Minute), "GET", "/api/v1/search", 200, 40)
	entries := cloudEntries(t, jsonForms(t, []string{line}))
	want, err := searchTimesOf(t, entries)
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(entries[0].JSONPayload, &members); err != nil {
		t.Fatal(err)
	}
	delete(members, "time")
	if entries[0].JSONPayload, err = json.Marshal(members); err != nil {
		t.Fatal(err)
	}
	if got, err := searchTimesOf(t, entries); err != nil || got != want {
		t.Errorf("the entry with no time in its members gives\n%s(%v)\nwant\n%s", got, err, want)
	}
}

// TestAReaderOfAWindowWithNoRequestLineSaysSo: where the log a reader reads holds no request line in
// its window, whatever it holds of other times or of other messages, the reader fails and names it.
//
//nolint:paralleltest // it sends on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes.
func TestAReaderOfAWindowWithNoRequestLineSaysSo(t *testing.T) {
	early := requestLineAt(winStart.Add(-48*time.Hour), "GET", "/api/v1/search", 200, 40)
	log := filepath.Join(t.TempDir(), "dispatch.log")
	if err := os.WriteFile(log, []byte(early+"\n"+`time=2026-12-01T12:01:00Z level=INFO msg="dispatch: serving"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		reader, named string
		read          func(t *testing.T) error
	}{
		{"server-latency", log, func(t *testing.T) error {
			return serverLatency([]string{"-log", log, "-from", winStart.Format(time.RFC3339)}, io.Discard)
		}},
		{"prewarm-report", "final-metrics-dispatch-a.log", func(t *testing.T) error {
			step := t.TempDir()
			writeJudgeStepJSON(t, step, "meta.json", metaFile{Step: "replay", WindowStart: winStart, WindowEnd: winStart.Add(time.Hour)})
			if err := os.WriteFile(filepath.Join(step, "final-metrics-dispatch-a.log"), []byte(early+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			at := func(d time.Duration) string { return winStart.Add(d).Format(time.RFC3339) }
			return prewarmReportCommand(t.Context(), []string{"-step", step, "-name", "a", "-restart-at", at(time.Minute), "-accepting-at", at(2 * time.Minute),
				"-ready-at", at(2 * time.Minute), "-base-build"}, cloudsqlTestTokens, loggingPacing{})
		}},
		{"mix-fetch", mixTestView, func(t *testing.T) error {
			return runMixFetchAgainst(t, &fakeLogging{entries: cloudEntries(t, []string{early})}).err
		}},
		{"route-census", mixTestView, func(t *testing.T) error {
			_, err := runRouteCensusAgainst(t, &fakeLogging{}, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
			return err
		}},
		{"prod-latency", mixTestView, func(t *testing.T) error { return prodLatencyOf(t, cloudEntries(t, []string{early})) }},
		{"search-times", "example-run-", func(t *testing.T) error {
			_, err := searchTimesOf(t, cloudEntries(t, []string{early}))
			return err
		}},
		{"open-docs-day", "lines.jsonl", func(t *testing.T) error {
			dir := t.TempDir()
			lines := filepath.Join(dir, "lines.jsonl")
			openDocsTestWriteExtract(t, lines, nil)
			openDocsTestWriteMemory(t, filepath.Join(dir, "memory.json"), openDocsMemoryExtract{})
			return openDocsDayRunWith(t.Context(), []string{"-from", "2026-11-30T23:13:00Z", "-to", "2026-11-30T23:15:00Z", "-lines", lines,
				"-memory", filepath.Join(dir, "memory.json"), "-out", filepath.Join(dir, "out")}, openDocsDayDeps{stdout: io.Discard})
		}},
	} {
		t.Run(c.reader, func(t *testing.T) {
			if err := c.read(t); err == nil || !strings.Contains(err.Error(), c.named) {
				t.Errorf("a window with no request line gives the error %v, want one that names %s", err, c.named)
			}
		})
	}
}

// TestKeptLinesNamesAnHourInWhichNoPodServedARequest: a pod with no request line in the counted hour
// may be a worker, but an hour in which no pod's log holds one is an hour whose lines were lost.
func TestKeptLinesNamesAnHourInWhichNoPodServedARequest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var quiet []string
	for at := time.Duration(0); at <= time.Hour; at += 30 * time.Second {
		quiet = append(quiet, `time=`+keptAt(at)+` level=INFO msg="outbox: published 3"`)
	}
	writeKeptLog(t, dir, "final-metrics-dispatch-a1.log", quiet...)
	writeKeptLog(t, dir, "final-metrics-dispatch-worker-w1.log", quiet...)
	rec, _ := runKeptLines(t, dir, []keptPeriod{{Name: "hour", From: keptT0, To: keptT0.Add(time.Hour), Logs: finalLogPrefix, GapAfterS: 60}})
	if len(rec.Pods) != 2 {
		t.Fatalf("the record covers %+v, want both pods", rec.Pods)
	}
	for _, c := range rec.Pods {
		if c.Covers || len(c.Gaps) != 1 || !c.Gaps[0].From.Equal(keptT0) || !c.Gaps[0].To.Equal(keptT0.Add(time.Hour)) {
			t.Errorf("%s's coverage of an hour with no request line is %+v, want the whole hour a gap", c.Pod, c)
		}
	}
}
