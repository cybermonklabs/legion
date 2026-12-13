// test-times writes .github/ci/test-times.json, the committed times table of the CI `targets` job:
// it packs each test job's class population into the job's legs by each target's packing time,
// marks slow each target that runs in merge groups rather than pull requests, with the evidence it
// was read from, and takes each leg's time limit from its family's measured limit.
//
//	test-times table --pack-runs <ids> --pr-runs <ids> --base <start head> --artifacts <dir> [flags]
//
// It reads runs whose files are already downloaded, one directory per run under --artifacts:
//
//	<dir>/<run id>/run.json   the run, as GET /repos/{owner}/{repo}/actions/runs/{run id} answers
//	<dir>/<run id>/jobs.json  its jobs, as GET .../actions/runs/{run id}/jobs answers (gh api
//	                          --paginate pages, one after another); read for --pr-runs,
//	                          --lint-pr-runs, --ordinary-runs and --pair-runs
//	<dir>/<run id>/<artifact>/... its bazel-bep-* artifacts (gh run download -p 'bazel-bep-*'), each
//	                          bep.json under them a Bazel build-event stream
//
// Each row of the table is a test target, with three parts that never stand in for each other:
//
//   - Packing (pack_s, pack_runs): the target's executed seconds in the --pack-runs, the fresh
//     named-job dispatches at the candidate head: the sum over its shards of each shard's executed
//     attempts, the load it puts on its leg; the largest where several pack runs executed it. A
//     result a cache served is no time. Every target a pack run reached must have executed there.
//   - Placement (placement, pr_p90_s, pr_samples, pr_runs, pr_heads, pr_profiles, pr_since,
//     owners), the evidence a hold rests on. A target with executed pull-request samples takes the
//     nearest-rank 90th percentile of them, one sample a run (its longest shard, attempts summed),
//     with placement "pull_request". The samples are the --pr-runs, pull-request runs of main's
//     history; for lint's check targets only (the targets every pre-cut owner of which is the lint
//     caller) also the --lint-pr-runs, the cut's own draft pull-request runs at three heads or more,
//     and a lint check target those runs place needs samples at three heads. A p90 takes a sample
//     only from a test leg's artifact (bazel-bep-<job>-<leg>) whose job concluded success or
//     failure, never cancelled, skipped, timed_out, neutral or action_required, and ran its job's
//     current form: the job's definition, its block of ci.yaml with anchors resolved and
//     .github/scripts/ci-leg.sh, read at the run's head with git show, equals the definition at the
//     table's head, the head the pack runs measured. pr_since is the first head of that form the
//     p90 read from. A target with no such sample keeps the placement its work had before the cut:
//     placement "pre-cut". Its owners are the entries of the start head's configured plan
//     (bazel-shards plan, scheduled, over the whole catalog) that hold it, or, for a target the cut
//     adds, the entries --replaces names for it. An owner is held where the start head's
//     .github/ci/pull-request-held-back.json holds its caller, its job or its leg, where ci.yaml's
//     job of its caller refuses pull_request in its `if:`, or where its own job's `if:` in its
//     workflow does; an owner of the dispatch-two-builds or the worker-image caller never is,
//     since their merge-group run is a placement their targets keep through the tag
//     merge-group-placement, not a hold. A held owner names its hold as that list names the held
//     work: <caller>, <caller>/<job> or <caller>/<job>/<leg>. A pre-cut target every owner of
//     which was held carries, in the first table, the reading its holds were read at before the
//     hold: pr_p90_s, the pull-request p90 in seconds, pr_runs, the runs it was read from, and
//     pr_samples, of its owners' holds the one with the least p90, copied as it was read; nothing
//     here measures it. The readings come from --pre-hold-readings, a JSON object {"<hold>":
//     {"p90_s", "runs", "samples"}}. Where the start head's list carries a hold's reading in
//     seconds (its form with a number in place of null, and an object of numbers by leg in place
//     of a list of legs), that is the hold's p90: the file gives its runs and samples, and a p90_s
//     of the file that differs refuses by name. A hold with no reading and runs, or with a reading
//     of 600 s or less, is not carried over, and a standing hold is carried over only to a target
//     whose own pack_s is above 600 s, since R4 holds a test and not the job it came from: the
//     other targets run on pull requests, and the command prints
//     `test-times: carried hold <hold> left unheld (<why>): <targets>` for them.
//   - The measured slow placement (slow): a target runs in merge groups rather than pull
//     requests, independently of fix issues, and nothing expires it. Every table marks slow a
//     target whose pull-request p90 is above 600 s; the first table, written with no previous one,
//     also marks a pre-cut target every owner of which was kept off pull requests, whose owners'
//     reading from before then is above 600 s and whose own pack_s is above 600 s. A later table
//     keeps each slow row of the previous one (--previous, or the table the checkout holds), with
//     the placement fields it was read from, since a slow target runs on no pull request and so
//     gets no new sample. Only a change to the table makes a slow target run on pull requests
//     again: that change brings readings at or under 600 s, sets its slow to false and takes its
//     BUILD tag off together. A slow target that no pack run executed refuses the table by name.
//
// The limits of each test job family (test-arm64, test-x86_64, test-browser) are 1.5 times the
// largest measured leg of the family, from its job's start to its end (setup included, pickup
// excluded), rounded up to 5 minutes: ordinary_minutes from the --ordinary-runs (the named-job
// dispatches at the candidate head with fresh: false), pair_minutes from the --pair-runs (the
// scheduled pair's rehearsal, or the pack runs' uncached pass of the whole population, which
// bounds a cached ordinary pass plus an uncached subset). setup_minutes is the largest time a
// leg of the family spent outside its ordinary Bazel test step, rounded up to a minute. A limit
// is a maximum, not a p90, and reads the legs that concluded success alone. A limit with no
// measurement is null, which `targets` reads as pending.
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

const usage = "usage: test-times table --pack-runs <ids> --pr-runs <ids> --base <start head> --artifacts <dir> [flags]\n"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, deps{})) }

func run(args []string, stdout, stderr io.Writer, d deps) int {
	if len(args) == 0 || args[0] != "table" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	return runTable(args[1:], stdout, stderr, d)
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
