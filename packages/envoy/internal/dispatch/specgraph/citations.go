package specgraph

import (
	"errors"
	"fmt"
	"slices"
)

type CodeTests interface {
	Find(t Test) (int, error)
}

type JobReport struct {
	Job, Leg       string
	Ran, HasReport bool
	Tests          []TestOutcome
}

type CitationFault struct {
	Check        string
	Pos          Position
	Rule, Detail string
}

type CitationFaults []CitationFault

const (
	citeNoTest           = "no-test"
	citeTestNotInCode    = "test-not-in-code"
	citeTwoTests         = "two-tests"
	citeTestLookupFailed = "test-lookup-failed"
	citeJobNotInWorkflow = "job-not-in-workflow"
	citeJobNotAwaited    = "job-not-awaited"
	citeTestNotRun       = "test-not-run"
)

// CitationInput is what Citations reads beyond the tree: the code at the commit, the jobs of the
// workflow, and the report of each leg of each job of the run. No list of changed files and no
// tie is among them: R48 refuses a check whose test did not run at the commit whatever the change
// holds, and Dispatch reads no file to decide where a result counts (R8).
type CitationInput struct {
	Code    CodeTests
	Jobs    WorkflowJobs
	Reports []JobReport
}

// Citations finds each program check of t that CI refuses at the commit (R48), in the order of
// t.Checks, with the first rule it breaks of these:
//
//   - no-test: the check names no runner or no selector, or one with no letter and no digit;
//   - test-not-in-code, two-tests: in.Code finds no test or more than one for its test part (R6:
//     "a runner and a selector, which pick one test in the code"), and a test that only a test
//     file under a build constraint declares, which go test with no tags does not build, is
//     test-not-in-code with a detail that names that file (ExcludedTestError);
//     test-lookup-failed: in.Code cannot search for it, as for a package that go cannot list;
//   - job-not-in-workflow, job-not-awaited: in.Jobs has no job of its name, or the citations job
//     does not wait for it and so cannot read its report;
//   - test-not-run: the job did not run the check's test at this commit (R48: "It also fails on a
//     check whose test did not run at that commit"). Each report of the job, one per leg, must
//     hold the test as a pass or a failure: a job that did not run, left no report, skipped the
//     test, does not hold it or could not run it did not run it. A run that go test replayed from
//     its test cache did run it (R48: "A build tool's reuse of an unchanged run of the test counts
//     as a run there"), and the report gives it the outcome that go test replayed
//     (ReadGoTestJSON). No file of the change enters this rule: the test runs again at each new
//     commit, and the build tool alone decides which runs it can reuse.
//
// A report is the account of the process under test (ReadGoTestJSON), so this rule stands against
// a test that is missing, skipped or filtered out, and not against
// test code that forges the lines of the testing package: a test that prints the marker byte and
// the run and pass lines of another test makes that test read as run, and that test can be one that
// go test did not run (TestCitationsStatedLimitAForgedRun). What stands against a test that proves
// nothing is its failing example (R9: "An agent that did not write the test writes the fault", and
// "The check reads true only when its test, as it is now, failed on that fault") and the review of
// each change to the code of its test (R25: "A change to the code of a test that runs a check is a
// change to that check").
//
// A check that this rule refuses reads unknown at the commit, and no result of it counts there
// (R48).
//
// Citations judges no check whose runner is models: it skips one before any rule, as it skips a
// check whose procedure is not program. A model check's test is the step check-<check id> of its
// job, not a go test of a report. .github/scripts/model-outcomes.sh fails the job where a check of
// the job has no such step or a check step has no check, and the results step writes could_not_run
// for a step that ended neither success nor failure, so the job holds both of R48's rules for its
// own checks in every run.
func Citations(t Tree, in CitationInput) CitationFaults {
	var faults CitationFaults
	for _, c := range t.Checks {
		if c.Procedure != ProcedureProgram || (c.Test != nil && c.Test.Runner == "models") {
			continue
		}
		if rule, detail := in.cite(c); rule != "" {
			faults = append(faults, CitationFault{Check: c.ID, Pos: c.Pos, Rule: rule, Detail: rule + ": " + detail})
		}
	}
	return faults
}

func (in CitationInput) cite(c Check) (rule, detail string) {
	if c.Test == nil || !hasWord(c.Test.Runner) || !hasWord(c.Test.Selector) {
		return citeNoTest, "the check names no test"
	}
	test := *c.Test
	var excluded *ExcludedTestError
	switch n, err := in.Code.Find(test); {
	case errors.As(err, &excluded):
		return citeTestNotInCode, fmt.Sprintf("%s is not in the code that go test builds at this commit: a build constraint leaves out %s, which declares it",
			test.Selector, excluded.File)
	case err != nil:
		return citeTestLookupFailed, fmt.Sprintf("%s could not be looked up in the code at this commit (%v)", test.Selector, err)
	case n == 0:
		return citeTestNotInCode, fmt.Sprintf("%s is not in the code at this commit", test.Selector)
	case n > 1:
		return citeTwoTests, fmt.Sprintf("%s picks %d tests", test.Selector, n)
	}
	if !in.Jobs.Jobs[test.Job] {
		return citeJobNotInWorkflow, fmt.Sprintf("no job %q", test.Job)
	}
	if !in.Jobs.Awaited[test.Job] {
		return citeJobNotAwaited, fmt.Sprintf("the citations job does not wait for %q, so it cannot read its report", test.Job)
	}
	job, why := in.notRun(test)
	if why == "" {
		return "", ""
	}
	return citeTestNotRun, fmt.Sprintf("%s did not run %s (%s)", job, test.Selector, why)
}

func (in CitationInput) notRun(test Test) (job, why string) {
	reported := false
	firstLeg := ""
	for _, r := range in.Reports {
		if r.Job != test.Job {
			continue
		}
		reported = true
		if legWhy := notRunInLeg(test, r); legWhy != "" && (why == "" || r.Leg < firstLeg) {
			firstLeg, why = r.Leg, legWhy
		}
	}
	switch {
	case !reported:
		return test.Job, "the job did not run"
	case why == "":
		return "", ""
	case firstLeg != "":
		return fmt.Sprintf("%s (leg %s)", test.Job, firstLeg), why
	}
	return test.Job, why
}

// notRunInLeg is why the report of one leg does not show test run, or "" when it ran: a pass or a
// failure. A runner that MatchTests cannot read (code found the test, so the selector is sound)
// leaves the test in no report that Citations can read. Any run of the test that did not run
// decides. A run that go test replayed from its test cache is a run of the test at this commit
// (R48: "A build tool's reuse of an unchanged run of the test counts as a run there"), and the
// report gives it the outcome that go test replayed, so it decides here as that outcome does.
func notRunInLeg(test Test, leg JobReport) string {
	switch {
	case !leg.Ran:
		return "the job did not run"
	case !leg.HasReport:
		return "the job left no report"
	}
	matched, err := MatchTests(test, leg.Tests)
	if err != nil || len(matched) == 0 {
		return "its report does not hold it"
	}
	someRun := func(outcome string) bool {
		return slices.ContainsFunc(matched, func(o TestOutcome) bool { return o.Outcome == outcome })
	}
	switch {
	case someRun(string(OutcomeCouldNotRun)):
		return "it could not run"
	case someRun("skip"):
		return "its report shows it skipped"
	}
	return ""
}
