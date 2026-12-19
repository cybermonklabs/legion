package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// playwrightReport is the reference name of a browser target's Playwright JSON report in its
// TestResult: the target writes it as playwright-report.json at the top of its undeclared outputs
// ($TEST_UNDECLARED_OUTPUTS_DIR), which the build events name test.outputs/<path>, as
// tools/bazelci/testdata/capture-ws's reports_test and browser_retry_test do. A browser target's
// Playwright configuration retries a failed row once on CI inside the one Bazel action
// (packages/dispatch/e2e/playwright.config.ts, retries), so the target exits 0 and Bazel records a
// pass: the report is where the retry shows.
const playwrightReport = "test.outputs/playwright-report.json"

// The parts of Playwright's JSON reporter's output (--reporter=json) that ran and cases read:
// suites hold suites and specs, a spec's tests hold, one for each project, the results of each
// try, retries included.
type pwSuite struct {
	Title  string    `json:"title"`
	Suites []pwSuite `json:"suites"`
	Specs  []pwSpec  `json:"specs"`
}

type pwSpec struct {
	Title string   `json:"title"`
	File  string   `json:"file"`
	Tests []pwTest `json:"tests"`
}

type pwTest struct {
	ProjectName string     `json:"projectName"`
	Results     []pwResult `json:"results"`
}

type pwResult struct {
	Status string `json:"status"`
	Retry  int    `json:"retry"`
}

// pwCase is one row of a Playwright report: a spec in one project, with the result of each try.
type pwCase struct {
	project string
	file    string
	// titles are the titles of the suites that hold the row, its file's suite first, and then its
	// spec's title.
	titles []string
	// repeat is the row's repetition under --repeat-each, 0 for the first: the report writes each
	// repetition as another entry of the spec's tests with the same project, in order, and names
	// no index.
	repeat  int
	results []pwResult
}

// pwReport is what a Playwright JSON report holds that ran and cases read: its rows in the
// report's order, and the first line of each top-level error, an error of the run outside every
// row (global setup, a configuration that failed to load).
type pwReport struct {
	cases  []pwCase
	errors []string
}

// playwrightCases reads a Playwright JSON report.
func playwrightCases(report []byte) (pwReport, error) {
	var r struct {
		Suites []pwSuite `json:"suites"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(report, &r); err != nil {
		return pwReport{}, fmt.Errorf("the Playwright report is no JSON report: %w", err)
	}
	if r.Suites == nil {
		return pwReport{}, fmt.Errorf("the Playwright report holds no suites")
	}
	var out pwReport
	for _, e := range r.Errors {
		first, _, _ := strings.Cut(e.Message, "\n")
		out.errors = append(out.errors, first)
	}
	var walk func(titles []string, s pwSuite)
	walk = func(titles []string, s pwSuite) {
		titles = append(titles, s.Title)
		for _, spec := range s.Specs {
			repeats := map[string]int{}
			for _, test := range spec.Tests {
				out.cases = append(out.cases, pwCase{
					project: test.ProjectName,
					file:    spec.File,
					titles:  slices.Concat(titles, []string{spec.Title}),
					repeat:  repeats[test.ProjectName],
					results: test.Results,
				})
				repeats[test.ProjectName]++
			}
		}
		for _, child := range s.Suites {
			walk(titles, child)
		}
	}
	for _, s := range r.Suites {
		walk(nil, s)
	}
	return out, nil
}

// retried names the row's first try that neither passed nor was skipped, as "failed on try 1",
// or answers "" where each try passed or was skipped.
func (c pwCase) retried() string {
	for _, res := range c.results {
		if res.Status != "passed" && res.Status != "skipped" {
			return fmt.Sprintf("%s on try %d", res.Status, res.Retry+1)
		}
	}
	return ""
}

// retriedRows reads a Playwright JSON report and names each row whose results hold a try that
// neither passed nor was skipped: a row that failed (or timed out, or was interrupted) on a try,
// whatever its last try did. A target whose report names one failed for its digest.
func retriedRows(report []byte) ([]string, error) {
	read, err := playwrightCases(report)
	if err != nil {
		return nil, err
	}
	var rows []string
	for _, c := range read.cases {
		if try := c.retried(); try != "" {
			rows = append(rows, fmt.Sprintf("%s (%s)", strings.Join(c.titles, " > "), try))
		}
	}
	return rows, nil
}
