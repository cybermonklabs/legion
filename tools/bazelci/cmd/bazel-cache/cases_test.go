package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The directories under testdata/cases are hand-made evidence artifacts of a test leg, as
// .github/scripts/leg-evidence.sh lays one out: ordinary/ and fresh/ each hold //app:browser_test's
// Playwright report. same is the control, and each other directory but other-leg differs from it
// by one change; other-leg holds //app/admin:browser_test alone, as another leg's artifact would.

func casesFixture(name string) string { return testdata("cases", name) }

// runCases runs bazel-cache cases and answers its exit status and standard output, with its
// standard error apart.
func runCases(t *testing.T, args ...string) (result, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := execute(context.Background(), append([]string{"cases"}, args...), &stdout, &stderr)
	t.Logf("bazel-cache cases %s\n%s%s", strings.Join(args, " "), stdout.String(), stderr.String())
	return result{status: status, out: stdout.String()}, stderr.String()
}

func requireOutput(t *testing.T, r result, status int, want string) {
	t.Helper()
	r.require(t, status)
	if r.out != want {
		t.Errorf("bazel-cache cases printed\n%s\nwant\n%s", r.out, want)
	}
}

// swapped is a copy of a fixture whose ordinary and fresh runs trade places.
func swapped(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	for from, to := range map[string]string{"ordinary": "fresh", "fresh": "ordinary"} {
		src := filepath.Join(casesFixture(name), from)
		if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		copyDir(t, src, filepath.Join(dir, to))
	}
	return dir
}

// oneCaseReport is a Playwright report of one chromium case, x.e2e.ts's title, whose tries are
// results.
func oneCaseReport(t *testing.T, title, results string) string {
	t.Helper()
	quoted, err := json.Marshal(title)
	if err != nil {
		t.Fatal(err)
	}
	return `{"config": {}, "suites": [{"title": "x.e2e.ts", "file": "x.e2e.ts", "specs": [{"title": ` + string(quoted) +
		`, "file": "x.e2e.ts", "tests": [{"projectName": "chromium", "results": ` + results + `}]}], "suites": []}]}`
}

