package specreport

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

// The reports in testdata are what go test -json wrote, not text written by hand, and
// testdata/probe/make-reports.sh makes report.jsonl, killed.jsonl and cached.jsonl again from the
// packages of testdata/probe/cases. cmd/ci-report's tests run the reporter over testdata/spec and
// these reports too.
// testdata/report.jsonl is `go test -json -count=1 -trimpath -timeout 5s ./...` over a module,
// example.com/acme/probe, of four packages: claims, where one test passes, one fails and one
// skips; slow, where one test passes and one sleeps for 30 s, so go test stops it at the 5 s time
// limit; broken, whose test file does not build; and twice, which defines one test name in
// package twice and in package twice_test. testdata/killed.jsonl is go test of the sleeping test
// alone, with a time limit of 10 minutes, killed with SIGKILL once it logged its first line, as
// the end of a job kills it: the report stops after that line. testdata/cached.jsonl is the second
// of two runs of slow's passing test, which go test replayed from its test cache, its summary line
// reading "(cached)" in place of the elapsed time. testdata/spec
// holds one check for each of those tests, one check of a test the report does not hold, one
// check of runner bun, and one check of another job.

// job is the job that the checks of testdata/spec name, all but a-read-of-one-claim-ends-in-time.
const job = "go-checks"

// TestOnlyTheChecksOfTheJobArePlanned plans the checks of testdata/spec for go-checks: each check
// that names go-checks is planned, in the tree's order, and the check of web-checks is not, though
// its test ran and passed in the report.
func TestOnlyTheChecksOfTheJobArePlanned(t *testing.T) {
	t.Parallel()
	var got []string
	for _, p := range PlanReports(specTree(t), job, readReport(t, "report.jsonl")) {
		got = append(got, p.Check)
	}
	want := []string{
		"a-read-of-many-claims-ends-in-time", "the-build-reads-the-claim", "the-claim-has-one-name",
		"the-claim-stays-after-a-restart", "the-daemon-waits-for-the-database", "the-lock-stays-after-a-restart",
		"the-owner-stays-after-a-restart", "the-page-shows-the-claim",
	}
	if !slices.Equal(got, want) {
		t.Errorf("planned checks = %q, want %q", got, want)
	}
	got = nil
	for _, p := range PlanReports(specTree(t), "web-checks", readReport(t, "report.jsonl")) {
		got = append(got, p.Check+" "+p.Outcome)
	}
	if want := []string{"a-read-of-one-claim-ends-in-time pass"}; !slices.Equal(got, want) {
		t.Errorf("web-checks plans %q, want %q", got, want)
	}
}

// legsWorkflow is a workflow file whose matrix job is named by an expression, go-checks (leg
// ${{ matrix.leg }}), beside a job web-checks with no matrix.
const legsWorkflow = `
jobs:
  go-checks-legs:
    name: go-checks (leg ${{ matrix.leg }})
    strategy:
      matrix:
        leg: [1, 2]
  web-checks:
    runs-on: ubuntu-24.04
`

// TestPlanCheckRunReportsPlansTheChecksOfTheCheckRunsJob plans testdata/spec for a check run by
// its name and the jobs of legsWorkflow (R5, checkrunjob.JobOf): a leg of the matrix job plans
// what go-checks plans, the check run of web-checks what web-checks plans, the leg of a called
// workflow is the job of its calling job, which no check names, and a name of no job of the file
// plans nothing, with the words that say why.
func TestPlanCheckRunReportsPlansTheChecksOfTheCheckRunsJob(t *testing.T) {
	t.Parallel()
	tree, ran, jobs := specTree(t), readReport(t, "report.jsonl"), checkrunjob.ReadJobs([]byte(legsWorkflow))
	for _, row := range []struct{ checkRun, job string }{
		{"go-checks (leg 2)", job},
		{"web-checks", "web-checks"},
		{"ci / go-checks (leg 2)", "ci / go-checks"},
	} {
		gotJob, planned, err := PlanCheckRunReports(tree, row.checkRun, jobs, ran)
		if want := PlanReports(tree, row.job, ran); err != nil || gotJob != row.job || !slices.Equal(planned, want) {
			t.Errorf("PlanCheckRunReports(%q) = %q, %+v, %v; want %q and its plan %+v", row.checkRun, gotJob, planned, err, row.job, want)
		}
	}
	if planned := PlanReports(tree, job, ran); len(planned) == 0 {
		t.Fatalf("go-checks plans no check of testdata/spec, so the leg's row proves nothing")
	}
	gotJob, planned, err := PlanCheckRunReports(tree, "web-checks (leg 2)", jobs, ran)
	if gotJob != "" || planned != nil || err == nil || !strings.Contains(err.Error(), `"web-checks (leg 2)"`) {
		t.Errorf("PlanCheckRunReports(web-checks (leg 2)) = %q, %+v, %v; want no job, no plan and words that name the name", gotJob, planned, err)
	}
}

