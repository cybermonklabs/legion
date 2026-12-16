package specgraph

import (
	"errors"
	"slices"
	"testing"
)

// codeStub is a CodeTests that answers the count it holds for a selector, and an error for any
// other. citationCode holds what GoCode finds in testdata/citations/repo (TestGoCodeFindsTests).
type codeStub map[string]int

func (c codeStub) Find(t Test) (int, error) {
	n, ok := c[t.Selector]
	if !ok {
		return 0, errors.New("no required module provides package")
	}
	return n, nil
}

var citationCode = codeStub{
	"example.com/citations/a TestA":       1,
	"example.com/citations/a TestRenamed": 0,
	"example.com/citations/b TestB":       2,
}

// citationCheck is the program check of TestCitations: its test is TestA of package a, run by
// go-checks.
var citationCheck = Check{ID: "check-a", Serves: "a-statement", Subject: SubjectCode, Procedure: ProcedureProgram,
	Test: &Test{Runner: "go", Selector: "example.com/citations/a TestA", Job: "go-checks"},
	Pos:  Position{File: "checks.md", Line: 12}}

// citationJobs is the workflow of testdata/citations/workflow.yaml: spec-citations waits for
// changes and go-checks, and not for envoy-go.
var citationJobs = WorkflowJobs{
	Jobs:    map[string]bool{"changes": true, "go-checks": true, "envoy-go": true, "spec-citations": true},
	Awaited: map[string]bool{"changes": true, "go-checks": true},
}

// citationCase is the input of one row of TestCitations.
type citationCase struct {
	tree    Tree
	code    CodeTests
	jobs    WorkflowJobs
	reports []JobReport
}

// newCitationCase is the base of TestCitations: check-a, whose test is in the code once; go-checks
// ran and its report holds TestA as a pass.
func newCitationCase(t *testing.T) *citationCase {
	t.Helper()
	c := &citationCase{tree: Tree{Checks: []Check{citationCheck}}, code: citationCode, jobs: citationJobs}
	c.outcome("pass")
	return c
}

// citations runs Citations over the case.
func (c *citationCase) citations() CitationFaults {
	return Citations(c.tree, CitationInput{Code: c.code, Jobs: c.jobs, Reports: c.reports})
}

// test sets the test part of check-a.
func (c *citationCase) test(selector, job string) {
	check := citationCheck
	check.Test = &Test{Runner: "go", Selector: selector, Job: job}
	c.tree.Checks = []Check{check}
}

// outcome makes go-checks' report hold TestA with outcome.
func (c *citationCase) outcome(outcome string) {
	c.reports = []JobReport{{Job: "go-checks", Ran: true, HasReport: true,
		Tests: []TestOutcome{{Package: "example.com/citations/a", Test: "TestA", Outcome: outcome}}}}
}

// fault is the one fault of check-a with rule, and the detail that Citations writes after the rule.
func fault(rule, detail string) CitationFaults {
	return CitationFaults{{Check: citationCheck.ID, Pos: citationCheck.Pos, Rule: rule, Detail: rule + ": " + detail}}
}

