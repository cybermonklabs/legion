package runs

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/tools/quality/internal/textout"
)

// The fake gh: this test binary, run with QUALITY_FAKE_GH naming a file of answers. It answers
// `gh api -i <path>` as gh does: a status line, headers, a blank line and the body, and exits 1
// for a status of 400 or more. Each path it is asked is appended to the file QUALITY_FAKE_GH_LOG.
type fakeAnswer struct {
	Status    int    `json:"status"`
	Remaining string `json:"remaining"`
	Body      string `json:"body"`
	BodyFile  string `json:"body_file"`
}

func TestMain(m *testing.M) {
	if spec := os.Getenv("QUALITY_FAKE_GH"); spec != "" {
		os.Exit(fakeGH(spec, os.Args[1:]))
	}
	os.Exit(testwait.Run(m))
}

func fakeGH(spec string, args []string) int {
	data, err := os.ReadFile(spec)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var answers map[string]fakeAnswer
	if err := json.Unmarshal(data, &answers); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if len(args) != 3 || args[0] != "api" || args[1] != "-i" {
		fmt.Fprintf(os.Stderr, "fake gh: unexpected arguments %q\n", args)
		return 2
	}
	path := args[2]
	if log := os.Getenv("QUALITY_FAKE_GH_LOG"); log != "" {
		f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return 2
		}
		_, err = fmt.Fprintln(f, path)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return 2
		}
	}
	a, ok := answers[path]
	if !ok {
		a = fakeAnswer{Status: 404, Body: `{"message":"Not Found"}`}
	}
	body := []byte(a.Body)
	if a.BodyFile != "" {
		body, err = os.ReadFile(a.BodyFile)
		if err != nil {
			return 2
		}
	}
	p := textout.Printer{W: os.Stdout}
	p.Printf("HTTP/2.0 %d %s\n", a.Status, "status")
	p.Printf("Content-Type: application/json\r\n")
	if a.Remaining != "" {
		p.Printf("X-Ratelimit-Remaining: %s\r\n", a.Remaining)
	}
	p.Printf("\r\n%s", body)
	if p.Err != nil {
		return 2
	}
	if a.Status >= 400 {
		return 1
	}
	return 0
}

type fixture struct {
	t       *testing.T
	dir     string
	answers map[string]fakeAnswer
}

func newFixture(t *testing.T) *fixture {
	return &fixture{t: t, dir: t.TempDir(), answers: map[string]fakeAnswer{}}
}

const listPath = "repos/acme/repo/actions/artifacts?name=quality-report&per_page=100&page=1"

type artifact struct {
	ID          int64          `json:"id"`
	Name        string         `json:"name"`
	CreatedAt   string         `json:"created_at"`
	Expired     bool           `json:"expired"`
	WorkflowRun map[string]any `json:"workflow_run"`
}

func art(id, run int64, created string) artifact {
	return artifact{ID: id, Name: "quality-report", CreatedAt: created, WorkflowRun: map[string]any{"id": run}}
}

func (f *fixture) list(remaining string, arts ...artifact) {
	body, err := json.Marshal(map[string]any{"total_count": len(arts), "artifacts": arts})
	if err != nil {
		f.t.Fatal(err)
	}
	f.answers[listPath] = fakeAnswer{Status: 200, Remaining: remaining, Body: string(body)}
}

// zipOf answers an artifact's download with a zip holding report.json.
func (f *fixture) zipOf(id int64, report string) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	file, err := w.Create("report.json")
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := file.Write([]byte(report)); err != nil {
		f.t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		f.t.Fatal(err)
	}
	name := filepath.Join(f.dir, fmt.Sprintf("art-%d.zip", id))
	if err := os.WriteFile(name, buf.Bytes(), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.answers[fmt.Sprintf("repos/acme/repo/actions/artifacts/%d/zip", id)] = fakeAnswer{Status: 200, Remaining: "9000", BodyFile: name}
}

func (f *fixture) run(since time.Time) (string, string, error) {
	f.t.Helper()
	spec := filepath.Join(f.dir, "answers.json")
	data, err := json.Marshal(f.answers)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(spec, data, 0o644); err != nil {
		f.t.Fatal(err)
	}
	log := filepath.Join(f.dir, "asked.log")
	f.t.Setenv("QUALITY_FAKE_GH", spec)
	f.t.Setenv("QUALITY_FAKE_GH_LOG", log)
	var out bytes.Buffer
	err = Run(context.Background(), Options{
		Repo: "acme/repo", Since: since, Store: filepath.Join(f.dir, "store"), GH: os.Args[0], Out: &out,
	})
	asked, readErr := os.ReadFile(log)
	if readErr != nil {
		f.t.Fatal(readErr)
	}
	return out.String(), string(asked), err
}

func reportOf(pr int, rows string) string {
	return fmt.Sprintf(`{"Schema":"legion-quality-report/v1","PullRequest":%d,"Rows":[%s]}`, pr, rows)
}

const ranRow = `{"Tool":"ryl","Status":"ran","Delta":{"New":[{"Rule":"truthy"}],"Fixed":null,"Unchanged":null},"Elapsed":2000000000}`
const failedRow = `{"Tool":"sqruff","Status":"FAILED","Delta":{"New":null,"Fixed":null,"Unchanged":null},"Elapsed":5000000000}`
const partialRow = `{"Tool":"tsc","Status":"PARTIAL","Unread":["scripts/loose.ts"],"Delta":{"New":[{"Rule":"TS2322"},{"Rule":"TS2532"}],"Fixed":[{"Rule":"TS7006"}],"Unchanged":null},"Elapsed":40000000000}`