// TestEachCheckHasTheOutcomeOfItsTest plans each check of go-checks over the report and holds it
// to what its test did there.
func TestEachCheckHasTheOutcomeOfItsTest(t *testing.T) {
	t.Parallel()
	ran := readReport(t, "report.jsonl")
	planned := map[string]Planned{}
	for _, p := range PlanReports(specTree(t), job, ran) {
		planned[p.Check] = p
	}
	output := func(pkg, test string) string {
		t.Helper()
		i := slices.IndexFunc(ran, func(o specgraph.TestOutcome) bool {
			return o.Package == "example.com/acme/probe/"+pkg && o.Test == test
		})
		if i < 0 {
			t.Fatalf("the report holds no run of %s %s", pkg, test)
		}
		return ran[i].Output
	}
	for _, row := range []struct {
		name, check string
		want        Planned
		// observed is a line that the test's output, and so Observed, must hold.
		observed string
	}{
		{"one matching entry that passed gives its pass and its output", "the-claim-stays-after-a-restart", Planned{
			Test: "example.com/acme/probe/claims TestTheClaimStaysAfterARestart", Outcome: "pass",
			Observed: output("claims", "TestTheClaimStaysAfterARestart"),
		}, "--- PASS: TestTheClaimStaysAfterARestart"},
		{"one matching entry that failed gives its failure and its output", "the-owner-stays-after-a-restart", Planned{
			Test: "example.com/acme/probe/claims TestTheOwnerStaysAfterARestart", Outcome: "fail",
			Observed: output("claims", "TestTheOwnerStaysAfterARestart"),
		}, "--- FAIL: TestTheOwnerStaysAfterARestart"},
		{"a test that go test stopped at its time limit could not run, and did not fail", "a-read-of-many-claims-ends-in-time", Planned{
			Test: "example.com/acme/probe/slow TestTheSlowReadEnds", Outcome: "could_not_run",
			Observed: output("slow", "TestTheSlowReadEnds"),
			Why:      "the report gives the test no one end: go test stopped it at its time limit, its process or the job ended inside it, or the report gives it two ends",
		}, "panic: test timed out after 5s"},
		{"a skipped test gives a skip", "the-daemon-waits-for-the-database", Planned{
			Test: "example.com/acme/probe/claims TestTheWaitIsSkipped", Outcome: "skip",
			Observed: output("claims", "TestTheWaitIsSkipped"), Why: "the test skipped at this commit",
		}, "--- SKIP: TestTheWaitIsSkipped"},
		{"a test the report does not hold is absent", "the-lock-stays-after-a-restart", Planned{
			Test: "example.com/acme/probe/claims TestTheLockStaysAfterARestart", Outcome: "absent",
			Why: "the test did not run at this commit",
		}, ""},
		{"a test of a package that did not build is absent", "the-build-reads-the-claim", Planned{
			Test: "example.com/acme/probe/broken TestTheBuildReadsTheClaim", Outcome: "absent",
			Why: "the test did not run at this commit",
		}, ""},
		{"two matching entries are two tests", "the-claim-has-one-name", Planned{
			Test: "example.com/acme/probe/twice TestTheNameRunsTwice", Outcome: "two_tests",
			Why: "the report holds 2 runs of the test, and a result is the result of one test",
		}, ""},
		{"a test of runner bun is absent, and the reason names the runner", "the-page-shows-the-claim", Planned{
			Test: "packages/web/src/claims.test.ts", Outcome: "absent",
			Why: `the reporter reads reports for go and models only; this check's runner is bun`,
		}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.want.Check = row.check
			if got := planned[row.check]; got != row.want {
				t.Errorf("PlanReports gives %+v\nwant %+v", got, row.want)
			}
			if row.observed != "" && !strings.Contains(row.want.Observed, row.observed) {
				t.Errorf("the output of %s holds no %q, so the fixture does not show the case", row.check, row.observed)
			}
		})
	}
}

