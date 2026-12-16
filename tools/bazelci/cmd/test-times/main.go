// test-times writes the test-times artifact, which ci.yaml's targets job packs its legs by, from
// completed runs of CI, which may each test a different head. Group runs are its merge-group runs,
// the train's workflow_dispatch runs and the scheduled runs of main; fresh runs are full named-job
// dispatches, whose legs ran every test. A run's sample of a target is the sum of its executed
// attempts across shards, the largest such sum among the run's streams; cached attempts do not
// contribute, and in a run that did not conclude success only a target whose own summary in the
// stream passed (PASSED or FLAKY) gives a sample. A target's samples are its group-run samples
// where there are 3 or more; otherwise its fresh-run samples join them, since the cache answers
// many tests in every merge group. A row is the median of the target's samples, not the largest: a
// sample more than 1.5 times above or below the median of all of them is named on stderr and left
// out, so one slow runner does not set the row; where no sample is within 1.5 times of the median,
// all are kept and the row is named.
// A row's lead is the median, over the kept group runs, of the seconds from the stream's
// BuildStarted to the target's earliest executed attempt, which Bazel stamps when the test's inputs
// are built and it is queued; a test cannot start in a leg before then. A fresh run gives no lead:
// its legs hold hundreds of uncached tests, so an attempt there also waits for an action slot. An
// exclusive or exclusive-if-local test has no lead: Bazel runs it after every other test and all
// build work. A row from fewer than 3 kept runs is still written and named on stderr. Unmeasured
// targets get no row, so the selector estimates them.
//
//	test-times table --group-runs <ids> [--fresh-runs <ids>] --artifacts <dir> --out <file> [flags]
//
// Each run directory holds run.json, its bazel-bep-* artifacts and, for
// --ordinary-runs or --pair-runs, jobs.json. Successful legs' job durations
// determine the ordinary and pair limits at 1.5 times the longest, rounded up
// to five minutes. Their longest setup duration supplies setup_minutes.
// A missing measurement leaves the corresponding limit pending.
//
// --out is rewritten in place. A test the runs executed adds their samples to its earlier row's
// and keeps its 5 newest by run, whatever order the runs were read in, and its row is their median
// by the rule above; an earlier row the runs did not execute is kept with its own runs and samples,
// since the cache answered it in every run and it has not changed, and with --population an earlier
// row whose test the population does not hold is dropped. A family's limits the runs do not bound
// keep their earlier value and runs the same way. A field the writer does not write refuses the
// rewrite rather than being dropped.
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

const usage = "usage: test-times table --group-runs <ids> [--fresh-runs <ids>] --artifacts <dir> --out <file> [flags]\n"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "table" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	return runTable(args[1:], stdout, stderr)
}

// fromWorkingDirectory resolves a path the user gave against the directory `bazel run` was started
// in, or the working directory.
func fromWorkingDirectory(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	if dir := os.Getenv("BUILD_WORKING_DIRECTORY"); dir != "" {
		return filepath.Join(dir, path)
	}
	return path
}

var runID = regexp.MustCompile(`^[1-9][0-9]*$`)

// runIDs is a flag of run ids, separated by commas or spaces, and repeatable.
type runIDs []string

func (r *runIDs) String() string { return strings.Join(*r, ",") }

func (r *runIDs) Set(value string) error {
	for _, field := range strings.FieldsFunc(value, func(c rune) bool { return c == ',' || unicode.IsSpace(c) }) {
		if !runID.MatchString(field) {
			return fmt.Errorf("%q is not a run id", field)
		}
		*r = append(*r, field)
	}
	return nil
}