// TestRunsCountsAPartialRowAsRunAndListsIt: a PARTIAL row read some of the change, so it counts
// with ran in every total and time, and a PARTIAL list names its run beside the FAILED one.
func TestRunsCountsAPartialRowAsRunAndListsIt(t *testing.T) {
	f := newFixture(t)
	f.list("9000", art(2, 200, "2026-11-30T02:00:00Z"), art(1, 100, "2026-11-30T01:00:00Z"))
	f.zipOf(2, reportOf(11, partialRow))
	f.zipOf(1, reportOf(10, `{"Tool":"tsc","Status":"ran","Delta":{"New":[{"Rule":"TS2322"}],"Fixed":null,"Unchanged":null},"Elapsed":20000000000}`))
	out, _, err := f.run(day)
	if err != nil {
		t.Fatal(err)
	}
	want := "tsc: selected in 2 pull requests (#10, #11), PARTIAL in 1 (#11), FAILED in 0, skipped in 0, new 3, fixed 1, time median 40s largest 40s"
	if !strings.Contains(out, want) {
		t.Fatalf("output %q lacks %q", out, want)
	}
}

var day = time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)

func TestRunsKeepsTheNewestReportPerPullRequest(t *testing.T) {
	f := newFixture(t)
	f.list("9000", art(3, 300, "2026-11-30T03:00:00Z"), art(2, 200, "2026-11-30T02:00:00Z"), art(1, 100, "2026-11-30T01:00:00Z"))
	f.zipOf(3, reportOf(11, ranRow))
	f.zipOf(2, reportOf(10, ranRow))
	f.zipOf(1, reportOf(10, failedRow))
	out, _, err := f.run(day)
	if err != nil {
		t.Fatal(err)
	}
	// #10's newest run (200) selected ryl, and its older run (100) failed sqruff: only the newest counts.
	if !strings.Contains(out, "ryl: selected in 2 pull requests (#10, #11)") {
		t.Fatalf("output %q does not keep #10 and #11 apart", out)
	}
	if !strings.Contains(out, "sqruff: selected in 0 pull requests") {
		t.Fatalf("output %q counts #10's older run", out)
	}
	if !strings.Contains(out, "fetched 3, stored 0, not fetched 0") {
		t.Fatalf("output %q lacks the fetch counts", out)
	}
}

func TestRunsReadsTheStoreBeforeFetching(t *testing.T) {
	f := newFixture(t)
	f.list("9000", art(2, 200, "2026-11-30T02:00:00Z"), art(1, 100, "2026-11-30T01:00:00Z"))
	f.zipOf(2, reportOf(11, ranRow))
	store := filepath.Join(f.dir, "store")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "100.json"), []byte(reportOf(10, ranRow)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, asked, err := f.run(day)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(asked, "artifacts/1/zip") {
		t.Fatalf("asked %q: fetched an artifact its store holds", asked)
	}
	if !strings.Contains(out, "fetched 1, stored 1, not fetched 0") {
		t.Fatalf("output %q lacks fetched 1, stored 1", out)
	}
}

func TestRunsStopsAboveTheAPIBudgetFloor(t *testing.T) {
	f := newFixture(t)
	f.list("5000", art(2, 200, "2026-11-30T02:00:00Z"), art(1, 100, "2026-11-30T01:00:00Z"))
	f.zipOf(2, reportOf(11, ranRow))
	store := filepath.Join(f.dir, "store")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "100.json"), []byte(reportOf(10, ranRow)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, asked, err := f.run(day)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(asked, "/zip") {
		t.Fatalf("asked %q: fetched with 5,000 calls left in the hour", asked)
	}
	if !strings.Contains(out, "fetched 0, stored 1, not fetched 1") {
		t.Fatalf("output %q does not say one report was not fetched", out)
	}
}

func TestRunsTellsARefusalFromAnEmptyList(t *testing.T) {
	f := newFixture(t)
	f.answers[listPath] = fakeAnswer{Status: 403, Remaining: "0", Body: ""}
	out, _, err := f.run(day)
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN: 403") {
		t.Fatalf("err = %v, want UNKNOWN: 403", err)
	}
	if strings.Contains(out, "selected in 0") {
		t.Fatalf("output %q prints counts of 0 for a refused call", out)
	}
}

func TestRunsWithNoArtifactIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.list("9000", art(1, 100, "2026-11-28T01:00:00Z"))
	_, _, err := f.run(day)
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN") {
		t.Fatalf("err = %v, want UNKNOWN for a window with no artifact", err)
	}
}

// TestRunsRefusesAReportOfAnotherSchema: report.json's layout is the report package's, so a
// stored report of another schema is not counted as if its fields meant the same.
func TestRunsRefusesAReportOfAnotherSchema(t *testing.T) {
	f := newFixture(t)
	f.list("9000", art(1, 100, "2026-11-30T01:00:00Z"))
	f.zipOf(1, `{"Schema":"legion-quality-report/v0","PullRequest":10,"Rows":[`+ranRow+`]}`)
	out, _, err := f.run(day)
	if err == nil || !strings.Contains(err.Error(), "legion-quality-report/v0") {
		t.Fatalf("err = %v, want a refusal naming the schema legion-quality-report/v0", err)
	}
	if strings.Contains(out, "selected in") {
		t.Fatalf("output %q counts a report of another schema", out)
	}
}
