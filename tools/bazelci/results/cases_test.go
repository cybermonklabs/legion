package results_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/results"
)

func parse(t *testing.T, name string) []results.Case {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	cases, err := results.ParseJUnit(data)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return cases
}

func find(t *testing.T, cases []results.Case, file, classname, name string) results.Case {
	t.Helper()
	for _, c := range cases {
		if c.File == file && c.Classname == classname && c.Name == name {
			return c
		}
	}
	t.Fatalf("no case %q %q %q among %+v", file, classname, name, cases)
	return results.Case{}
}

func TestAGoReportsCasesAndTheirStatuses(t *testing.T) {
	t.Parallel()
	cases := parse(t, "go.xml")
	if len(cases) != 4 {
		t.Fatalf("%d cases, want 4: %+v", len(cases), cases)
	}
	for name, status := range map[string]string{
		"TestPasses": results.CasePassed, "TestFails": results.CaseFailed,
		"TestFails/subtest": results.CaseFailed, "TestSkipped": results.CaseSkipped,
	} {
		if c := find(t, cases, "", "example", name); c.Status != status {
			t.Errorf("%s: status %q, want %q", name, c.Status, status)
		}
	}
	if c := find(t, cases, "", "example", "TestFails"); c.TimeSeconds != 0.2 || !c.FailedOnce() || c.Passed() {
		t.Errorf("TestFails: %+v, want a failed case of 0.2 s", c)
	}
}

func TestBunCasesOfOneNameInTwoFilesStayApart(t *testing.T) {
	t.Parallel()
	cases := parse(t, "bun.xml")
	a, b := find(t, cases, "a/x.test.ts", "group", "same name"), find(t, cases, "b/x.test.ts", "group", "same name")
	if a.ID() == b.ID() || !a.Passed() || !b.Passed() {
		t.Errorf("%+v and %+v: want two passed cases with two identities", a, b)
	}
	if c := find(t, cases, "a/x.test.ts", "group", "fails"); c.Status != results.CaseFailed {
		t.Errorf("fails: %+v, want failed", c)
	}
	if c := find(t, cases, "a/x.test.ts", "", "skipped"); c.Status != results.CaseSkipped {
		t.Errorf("skipped: %+v, want skipped", c)
	}
}

func TestAPlaywrightRetryIsAFailedTryOfItsCase(t *testing.T) {
	t.Parallel()
	cases := parse(t, "playwright.xml")
	flaky := find(t, cases, "", "layout.e2e.ts", "[chromium] the header › keeps its place")
	if !flaky.Passed() || !flaky.FailedOnce() || !slices.Equal(flaky.Retries, []string{"flakyFailure"}) || flaky.TimeSeconds != 1.5 {
		t.Errorf("a case that failed, then passed: %+v, want passed with one flakyFailure", flaky)
	}
	threw := find(t, cases, "", "other.e2e.ts", "[narrow] the header › keeps its place")
	if !threw.Passed() || !threw.FailedOnce() || !slices.Equal(threw.Retries, []string{"flakyError"}) {
		t.Errorf("a case that threw, then passed: %+v, want passed with one flakyError", threw)
	}
	failed := find(t, cases, "", "layout.e2e.ts", "[chromium] the header › shows the title")
	if failed.Passed() || failed.Status != results.CaseFailed || !slices.Equal(failed.Retries, []string{"rerunFailure"}) {
		t.Errorf("a case that failed twice: %+v, want failed with one rerunFailure", failed)
	}
	other := find(t, cases, "", "other.e2e.ts", "[chromium] the header › keeps its place")
	if other.Status != results.CaseError || other.ID() == flaky.ID() {
		t.Errorf("one title in another file: %+v, want an error case with its own identity", other)
	}
}

// playwright-cli.xml is Playwright 1.64.1's own JUnit report of two projects run with the browser
// scripts' reporter mechanism: `--reporter=list,junit` on the command line, and
// PLAYWRIGHT_JUNIT_OUTPUT_FILE, PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 and
// PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1, where "same title" of a.e2e.ts fails its first try in the
// chromium project and b.e2e.ts has a case of the same title.
func TestTheBrowserScriptsJUnitReportNamesEachCasesProjectAndFailedTry(t *testing.T) {
	t.Parallel()
	cases := parse(t, "playwright-cli.xml")
	flaky := find(t, cases, "", "a.e2e.ts", "[chromium] same title")
	if !flaky.Passed() || !flaky.FailedOnce() || !slices.Equal(flaky.Retries, []string{"flakyFailure"}) {
		t.Errorf("a case that failed, then passed: %+v, want passed with one flakyFailure", flaky)
	}
	alone := find(t, cases, "", "a.e2e.ts", "[chromium-alone] same title")
	other := find(t, cases, "", "b.e2e.ts", "[chromium] same title")
	if alone.FailedOnce() || other.FailedOnce() || alone.ID() == flaky.ID() || other.ID() == flaky.ID() {
		t.Errorf("one title in another project and in another file: %+v and %+v, want passed cases with their own identities", alone, other)
	}
	if len(cases) != 6 {
		t.Errorf("%d cases, want 6: two projects of three cases", len(cases))
	}
}

