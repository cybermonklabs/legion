package runnerserver

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/testexec"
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
		Commands: map[string]bazelOutcome{"arm64/tests": {Started: true}, "x86_64/tests": {Started: true}},
		Elapsed:  20 * time.Minute,
		Bound:    time.Hour,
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

// withCommand sets the outcome of the Bazel command key.
func withCommand(in verdictInput, key string, outcome bazelOutcome) verdictInput {
	in.Commands = maps.Clone(in.Commands)
	in.Commands[key] = outcome
	return in
}

// withExit is a started command of key that exited exit.
func withExit(in verdictInput, key string, exit int) verdictInput {
	return withCommand(in, key, bazelOutcome{Exit: exit, Started: true})
}

// withFailedTest is the green run in which //b:b_test failed: its verdict check failed.
func withFailedTest() verdictInput {
	in := withoutTarget(greenInput(), "//b:b_test", "x86_64")
	in.Evidence.Targets = append(in.Evidence.Targets, runner.TargetResult{Label: "//b:b_test", Arch: "x86_64", Status: "FAILED"})
	return withExit(withCheck(in, "verdict", runner.Failed), "x86_64/tests", 3)
}

// The build events of a command, one JSON event a line, as Bazel's --build_event_json_file
// writes them.
const (
	startedEvent       = `{"id":{"started":{}},"children":[{"progress":{}},{"buildFinished":{}}],"started":{"uuid":"3103b1be-8276-42cb-86b6-2d99a183c11b","buildToolVersion":"8.9.0","command":"test"}}`
	progressEvent      = `{"id":{"progress":{}},"progress":{"stderr":"Loading: 0 packages loaded\n"}}`
	passedEvent        = `{"id":{"testResult":{"label":"//b:b_test","run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED","executionInfo":{"strategy":"remote"}}}`
	failedEvent        = `{"id":{"testResult":{"label":"//b:b_test","run":1,"shard":1,"attempt":1}},"testResult":{"status":"FAILED","executionInfo":{"strategy":"remote"}}}`
	remoteFailureEvent = `{"id":{"testResult":{"label":"//b:b_test","run":1,"shard":1,"attempt":1}},"testResult":{"status":"REMOTE_FAILURE","executionInfo":{"strategy":"remote"}}}`
	environmentAbort   = `{"id":{"targetCompleted":{"label":"//b:b_test","configuration":{"id":"k8-fastbuild"}}},"aborted":{"reason":"REMOTE_ENVIRONMENT_FAILURE","description":"failed to create build directory"}}`
	outOfMemoryAbort   = `{"id":{"targetCompleted":{"label":"//b:b_test","configuration":{"id":"k8-fastbuild"}}},"aborted":{"reason":"OUT_OF_MEMORY","description":"ran out of memory"}}`
	interruptedAbort   = `{"id":{"targetCompleted":{"label":"//b:b_test","configuration":{"id":"k8-fastbuild"}}},"aborted":{"reason":"USER_INTERRUPTED"}}`
)

// unknownOption is Bazel's refusal of an option it does not know, the line of the operator's file
// or of its command line: exit 2, before its build starts.
const unknownOption = "ERROR: --remote_timeoutt=120s :: Unrecognized option: --remote_timeoutt=120s"

