package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeJobLogging struct {
	lines   []string
	maxPage int
	at      time.Time
}

func (f *fakeJobLogging) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v2/entries:list" {
		http.Error(w, "no such route", http.StatusNotFound)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+cloudsqlTestToken {
		http.Error(w, "no credential", http.StatusUnauthorized)
		return
	}
	var req entriesListRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	size := req.PageSize
	if f.maxPage > 0 {
		size = min(size, f.maxPage)
	}
	offset := 0
	if req.PageToken != "" {
		offset, _ = strconv.Atoi(req.PageToken)
	}
	end := min(offset+size, len(f.lines))
	var entries []loggingEntry
	for _, line := range f.lines[min(offset, end):end] {
		entries = append(entries, loggingEntry{TextPayload: line, Timestamp: f.at})
	}
	page := entriesListPage{Entries: entries}
	if end < len(f.lines) {
		page.NextPageToken = strconv.Itoa(end)
	}
	_ = json.NewEncoder(w).Encode(page)
}

func frameToLines(t *testing.T, step, run string, names ...string) []string {
	t.Helper()
	var buf bytes.Buffer
	for _, name := range names {
		if err := frameStepFile(&buf, step, run, name); err != nil {
			t.Fatalf("frame %s: %v", name, err)
		}
	}
	return strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
}

func jobFilesFetchLines(t *testing.T, lines []string, maxPage int) (string, error) {
	t.Helper()
	at := winStart.Add(30 * time.Minute)
	srv := httptest.NewServer(&fakeJobLogging{lines: lines, maxPage: maxPage, at: at})
	defer srv.Close()
	out := t.TempDir()
	args := []string{
		"-project", "example-project", "-namespace", "dispatch-scratch", "-job", "tenfold", "-run", "run-7",
		"-from", winStart.Format(time.RFC3339), "-to", winStart.Add(time.Hour).Format(time.RFC3339),
		"-out", out, "-logging-api", srv.URL,
	}
	return out, jobFilesFetchCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{})
}

