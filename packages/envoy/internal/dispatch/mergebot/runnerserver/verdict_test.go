package runnerserver

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
// or of its command line, with exit 2.
const unknownOption = "ERROR: --remote_timeoutt=120s :: Unrecognized option: --remote_timeoutt=120s"

// refusalEvent is the last build event of a command whose option on a config's line Bazel 8.9.0
// refused, after its started event.
const refusalEvent = `{"id":{"progress":{}},"progress":{"stderr":"INFO: Found applicable config definition build:remote in file /etc/operator.bazelrc: --remote_timeoutt\u003d120s\nERROR: --remote_timeoutt\u003d120s :: Unrecognized option: --remote_timeoutt\u003d120s\n"},"lastMessage":true}`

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
		{"an unknown option on a config's line, after its started event", 2, eventFile(t, startedEvent, refusalEvent),
			"INFO: Found applicable config definition build:remote in file /etc/operator.bazelrc: --remote_timeoutt=120s\n" + unknownOption, bazelOutcome{Exit: 2, Refused: "--remote_timeoutt=120s"}},
		{"an undefined config, after its started event", 2, eventFile(t, startedEvent), "ERROR: Config value 'remot' is not defined in any .rc file", bazelOutcome{Exit: 2, Refused: "--config=remot"}},
		{"a build's failure, after its started event", 1, eventFile(t, startedEvent), "ERROR: /w/BUILD.bazel:1:8: Executing genrule //:g failed: (Exit 1): bash failed: error executing Genrule command", bazelOutcome{Exit: 1, Started: true}},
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

// wrappedRunner opens a runner of arch over fx whose Bazel client is body, a script that hands the
// commands it does not answer itself to the fixture's fake Bazel, '@FAKE@'.
func wrappedRunner(t *testing.T, fx runFixture, arch, body string) *Runner {
	t.Helper()
	bazel := filepath.Join(t.TempDir(), "bazel")
	if err := testexec.WriteFile(bazel, []byte(strings.NewReplacer("@FAKE@", fx.bazel, "@REC@", fx.rec).Replace(body)), 0o755); err != nil {
		t.Fatal(err)
	}
	s := testSettings(t, fx.origin, bazel)
	s.Arch, s.Path, s.Bazelrc = arch, fx.path, filepath.Join(fx.rec, "operator.bazelrc")
	return openRunner(t, s)
}

// fakeOptionBazel reads its --bazelrc files (the operator's and the runner's own) as Bazel 8.9.0
// reads them for a command: an option it does not know on a plain line (build, common) it refuses
// with exit 2 before its build starts, writing no build event; one on a line of a config the
// command names (build:remote under --config=remote) it refuses with exit 2 after it wrote its
// started event. Every other command is the fixture's fake Bazel's.
const fakeOptionBazel = `#!/bin/sh
rcs=; cmd=; remote=; bep=
for a; do
  case "$a" in
    --bazelrc=*) [ -n "$cmd" ] || rcs="$rcs ${a#--bazelrc=}" ;;
    --build_event_json_file=*) bep=${a#*=} ;;
    --config=remote) remote=1 ;;
    --*) ;;
    *) [ -n "$cmd" ] || cmd=$a ;;
  esac
done
known() {
  case "${1%%=*}" in --remote_executor|--remote_instance_name|--remote_timeout|--test_env|--repository_cache) return 0 ;; esac
  return 1
}
for rc in $rcs; do
  while read -r scope options; do
    case "$scope" in build|common) ;; *) continue ;; esac
    for option in $options; do
      known "$option" && continue
      printf "INFO: Reading rc options for '%s' from %s:\n  Inherited '%s' options: %s\nERROR: %s :: Unrecognized option: %s\n" "$cmd" "$rc" "$scope" "$options" "$option" "$option" >&2
      exit 2
    done
  done < "$rc"
done
if [ -n "$remote" ]; then
  for rc in $rcs; do
    while read -r scope options; do
      case "$scope" in build:remote|common:remote) ;; *) continue ;; esac
      for option in $options; do
        known "$option" && continue
        mkdir -p "$(dirname "$bep")"
        printf '{"id":{"started":{}},"children":[{"progress":{}}],"started":{"uuid":"u","buildToolVersion":"8.9.0","command":"%s"}}\n{"id":{"progress":{}},"progress":{"stderr":"ERROR: %s :: Unrecognized option: %s\\n"},"lastMessage":true}\n' "$cmd" "$option" "$option" > "$bep"
        printf 'INFO: Found applicable config definition %s in file %s: %s\nERROR: %s :: Unrecognized option: %s\n' "$scope" "$rc" "$options" "$option" "$option" >&2
        exit 2
      done
    done < "$rc"
  done
fi
exec '@FAKE@' "$@"
`

