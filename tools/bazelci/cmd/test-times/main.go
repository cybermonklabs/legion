// test-times writes .github/ci/test-times.json from completed, fresh CI runs.
// The selector uses each target's executed test time to balance its legs. A row is
// the sum of executed attempts across shards, not a pull-request percentile;
// when multiple runs measure a target, it is the largest sum. Cached attempts
// do not contribute and unmeasured targets are omitted, so the selector estimates them.
//
//	test-times table --pack-runs <ids> --artifacts <dir> [flags]
//	test-times update --runs <ids> --artifacts <dir> [flags]
//
// Each run directory holds run.json, its bazel-bep-* artifacts, its ci-targets
// artifact (gh run download <run> -p 'bazel-bep-*' -p ci-targets -D <dir>/<run>),
// whose selection.json says which legs the run started and so must hold (a run short of one, or of
// a leg's invocation or empty-part record, is refused, its samples partial) and,
// for --ordinary-runs or --pair-runs, jobs.json. Successful legs' job durations
// determine the ordinary and pair limits at 1.5 times the longest, rounded up
// to five minutes. Their longest setup duration supplies setup_minutes.
// A missing measurement leaves the corresponding limit pending.
//
// update refreshes the rows of the existing table from passed merge-group runs at any heads: a
// target's measurement is the nearest-rank 90th percentile of its per-run sums (--percentile), and
// a row whose seconds differ from it by more than a quarter of the row's own seconds (--tolerance),
// or a target with no row, takes it, each run a new row names going into supplemental_heads with
// its head (runUpdate).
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

const usage = "usage: test-times table --pack-runs <ids> --artifacts <dir> [flags]\n" +
	"       test-times update --runs <ids> --artifacts <dir> [flags]\n"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "table":
			return runTable(args[1:], stdout, stderr)
		case "update":
			return runUpdate(args[1:], stdout, stderr)
		}
	}
	fmt.Fprint(stderr, usage)
	return 2
}

// defaultRoot is the checkout `bazel run` was started in, or the working directory.
func defaultRoot() string {
	if root := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); root != "" {
		return root
	}
	root, _ := os.Getwd()
	return root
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
