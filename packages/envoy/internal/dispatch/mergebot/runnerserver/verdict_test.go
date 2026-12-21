package runnerserver

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// greenInput is a run on both architectures in which every owed check passed: a docker leg on
// arm64, a host leg on x86_64 and a browser leg, each requested label PASSED on its architecture,
// the canary on arm64 and the Postgres contract on both host architectures.
func greenInput() verdictInput {
	checks := map[string]runner.Outcome{}
	for _, id := range []string{"route", "base", "downloader", "selection", "validate", "service", "tests", "evidence", "verdict", "graph-checks", "browser-rows"} {
		checks[id] = runner.Passed
	}
	return verdictInput{
		Arches: []string{"arm64", "x86_64"},
		Evidence: runner.RunnerEvidence{
			Selection: runner.Selection{Complete: true, Route: "group", Legs: map[string]map[string]runner.SelectedLeg{
				"test-arm64":   {"1": {Labels: []string{"//a:a_test"}, Docker: true}},
				"test-x86_64":  {"1": {Labels: []string{"//b:b_test"}}},
				"test-browser": {"1": {Labels: []string{"//c:c_test"}}},
			}},
			Checks: checks,
			Targets: []runner.TargetResult{
				{Label: "//a:a_test", Arch: "arm64", Status: "PASSED"},
				{Label: "//b:b_test", Arch: "x86_64", Status: "PASSED"},
				{Label: "//c:c_test", Arch: "x86_64", Status: "PASSED"},
				{Label: runner.DockerCanary, Arch: "arm64", Status: "PASSED"},
				{Label: runner.PostgresContract, Arch: "arm64", Status: "PASSED"},
				{Label: runner.PostgresContract, Arch: "x86_64", Status: "PASSED"},
			},
		},
		ExitCodes: map[string]int{"arm64/tests": 0, "x86_64/tests": 0},
		Elapsed:   20 * time.Minute,
		Bound:     time.Hour,
	}
}

func withoutTarget(in verdictInput, label, arch string) verdictInput {
	in.Evidence.Targets = slices.DeleteFunc(slices.Clone(in.Evidence.Targets), func(t runner.TargetResult) bool { return t.Label == label && t.Arch == arch })
	return in
}

func withCheck(in verdictInput, id string, outcome runner.Outcome) verdictInput {
	in.Evidence.Checks = maps.Clone(in.Evidence.Checks)
	if outcome == "" {
		delete(in.Evidence.Checks, id)
	} else {
		in.Evidence.Checks[id] = outcome
	}
	return in
}

func withExit(in verdictInput, key string, exit int) verdictInput {
	in.ExitCodes = maps.Clone(in.ExitCodes)
	in.ExitCodes[key] = exit
	return in
}

func TestTheVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		in      verdictInput
		verdict runner.Verdict
		reason  string
	}{
		{"every owed check passed, exit 0, PASS and complete on both architectures", greenInput(), runner.Green, ""},
		{"one requested label unjudged", withCheck(withoutTarget(greenInput(), "//b:b_test", "x86_64"), "verdict", runner.Failed), runner.Red, "verdict"},
		{"the canary's row absent while the selection holds a docker test", withoutTarget(greenInput(), runner.DockerCanary, "arm64"), runner.Red, "missing_check:ci-step"},
		{"the canary failed", func() verdictInput {
			in := withoutTarget(greenInput(), runner.DockerCanary, "arm64")
			in.Evidence.Targets = append(in.Evidence.Targets, runner.TargetResult{Label: runner.DockerCanary, Arch: "arm64", Status: "FAILED"})
			return in
		}(), runner.Red, "ci-step"},
		{"the graph checks failed", withCheck(greenInput(), "graph-checks", runner.Failed), runner.Red, "graph-checks"},
		{"the browser rows absent while the selection holds a browser test", withCheck(greenInput(), "browser-rows", ""), runner.Red, "missing_check:browser-rows"},
		{"the browser rows not owed where no browser test is selected", func() verdictInput {
			in := withCheck(withoutTarget(greenInput(), "//c:c_test", "x86_64"), "browser-rows", runner.NotOwed)
			in.Evidence.Selection.Legs = maps.Clone(in.Evidence.Selection.Legs)
			in.Evidence.Selection.Legs["test-browser"] = map[string]runner.SelectedLeg{"1": {}}
			return in
		}(), runner.Green, ""},
		{"the Postgres contract absent where a host leg has work", withoutTarget(greenInput(), runner.PostgresContract, "x86_64"), runner.Red, "missing_check:service-settings"},
		{"a test left out by the exclude tags", func() verdictInput {
			in := greenInput()
			in.Evidence.ExcludedTags = []string{"external"}
			return in
		}(), runner.Red, "missing_check:prepare"},
		{"bazel test exited 3", withExit(greenInput(), "x86_64/tests", 3), runner.Red, "tests"},
		{"bazel test exited 1", withExit(greenInput(), "arm64/tests", 1), runner.Red, "tests"},
		{"bazel test exited 34", withExit(greenInput(), "arm64/tests", 34), runner.Unavailable, "bazel_exit_34"},
		{"bazel test exited 36", withExit(greenInput(), "x86_64/tests", 36), runner.Unavailable, "bazel_exit_36"},
		{"bazel test exited 37", withExit(greenInput(), "x86_64/tests", 37), runner.Unavailable, "bazel_exit_37"},
		{"a selection command exited 37", withExit(greenInput(), "arm64/selection", 37), runner.Unavailable, "bazel_exit_37"},
		{"61 minutes against a bound of 60", func() verdictInput {
			in := greenInput()
			in.Elapsed = 61 * time.Minute
			return in
		}(), runner.Unavailable, "run_bound"},
		{"a reason of the runner's own", func() verdictInput {
			in := greenInput()
			in.Unavailable = "runner_lost"
			return in
		}(), runner.Unavailable, "runner_lost"},
		{"a failure and then a fault of Bazel's", withExit(withCheck(greenInput(), "verdict", runner.Failed), "arm64/tests", 34), runner.Unavailable, "bazel_exit_34"},
		{"one architecture judges its own classes alone", func() verdictInput {
			in := greenInput()
			in.Arches = []string{"arm64"}
			in.Evidence.Checks = maps.Clone(in.Evidence.Checks)
			in.Evidence.Checks["browser-rows"] = runner.NotOwed
			in.Evidence.Targets = slices.DeleteFunc(slices.Clone(in.Evidence.Targets), func(t runner.TargetResult) bool { return t.Arch == "x86_64" })
			delete(in.ExitCodes, "x86_64/tests")
			return in
		}(), runner.Green, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			verdict, reason := verdictOf(tc.in)
			if verdict != tc.verdict || reason != tc.reason {
				t.Fatalf("verdictOf = %s %q, want %s %q", verdict, reason, tc.verdict, tc.reason)
			}
		})
	}
}

// A check that no result shows is never green: each owed check removed from the green run's
// record leaves it red, naming the check, except the checks the run reads from its targets and
// its own judgment.
func TestEveryRecordedCheckIsOwed(t *testing.T) {
	t.Parallel()
	for _, id := range slices.Sorted(maps.Keys(greenInput().Evidence.Checks)) {
		verdict, reason := verdictOf(withCheck(greenInput(), id, ""))
		if verdict != runner.Red || reason != "missing_check:"+id {
			t.Errorf("without a record of %s: verdictOf = %s %q, want red missing_check:%s", id, verdict, reason, id)
		}
	}
}