// eventFile writes events to a build event file of the test's and answers its path.
func eventFile(t *testing.T, events ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bep.json")
	data := ""
	for _, event := range events {
		data += event + "\n"
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheVerdict(t *testing.T) {
	t.Parallel()
	type verdictCase struct {
		name    string
		in      verdictInput
		verdict runner.Verdict
		reason  string
	}
	cases := []verdictCase{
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
		{"bazel test exited 7, an analysis failure", withExit(greenInput(), "arm64/tests", 7), runner.Red, "tests"},
		{"bazel test exited 48, a stale lock file", withExit(greenInput(), "x86_64/tests", 48), runner.Red, "tests"},
		{"the canary's own command exited 48 and left no result", withExit(withoutTarget(greenInput(), runner.DockerCanary, "arm64"), "arm64/ci-step", 48), runner.Red, "missing_check:ci-step"},
		{"a failed test", withFailedTest(), runner.Red, "verdict"},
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
			delete(in.Commands, "x86_64/tests")
			return in
		}(), runner.Green, ""},
		{"a test's remote failure, under exit 3", withCommand(withFailedTest(), "x86_64/tests",
			readBazelOutcome(3, eventFile(t, startedEvent, remoteFailureEvent), "")), runner.Unavailable, "bep_remote_failure"},
		{"a test's remote failure, under exit 0", withCommand(greenInput(), "x86_64/tests",
			readBazelOutcome(0, eventFile(t, startedEvent, remoteFailureEvent), "")), runner.Unavailable, "bep_remote_failure"},
		{"an abort for a remote environment failure, under exit 1", withCommand(greenInput(), "x86_64/tests",
			readBazelOutcome(1, eventFile(t, startedEvent, environmentAbort), "")), runner.Unavailable, "bep_remote_environment_failure"},
		{"an abort for out of memory, under exit 33", withCommand(greenInput(), "arm64/tests",
			readBazelOutcome(33, eventFile(t, startedEvent, outOfMemoryAbort), "")), runner.Unavailable, "bep_out_of_memory"},
		{"a failed test's events, under exit 3", withCommand(withFailedTest(), "x86_64/tests",
			readBazelOutcome(3, eventFile(t, startedEvent, failedEvent), "")), runner.Red, "verdict"},
		{"an operator file's unknown option, before the selection's build started", withCommand(withCheck(greenInput(), "selection", runner.Failed), "arm64/selection",
			readBazelOutcome(2, filepath.Join(t.TempDir(), "bep.json"), unknownOption)), runner.Unavailable, "bazel_not_started:--remote_timeoutt=120s"},
		{"a command that never started, beside a remote failure", withCommand(withCommand(greenInput(), "x86_64/tests",
			readBazelOutcome(3, eventFile(t, startedEvent, remoteFailureEvent), "")), "arm64/tests",
			readBazelOutcome(2, filepath.Join(t.TempDir(), "bep.json"), unknownOption)), runner.Unavailable, "bazel_not_started:--remote_timeoutt=120s"},
	}
	for _, exit := range []int{32, 33, 34, 36, 37, 38, 39, 45} {
		cases = append(cases, verdictCase{fmt.Sprintf("bazel test exited %d", exit), withExit(greenInput(), "x86_64/tests", exit), runner.Unavailable, fmt.Sprintf("bazel_exit_%d", exit)})
	}
	// Bazel reports a failure to upload the build events in place of the failed tests' exit 3
	// (https://github.com/bazelbuild/bazel/issues/25756).
	for _, exit := range []int{38, 45} {
		cases = append(cases, verdictCase{fmt.Sprintf("bazel test exited %d after a test failed", exit), withExit(withFailedTest(), "x86_64/tests", exit), runner.Unavailable, fmt.Sprintf("bazel_exit_%d", exit)})
	}
	for _, tc := range cases {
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

// A Bazel command's outcome reads its build events and, for a command whose build never started,
// the option or file its standard error names.
func TestReadingABazelCommandsOutcome(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "bep.json")
	// Bazelisk's own lines, as it prints them where it cannot download the Bazel the tree pins.
	unreachableDownload := "2026/12/21 12:17:43 Downloading http://127.0.0.1:1/bazel/8.9.0/bazel-8.9.0-linux-x86_64...\n" +
		"2026/12/21 12:17:59 could not download Bazel: failed to download bazel: failed to download bazel: HTTP GET http://127.0.0.1:1/bazel/8.9.0/bazel-8.9.0-linux-x86_64 failed: unable to complete 5 requests to http://127.0.0.1:1/bazel/8.9.0/bazel-8.9.0-linux-x86_64 within 30s. Most recent failure: Get \"http://127.0.0.1:1/bazel/8.9.0/bazel-8.9.0-linux-x86_64\": dial tcp 127.0.0.1:1: connect: connection refused"
	absentDownload := "2026/12/21 12:17:59 Downloading https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64...\n" +
		"2026/12/21 12:18:01 could not download Bazel: failed to download bazel: failed to download bazel: not found"
	for _, tc := range []struct {
		name   string
		exit   int
		bep    string
		stderr string
		want   bazelOutcome
	}{
		{"a build that passed", 0, eventFile(t, startedEvent, progressEvent, passedEvent), "", bazelOutcome{Exit: 0, Started: true}},
		{"a failed test", 3, eventFile(t, startedEvent, failedEvent), "ERROR: //b:b_test failed", bazelOutcome{Exit: 3, Started: true}},
		{"a test's remote failure", 3, eventFile(t, startedEvent, passedEvent, remoteFailureEvent), "", bazelOutcome{Exit: 3, Started: true, Remote: "bep_remote_failure"}},
		{"an abort for a remote environment failure", 1, eventFile(t, startedEvent, environmentAbort), "", bazelOutcome{Exit: 1, Started: true, Remote: "bep_remote_environment_failure"}},
		{"an abort for out of memory", 33, eventFile(t, startedEvent, outOfMemoryAbort), "", bazelOutcome{Exit: 33, Started: true, Remote: "bep_out_of_memory"}},
		{"the first remote failure", 33, eventFile(t, startedEvent, outOfMemoryAbort, remoteFailureEvent), "", bazelOutcome{Exit: 33, Started: true, Remote: "bep_out_of_memory"}},
		{"an abort for an interrupt", 8, eventFile(t, startedEvent, interruptedAbort), "", bazelOutcome{Exit: 8, Started: true}},
		{"a malformed event", 37, eventFile(t, startedEvent, `{"id":{"testResult":{"label":"//b:b_te`), "", bazelOutcome{Exit: 37, Started: true}},
		{"an unknown option, no build event file", 2, missing, "INFO: Reading rc options for 'test' from /etc/operator.bazelrc:\n" + unknownOption, bazelOutcome{Exit: 2, Refused: "--remote_timeoutt=120s"}},
		{"events with no started build", 2, eventFile(t, progressEvent), unknownOption, bazelOutcome{Exit: 2, Refused: "--remote_timeoutt=120s"}},
		{"an undefined config", 2, missing, "ERROR: Config value 'remot' is not defined in any .rc file", bazelOutcome{Exit: 2, Refused: "--config=remot"}},
		{"Bazel's download from an unreachable host", 1, missing, unreachableDownload, bazelOutcome{Exit: 1, Refused: "http://127.0.0.1:1/bazel/8.9.0/bazel-8.9.0-linux-x86_64"}},
		{"Bazel's download of a release the host lacks", 1, missing, absentDownload, bazelOutcome{Exit: 1, Refused: "https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64"}},
		{"any other refusal", 9, missing, "Loading:\nERROR: Another command is running (pid=42). Exiting immediately.", bazelOutcome{Exit: 9, Refused: "Another command is running (pid=42). Exiting immediately."}},
		{"no word of why", 37, missing, "", bazelOutcome{Exit: 37, Refused: "exit 37"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := readBazelOutcome(tc.exit, tc.bep, tc.stderr); got != tc.want {
				t.Fatalf("readBazelOutcome = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// fakeOptionBazel refuses, as Bazel does, an option of a --bazelrc file (the operator's, or the
// runner's own) that it does not know, before its build starts and before it writes a build event;
// files of known options start its build.
const fakeOptionBazel = `#!/bin/sh
rcs=
while [ $# -gt 0 ]; do
  case "$1" in --bazelrc=*) rcs="$rcs ${1#--bazelrc=}" ;; --*) ;; *) break ;; esac
  shift
done
shift
bep=
for a; do case "$a" in --build_event_json_file=*) bep=${a#*=} ;; esac; done
for option in $(sed 's/^[^ ]*//' $rcs); do
  case "${option%%=*}" in
    --remote_executor|--remote_instance_name|--remote_timeout|--test_env|--repository_cache) ;;
    *) echo "ERROR: $option :: Unrecognized option: $option" >&2; exit 2 ;;
  esac
done
mkdir -p "$(dirname "$bep")"
printf '{"id":{"started":{}},"started":{"uuid":"u","command":"run"}}\n' > "$bep"
`

// An operator's file with a flag Bazel does not know stops the run's first Bazel command before
// its build starts: the run is unavailable, naming the flag, not red on the selection that command
// failed; the same file with known flags alone starts the build.
func TestAnOperatorFileWithAnUnknownFlagIsNotStarted(t *testing.T) {
	t.Parallel()
	bazel := filepath.Join(t.TempDir(), "bazel")
	if err := testexec.WriteFile(bazel, []byte(fakeOptionBazel), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, line string
		started    bool
	}{
		{"an unknown flag", "build:remote --remote_timeoutt=120s", false},
		{"known flags alone", "build:remote --remote_timeout=120s", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := testSettings(t, origin{root: t.TempDir(), repo: "owner/name"}, bazel)
			data, err := os.ReadFile(s.Bazelrc)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(s.Bazelrc, append(data, []byte(tc.line+"\n")...), 0o600); err != nil {
				t.Fatal(err)
			}
			r := openRunner(t, s)
			p := newTestPass(t, r, testRequest("operator", "automation/merge-bot-run", stagingA, 1, shaA, baseA))
			if err := os.MkdirAll(p.checkout.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			bep := filepath.Join(p.temp, "selection", "bep.json")
			exit, _, detail := p.bazel(testContext(t), p.toolClient(), "selection", bep, "run", "--config=ci", "--config=remote", "//tools/bazelci/cmd/ci-executed")
			outcome := readBazelOutcome(exit, bep, detail)
			if outcome.Started != tc.started {
				t.Fatalf("the selection's command exited %d (%s) with %+v, want started %t", exit, detail, outcome, tc.started)
			}
			if tc.started {
				return
			}
			for _, id := range []string{"route", "base", "downloader"} {
				p.record(id, runner.Passed, "")
			}
			p.record("selection", runner.Failed, fmt.Sprintf("bazel run //tools/bazelci/cmd/ci-executed exited %d: %s", exit, detail))
			verdict, reason := verdictOf(verdictInput{Arches: []string{r.s.Arch}, Evidence: runner.RunnerEvidence{Checks: p.checks}, Commands: map[string]bazelOutcome{r.s.Arch + "/selection": outcome}, Bound: time.Hour})
			if verdict != runner.Unavailable || reason != "bazel_not_started:--remote_timeoutt=120s" {
				t.Fatalf("the run is %s %q, want unavailable bazel_not_started:--remote_timeoutt=120s", verdict, reason)
			}
		})
	}
}
