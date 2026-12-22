package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// nativeBuildFailure is the captured failing test's events rewritten, synthetically, to the shape
// Bazel 8.9.0 writes for a target whose build failed (bep's TestCompletedCarriesTheFailureDetailAndStderr
// holds the two events it wrote for one): the test's results and summary are gone, its
// TargetCompleted fails with a failure detail of category spawn and the code given and announces
// the failed action as its root cause, whose ActionExecuted, posted just before it, names its
// stderr at stderrURI, and the build ends with exit 1, BUILD_FAILURE. A NON_ZERO_EXIT detail
// carries the spawn's exit 1, as Bazel's does for an action that exited 1.
func nativeBuildFailure(t *testing.T, code, stderrURI string) []byte {
	t.Helper()
	exit := 0
	if code == "NON_ZERO_EXIT" {
		exit = 1
	}
	return nativeBuildFailureExit(t, code, exit, stderrURI)
}

// nativeBuildFailureExit is nativeBuildFailure whose failure detail carries the spawn exit given,
// none where it is 0: 137 is the shape Bazel 8.9.0 wrote for a spawn a SIGKILL ended (bep's
// capturedKilledTarget).
func nativeBuildFailureExit(t *testing.T, code string, exit int, stderrURI string) []byte {
	t.Helper()
	const label = "//:fail_test"
	var out bytes.Buffer
	encode := func(e map[string]any) {
		if err := json.NewEncoder(&out).Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	for _, line := range bytes.Split(nativeFixture(t, "failure"), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		if nativeID(e, "testResult") != nil || nativeID(e, "testSummary") != nil {
			continue
		}
		if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == label {
			action := map[string]any{"primaryOutput": "bazel-out/k8-fastbuild/bin/fail_test.o", "label": label, "configuration": id["configuration"]}
			spawn := map[string]any{"code": code}
			if exit != 0 {
				spawn["spawnExitCode"] = exit
			}
			detail := map[string]any{"message": "compile failed: error executing Compile command (from target //:fail_test)", "spawn": spawn}
			encode(map[string]any{"id": map[string]any{"actionCompleted": action}, "action": map[string]any{
				"exitCode": 1, "type": "Compile", "label": label, "stderr": map[string]any{"name": "stderr", "uri": stderrURI}, "failureDetail": detail}})
			e["children"] = []any{map[string]any{"actionCompleted": action}}
			e["completed"] = map[string]any{"failureDetail": detail}
		}
		if nativeID(e, "buildFinished") != nil {
			e["finished"].(map[string]any)["exitCode"] = map[string]any{"code": 1, "name": "BUILD_FAILURE"}
		}
		encode(e)
	}
	return out.Bytes()
}

// Bazel ends a run in which every target it asked for ran to a result with exit 0, 1 (a build
// failure) or 3 (a test failure). Any other exit, such as 34 (remote), 36 (local environment), 39
// (remote cache eviction), 37 (internal error) or 8 (interrupted), says the run did not, so the
// verdict is incomplete even where a target failed, and stays a failure. It names that exit as
// infrastructure_exit, which failed-targets carries into the file, so the merge bot reads the
// run's cause as unknown and no member leaves on it; an exit of 0, 1 or 3 names none.
func TestVerdictIsIncompleteForAnExitOtherThanZeroOneOrThree(t *testing.T) {
	t.Parallel()
	const label = "//:fail_test"
	exit := func(data []byte, code int, name string) []byte {
		return alterNative(t, data, func(e map[string]any) bool {
			if nativeID(e, "buildFinished") != nil {
				e["finished"].(map[string]any)["exitCode"] = map[string]any{"code": code, "name": name}
			}
			return true
		})
	}
	failedTest, failedBuild := nativeFixture(t, "failure"), nativeBuildFailure(t, "NON_ZERO_EXIT", "file:///nowhere/stderr-1")
	fail, failOpen := nativeWant{nativeFail, true}, nativeWant{nativeFail, false}
	labels, failed := []string{label}, map[string]nativeWant{label: fail}
	cases := []nativeCase{
		{name: "a pass that exits 0 is complete", data: nativeFixture(t, "cold"), labels: []string{"//:pass_test"}, want: nativeWant{nativePass, true}},
		{name: "a failed test that exits 3 is complete", data: failedTest, labels: labels, want: fail},
		{name: "a failed build that exits 1 is complete", data: failedBuild, labels: labels, want: fail},
	}
	// infrastructureExit is the infrastructure_exit each case's verdict names, by its name.
	infrastructureExit := map[string]int32{}
	for _, e := range []struct {
		code int32
		name string
	}{{34, "REMOTE_ERROR"}, {36, "LOCAL_ENVIRONMENTAL_ERROR"}, {39, "REMOTE_CACHE_EVICTED"}, {37, "BLAZE_INTERNAL_ERROR"}, {8, "INTERRUPTED"}} {
		reason := fmt.Sprintf("BuildFinished exit %d (%s)", e.code, e.name)
		test, build := fmt.Sprintf("a failed test that exits %d", e.code), fmt.Sprintf("a failed build that exits %d", e.code)
		infrastructureExit[test], infrastructureExit[build] = e.code, e.code
		cases = append(cases,
			nativeCase{name: test, data: exit(failedTest, int(e.code), e.name), labels: labels, want: failOpen, targets: failed, reason: reason},
			nativeCase{name: build, data: exit(failedBuild, int(e.code), e.name), labels: labels, want: failOpen, targets: failed, reason: reason})
	}
	requireNativeCases(t, cases)
	for _, tc := range cases {
		s, err := bep.ReadPrefix(bytes.NewReader(tc.data))
		if got := nativeVerdicts(s, err, tc.labels, "test").InfrastructureExit; got != infrastructureExit[tc.name] {
			t.Errorf("%s: infrastructure_exit %d, want %d", tc.name, got, infrastructureExit[tc.name])
		}
	}
}

// The verdict names each target whose own build failed with its failure class, the category and
// code of Bazel's failure detail, and its log line: the first line that holds text of the failing
// action's stderr, cut to failureLogLimit bytes, read where the build events name it or, with
// --action-logs, from that directory by the file's base name. A failure whose stderr cannot be read
// has no log line, and a failed test has no failure.
func TestVerdictNamesABuildFailuresClassAndLogLine(t *testing.T) {
	t.Parallel()
	dir, kept := t.TempDir(), t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stderr := filepath.Join(dir, "stderr-7")
	write(stderr, "\n  \npkg/a.go:3:2: undefined: b\ncompilepkg: error running subcommand\n")
	write(filepath.Join(kept, "stderr-7"), "kept/a.go:1:1: syntax error\n")
	long := filepath.Join(dir, "stderr-8")
	write(long, strings.Repeat("é", failureLogLimit)+"\n")
	verdict := func(t *testing.T, data []byte, args ...string) nativeReport {
		t.Helper()
		work := t.TempDir()
		bepPath, labels := filepath.Join(work, "bep.json"), filepath.Join(work, "requested.txt")
		write(bepPath, string(data))
		write(labels, "//:fail_test\n")
		var out, errs bytes.Buffer
		status := execute(context.Background(), append(append([]string{"verdict", "--requested", labels}, args...), bepPath), &out, &errs)
		var got nativeReport
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || status != 0 || errs.Len() != 0 || len(got.Targets) != 1 {
			t.Fatalf("exit %d, stdout %q, stderr %q: %v", status, out.String(), errs.String(), err)
		}
		return got
	}
	for _, tc := range []struct {
		name, code, uri string
		exit            int
		args            []string
		want            nativeFailure
	}{
		{"read where the build events name it", "NON_ZERO_EXIT", "file://" + stderr, 1, nil, nativeFailure{Class: "spawn.NON_ZERO_EXIT", Log: "pkg/a.go:3:2: undefined: b", Exit: 1}},
		{"read from the kept copies", "NON_ZERO_EXIT", "file:///gone/stderr-7", 1, []string{"--action-logs", kept}, nativeFailure{Class: "spawn.NON_ZERO_EXIT", Log: "kept/a.go:1:1: syntax error", Exit: 1}},
		{"an infrastructure failure", "REMOTE_CACHE_EVICTED", "file://" + stderr, 0, nil, nativeFailure{Class: "spawn.REMOTE_CACHE_EVICTED", Log: "pkg/a.go:3:2: undefined: b"}},
		{"a spawn a signal killed", "NON_ZERO_EXIT", "file://" + stderr, 137, nil, nativeFailure{Class: "spawn.NON_ZERO_EXIT", Log: "pkg/a.go:3:2: undefined: b", Exit: 137}},
		{"a stderr that is gone", "NON_ZERO_EXIT", "file:///gone/stderr-7", 1, nil, nativeFailure{Class: "spawn.NON_ZERO_EXIT", Exit: 1}},
		{"a stderr that is no local file", "NON_ZERO_EXIT", "bytestream://cache/blobs/abc/1", 1, nil, nativeFailure{Class: "spawn.NON_ZERO_EXIT", Exit: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := verdict(t, nativeBuildFailureExit(t, tc.code, tc.exit, tc.uri), tc.args...).Targets[0]
			if target.Status != "FAILED_TO_BUILD" || target.Failure == nil || *target.Failure != tc.want {
				t.Fatalf("target %s %s failure %+v, want FAILED_TO_BUILD with %+v", target.Label, target.Status, target.Failure, tc.want)
			}
		})
	}
	t.Run("a long line", func(t *testing.T) {
		t.Parallel()
		f := verdict(t, nativeBuildFailure(t, "NON_ZERO_EXIT", "file://"+long)).Targets[0].Failure
		if f == nil || len(f.Log) > failureLogLimit || len(f.Log) < failureLogLimit-1 || !utf8.ValidString(f.Log) || !strings.HasPrefix(f.Log, "éé") {
			t.Fatalf("failure %+v, want the line cut whole runes within %d bytes", f, failureLogLimit)
		}
	})
	t.Run("a failed test", func(t *testing.T) {
		t.Parallel()
		if target := verdict(t, nativeFixture(t, "failure")).Targets[0]; target.Failure != nil {
			t.Fatalf("the failed test %s names a build failure %+v", target.Label, target.Failure)
		}
	})
}