// An operator's file with a flag Bazel does not know stops the run's first Bazel command, the
// selection's, before its build starts, also where Bazel wrote the command's started event: the
// run is unavailable, naming the flag, never red on the selection that command failed. The same
// file with known flags alone starts the build.
func TestAnOperatorFileWithAnUnknownFlagIsNotStarted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, line string
		verdict    runner.Verdict
		reason     string
	}{
		{"an unknown flag on a config's line", "build:remote --remote_timeoutt=120s", runner.Unavailable, "bazel_not_started:--remote_timeoutt=120s"},
		{"an unknown flag on a plain build line", "build --remote_timeoutt=120s", runner.Unavailable, "bazel_not_started:--remote_timeoutt=120s"},
		{"known flags alone", "build:remote --remote_timeout=120s", runner.Green, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newRunFixture(t)
			fx.useREAPI(t, serveREAPI(t, healthyREAPI()), tc.line)
			r := wrappedRunner(t, fx, "arm64", fakeOptionBazel)
			main := fx.origin.tip(t, "main")
			staged := fx.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
			if result := start(t, r, testRequest("operator", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != tc.verdict || result.Reason != tc.reason {
				t.Fatalf("the run is %s %q, want %s %q", result.Verdict, result.Reason, tc.verdict, tc.reason)
			}
		})
	}
}

// fakeReaderBazel is the fixture's fake Bazel whose part's test command leaves no result of
// //b:b2_test, and whose bazel-cache verdict reads the part's build events as the real reader
// does: it judges a requested label by its test summary, and reports one with no summary
// INCOMPLETE, as it then reports the run, and exits 0. Where rec/passes-unjudged exists, its
// report passes that label all the same, with no status.
const fakeReaderBazel = `#!/bin/sh
rec='@REC@'
cmd=; patterns=; bep=; requested=; prev=; reader=; last=
for a; do
  case "$a" in
    --target_pattern_file=*) patterns=${a#*=} ;;
    --build_event_json_file=*) bep=${a#*=} ;;
    --*) ;;
    *) [ -n "$cmd" ] || cmd=$a ;;
  esac
  [ "$prev" = -- ] && [ "$a" = verdict ] && reader=1
  [ "$prev" = --requested ] && requested=$a
  prev=$a; last=$a
done
if [ -z "$reader" ]; then
  '@FAKE@' "$@"; exit=$?
  if [ "$cmd" = test ] && [ -n "$patterns" ]; then
    sed -i '/"label":"\/\/b:b2_test"/d' "$bep"
  fi
  exit $exit
fi
'@FAKE@' "$@" >/dev/null || exit
outcome=PASS; complete=true; targets=; sep=
while read -r l; do
  status=$(sed -n "s|^{\"id\":{\"testSummary\":{\"label\":\"$l\"}},\"testSummary\":{\"overallStatus\":\"\([A-Z_]*\)\"}}\$|\1|p" "$last")
  if [ -n "$status" ]; then
    o=PASS; [ "$status" = PASSED ] || { o=FAIL; outcome=FAIL; }
    targets="$targets$sep{\"label\":\"$l\",\"outcome\":\"$o\",\"complete\":true,\"reasons\":[],\"status\":\"$status\"}"
  elif [ -f "$rec/passes-unjudged" ]; then
    targets="$targets$sep{\"label\":\"$l\",\"outcome\":\"PASS\",\"complete\":true,\"reasons\":[]}"
  else
    [ "$outcome" = FAIL ] || outcome=INCOMPLETE
    complete=false
    targets="$targets$sep{\"label\":\"$l\",\"outcome\":\"INCOMPLETE\",\"complete\":false,\"reasons\":[\"expected one TestSummary\"]}"
  fi
  sep=,
done < "$requested"
printf '{"outcome":"%s","complete":%s,"reasons":[],"targets":[%s]}\n' "$outcome" "$complete" "$targets"
`

// A requested label whose test left no result is never green: where the verdict reader leaves it
// unjudged, the run is red on its verdict; where the reader passes it all the same, the run's
// results still hold no result of it, and the verdict's check reads it as missing.
func TestARequestedLabelWithNoResultIsNeverGreen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		passes bool
		reason string
	}{
		{"the reader leaves it unjudged", false, "verdict"},
		{"the reader passes it", true, "missing_check:verdict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newRunFixture(t)
			if tc.passes {
				if err := os.WriteFile(filepath.Join(fx.rec, "passes-unjudged"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := wrappedRunner(t, fx, "x86_64", fakeReaderBazel)
			main := fx.origin.tip(t, "main")
			staged := fx.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
			if result := start(t, r, testRequest("reader", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != runner.Red || result.Reason != tc.reason {
				t.Fatalf("the run is %s %q, want red %q", result.Verdict, result.Reason, tc.reason)
			}
		})
	}
}
