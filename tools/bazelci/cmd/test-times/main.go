// test-times writes .github/ci/test-times.json from completed, fresh CI runs (table), folds
// later runs into it (supplement), and counts the tests a set of labels reaches (reach).
// The selector uses each target's executed test time to balance its legs. A row is
// the sum of executed attempts across shards, not a pull-request percentile;
// when multiple runs measure a target, it is the largest sum. Cached attempts
// do not contribute and unmeasured targets are omitted, so the selector estimates them.
//
//	test-times table --pack-runs <ids> --artifacts <dir> [flags]
//
// Each run directory holds run.json, its bazel-bep-* artifacts, its ci-targets
// artifact (gh run download <run> -p 'bazel-bep-*' -p ci-targets -D <dir>/<run>),
// whose selection.json says which legs the run started and so must hold (a run short of one, of a
// leg's invocation or empty-part record, or of a whole result for a label of its part, is refused,
// its samples partial) and, for --ordinary-runs or --pair-runs, jobs.json. Successful legs' job
// durations determine the ordinary and pair limits at 1.5 times the longest, rounded up to five
// minutes. Their longest setup duration supplies setup_minutes.
// A missing measurement leaves the corresponding limit pending.
//
//	test-times supplement --runs <ids> --artifacts <dir> [--root <checkout>] [--out <file>]
//
// supplement folds later runs into the committed table at --out: runs of any event and any head,
// such as merge-group runs, each downloaded as for table. It counts executed attempts as table
// does, but reads a run short of a leg's evidence (a leg whose build failed or whose upload is
// missing) as giving no sample for that leg's missing labels, nor for a label it ran in part (an
// interrupted leg's, or a sharded test some of whose shards the cache served), and names the leg
// in a warning; a run that executed no test is refused. Each target a run executed gets the row of
// its largest sample across the runs; every other row keeps its earlier measurement, head, runs
// and limits stay as they were, and supplemental_heads names each run with its head.
//
//	test-times reach --labels <file> --times <test-times.json>
//
// reach reads one Bazel label a line, as bazel query --output=label writes them, and prints
// targets=<n> measured=<m> seconds=<s>: s sums the table's uncached_seconds over the labels it
// holds a row for. Then one UNMEASURED <label> line for each label it holds none for. A labels
// file with no label prints UNKNOWN and exits 2.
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
	"       test-times supplement --runs <ids> --artifacts <dir> [--root <checkout>] [--out <file>]\n" +
	"       test-times reach --labels <file> --times <test-times.json>\n"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) > 0 && args[0] == "table":
		return runTable(args[1:], stdout, stderr)
	case len(args) > 0 && args[0] == "supplement":
		return runSupplement(args[1:], stdout, stderr)
	case len(args) > 0 && args[0] == "reach":
		return runReach(args[1:], stdout, stderr)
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