func TestAReportThatIsNoJUnitIsRefused(t *testing.T) {
	t.Parallel()
	for _, data := range []string{"", "not xml", "<testsuites><testcase name=\"x\">"} {
		if _, err := results.ParseJUnit([]byte(data)); err == nil {
			t.Errorf("%q: read, want a refusal", data)
		}
	}
}

// copyShape copies a captured shape's directory into a new temporary one.
func copyShape(t *testing.T, shape string) string {
	t.Helper()
	dst := t.TempDir()
	src := shapeDir(shape)
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestAResultReadsTheCasesOfTheReportItsOwnSpawnWrote(t *testing.T) {
	t.Parallel()
	inv := read(t, "cold")
	for _, label := range []string{"//:pass_test", "//:reports_test", "@@ext+//:ext_test"} {
		r := row(t, inv, label, 1, 1)
		if len(r.Cases) != 1 || !r.Cases[0].Passed() || r.CasesReason != "" {
			t.Errorf("%s: cases %+v (%s), want its one passed case", label, r.Cases, r.CasesReason)
		}
	}
	failed := row(t, read(t, "flaky"), "//:flaky_test", 1, 1)
	if len(failed.Cases) != 1 || failed.Cases[0].Name != "flaky_test" || failed.Cases[0].Status != results.CaseError || failed.CasesReason != "" {
		t.Errorf("flaky_test attempt 1: cases %+v (%s), want flaky_test in error", failed.Cases, failed.CasesReason)
	}
}

// In the captured flaky shape Bazel 8.9.0's compact log gives the second attempt's test.xml
// (entry 22) the digest of the first attempt's (entry 16), so the log vouches for no copy of the
// second attempt's report, and its cases are not read.
func TestAReportTheLogGivesNoDigestOfIsNotRead(t *testing.T) {
	t.Parallel()
	passed := row(t, read(t, "flaky"), "//:flaky_test", 1, 2)
	if passed.Cases != nil || !strings.Contains(passed.CasesReason, "no spawn of the result wrote") {
		t.Errorf("attempt 2: cases %+v (%s), want none, because no spawn of the result wrote its copy", passed.Cases, passed.CasesReason)
	}
}

func TestACopyThatIsNotTheReportItsSpawnWroteIsNotRead(t *testing.T) {
	t.Parallel()
	dir := copyShape(t, "flaky")
	report := filepath.Join(dir, "testlogs", "flaky_test", "test_attempts", "attempt_1.xml")
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), `<error message="exited with error code 1"></error>`, "", 1)
	if changed == string(data) {
		t.Fatal("the planted change found nothing to change")
	}
	if err := os.WriteFile(report, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	inv, err := results.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	failed := row(t, inv, "//:flaky_test", 1, 1)
	if failed.Cases != nil || !strings.Contains(failed.CasesReason, "no spawn of the result wrote") {
		t.Errorf("a copy changed to pass: cases %+v (%s), want none, because no spawn of the result wrote it", failed.Cases, failed.CasesReason)
	}
}

func TestAResultWithNoCopyOrNoSpawnHasNoCasesAndSaysWhy(t *testing.T) {
	t.Parallel()
	if r := row(t, read(t, "failure"), "//:fail_test", 1, 1); r.Cases != nil || !strings.Contains(r.CasesReason, "no copy") {
		t.Errorf("no copy of its report: cases %+v (%s), want none, because the directory holds no copy", r.Cases, r.CasesReason)
	}
	if r := row(t, read(t, "action-cache-hit"), "//:pass_test", 1, 1); r.Cases != nil || !strings.Contains(r.CasesReason, "local action cache") {
		t.Errorf("a local-cache row: cases %+v (%s), want none, because the log holds no spawn of it", r.Cases, r.CasesReason)
	}
	s, log := streams(t, "flaky")
	if r := row(t, results.FromStreams(s, log, ""), "//:flaky_test", 1, 1); r.Cases != nil || r.CasesReason == "" {
		t.Errorf("no report directory: cases %+v (%s), want none, with the reason", r.Cases, r.CasesReason)
	}
}