func TestPlanReportsUsesModelPropertyOutcomes(t *testing.T) {
	t.Parallel()
	const job = "formal-models"
	report := `{"Package":"models:fixture","Action":"run","Test":"mutex"}
{"Package":"models:fixture","Action":"output","Test":"mutex","OutputType":"frame","Output":"--- PASS: mutex (0.01s)\n"}
{"Package":"models:fixture","Action":"pass","Test":"mutex"}
{"Package":"models:fixture","Action":"run","Test":"agrees"}
{"Package":"models:fixture","Action":"output","Test":"agrees","OutputType":"frame","Output":"--- FAIL: agrees (0.01s)\n"}
{"Package":"models:fixture","Action":"fail","Test":"agrees"}
{"Package":"models:fixture","Action":"fail"}
`
	ran, err := specgraph.ReadGoTestJSON(strings.NewReader(report))
	if err != nil {
		t.Fatal(err)
	}
	tree := specgraph.Tree{Checks: []specgraph.Check{
		{ID: "the-lock-excludes", Procedure: specgraph.ProcedureProgram,
			Test: &specgraph.Test{Runner: "models", Selector: "fixture mutex", Job: job}},
		{ID: "the-lock-agrees", Procedure: specgraph.ProcedureProgram,
			Test: &specgraph.Test{Runner: "models", Selector: "fixture agrees", Job: job}},
	}}
	want := []Planned{
		{Check: "the-lock-excludes", Test: "fixture mutex", Outcome: "pass", Observed: "--- PASS: mutex (0.01s)\n"},
		{Check: "the-lock-agrees", Test: "fixture agrees", Outcome: "fail", Observed: "--- FAIL: agrees (0.01s)\n"},
	}
	if got := PlanReports(tree, job, ran); !slices.Equal(got, want) {
		t.Errorf("PlanReports gives %+v\nwant %+v", got, want)
	}
}

func TestPlanReportsExplainsAnUndecidedModelProperty(t *testing.T) {
	t.Parallel()
	const job = "formal-models"
	const report = `{"Package":"models:fixture","Action":"run","Test":"mutex"}
{"Package":"models:fixture","Action":"output","Test":"mutex","OutputType":"frame","Output":"=== RUN   mutex\n"}
{"Package":"models:fixture","Action":"output","Test":"mutex","Output":"NOTRUN fixture mutex exhaustive: temporal properties require exhaustive [backend=pipeline schema 1; bounds=none; seed=none; completed=no]\n"}
`
	ran, err := specgraph.ReadGoTestJSON(strings.NewReader(report))
	if err != nil {
		t.Fatal(err)
	}
	tree := specgraph.Tree{Checks: []specgraph.Check{{
		ID: "the-lock-excludes", Procedure: specgraph.ProcedureProgram,
		Test: &specgraph.Test{Runner: "models", Selector: "fixture mutex", Job: job},
	}}}
	want := []Planned{{
		Check: "the-lock-excludes", Test: "fixture mutex", Outcome: "could_not_run",
		Observed: "=== RUN   mutex\nNOTRUN fixture mutex exhaustive: temporal properties require exhaustive [backend=pipeline schema 1; bounds=none; seed=none; completed=no]\n",
		Why:      "the report gives the property no one end: the run did not decide it, or the report gives it two ends",
	}}
	if got := PlanReports(tree, job, ran); !slices.Equal(got, want) {
		t.Errorf("PlanReports gives %+v\nwant %+v", got, want)
	}
}

