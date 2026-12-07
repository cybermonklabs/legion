// Package specreport reads a CI job's report for go and models checks of the spec files: which
// checks of a tree the job runs, the outcome of each one's test in the report (PlanReports, or
// PlanCheckRunReports for a job named by its check run), and which of those outcomes get a result
// (Recorded). The reporter, cmd/ci-report, plans by it, and so does any other reader of a job's
// report, by the one rule. It reads nothing of GitHub, of Postgres or of the API, so the
// reporter's build stays as small as the spec rules it reads and the one reading of a check run's
// name (package checkrunjob).
package specreport

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

// Planned is what the reporter does for one check whose test part names the job: the check's id,
// its test's selector, the outcome, what the test wrote, and why the outcome is what it is when
// that is not plain. Outcome is the test's own pass, fail, skip or could_not_run when the report
// holds one run of the test (specgraph.TestOutcome); absent when it holds none, or when the
// check uses a runner other than go or models; two_tests when it holds two or more runs of the test.
// A run of a package that go test replayed from its test cache keeps the outcome go test
// replayed, and is recorded as a run is: a build tool's reuse of an unchanged run of the test
// counts as a run at the commit (The Spec R48).
type Planned struct {
	Check, Test, Outcome, Observed, Why string
}

// The outcomes of a check that are no outcome of its test.
const (
	outcomeAbsent   = "absent"
	outcomeTwoTests = "two_tests"
)

// notRun is the reason of a check whose test the report holds no run of.
const notRun = "the test did not run at this commit"

// Recorded reports whether a check with outcome gets a result: a pass, a failure, or a test that
// could not run. A skip, a test that did not run and a test that ran twice get none (R12: nobody
// writes a result for work that it did not do).
func Recorded(outcome string) bool {
	return outcome == "pass" || outcome == "fail" || outcome == "could_not_run"
}

// PlanReports is what the reporter does for each check of tree that the job runs: each program
// check whose test part names job, in the tree's order, with the outcome of its test in ran, the
// job's report as specgraph.ReadGoTestJSON reads it. specgraph.MatchTests decides which
// entries of ran are the check's test, the one rule the reporter and Dispatch's reading of the
// files share. A check of another job is not planned, since only the job its test part names
// writes its result.
func PlanReports(tree specgraph.Tree, job string, ran []specgraph.TestOutcome) []Planned {
	var planned []Planned
	for _, check := range tree.Checks {
		if check.Procedure != specgraph.ProcedureProgram || check.Test == nil || check.Test.Job != job {
			continue
		}
		p := Planned{Check: check.ID, Test: check.Test.Selector}
		if check.Test.Runner != "go" && check.Test.Runner != "models" {
			p.Outcome, p.Why = outcomeAbsent, "the reporter reads reports for go and models only; this check's runner is "+check.Test.Runner
			planned = append(planned, p)
			continue
		}
		matched, err := specgraph.MatchTests(*check.Test, ran)
		switch {
		case err != nil:
			p.Outcome, p.Why = outcomeAbsent, notRun+": "+err.Error()
		case len(matched) == 0:
			p.Outcome, p.Why = outcomeAbsent, notRun
		case len(matched) > 1:
			p.Outcome = outcomeTwoTests
			p.Why = fmt.Sprintf("the report holds %d runs of the test, and a result is the result of one test", len(matched))
		default:
			p.Outcome, p.Observed = matched[0].Outcome, matched[0].Output
			switch p.Outcome {
			case "skip":
				p.Why = "the test skipped at this commit"
			case "could_not_run":
				if check.Test.Runner == "models" {
					p.Why = "the report gives the property no one end: the run did not decide it, or the report gives it two ends"
				} else {
					p.Why = "the report gives the test no one end: go test stopped it at its time limit, its process or the job ended inside it, or the report gives it two ends"
				}
			}
		}
		planned = append(planned, p)
	}
	return planned
}

// PlanCheckRunReports is PlanReports for the job of the check run named checkRun, which
// checkrunjob.JobOf maps with jobs, the jobs of the workflow file the check run's job ran (R5):
// that job, and the plan of each check whose test part names it. A name that maps to no job plans
// no check, and the error is JobOf's, which says why.
func PlanCheckRunReports(tree specgraph.Tree, checkRun string, jobs checkrunjob.Jobs, ran []specgraph.TestOutcome) (string, []Planned, error) {
	job, err := checkrunjob.JobOf(checkRun, jobs)
	if err != nil {
		return "", nil, err
	}
	return job, PlanReports(tree, job, ran), nil
}
