package specgraph

import (
	"errors"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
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

type CitationInput struct {
	Code    CodeTests
	Jobs    WorkflowJobs
	Reports []JobReport
}

func Citations(t Tree, in CitationInput) CitationFaults {
	var faults CitationFaults
	for _, c := range t.Checks {
		if c.Procedure != ProcedureProgram {
			continue
		}
		if rule, detail := in.cite(c); rule != "" {
			faults = append(faults, CitationFault{Check: c.ID, Pos: c.Pos, Rule: rule, Detail: rule + ": " + detail})
		}
	}
	return faults
}

func (in CitationInput) cite(c Check) (rule, detail string) {
	if c.Test == nil || !text.HasWordRune(c.Test.Runner) || !text.HasWordRune(c.Test.Selector) {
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