// TestATestTheJobsEndKilledCouldNotRun plans the sleeping test's check over the report that the
// end of the job cut after the test started: the test could not run, and its result is written,
// never as a failure.
func TestATestTheJobsEndKilledCouldNotRun(t *testing.T) {
	t.Parallel()
	ran := readReport(t, "killed.jsonl")
	var got []Planned
	for _, p := range PlanReports(specTree(t), job, ran) {
		if p.Check == "a-read-of-many-claims-ends-in-time" {
			got = append(got, p)
		}
	}
	want := []Planned{{
		Check: "a-read-of-many-claims-ends-in-time", Test: "example.com/acme/probe/slow TestTheSlowReadEnds",
		Outcome: "could_not_run", Observed: "=== RUN   TestTheSlowReadEnds\n    slow_test.go:13: the read starts\n",
		Why: "the report gives the test no one end: go test stopped it at its time limit, its process or the job ended inside it, or the report gives it two ends",
	}}
	if !slices.Equal(got, want) {
		t.Errorf("PlanReports gives %+v\nwant %+v", got, want)
	}
	if !Recorded(want[0].Outcome) {
		t.Errorf("a check whose test could not run is not recorded, want a result")
	}
}

// TestATestOfAPackageReplayedFromTheCacheKeepsItsOutcome plans the check of web-checks over the
// report whose package go test replayed from its test cache. A build tool's reuse of an unchanged
// run of the test counts as a run at the commit (The Spec R48), so the outcome is the pass that go
// test replayed, with no why, and the check gets its result. The report must hold go test's
// summary line of a replay, or the row would read a fresh run and prove nothing about a replay.
func TestATestOfAPackageReplayedFromTheCacheKeepsItsOutcome(t *testing.T) {
	t.Parallel()
	content, err := os.ReadFile(filepath.Join("testdata", "cached.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), `"Output":"ok  \texample.com/acme/probe/slow\t(cached)\n"`) {
		t.Fatalf("testdata/cached.jsonl holds no summary line of a package go test replayed from its test cache")
	}
	ran := readReport(t, "cached.jsonl")
	got := PlanReports(specTree(t), "web-checks", ran)
	want := []Planned{{
		Check: "a-read-of-one-claim-ends-in-time", Test: "example.com/acme/probe/slow TestTheQuickReadEnds",
		Outcome: "pass", Observed: "=== RUN   TestTheQuickReadEnds\n    slow_test.go:9: the read ended in 1 ms\n--- PASS: TestTheQuickReadEnds (0.00s)\n",
	}}
	if !slices.Equal(got, want) {
		t.Errorf("PlanReports gives %+v\nwant %+v", got, want)
	}
	if !Recorded(want[0].Outcome) {
		t.Errorf("a check whose test go test replayed from its cache is not recorded, want a result")
	}
}

// specTree is the tree of testdata/spec, which specgraph.Judge must take with no problem.
func specTree(t *testing.T) specgraph.Tree {
	t.Helper()
	tree, problems := specgraph.Judge(filesOf(t, filepath.Join("testdata", "spec")), specgraph.Options{})
	if len(problems) > 0 {
		t.Fatalf("testdata/spec has problems: %+v", problems)
	}
	return tree
}

// filesOf is each file directly in dir by its name, with its content.
func filesOf(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = content
	}
	return files
}

// readReport is testdata/<name> read with specgraph.ReadGoTestJSON.
func readReport(t *testing.T, name string) []specgraph.TestOutcome {
	t.Helper()
	report, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	ran, err := specgraph.ReadGoTestJSON(report)
	if err != nil {
		t.Fatal(err)
	}
	return ran
}