// R48: CI fails on a check whose test is not in the code at the commit, and on a check whose test
// did not run although code that the check runs changed (R8). The rows of v-citations, each run
// alone; fixture 4, "the pass at the commit before no longer counts", is a row of TestCheckState.
func TestCitations(t *testing.T) {
	t.Parallel()
	const notRun = "test-not-run"
	// models makes check-a a check of the property mutex of the model fixture, whose test the code
	// finds by its selector's shape alone (ModelSelectors), and go-checks' report hold tests.
	models := func(c *citationCase, tests ...TestOutcome) {
		c.code = RunnerCode{"go": citationCode, "models": ModelSelectors{}}
		check := citationCheck
		check.Test = &Test{Runner: "models", Selector: "fixture mutex", Job: "go-checks"}
		c.tree.Checks = []Check{check}
		c.reports[0].Tests = tests
	}
	for _, row := range []struct {
		name   string
		change func(c *citationCase)
		want   CitationFaults
	}{
		{name: "v-citations 1: the check names a test that someone renamed", change: func(c *citationCase) {
			c.test("example.com/citations/a TestRenamed", "go-checks")
		}, want: fault("test-not-in-code", "example.com/citations/a TestRenamed is not in the code at this commit")},
		// Fixtures 2 and 5 are one row: the rule reads no file, so a change that touches code the
		// check runs and one that touches none are one input.
		{name: "v-citations 2 and 5: the job skipped the test", change: func(c *citationCase) {
			c.outcome("skip")
		}, want: fault(notRun, "go-checks did not run example.com/citations/a TestA (its report shows it skipped)")},
		{name: "v-citations 3: a program check names no test", change: func(c *citationCase) {
			check := citationCheck
			check.Test = nil
			c.tree.Checks = []Check{check}
		}, want: fault("no-test", "the check names no test")},
		{name: "a program check whose runner is only spaces names no test", change: func(c *citationCase) {
			check := citationCheck
			check.Test = &Test{Runner: "   ", Selector: "example.com/citations/a TestA", Job: "go-checks"}
			c.tree.Checks = []Check{check}
		}, want: fault("no-test", "the check names no test")},
		{name: "a program check whose selector is only punctuation names no test", change: func(c *citationCase) {
			c.test("-", "go-checks")
		}, want: fault("no-test", "the check names no test")},
		{name: "v-citations 6: the selector picks two tests", change: func(c *citationCase) {
			c.test("example.com/citations/b TestB", "go-checks")
		}, want: fault("two-tests", "example.com/citations/b TestB picks 2 tests")},
		{name: "the job did not run", change: func(c *citationCase) {
			c.reports = []JobReport{{Job: "go-checks"}}
		}, want: fault(notRun, "go-checks did not run example.com/citations/a TestA (the job did not run)")},
		{name: "nothing says the job ran", change: func(c *citationCase) {
			c.reports = nil
		}, want: fault(notRun, "go-checks did not run example.com/citations/a TestA (the job did not run)")},
		{name: "the job ran and uploaded no report", change: func(c *citationCase) {
			c.reports = []JobReport{{Job: "go-checks", Ran: true}}
		}, want: fault(notRun, "go-checks did not run example.com/citations/a TestA (the job left no report)")},
		{name: "the report holds no run of the test", change: func(c *citationCase) {
			c.reports = []JobReport{{Job: "go-checks", Ran: true, HasReport: true}}
		}, want: fault(notRun, "go-checks did not run example.com/citations/a TestA (its report does not hold it)")},
		{name: "the report holds a test of another package", change: func(c *citationCase) {
			c.reports[0].Tests = []TestOutcome{{Package: "example.com/citations/b", Test: "TestA", Outcome: "pass"}}
		}, want: fault(notRun, "go-checks did not run example.com/citations/a TestA (its report does not hold it)")},
		{name: "the check names a job that the citations job does not wait for", change: func(c *citationCase) {
			c.test("example.com/citations/a TestA", "envoy-go")
		}, want: fault("job-not-awaited", `the citations job does not wait for "envoy-go", so it cannot read its report`)},
		{name: "the check names a job that the workflow does not have", change: func(c *citationCase) {
			c.test("example.com/citations/a TestA", "gone-job")
		}, want: fault("job-not-in-workflow", `no job "gone-job"`)},
		{name: "the test could not run", change: func(c *citationCase) {
			c.outcome("could_not_run")
		}, want: fault(notRun, "go-checks did not run example.com/citations/a TestA (it could not run)")},
		{name: "one leg of the job skipped the test", change: func(c *citationCase) {
			c.reports = []JobReport{
				{Job: "go-checks", Leg: "amd64", Ran: true, HasReport: true,
					Tests: []TestOutcome{{Package: "example.com/citations/a", Test: "TestA", Outcome: "pass"}}},
				{Job: "go-checks", Leg: "arm64", Ran: true, HasReport: true,
					Tests: []TestOutcome{{Package: "example.com/citations/a", Test: "TestA", Outcome: "skip"}}},
				{Job: "envoy-go", Ran: false},
			}
		}, want: fault(notRun, "go-checks (leg arm64) did not run example.com/citations/a TestA (its report shows it skipped)")},
		{name: "two legs did not run the test: the first leg in sorted order", change: func(c *citationCase) {
			c.reports = []JobReport{
				{Job: "go-checks", Leg: "linux", Ran: true},
				{Job: "go-checks", Leg: "darwin", Ran: true, HasReport: true,
					Tests: []TestOutcome{{Package: "example.com/citations/a", Test: "TestA", Outcome: "skip"}}},
			}
		}, want: fault(notRun, "go-checks (leg darwin) did not run example.com/citations/a TestA (its report shows it skipped)")},
		{name: "the code cannot be searched for the test", change: func(c *citationCase) {
			c.test("example.com/citations/gone TestA", "go-checks")
		}, want: fault("test-lookup-failed", "example.com/citations/gone TestA could not be looked up in the code at this commit (no required module provides package)")},
		{name: "the report of a models check's job holds the property of another model", change: func(c *citationCase) {
			models(c, TestOutcome{Package: ModelsPackagePrefix + "other", Test: "mutex", Outcome: "pass"})
		}, want: fault(notRun, "go-checks did not run fixture mutex (its report does not hold it)")},
		// The controls for the other direction: a test that ran leaves its check cited, whatever its
		// outcome, and a tree with no program check cites nothing.
		{name: "control: the test ran and passed", change: func(*citationCase) {}},
		{name: "control: the test ran and failed", change: func(c *citationCase) { c.outcome("fail") }},
		{name: "control: the report of a models check's job holds its property", change: func(c *citationCase) {
			models(c, TestOutcome{Package: ModelsPackagePrefix + "fixture", Test: "mutex", Outcome: "pass"})
		}},
		{name: "control: no program check", change: func(c *citationCase) {
			c.tree.Checks = []Check{checkStateProduction}
			c.reports = nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newCitationCase(t)
			row.change(c)
			if got := c.citations(); !slices.Equal(got, row.want) {
				t.Errorf("Citations =\n%+v\nwant\n%+v", got, row.want)
			}
		})
	}
}

// Citations gives one fault for each check that breaks a rule, in the order of the tree, and none
// for a sound check.
func TestCitationsGivesOneFaultForEachFaultyCheckInTheOrderOfTheTree(t *testing.T) {
	t.Parallel()
	c := newCitationCase(t)
	renamed, untested, sound := citationCheck, citationCheck, citationCheck
	renamed.ID, renamed.Test = "check-b", &Test{Runner: "go", Selector: "example.com/citations/a TestRenamed", Job: "gone-job"}
	untested.ID, untested.Test = "check-c", nil
	sound.ID = "check-d"
	c.tree.Checks = []Check{citationCheck, renamed, untested, sound}
	var got []string
	for _, f := range c.citations() {
		got = append(got, f.Check+" "+f.Rule)
	}
	if want := []string{"check-b test-not-in-code", "check-c no-test"}; !slices.Equal(got, want) {
		t.Errorf("Citations gave %q; want %q", got, want)
	}
}