func jobFilesStep(t *testing.T) (dir string, want map[string][]byte) {
	t.Helper()
	dir = t.TempDir()
	want = map[string][]byte{}
	big := make([]byte, 3*jobFileChunkBytes+17)
	for i := range big {
		big[i] = byte(i*31 + 7)
	}
	want["judge-input.json"] = big
	want["final-metrics-10.0.0.1.log"] = []byte("envoy_dispatch_http_request_duration_seconds_count 123\n")
	for name, b := range want {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, want
}

//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestJobFilesRoundTripsThroughCloudLogging(t *testing.T) {
	step, want := jobFilesStep(t)
	lines := frameToLines(t, step, "run-7", "judge-input.json", "final-metrics-10.0.0.1.log")
	slices.Reverse(lines)

	out, err := jobFilesFetchLines(t, lines, 3)
	if err != nil {
		t.Fatalf("job-files-fetch: %v", err)
	}
	for name, b := range want {
		got, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatalf("job-files-fetch wrote no %s: %v", name, err)
		}
		if !bytes.Equal(got, b) {
			t.Errorf("%s came back as %d bytes, want the %d it was framed from", name, len(got), len(b))
		}
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestJobFilesFetchRefusesADroppedChunkByName(t *testing.T) {
	step, _ := jobFilesStep(t)
	lines := frameToLines(t, step, "run-7", "judge-input.json", "final-metrics-10.0.0.1.log")
	var kept []string
	dropped := false
	for _, line := range lines {
		if !dropped && strings.HasPrefix(line, "loadtest-file run-7 judge-input.json 2/") {
			dropped = true
			continue
		}
		kept = append(kept, line)
	}
	if !dropped {
		t.Fatal("found no chunk 2 of judge-input.json to drop")
	}
	out, err := jobFilesFetchLines(t, kept, 0)
	if err == nil || !strings.Contains(err.Error(), "judge-input.json") || !strings.Contains(err.Error(), "chunk 2") {
		t.Fatalf("a dropped chunk was refused with %v, want it named with judge-input.json and chunk 2", err)
	}
	if _, statErr := os.Stat(filepath.Join(out, "judge-input.json")); statErr == nil {
		t.Error("the file with a dropped chunk was written anyway")
	}
	if _, statErr := os.Stat(filepath.Join(out, "final-metrics-10.0.0.1.log")); statErr != nil {
		t.Error("the whole file was not written beside the refused one")
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestJobFilesFetchRefusesAWrongSha256ByName(t *testing.T) {
	step, _ := jobFilesStep(t)
	lines := frameToLines(t, step, "run-7", "final-metrics-10.0.0.1.log")
	for i, line := range lines {
		if fields := strings.Fields(line); len(fields) == 7 && fields[3] == "begin" {
			fields[5] = strings.Repeat("0", len(fields[5]))
			lines[i] = strings.Join(fields, " ")
		}
	}
	out, err := jobFilesFetchLines(t, lines, 0)
	if err == nil || !strings.Contains(err.Error(), "final-metrics-10.0.0.1.log") || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("a wrong sha256 was refused with %v, want it named with the file and sha256", err)
	}
	if _, statErr := os.Stat(filepath.Join(out, "final-metrics-10.0.0.1.log")); statErr == nil {
		t.Error("the file with a wrong sha256 was written anyway")
	}
}

func TestJobFilesRefusesANameOutsideTheStep(t *testing.T) {
	t.Parallel()
	step := t.TempDir()
	for _, name := range []string{"../secret", "/etc/passwd", "sub/../../escape"} {
		if err := frameStepFile(&bytes.Buffer{}, step, "run-7", name); err == nil {
			t.Errorf("job-files framed %q, a name outside the step directory", name)
		}
	}
}

const pgPrivateLogFixture = `2026-12-01 11:59:59.999 UTC [1] LOG:  duration: 9000.000 ms  statement: COMMIT /* PRIVATE_BEFORE_MARKER */
2026-12-01 12:00:00.000 UTC [1] PRIVATE_APPLICATION_MARKER LOG:  duration: 1000.000 ms  statement: COMMIT /* PRIVATE_COMMIT_MARKER */
2026-12-01 12:00:30.000 UTC [1] LOG:  duration: 999.999 ms  statement: COMMIT /* PRIVATE_THRESHOLD_MARKER */
2026-12-01 12:00:59.999 UTC [2] LOG:  duration: 2000.500 ms  execute PRIVATE_PREPARED_MARKER: 
	INSERT INTO private_rows (body)
	VALUES ('PRIVATE_LITERAL_MARKER')
2026-12-01 12:00:59.999 UTC [2] DETAIL:  Parameters: $1 = 'PRIVATE_BIND_MARKER'
2026-12-01 12:01:00.000 UTC [3] LOG:  duration: 3000.000 ms  statement: UPDATE private_rows SET body = 'PRIVATE_UPDATE_MARKER'
2026-12-01 12:01:10.000 UTC [4] LOG:  duration: 1100.000 ms  statement: SELECT 'PRIVATE_SELECT_MARKER'
2026-12-01 12:01:20.000 UTC [4] LOG:  duration: 1200.000 ms  statement: SELECT 'PRIVATE_SELECT_MARKER'
2026-12-01 12:01:30.000 UTC [5] LOG:  duration: 4000.000 ms  statement: END /* PRIVATE_END_MARKER */
2026-12-01 12:01:50.000 UTC [6] LOG:  duration: 1800.000 ms  statement: VACUUM private_rows /* PRIVATE_OTHER_MARKER */
2026-12-01 12:02:00.000 UTC [7] LOG:  duration: 5000.000 ms  statement: DELETE FROM private_rows WHERE body = 'PRIVATE_DELETE_MARKER'
2026-12-01 12:02:10.000 UTC [8] LOG:  duration: 1600.000 ms  execute <unnamed>: -- PRIVATE_COMMENT_MARKER
	SELECT 'PRIVATE_CONTINUATION_MARKER'
2026-12-01 12:02:20.000 UTC [9] ERROR:  PRIVATE_ERROR_MARKER
2026-12-01 12:02:21.000 UTC [9] DETAIL:  PRIVATE_DETAIL_MARKER
2026-12-01 12:02:22.000 UTC [9] CONTEXT:  PRIVATE_CONTEXT_MARKER
2026-12-01 12:03:00.000 UTC [1] LOG:  duration: 8000.000 ms  statement: COMMIT /* PRIVATE_AFTER_MARKER */
`

func pgExportContainsPrivateText(b []byte) bool {
	return bytes.Contains(b, []byte("PRIVATE_")) || bytes.Contains(b, []byte("private_rows"))
}

func framePGJudgeInput(t *testing.T, step string) judgeInput {
	t.Helper()
	if err := runJudgeInput([]string{"-step", step}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	summary, err := os.ReadFile(filepath.Join(step, judgeInputFile))
	if err != nil {
		t.Fatal(err)
	}
	if pgExportContainsPrivateText(summary) {
		t.Error("judge-input exported private PostgreSQL text")
	}
	var framed bytes.Buffer
	if err := frameStepFile(&framed, step, "pg-proof", judgeInputFile); err != nil {
		t.Fatal(err)
	}
	if pgExportContainsPrivateText(framed.Bytes()) {
		t.Error("job-files framing exported private PostgreSQL text")
	}
	assembler := newFileAssembler()
	for _, line := range strings.Split(framed.String(), "\n") {
		assembler.line("pg-proof", line)
	}
	files, refused := assembler.assemble()
	if len(refused) != 0 || len(files) != 1 || !bytes.Equal(files[judgeInputFile], summary) {
		t.Fatalf("framed judge input did not round trip: %v", refused)
	}
	if pgExportContainsPrivateText(files[judgeInputFile]) {
		t.Error("decoded job-files chunks exported private PostgreSQL text")
	}
	exported := t.TempDir()
	if err := os.WriteFile(filepath.Join(exported, judgeInputFile), files[judgeInputFile], 0o600); err != nil {
		t.Fatal(err)
	}
	in, _, err := readJudgeInput(exported)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestPGSummaryFramingPreservesMeasuresWithoutLogText(t *testing.T) {
	t.Parallel()
	ws := winStart
	minute := func(m int) time.Time { return ws.Add(time.Duration(m) * time.Minute) }
	wantWindow := map[string]pgSlowCount{
		"commit": {Count: 2, MaxMs: 4000, Minutes: []time.Time{minute(0), minute(1)}},
		"insert": {Count: 1, MaxMs: 2000.5, Minutes: []time.Time{minute(0)}},
		"update": {Count: 1, MaxMs: 3000, Minutes: []time.Time{minute(1)}},
		"delete": {Count: 1, MaxMs: 5000, Minutes: []time.Time{minute(2)}},
		"select": {Count: 3, MaxMs: 1600, Minutes: []time.Time{minute(1), minute(2)}},
		"other":  {Count: 1, MaxMs: 1800, Minutes: []time.Time{minute(1)}},
	}
	wantSeed := map[string]pgSlowCount{
		"commit": {Count: 1, MaxMs: 1000, Minutes: []time.Time{minute(0)}},
		"insert": {Count: 1, MaxMs: 2000.5, Minutes: []time.Time{minute(0)}},
		"update": {Minutes: []time.Time{}}, "delete": {Minutes: []time.Time{}},
		"select": {Minutes: []time.Time{}}, "other": {Minutes: []time.Time{}},
	}
	wantCopy := map[string]pgSlowCount{
		"commit": {Count: 1, MaxMs: 4000, Minutes: []time.Time{minute(1)}},
		"insert": {Minutes: []time.Time{}},
		"update": {Count: 1, MaxMs: 3000, Minutes: []time.Time{minute(1)}},
		"delete": {Minutes: []time.Time{}},
		"select": {Count: 2, MaxMs: 1200, Minutes: []time.Time{minute(1)}},
		"other":  {Count: 1, MaxMs: 1800, Minutes: []time.Time{minute(1)}},
	}
	for _, compressed := range []bool{false, true} {
		name := "plain"
		if compressed {
			name = "gzip-with-log-suffix"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := judgeInputFixture(t)
			meta, err := readStepMeta(dir)
			if err != nil {
				t.Fatal(err)
			}
			meta.WindowEnd = minute(3)
			writeJudgeStepJSON(t, dir, "meta.json", meta)
			for _, span := range []pgStageSpan{
				{Stage: "window", From: ws, To: minute(3), Log: pgLogFileName},
				{Stage: "seed", From: ws, To: minute(1), Log: "postgres-seed.log"},
				{Stage: "copy", From: minute(1), To: minute(2), Log: "postgres-copy.log"},
			} {
				writeJudgeStepJSON(t, dir, pgStageSpanFile(span.Stage), span)
				writePGTestLog(t, dir, span.Log, []byte(pgPrivateLogFixture), compressed)
			}
			raw := readStepDiskStalls(dir, meta, ws, minute(3))
			in := framePGJudgeInput(t, dir)
			if in.DiskStalls == nil || !reflect.DeepEqual(in.DiskStalls, raw) {
				t.Fatal("framing changed the reduced PostgreSQL readings")
			}
			assertPGSlowCounts(t, in.DiskStalls.SlowStatements, wantWindow)
			if len(in.DiskStalls.Stages) != 2 {
				t.Fatalf("got %d stage summaries, want seed and copy", len(in.DiskStalls.Stages))
			}
			for _, stage := range in.DiskStalls.Stages {
				switch stage.Stage {
				case "seed":
					if !stage.From.Equal(ws) || !stage.To.Equal(minute(1)) {
						t.Error("seed summary changed its span")
					}
					assertPGSlowCounts(t, stage.Slow, wantSeed)
				case "copy":
					if !stage.From.Equal(minute(1)) || !stage.To.Equal(minute(2)) {
						t.Error("copy summary changed its span")
					}
					assertPGSlowCounts(t, stage.Slow, wantCopy)
				default:
					t.Fatalf("unexpected stage %q", stage.Stage)
				}
			}
			window := reportWindow{From: ws, To: minute(3)}
			rawMeasures := diskStallMeasures(raw, nil, "", window)
			exportedMeasures := diskStallMeasures(in.DiskStalls, nil, "", in.Measured)
			if !reflect.DeepEqual(exportedMeasures, rawMeasures) {
				t.Error("the exported summary changed PostgreSQL measures")
			}
			var passthrough bytes.Buffer
			if err := frameStepFile(&passthrough, dir, "raw-control", pgLogFileName); err != nil {
				t.Fatal(err)
			}
			assembler := newFileAssembler()
			for _, line := range strings.Split(passthrough.String(), "\n") {
				assembler.line("raw-control", line)
			}
			files, refused := assembler.assemble()
			if len(refused) != 0 {
				t.Fatal(refused)
			}
			decoded := files[pgLogFileName]
			if compressed {
				z, err := gzip.NewReader(bytes.NewReader(decoded))
				if err != nil {
					t.Fatal(err)
				}
				var b bytes.Buffer
				if _, err := b.ReadFrom(z); err != nil {
					t.Fatal(err)
				}
				if err := z.Close(); err != nil {
					t.Fatal(err)
				}
				decoded = b.Bytes()
			}
			if !pgExportContainsPrivateText(decoded) {
				t.Error("the leakage control did not detect framed raw PostgreSQL text")
			}
		})
	}
}

func TestPGSummaryFramingKeepsFailedCoverageUnmeasured(t *testing.T) {
	t.Parallel()
	valid := "2026-12-01 12:00:00.000 UTC [1] LOG:  duration: 1500.000 ms  statement: COMMIT\n"
	malformed := "2026-12-01 12:00:01.000 UTC [2] LOG:  duration: PRIVATE_DURATION_MARKER ms  statement: SELECT 'PRIVATE_SQL_MARKER'\n"
	badZone := "2026-12-01 12:00:01.000 PRIVATE_ZONE_MARKER [2] LOG:  duration: 1500.000 ms  statement: SELECT 'PRIVATE_SQL_MARKER'\n"
	for _, c := range []struct {
		name, log, reason string
		missingLog        bool
		missingSpan       bool
		truncate          bool
		oversize          bool
	}{
		{name: "malformed-duration", log: valid + malformed},
		{name: "private-zone", log: valid + badZone},
		{name: "negative-duration", log: valid + strings.ReplaceAll(malformed, "PRIVATE_DURATION_MARKER", "-1")},
		{name: "nan-duration", log: valid + strings.ReplaceAll(malformed, "PRIVATE_DURATION_MARKER", "NaN")},
		{name: "infinite-duration", log: valid + strings.ReplaceAll(malformed, "PRIVATE_DURATION_MARKER", "+Inf")},
		{name: "truncated-gzip", log: valid + pgPrivateLogFixture, truncate: true},
		{name: "oversize-line", log: valid + "PRIVATE_OVERSIZE_MARKER", oversize: true},
		{name: "missing-log", missingLog: true},
		{name: "missing-span", missingLog: true, missingSpan: true},
		{name: "failed-follow", reason: "the follower ended before the stage's end", missingLog: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := judgeInputFixture(t)
			if !c.missingSpan {
				writeJudgeStepJSON(t, dir, pgStageSpanFile("window"), pgStageSpan{Stage: "window", From: winStart, To: winStart.Add(30 * time.Minute), Log: pgLogFileName, Reason: c.reason})
				writeJudgeStepJSON(t, dir, pgStageSpanFile("copy"), pgStageSpan{Stage: "copy", From: winStart, To: winStart.Add(30 * time.Minute), Log: "postgres-copy.log", Reason: c.reason})
			}
			if !c.missingLog {
				for _, name := range []string{pgLogFileName, "postgres-copy.log"} {
					writePGTestLog(t, dir, name, []byte(c.log), c.truncate)
					if c.truncate {
						b, err := os.ReadFile(filepath.Join(dir, name))
						if err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(dir, name), b[:len(b)-4], 0o600); err != nil {
							t.Fatal(err)
						}
					}
					if c.oversize {
						if err := os.Truncate(filepath.Join(dir, name), int64(len(c.log)+pgLogLineMax)); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			in := framePGJudgeInput(t, dir)
			if in.DiskStalls == nil {
				t.Fatal("the judge input lost coverage reasons")
			}
			if s := in.DiskStalls.SlowStatements; s.Reason == "" || s.Commits.Count != 0 || s.Verbs != nil {
				t.Error("a failed read kept partial window counts")
			}
			ms := diskStallMeasures(in.DiskStalls, nil, "", in.Measured)
			for _, prefix := range []string{"", "seed.", "copy."} {
				for _, suffix := range []string{"db.slow_commits", "db.slow_writes.insert", "db.slow_writes.update", "db.slow_writes.delete", "db.slow_writes.select", "db.slow_writes.other"} {
					m := measureByID(t, ms, prefix+suffix)
					if m.Value != nil || m.State != measureUnmeasured || m.Gated || m.Reason == "" {
						t.Errorf("%s fabricated measured evidence from failed coverage", m.ID)
					}
					if c.reason != "" && prefix != "seed." && m.Reason != c.reason {
						t.Errorf("%s lost its known coverage reason", m.ID)
					}
				}
			}
		})
	}
}