// legWith writes a leg's evidence artifact whose runs each hold //x:browser_test's report.
func legWith(t *testing.T, cached, fresh string) string {
	t.Helper()
	dir := t.TempDir()
	for run, report := range map[string]string{"ordinary": cached, "fresh": fresh} {
		path := filepath.Join(dir, run, "testlogs", "x", "browser_test", filepath.FromSlash(playwrightReport))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestCasesNamesEachTargetWhoseCasesAgreeSame(t *testing.T) {
	r, _ := runCases(t, casesFixture("same"), casesFixture("other-leg"))
	requireOutput(t, r, 0, "//app/admin:browser_test same (2 cases)\n//app:browser_test same (5 cases)\n")
}

func TestCasesNamesEachDifferenceAndItsSide(t *testing.T) {
	for _, c := range []struct {
		fixture, difference, swapped string
	}{
		{"retried",
			"[chromium] chat.e2e.ts > the composer > sends a message: failed on try 1 on the fresh side",
			"[chromium] chat.e2e.ts > the composer > sends a message: failed on try 1 on the cached side"},
		{"skipped",
			"[chromium] chat.e2e.ts > the composer > sends a message: passed on the cached side, skipped on the fresh side",
			"[chromium] chat.e2e.ts > the composer > sends a message: skipped on the cached side, passed on the fresh side"},
		{"absent",
			"[firefox] chat.e2e.ts > opens the chat: absent on the fresh side",
			"[firefox] chat.e2e.ts > opens the chat: absent on the cached side"},
		{"one-side",
			"no Playwright report on the fresh side",
			"no Playwright report on the cached side"},
	} {
		t.Run(c.fixture, func(t *testing.T) {
			r, _ := runCases(t, casesFixture(c.fixture))
			requireOutput(t, r, 1, "//app:browser_test differs\n  "+c.difference+"\n")
			r, _ = runCases(t, swapped(t, c.fixture))
			requireOutput(t, r, 1, "//app:browser_test differs\n  "+c.swapped+"\n")
		})
	}
}

func TestCasesComparesTheNamedTargetsAlone(t *testing.T) {
	r, _ := runCases(t, "--target", "//app:browser_test", casesFixture("same"), casesFixture("other-leg"))
	requireOutput(t, r, 0, "//app:browser_test same (5 cases)\n")
}

func TestCasesNamesANamedTargetWithNoReport(t *testing.T) {
	r, _ := runCases(t, "--target", "//app:browser_test", "--target", "//app:gone", casesFixture("same"))
	requireOutput(t, r, 1, "//app:browser_test same (5 cases)\n"+
		"//app:gone differs\n  no Playwright report on the cached side\n  no Playwright report on the fresh side\n")
}

func TestCasesNamesAReportItCannotRead(t *testing.T) {
	r, stderr := runCases(t, casesFixture("unreadable"))
	requireOutput(t, r, 1, "")
	path := filepath.Join(casesFixture("unreadable"), "fresh", "testlogs", "app", "browser_test", filepath.FromSlash(playwrightReport))
	if !strings.Contains(stderr, path) {
		t.Errorf("the error names no %s:\n%s", path, stderr)
	}
}

func TestCasesRefusesATargetFoundInTwoDirs(t *testing.T) {
	r, stderr := runCases(t, casesFixture("same"), casesFixture("one-side"))
	requireOutput(t, r, 1, "")
	for _, text := range []string{"//app:browser_test", casesFixture("same"), casesFixture("one-side")} {
		if !strings.Contains(stderr, text) {
			t.Errorf("the error names no %s:\n%s", text, stderr)
		}
	}
	r, _ = runCases(t, casesFixture("same"), casesFixture("same"))
	requireOutput(t, r, 1, "")
}

func TestCasesReadsACaseWithNoResultAsSkipped(t *testing.T) {
	none := oneCaseReport(t, "is not reached", `[]`)
	r, _ := runCases(t, legWith(t, oneCaseReport(t, "is not reached", `[{"status": "skipped", "retry": 0}]`), none))
	requireOutput(t, r, 0, "//x:browser_test same (1 cases)\n")
	r, _ = runCases(t, legWith(t, oneCaseReport(t, "is not reached", `[{"status": "passed", "retry": 0}]`), none))
	requireOutput(t, r, 1, "//x:browser_test differs\n  [chromium] x.e2e.ts > is not reached: passed on the cached side, skipped on the fresh side\n")
}

func TestCasesNamesAFailedOutcomeAndItsFirstFailedTry(t *testing.T) {
	passed := oneCaseReport(t, "fails", `[{"status": "passed", "retry": 0}]`)
	failed := oneCaseReport(t, "fails", `[{"status": "timedOut", "retry": 0}, {"status": "failed", "retry": 1}]`)
	r, _ := runCases(t, legWith(t, passed, failed))
	requireOutput(t, r, 1, "//x:browser_test differs\n"+
		"  [chromium] x.e2e.ts > fails: passed on the cached side, failed on the fresh side\n"+
		"  [chromium] x.e2e.ts > fails: timedOut on try 1 on the fresh side\n")
}

func TestCasesPrintsATitleOnOneLine(t *testing.T) {
	title := "breaks\n::error::the line"
	r, _ := runCases(t, legWith(t,
		oneCaseReport(t, title, `[{"status": "passed", "retry": 0}]`),
		oneCaseReport(t, title, `[{"status": "failed", "retry": 0}]`)))
	requireOutput(t, r, 1, "//x:browser_test differs\n"+
		`  [chromium] x.e2e.ts > breaks\n::error::the line: passed on the cached side, failed on the fresh side`+"\n"+
		`  [chromium] x.e2e.ts > breaks\n::error::the line: failed on try 1 on the fresh side`+"\n")
}

// A report whose run met an error outside every case (global setup, a config that failed to
// load) holds it in its top-level errors, whatever cases it also holds: the run is no evidence
// that its cases are all it owed.
func TestCasesNamesTopLevelErrorsBesideTheCases(t *testing.T) {
	passed := oneCaseReport(t, "opens", `[{"status": "passed", "retry": 0}]`)
	errored := strings.Replace(passed, `{"config": {}, `,
		`{"config": {}, "errors": [{"message": "Error: global setup failed\n    at setup.ts:3"}, {"message": "Error: a second"}], `, 1)
	r, _ := runCases(t, legWith(t, passed, errored))
	requireOutput(t, r, 1, "//x:browser_test differs\n  2 top-level errors on the fresh side, the first: Error: global setup failed\n")
	r, _ = runCases(t, legWith(t, errored, passed))
	requireOutput(t, r, 1, "//x:browser_test differs\n  2 top-level errors on the cached side, the first: Error: global setup failed\n")
}

// Two reports that hold no case agree on nothing: no run of the target's cases was compared.
func TestCasesNamesATargetWithNoCaseOnEitherSide(t *testing.T) {
	none := `{"config": {}, "suites": []}`
	r, _ := runCases(t, legWith(t, none, none))
	requireOutput(t, r, 1, "//x:browser_test differs\n  no case on either side\n")
}

// --repeat-each writes a spec's case once for each repetition, each an entry of the spec's tests
// with the same project; each repetition is compared with its own.
func TestCasesComparesEachRepetitionOfACase(t *testing.T) {
	report := func(first, second string) string {
		return `{"config": {}, "suites": [{"title": "x.e2e.ts", "file": "x.e2e.ts", "specs": [{"title": "repeats", "file": "x.e2e.ts", "tests": [` +
			`{"projectName": "chromium", "results": [{"status": "` + first + `", "retry": 0}]}, ` +
			`{"projectName": "chromium", "results": [{"status": "` + second + `", "retry": 0}]}]}], "suites": []}]}`
	}
	r, _ := runCases(t, legWith(t, report("failed", "passed"), report("passed", "passed")))
	requireOutput(t, r, 1, "//x:browser_test differs\n"+
		"  [chromium] x.e2e.ts > repeats: failed on the cached side, passed on the fresh side\n"+
		"  [chromium] x.e2e.ts > repeats: failed on try 1 on the cached side\n")
	r, _ = runCases(t, legWith(t, report("passed", "failed"), report("passed", "failed")))
	requireOutput(t, r, 1, "//x:browser_test differs\n"+
		"  [chromium] x.e2e.ts > repeats (repeat 1): failed on try 1 on the cached side\n"+
		"  [chromium] x.e2e.ts > repeats (repeat 1): failed on try 1 on the fresh side\n")
	r, _ = runCases(t, legWith(t, report("passed", "passed"), report("passed", "passed")))
	requireOutput(t, r, 0, "//x:browser_test same (2 cases)\n")
}

func TestCasesRefusesADirThatIsNoLegsArtifact(t *testing.T) {
	r, stderr := runCases(t, casesFixture("same"), testdata("cases"))
	requireOutput(t, r, 1, "")
	if !strings.Contains(stderr, testdata("cases")) {
		t.Errorf("the error names no %s:\n%s", testdata("cases"), stderr)
	}
	empty := t.TempDir()
	for _, run := range []string{"ordinary", "fresh"} {
		if err := os.Mkdir(filepath.Join(empty, run), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r, stderr = runCases(t, empty)
	requireOutput(t, r, 1, "")
	if !strings.Contains(stderr, "no DIR holds a Playwright report") {
		t.Errorf("a leg with no report reads as compared:\n%s", stderr)
	}
}

func TestCasesRefusesAUsageItDoesNotHave(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"--target", "app:browser_test", casesFixture("same")},
		{"--target", "//app:browser_test", "--target", "//app:browser_test", casesFixture("same")},
	} {
		r, _ := runCases(t, args...)
		requireOutput(t, r, 2, "")
	}
}
