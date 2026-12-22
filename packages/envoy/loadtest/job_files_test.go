package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeJobLogging is Cloud Logging's entries:list over the framed lines it holds: it returns them
// in the order they were given (so a test can hold them out of order), pageSize at most maxPage a
// page, each as a textPayload at the one timestamp.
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

// frameToLines frames each named file of step as job-files does and returns the framed lines.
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

// jobFilesFetchLines runs job-files-fetch against a fake Cloud Logging holding lines (paged by
// maxPage) into a fresh out directory, and returns it and the command's error.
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

// jobFilesStep writes a step directory with two files to ship: a large judge-input.json (several
// chunks) and a short final metrics log.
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

// TestJobFilesRoundTripsThroughCloudLogging: job-files frames the step's files, a fake Cloud
// Logging holds the lines out of order and across two pages, and job-files-fetch gives back the
// same bytes.
//
//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestJobFilesRoundTripsThroughCloudLogging(t *testing.T) {
	step, want := jobFilesStep(t)
	lines := frameToLines(t, step, "run-7", "judge-input.json", "final-metrics-10.0.0.1.log")
	slices.Reverse(lines) // out of order: ends and chunks before their begins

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

// TestJobFilesFetchRefusesADroppedChunkByName: a file one of whose chunk lines never reached the
// log is refused by name, and not written; the other file is still written.
//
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

// TestJobFilesFetchRefusesAWrongSha256ByName: a file whose header sha256 does not match the bytes
// is refused by name.
//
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

// TestJobFilesRefusesANameOutsideTheStep: job-files frames no file whose name escapes the step
// directory, so no credential outside it is ever written to the log.
func TestJobFilesRefusesANameOutsideTheStep(t *testing.T) {
	t.Parallel()
	step := t.TempDir()
	for _, name := range []string{"../secret", "/etc/passwd", "sub/../../escape"} {
		if err := frameStepFile(&bytes.Buffer{}, step, "run-7", name); err == nil {
			t.Errorf("job-files framed %q, a name outside the step directory", name)
		}
	}
}
