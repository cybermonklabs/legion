package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

func nativeFixture(t *testing.T, shape string) []byte {
	t.Helper()
	data, err := os.ReadFile(testdata("bazel", shape, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// alterNative creates synthetic protocol edges from captured events. Returning false omits
// an event. Unchanged fixture tests below use the captured bytes without this rewrite.
func alterNative(t *testing.T, data []byte, edit func(map[string]any) bool) []byte {
	t.Helper()
	var out bytes.Buffer
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		if edit(e) {
			if err := json.NewEncoder(&out).Encode(e); err != nil {
				t.Fatal(err)
			}
		}
	}
	return out.Bytes()
}

func nativeID(e map[string]any, kind string) map[string]any {
	id, _ := e["id"].(map[string]any)[kind].(map[string]any)
	return id
}

// nativeFailurePrefix cuts actual captured bytes during the event after the failed attempt.
func nativeFailurePrefix(t *testing.T, data []byte) []byte {
	t.Helper()
	s, err := bep.Read(bytes.NewReader(data))
	if err != nil || len(s.TestResults) == 0 {
		t.Fatalf("fixture has no test result: %v", err)
	}
	lines := bytes.SplitAfter(data, []byte("\n"))
	n := s.TestResults[0].Event + 1
	prefix := bytes.Join(lines[:n], nil)
	return append(prefix, lines[n][:len(lines[n])/2]...)
}

func TestNativeVerdictsPreserveFailuresAndMissingResults(t *testing.T) {
	t.Parallel()
	cold := nativeFixture(t, "cold")
	failure := nativeFixture(t, "failure")
	sharded := nativeFixture(t, "sharded")
	passLabel, failLabel := "//:pass_test", "//:fail_test"
	// All mutations below are synthetic protocol edges, not additional captured invocations.
	withoutTests := func(e map[string]any) bool {
		return nativeID(e, "testResult") == nil && nativeID(e, "testSummary") == nil
	}
	resultStatus := func(status string, exit int) []byte {
		return alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil && id["label"] == passLabel {
				p := e["testResult"].(map[string]any)
				p["status"] = status
				p["executionInfo"].(map[string]any)["exitCode"] = exit
			}
			return true
		})
	}
	type row struct {
		name     string
		data     []byte
		labels   []string
		outcome  string
		complete bool
		targets  map[string]string
		reason   string
		// configurations is how many configurations each target's verdict keeps apart, where set.
		configurations int
	}
	rows := []row{
		{name: "captured complete pass", data: cold, labels: []string{"//:gen", passLabel, "//:reports_test", "@@ext+//:ext_test"}, outcome: nativePass, complete: true},
		{name: "captured native action cache pass", data: nativeFixture(t, "action-cache-hit"), labels: []string{passLabel}, outcome: nativePass, complete: true},
		{name: "captured sharded pass", data: sharded, labels: []string{"//:sharded_test"}, outcome: nativePass, complete: true},
		{name: "captured failure", data: failure, labels: []string{failLabel}, outcome: nativeFail, complete: true, reason: "reports FAILED"},
		{name: "captured timeout is a check failure", data: nativeFixture(t, "timeout"), labels: []string{"//:timeout_test"}, outcome: nativeFail, complete: true, reason: "reports TIMEOUT"},
		{name: "captured flaky attempt never retries to green", data: nativeFixture(t, "flaky"), labels: []string{"//:flaky_test"}, outcome: nativeFail, complete: true, reason: "attempt 1 reports FAILED"},
		{name: "failed captured prefix and missing requested target", data: nativeFailurePrefix(t, failure), labels: []string{failLabel, "//:missing"}, outcome: nativeFail, targets: map[string]string{failLabel: nativeFail, "//:missing": nativeIncomplete}, reason: "BEP read:"},
		{name: "unrelated successful completion cannot cover a missing target", data: cold, labels: []string{"//:gen", "//:missing"}, outcome: nativeIncomplete, targets: map[string]string{"//:gen": nativePass, "//:missing": nativeIncomplete}},
		{name: "empty requested set does not prove selection", data: cold, outcome: nativeIncomplete, reason: "empty requested set"},
		{name: "unreadable BEP", data: []byte("not JSON"), labels: []string{passLabel}, outcome: nativeIncomplete},
		{name: "missing BEP", labels: []string{passLabel}, outcome: nativeIncomplete},
		{name: "synthetic build compile failure with omitted false bool", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == "//:gen" {
				e["completed"] = map[string]any{}
			}
			return true
		}), labels: []string{"//:gen"}, outcome: nativeFail, complete: true, reason: "failed target build"},
		{name: "synthetic missing build payload is not false success", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == "//:gen" {
				delete(e, "completed")
			}
			return true
		}), labels: []string{"//:gen"}, outcome: nativeIncomplete, reason: "no completed payload"},
		{name: "synthetic test build alone is not a test pass", data: alterNative(t, cold, withoutTests), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "expected one TestSummary"},
		{name: "synthetic build missing configured payload cannot establish target type", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "targetConfigured"); id != nil && id["label"] == "//:gen" {
				delete(e, "configured")
			}
			return true
		}), labels: []string{"//:gen"}, outcome: nativeIncomplete, reason: "cannot establish a build-only target"},
		{name: "synthetic passing shard without summary or other shard", data: alterNative(t, sharded, func(e map[string]any) bool {
			id := nativeID(e, "testResult")
			return nativeID(e, "testSummary") == nil && (id == nil || id["shard"] != float64(2))
		}), labels: []string{"//:sharded_test"}, outcome: nativeIncomplete},
		{name: "synthetic passing summary cannot cover absent shard", data: alterNative(t, sharded, func(e map[string]any) bool {
			id := nativeID(e, "testResult")
			return id == nil || id["shard"] != float64(2)
		}), labels: []string{"//:sharded_test"}, outcome: nativeIncomplete, reason: "missing announced TestResult run 1 shard 2 attempt 1"},
		{name: "synthetic preparation abort is not an executed failure", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == passLabel {
				delete(e, "completed")
				e["aborted"] = map[string]any{"reason": "ANALYSIS_FAILURE", "description": "FAILED TIMEOUT exit 143: this diagnostic is not a verdict"}
			}
			if nativeID(e, "buildFinished") != nil {
				e["finished"].(map[string]any)["exitCode"] = map[string]any{"code": 1, "name": "BUILD_FAILURE"}
			}
			return withoutTests(e)
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "aborted: ANALYSIS_FAILURE"},
		{name: "synthetic aborted test result is not a failure", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil && id["label"] == passLabel {
				delete(e, "testResult")
				e["aborted"] = map[string]any{"reason": "USER_INTERRUPTED"}
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "aborted: USER_INTERRUPTED"},
		{name: "synthetic missing test payload", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil && id["label"] == passLabel {
				delete(e, "testResult")
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "no testResult payload"},
		{name: "synthetic missing summary payload", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testSummary"); id != nil && id["label"] == passLabel {
				delete(e, "testSummary")
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "no testSummary payload"},
		{name: "synthetic unknown summary status", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testSummary"); id != nil && id["label"] == passLabel {
				e["testSummary"].(map[string]any)["overallStatus"] = "NEW_STATUS"
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "NEW_STATUS"},
		{name: "synthetic BuildFinished nonzero alone is not a check failure", data: alterNative(t, cold, func(e map[string]any) bool {
			if nativeID(e, "buildFinished") != nil {
				e["finished"].(map[string]any)["exitCode"] = map[string]any{"code": 1, "name": "BUILD_FAILURE"}
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, targets: map[string]string{passLabel: nativePass}, reason: "does not establish a check verdict"},
		{name: "synthetic missing invocation end", data: alterNative(t, cold, func(e map[string]any) bool {
			delete(e, "lastMessage")
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, targets: map[string]string{passLabel: nativePass}, reason: "missing lastMessage"},
		{name: "synthetic missing BuildFinished payload", data: alterNative(t, cold, func(e map[string]any) bool {
			delete(e, "finished")
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, targets: map[string]string{passLabel: nativePass}, reason: "missing BuildFinished payload"},
		{name: "synthetic missing BuildFinished exit code", data: alterNative(t, cold, func(e map[string]any) bool {
			if nativeID(e, "buildFinished") != nil {
				delete(e["finished"].(map[string]any), "exitCode")
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, targets: map[string]string{passLabel: nativePass}, reason: "missing BuildFinished payload or exit code"},
		{name: "synthetic result from another configuration cannot fill summary", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil && id["label"] == passLabel {
				id["configuration"] = map[string]any{"id": "other"}
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "do not cover TestSummary", configurations: 2},
		{name: "synthetic failed configuration survives missing original configuration", data: alterNative(t, failure, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil {
				id["configuration"] = map[string]any{"id": "other"}
			}
			return true
		}), labels: []string{failLabel}, outcome: nativeFail, configurations: 2},
		{name: "synthetic announced configuration has no completion", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "targetConfigured"); id != nil && id["label"] == "//:gen" {
				e["children"] = append(e["children"].([]any), map[string]any{"targetCompleted": map[string]any{"label": "//:gen", "configuration": map[string]any{"id": "other"}}})
			}
			return true
		}), labels: []string{"//:gen"}, outcome: nativeIncomplete, reason: "missing announced TargetCompleted", configurations: 2},
		{name: "synthetic attempt gap cannot pass", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil && id["label"] == passLabel {
				id["attempt"] = 2
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "incomplete or out-of-range TestResults"},
		{name: "synthetic missing second run", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testSummary"); id != nil && id["label"] == passLabel {
				p := e["testSummary"].(map[string]any)
				p["runCount"], p["totalRunCount"] = 2, 2
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "do not cover TestSummary"},
		{name: "synthetic missing announced later attempt", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil && id["label"] == passLabel {
				next := map[string]any{"label": passLabel, "configuration": id["configuration"], "run": 1, "shard": 1, "attempt": 2}
				e["children"] = []any{map[string]any{"testResult": next}}
			}
			return true
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "missing announced TestResult run 1 shard 1 attempt 2"},
	}
	multiRun := alterNative(t, sharded, func(e map[string]any) bool {
		// Synthetic two-run/unsharded equivalent of the captured two-shard invocation.
		ids := []any{e["id"]}
		if children, ok := e["children"].([]any); ok {
			ids = append(ids, children...)
		}
		for _, raw := range ids {
			if id, ok := raw.(map[string]any)["testResult"].(map[string]any); ok && id["shard"] == float64(2) {
				id["run"], id["shard"] = 2, 1
			}
		}
		if nativeID(e, "testSummary") != nil {
			// Bazel adds both runs' single attempts to the one shard's total: attempt_count 2.
			p := e["testSummary"].(map[string]any)
			p["runCount"], p["shardCount"], p["attemptCount"] = 2, 0, 2
		}
		return true
	})
	rows = append(rows, row{name: "synthetic complete multiple runs", data: multiRun, labels: []string{"//:sharded_test"}, outcome: nativePass, complete: true})
	for _, status := range []string{"FAILED", "TIMEOUT", "FLAKY", "FAILED_TO_BUILD"} {
		rows = append(rows, row{name: "synthetic confirmed test status " + status, data: resultStatus(status, 0), labels: []string{passLabel}, outcome: nativeFail, complete: true, reason: "reports " + status})
	}
	for _, status := range []string{"NEW_STATUS", "", "NO_STATUS", "INCOMPLETE", "REMOTE_FAILURE", "TOOL_HALTED_BEFORE_TESTING"} {
		rows = append(rows, row{name: "synthetic test status " + status, data: resultStatus(status, 0), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "no confirmed check verdict"})
	}
	for _, exit := range []int{124, 130, 137, 143} {
		rows = append(rows, row{name: fmt.Sprintf("synthetic executed check exit %d is not outer timeout", exit), data: resultStatus("PASSED", exit), labels: []string{passLabel}, outcome: nativeFail, complete: true, reason: fmt.Sprintf("check action exited %d", exit)})
	}
	// Unknown status alone is incomplete, but a separate native nonzero check exit proves FAIL.
	rows = append(rows, row{name: "synthetic unknown status with independent failed execution", data: resultStatus("NEW_STATUS", 143), labels: []string{passLabel}, outcome: nativeFail, reason: "check action exited 143"})
	// Syntactically invalid suffixes must stop interpretation before later passing evidence.
	prefix := nativeFailurePrefix(t, failure)
	rows = append(rows, row{name: "failed prefix before invalid suffix and later pass", data: append(append(prefix, '\n'), cold...), labels: []string{failLabel, passLabel}, outcome: nativeFail, targets: map[string]string{failLabel: nativeFail, passLabel: nativeIncomplete}, reason: "BEP read:"})
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := bep.ReadPrefix(bytes.NewReader(tc.data))
			got := nativeVerdicts(s, err, tc.labels, "test")
			out, marshalErr := json.Marshal(got)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			if got.Outcome != tc.outcome || got.Complete != tc.complete {
				t.Fatalf("outcome/complete = %s/%v, want %s/%v:\n%s", got.Outcome, got.Complete, tc.outcome, tc.complete, out)
			}
			if tc.reason != "" && !strings.Contains(string(out), tc.reason) {
				t.Errorf("missing reason %q:\n%s", tc.reason, out)
			}
			if len(got.Targets) != len(tc.labels) {
				t.Fatalf("got %d requested targets, want %d", len(got.Targets), len(tc.labels))
			}
			for _, target := range got.Targets {
				want := tc.outcome
				if len(tc.targets) > 0 {
					want = tc.targets[target.Label]
				}
				if target.Outcome != want {
					t.Errorf("%s outcome = %s, want %s:\n%s", target.Label, target.Outcome, want, out)
				}
				if tc.configurations != 0 && len(target.Configurations) != tc.configurations {
					t.Errorf("configuration distinctions lost: %s", out)
				}
			}
		})
	}
}

type nativeOutputError struct{}

func (nativeOutputError) Write([]byte) (int, error) { return 0, errors.New("synthetic stdout failure") }

func TestNativeVerdictCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, shape, labels, outcome string
		prefix, missing              bool
	}{
		{name: "captured pass", shape: "cold", labels: "# explicit expanded selection\n//:pass_test\n//:gen\n//:pass_test\n", outcome: nativePass},
		{name: "captured fail is JSON not CLI error", shape: "failure", labels: "//:fail_test\n", outcome: nativeFail},
		{name: "failure prefix with missing target", shape: "failure", labels: "//:fail_test\n//:missing\n", outcome: nativeFail, prefix: true},
		{name: "missing BEP is incomplete not CLI failure", labels: "//:pass_test\n", outcome: nativeIncomplete, missing: true},
		{name: "empty selection is incomplete", shape: "cold", outcome: nativeIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			bepPath, labelsPath := filepath.Join(dir, "bep.json"), filepath.Join(dir, "requested.txt")
			if !tc.missing {
				data := nativeFixture(t, tc.shape)
				if tc.prefix {
					data = nativeFailurePrefix(t, data)
				}
				if err := os.WriteFile(bepPath, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(labelsPath, []byte(tc.labels), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			args := []string{"verdict", "--requested", labelsPath, bepPath}
			status := execute(context.Background(), args, &out, &stderr)
			t.Logf("bazel-cache %s\nstdout: %s\nstderr: %s\nexit: %d", strings.Join(args, " "), out.String(), stderr.String(), status)
			var got nativeReport
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("invalid machine stdout %q: %v", out.String(), err)
			}
			if status != 0 || stderr.Len() != 0 || got.Outcome != tc.outcome {
				t.Fatalf("exit %d, stderr %q, outcome %q; want exit 0, no stderr, outcome %q", status, stderr.String(), got.Outcome, tc.outcome)
			}
			if tc.prefix && (got.Complete || len(got.Targets) != 2 || got.Targets[0].Outcome != nativeFail || got.Targets[1].Outcome != nativeIncomplete) {
				t.Fatalf("failure/missing results were not distinct: %s", out.String())
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			wantFiles := 2
			if tc.missing {
				wantFiles = 1
			}
			if len(entries) != wantFiles {
				t.Fatalf("read-only verdict created a result file: %v", entries)
			}
		})
	}
	t.Run("synthetic untrusted label is JSON escaped", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		label := "//:untrusted\"\x1b\u2028x"
		encoded, _ := json.Marshal(label)
		data := bytes.ReplaceAll(nativeFixture(t, "cold"), []byte(`"//:gen"`), encoded)
		labelsPath, bepPath := filepath.Join(dir, "requested"), filepath.Join(dir, "events")
		if err := os.WriteFile(labelsPath, []byte(label+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bepPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		status := execute(context.Background(), []string{"verdict", bepPath, "--requested", labelsPath}, &out, &stderr)
		var got nativeReport
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if status != 0 || stderr.Len() != 0 || got.Outcome != nativePass || len(got.Targets) != 1 || got.Targets[0].Label != label || bytes.ContainsRune(out.Bytes(), '\x1b') || bytes.Count(out.Bytes(), []byte("\n")) != 1 {
			t.Fatalf("unsafe or incorrect output: exit %d, stdout %q, stderr %q", status, out.String(), stderr.String())
		}
	})
	t.Run("missing requested artifact is incomplete", func(t *testing.T) {
		t.Parallel()
		var out, stderr bytes.Buffer
		status := execute(context.Background(), []string{"verdict", "--requested", filepath.Join(t.TempDir(), "absent"), testdata("bazel", "cold", "bep.json")}, &out, &stderr)
		var got nativeReport
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if status != 0 || stderr.Len() != 0 || got.Outcome != nativeIncomplete || got.Complete {
			t.Fatalf("missing selection artifact: exit %d, stdout %s, stderr %s", status, out.String(), stderr.String())
		}
	})
	t.Run("usage and output errors are not check failures", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{{"verdict"}, {"verdict", "events"}, {"verdict", "--unknown"}, {"verdict", "--requested", "labels", "one", "two"}} {
			var out, stderr bytes.Buffer
			if status := execute(context.Background(), args, &out, &stderr); status != 2 || out.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("usage %v: exit %d, stdout %q, stderr %q", args, status, out.String(), stderr.String())
			}
		}
		var stderr bytes.Buffer
		status := execute(context.Background(), []string{"verdict", "--requested", filepath.Join(t.TempDir(), "absent"), "events"}, nativeOutputError{}, &stderr)
		if status != 1 || !strings.Contains(stderr.String(), "synthetic stdout failure") {
			t.Fatalf("output error: exit %d, stderr %q", status, stderr.String())
		}
	})
}

type nativeWant struct {
	outcome  string
	complete bool
}

type nativeCase struct {
	name   string
	data   []byte
	labels []string
	want   nativeWant
	// targets holds each requested target's verdict where it differs from want.
	targets map[string]nativeWant
	reason  string
}

func requireNativeCases(t *testing.T, cases []nativeCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := bep.ReadPrefix(bytes.NewReader(tc.data))
			got := nativeVerdicts(s, err, tc.labels, "test")
			out, marshalErr := json.Marshal(got)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			if got.Outcome != tc.want.outcome || got.Complete != tc.want.complete {
				t.Fatalf("outcome/complete = %s/%v, want %s/%v:\n%s", got.Outcome, got.Complete, tc.want.outcome, tc.want.complete, out)
			}
			if tc.reason != "" && !strings.Contains(string(out), tc.reason) {
				t.Errorf("missing reason %q:\n%s", tc.reason, out)
			}
			if len(got.Targets) != len(tc.labels) {
				t.Fatalf("got %d requested targets, want %d:\n%s", len(got.Targets), len(tc.labels), out)
			}
			for _, target := range got.Targets {
				want, ok := tc.targets[target.Label]
				if !ok {
					want = tc.want
				}
				if target.Outcome != want.outcome || target.Complete != want.complete {
					t.Errorf("%s outcome/complete = %s/%v, want %s/%v:\n%s", target.Label, target.Outcome, target.Complete, want.outcome, want.complete, out)
				}
			}
		})
	}
}

func TestNativeTestBuildFailureCompleteness(t *testing.T) {
	t.Parallel()
	const label = "//:fail_test"
	failure := nativeFixture(t, "failure")
	// Synthetic, from the captured failing test's events: the shape Bazel 8.9.0's
	// test_test_fails_to_build asserts (src/test/shell/integration/build_event_stream_test.sh).
	// A configured test target's completion fails, the build ends BUILD_FAILURE with
	// lastMessage, and no test result or summary is posted or announced. edit makes a control.
	failedBuild := func(edit func(map[string]any) bool) []byte {
		return alterNative(t, failure, func(e map[string]any) bool {
			if nativeID(e, "testResult") != nil || nativeID(e, "testSummary") != nil {
				return false
			}
			if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == label {
				// Root-cause children are not test evidence; the failed event announces no test child.
				delete(e, "children")
				p := e["completed"].(map[string]any)
				delete(p, "success")
				p["failureDetail"] = map[string]any{"message": "synthetic compile failure"}
			}
			if nativeID(e, "buildFinished") != nil {
				e["finished"].(map[string]any)["exitCode"] = map[string]any{"code": 1, "name": "BUILD_FAILURE"}
			}
			return edit == nil || edit(e)
		})
	}
	upstream := failedBuild(nil)
	for _, absent := range []string{"testResult", "testSummary"} {
		if bytes.Contains(upstream, []byte(absent)) {
			t.Fatalf("the upstream shape references %s:\n%s", absent, upstream)
		}
	}
	if !bytes.Contains(upstream, []byte(`"BUILD_FAILURE"`)) || !bytes.Contains(upstream, []byte(`"lastMessage":true`)) {
		t.Fatalf("the upstream shape lacks BUILD_FAILURE or lastMessage:\n%s", upstream)
	}
	s, err := bep.Read(bytes.NewReader(upstream))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(s.Completed, func(c bep.Completed) bool { return c.Label == label })
	if i < 0 {
		t.Fatalf("no TargetCompleted of %s", label)
	}
	lines := bytes.SplitAfter(upstream, []byte("\n"))
	next := s.Completed[i].Event + 1
	cut := append(bytes.Join(lines[:next], nil), lines[next][:len(lines[next])/2]...)
	ownCompletion := func(change func(e map[string]any)) func(map[string]any) bool {
		return func(e map[string]any) bool {
			if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == label {
				change(e)
			}
			return true
		}
	}
	fail, failOpen, open := nativeWant{nativeFail, true}, nativeWant{nativeFail, false}, nativeWant{nativeIncomplete, false}
	requireNativeCases(t, []nativeCase{
		{name: "synthetic upstream failed test build is a complete FAIL", data: upstream, labels: []string{label}, want: fail, reason: "reports a failed target build"},
		{name: "missing invocation end", data: failedBuild(func(e map[string]any) bool {
			delete(e, "lastMessage")
			return true
		}), labels: []string{label}, want: failOpen, targets: map[string]nativeWant{label: fail}, reason: "missing lastMessage"},
		{name: "missing BuildFinished", data: failedBuild(func(e map[string]any) bool {
			return nativeID(e, "buildFinished") == nil
		}), labels: []string{label}, want: failOpen, targets: map[string]nativeWant{label: fail}, reason: "missing BuildFinished"},
		{name: "cut after the failed build", data: cut, labels: []string{label}, want: failOpen, targets: map[string]nativeWant{label: fail}, reason: "BEP read:"},
		{name: "another requested target", data: upstream, labels: []string{label, "//:missing"}, want: failOpen, targets: map[string]nativeWant{label: fail, "//:missing": open}, reason: "requested target has no native terminal evidence"},
		{name: "another announced configuration", data: failedBuild(func(e map[string]any) bool {
			if id := nativeID(e, "targetConfigured"); id != nil && id["label"] == label {
				e["children"] = append(e["children"].([]any), map[string]any{"targetCompleted": map[string]any{"label": label, "configuration": map[string]any{"id": "other"}}})
			}
			return true
		}), labels: []string{label}, want: failOpen, reason: "missing announced TargetCompleted"},
		{name: "an announced test result is still required", data: failedBuild(ownCompletion(func(e map[string]any) {
			id := nativeID(e, "targetCompleted")
			e["children"] = []any{map[string]any{"testResult": map[string]any{"label": label, "configuration": id["configuration"], "run": 1, "shard": 1, "attempt": 1}}}
		})), labels: []string{label}, want: failOpen, reason: "missing announced TestResult run 1 shard 1 attempt 1"},
		{name: "a successful test build still needs its execution", data: failedBuild(func(e map[string]any) bool {
			if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == label {
				p := e["completed"].(map[string]any)
				delete(p, "failureDetail")
				p["success"] = true
			}
			if nativeID(e, "buildFinished") != nil {
				e["finished"].(map[string]any)["exitCode"] = map[string]any{"name": "SUCCESS"}
			}
			return true
		}), labels: []string{label}, want: open, reason: "expected one TestSummary"},
		{name: "aborted preparation is not a failed build", data: failedBuild(ownCompletion(func(e map[string]any) {
			delete(e, "completed")
			e["aborted"] = map[string]any{"reason": "ANALYSIS_FAILURE"}
		})), labels: []string{label}, want: open, reason: "aborted: ANALYSIS_FAILURE"},
		{name: "a missing completed payload is not a failed build", data: failedBuild(ownCompletion(func(e map[string]any) {
			delete(e, "completed")
		})), labels: []string{label}, want: open, reason: "has no completed payload"},
		{name: "an unestablished target kind stays incomplete", data: failedBuild(func(e map[string]any) bool {
			if id := nativeID(e, "targetConfigured"); id != nil && id["label"] == label {
				delete(e, "configured")
			}
			return true
		}), labels: []string{label}, want: failOpen, reason: "cannot establish a build-only target"},
	})
}

// nativeBuildFailure is the captured failing test's events rewritten, synthetically, to the shape
// Bazel 8.9.0 writes for a target whose build failed (bep's TestCompletedCarriesTheFailureDetailAndStderr
// holds the two events it wrote for one): the test's results and summary are gone, its
// TargetCompleted fails with a failure detail of category spawn and the code given and announces
// the failed action as its root cause, whose ActionExecuted, posted just before it, names its
// stderr at stderrURI, and the build ends with exit 1, BUILD_FAILURE.
func nativeBuildFailure(t *testing.T, code, stderrURI string) []byte {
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
			detail := map[string]any{"message": "compile failed: error executing Compile command (from target //:fail_test)", "spawn": map[string]any{"code": code}}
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
// verdict is incomplete even where a target failed, and stays a failure.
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
	for _, e := range []struct {
		code int
		name string
	}{{34, "REMOTE_ERROR"}, {36, "LOCAL_ENVIRONMENTAL_ERROR"}, {39, "REMOTE_CACHE_EVICTED"}, {37, "BLAZE_INTERNAL_ERROR"}, {8, "INTERRUPTED"}} {
		reason := fmt.Sprintf("BuildFinished exit %d (%s)", e.code, e.name)
		cases = append(cases,
			nativeCase{name: fmt.Sprintf("a failed test that exits %d", e.code), data: exit(failedTest, e.code, e.name), labels: labels, want: failOpen, targets: failed, reason: reason},
			nativeCase{name: fmt.Sprintf("a failed build that exits %d", e.code), data: exit(failedBuild, e.code, e.name), labels: labels, want: failOpen, targets: failed, reason: reason})
	}
	requireNativeCases(t, cases)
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
		args            []string
		class, log      string
	}{
		{"read where the build events name it", "NON_ZERO_EXIT", "file://" + stderr, nil, "spawn.NON_ZERO_EXIT", "pkg/a.go:3:2: undefined: b"},
		{"read from the kept copies", "NON_ZERO_EXIT", "file:///gone/stderr-7", []string{"--action-logs", kept}, "spawn.NON_ZERO_EXIT", "kept/a.go:1:1: syntax error"},
		{"an infrastructure failure", "REMOTE_CACHE_EVICTED", "file://" + stderr, nil, "spawn.REMOTE_CACHE_EVICTED", "pkg/a.go:3:2: undefined: b"},
		{"a stderr that is gone", "NON_ZERO_EXIT", "file:///gone/stderr-7", nil, "spawn.NON_ZERO_EXIT", ""},
		{"a stderr that is no local file", "NON_ZERO_EXIT", "bytestream://cache/blobs/abc/1", nil, "spawn.NON_ZERO_EXIT", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := verdict(t, nativeBuildFailure(t, tc.code, tc.uri), tc.args...).Targets[0]
			if target.Status != "FAILED_TO_BUILD" || target.Failure == nil || *target.Failure != (nativeFailure{Class: tc.class, Log: tc.log}) {
				t.Fatalf("target %s %s failure %+v, want FAILED_TO_BUILD with class %q and log line %q", target.Label, target.Status, target.Failure, tc.class, tc.log)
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

type nativeAttempts struct{ run, shard, attempts int32 }

// nativeAttemptShape is a test's runs and shards, the attempts of each run and shard that has
// results, and the TestSummary counts Bazel 8.9 writes for them, worked out by hand:
// total_run_count is every attempt, and attempt_count is each shard's attempts summed across
// runs, the largest of those totals (TestResultAggregator.incrementalAnalyze,
// TestSummary.getNumAttempts and asStreamProto).
type nativeAttemptShape struct {
	runs, shards            int32
	cells                   []nativeAttempts
	totalRuns, attemptCount int32
}

func nativeResultID(config any, label string, run, shard, attempt int32) map[string]any {
	return map[string]any{"testResult": map[string]any{"label": label, "configuration": config, "run": run, "shard": shard, "attempt": attempt}}
}

// nativeAttemptStream is synthetic: it rewrites the captured sharded test's events to shape. It
// announces as Bazel 8.9 does: the target's completion announces the first attempt of every run
// and shard (TargetCompleteEvent.getChildrenEvents), and a failed attempt announces its retry.
// Each attempt before a run and shard's last fails; the last passes.
func nativeAttemptStream(t *testing.T, shape nativeAttemptShape) []byte {
	t.Helper()
	const label = "//:sharded_test"
	var out bytes.Buffer
	encode := func(e map[string]any) {
		if err := json.NewEncoder(&out).Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	generated := false
	for _, line := range bytes.Split(nativeFixture(t, "sharded"), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		completed, result, summary := nativeID(e, "targetCompleted"), nativeID(e, "testResult"), nativeID(e, "testSummary")
		switch {
		case completed != nil && completed["label"] == label:
			var children []any
			for run := int32(1); run <= shape.runs; run++ {
				for shard := int32(1); shard <= shape.shards; shard++ {
					children = append(children, nativeResultID(completed["configuration"], label, run, shard, 1))
				}
			}
			e["children"] = append(children, map[string]any{"testSummary": map[string]any{"label": label, "configuration": completed["configuration"]}})
		case result != nil && generated:
			continue
		case result != nil:
			generated = true
			for _, cell := range shape.cells {
				for attempt := int32(1); attempt <= cell.attempts; attempt++ {
					var r map[string]any
					if err := json.Unmarshal(line, &r); err != nil {
						t.Fatal(err)
					}
					id := nativeID(r, "testResult")
					id["run"], id["shard"], id["attempt"] = cell.run, cell.shard, attempt
					p := r["testResult"].(map[string]any)
					info := p["executionInfo"].(map[string]any)
					if attempt < cell.attempts {
						p["status"], info["exitCode"] = "FAILED", 1
						r["children"] = []any{nativeResultID(id["configuration"], label, cell.run, cell.shard, attempt+1)}
					} else {
						p["status"] = "PASSED"
						delete(info, "exitCode")
						delete(r, "children")
					}
					encode(r)
				}
			}
			continue
		case summary != nil:
			p := e["testSummary"].(map[string]any)
			p["runCount"], p["totalRunCount"], p["attemptCount"], p["overallStatus"] = shape.runs, shape.totalRuns, shape.attemptCount, "PASSED"
			delete(p, "shardCount")
			if shape.shards > 1 {
				p["shardCount"] = shape.shards
			}
			for _, cell := range shape.cells {
				if cell.attempts > 1 {
					p["overallStatus"] = "FLAKY"
				}
			}
		}
		encode(e)
	}
	return out.Bytes()
}

func TestNativeAttemptCountsAcrossRuns(t *testing.T) {
	t.Parallel()
	const label = "//:sharded_test"
	twoRuns := nativeAttemptShape{runs: 2, shards: 1, cells: []nativeAttempts{{1, 1, 1}, {2, 1, 1}}, totalRuns: 2, attemptCount: 2}
	runsAndShards := nativeAttemptShape{runs: 2, shards: 2, cells: []nativeAttempts{{1, 1, 1}, {1, 2, 1}, {2, 1, 1}, {2, 2, 1}}, totalRuns: 4, attemptCount: 2}
	// Shard 1 holds 2+1 attempts and shard 2 holds 1+3, so attempt_count is 4 of 7.
	retries := nativeAttemptShape{runs: 2, shards: 2, cells: []nativeAttempts{{1, 1, 2}, {1, 2, 1}, {2, 1, 1}, {2, 2, 3}}, totalRuns: 7, attemptCount: 4}
	with := func(shape nativeAttemptShape, change func(*nativeAttemptShape)) nativeAttemptShape {
		shape.cells = slices.Clone(shape.cells)
		change(&shape)
		return shape
	}
	// result rewrites, or with nil drops, the generated TestResult event of one run, shard and attempt.
	result := func(shape nativeAttemptShape, run, shard, attempt float64, change func(id map[string]any)) []byte {
		return alterNative(t, nativeAttemptStream(t, shape), func(e map[string]any) bool {
			id := nativeID(e, "testResult")
			if id == nil || id["run"] != run || id["shard"] != shard || id["attempt"] != attempt {
				return true
			}
			if change == nil {
				return false
			}
			change(id)
			return true
		})
	}
	pass, open := nativeWant{nativePass, true}, nativeWant{nativeIncomplete, false}
	fail, failOpen := nativeWant{nativeFail, true}, nativeWant{nativeFail, false}
	labels := []string{label}
	requireNativeCases(t, []nativeCase{
		{name: "captured one run and two shards", data: nativeFixture(t, "sharded"), labels: labels, want: pass},
		{name: "captured one run with a retry", data: nativeFixture(t, "flaky"), labels: []string{"//:flaky_test"}, want: fail, reason: "attempt 1 reports FAILED"},
		{name: "synthetic two unsharded runs with one attempt each", data: nativeAttemptStream(t, twoRuns), labels: labels, want: pass},
		{name: "synthetic two runs of two shards with one attempt each", data: nativeAttemptStream(t, runsAndShards), labels: labels, want: pass},
		{name: "synthetic three unsharded runs with a retry in one", data: nativeAttemptStream(t, nativeAttemptShape{runs: 3, shards: 1, cells: []nativeAttempts{{1, 1, 1}, {2, 1, 2}, {3, 1, 1}}, totalRuns: 4, attemptCount: 4}), labels: labels, want: fail, reason: "TestResult run 2 shard 1 attempt 1 reports FAILED"},
		{name: "synthetic retries across runs and shards", data: nativeAttemptStream(t, retries), labels: labels, want: fail, reason: "TestResult run 2 shard 2 attempt 2 reports FAILED"},
		{name: "synthetic one run's highest attempt is not the count across runs", data: nativeAttemptStream(t, with(twoRuns, func(s *nativeAttemptShape) { s.attemptCount = 1 })), labels: labels, want: open, reason: "do not cover TestSummary"},
		{name: "synthetic total over all shards is not the count", data: nativeAttemptStream(t, with(runsAndShards, func(s *nativeAttemptShape) { s.attemptCount = 4 })), labels: labels, want: open, reason: "do not cover TestSummary"},
		{name: "synthetic count above the largest shard total", data: nativeAttemptStream(t, with(retries, func(s *nativeAttemptShape) { s.attemptCount = 5 })), labels: labels, want: failOpen, reason: "do not cover TestSummary"},
		{name: "synthetic missing run", data: nativeAttemptStream(t, with(twoRuns, func(s *nativeAttemptShape) {
			s.cells, s.totalRuns, s.attemptCount = s.cells[:1], 1, 1
		})), labels: labels, want: open, reason: "missing announced TestResult run 2 shard 1 attempt 1"},
		{name: "synthetic missing run under counts that claim it", data: nativeAttemptStream(t, with(twoRuns, func(s *nativeAttemptShape) { s.cells = s.cells[:1] })), labels: labels, want: open, reason: "do not cover TestSummary"},
		{name: "synthetic missing retry", data: result(retries, 2, 2, 3, nil), labels: labels, want: failOpen, reason: "missing announced TestResult run 2 shard 2 attempt 3"},
		{name: "synthetic attempt gap", data: result(retries, 1, 1, 2, func(id map[string]any) { id["attempt"] = 3 }), labels: labels, want: failOpen, reason: "incomplete or out-of-range TestResults for run 1 shard 1"},
		{name: "synthetic shard outside the summary", data: result(runsAndShards, 2, 2, 1, func(id map[string]any) { id["shard"] = 3 }), labels: labels, want: open, reason: "incomplete or out-of-range TestResults for run 2 shard 3"},
	})
}

// nativeCompileOnlyStream is synthetic: it rewrites a captured invocation as a build of a
// go_test rule. Bazel reports a target completion but posts and announces no test execution.
func nativeCompileOnlyStream(t *testing.T, success bool) []byte {
	t.Helper()
	return alterNative(t, nativeFixture(t, "cold"), func(e map[string]any) bool {
		if nativeID(e, "testResult") != nil || nativeID(e, "testSummary") != nil {
			return false
		}
		if started, ok := e["started"].(map[string]any); ok {
			started["command"] = "build"
		}
		if id := nativeID(e, "targetConfigured"); id != nil && id["label"] == "//:pass_test" {
			e["configured"] = map[string]any{"targetKind": "go_test rule", "testSize": "MEDIUM"}
		}
		if children, ok := e["children"].([]any); ok {
			e["children"] = slices.DeleteFunc(children, func(child any) bool {
				id := child.(map[string]any)
				return id["testResult"] != nil || id["testSummary"] != nil
			})
		}
		if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == "//:pass_test" {
			e["completed"].(map[string]any)["success"] = success
		}
		if !success && nativeID(e, "buildFinished") != nil {
			e["finished"].(map[string]any)["exitCode"] = map[string]any{"code": 1, "name": "BUILD_FAILURE"}
		}
		return true
	})
}

func TestNativeVerdictBuildCommand(t *testing.T) {
	t.Parallel()
	passed, failed := nativeCompileOnlyStream(t, true), nativeCompileOnlyStream(t, false)
	executedFailure := alterNative(t, nativeFixture(t, "cold"), func(e map[string]any) bool {
		if started, ok := e["started"].(map[string]any); ok {
			started["command"] = "build"
		}
		if id := nativeID(e, "testResult"); id != nil && id["label"] == "//:pass_test" {
			e["testResult"].(map[string]any)["status"] = "FAILED"
		}
		return true
	})
	announcedExecution := alterNative(t, passed, func(e map[string]any) bool {
		if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == "//:pass_test" {
			e["children"] = []any{nativeResultID(id["configuration"], "//:pass_test", 1, 1, 1)}
		}
		return true
	})
	for _, tc := range []struct {
		name, command string
		data          []byte
		outcome       string
		complete      bool
		reason        string
	}{
		{name: "compile-only go_test passes build", command: "build", data: passed, outcome: nativePass, complete: true},
		{name: "compile-only go_test fails build", command: "build", data: failed, outcome: nativeFail, complete: true},
		{name: "default test never accepts a build", data: passed, outcome: nativeIncomplete, reason: `BuildStarted command "build" does not match expected "test"`},
		{name: "explicit test never accepts a build", command: "test", data: passed, outcome: nativeIncomplete, reason: `BuildStarted command "build" does not match expected "test"`},
		{name: "command mismatch preserves a failed build", command: "test", data: failed, outcome: nativeFail, reason: `BuildStarted command "build" does not match expected "test"`},
		{name: "build never accepts another invocation command", command: "build", data: nativeFixture(t, "cold"), outcome: nativeIncomplete, reason: `BuildStarted command "test" does not match expected "build"`},
		{name: "build preserves a reported test failure", command: "build", data: executedFailure, outcome: nativeFail, complete: true},
		{name: "build still requires announced test execution", command: "build", data: announcedExecution, outcome: nativeIncomplete},
		{name: "build still requires a completion payload", command: "build", data: alterNative(t, passed, func(e map[string]any) bool {
			if id := nativeID(e, "targetCompleted"); id != nil && id["label"] == "//:pass_test" {
				delete(e, "completed")
			}
			return true
		}), outcome: nativeIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			requested, events := filepath.Join(dir, "requested"), filepath.Join(dir, "events")
			if err := os.WriteFile(requested, []byte("//:pass_test\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(events, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"verdict", "--requested", requested, events}
			if tc.command != "" {
				args = append(args, "--command", tc.command)
			}
			var stdout, stderr bytes.Buffer
			status := execute(t.Context(), args, &stdout, &stderr)
			var report nativeReport
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
				t.Fatalf("invalid JSON %q: %v", stdout.String(), err)
			}
			if status != 0 || stderr.Len() != 0 || report.Outcome != tc.outcome || report.Complete != tc.complete {
				t.Fatalf("status %d, stderr %q, report %s; want %s/%v", status, stderr.String(), stdout.String(), tc.outcome, tc.complete)
			}
			if len(report.Targets) != 1 || report.Targets[0].Label != "//:pass_test" {
				t.Fatalf("requested compile-only target was lost: %s", stdout.String())
			}
			if tc.reason != "" && !strings.Contains(strings.Join(report.Reasons, "\n"), tc.reason) {
				t.Errorf("missing command mismatch %q: %s", tc.reason, stdout.String())
			}
		})
	}
}

func TestNativeVerdictRejectsInvalidCommand(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"invalid", "", "run"} {
		t.Run("command="+command, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			status := execute(t.Context(), []string{"verdict", "--command", command, "--requested", "unread-labels", "unread-events"}, &stdout, &stderr)
			if status != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "--command must be test or build") {
				t.Fatalf("invalid command %q: status %d, stdout %q, stderr %q", command, status, stdout.String(), stderr.String())
			}
		})
	}
}

// TestVerdictTestWork exercises the CLI against captured BEPs with synthetic changes to
// their result payloads. The expected totals are independent of the reader.
func TestVerdictTestWork(t *testing.T) {
	cold := nativeFixture(t, "cold")
	timing := alterNative(t, cold, func(e map[string]any) bool {
		if id := nativeID(e, "testResult"); id != nil {
			p := e["testResult"].(map[string]any)
			switch id["label"] {
			case "//:pass_test":
				p["status"], p["testAttemptDuration"], p["testAttemptDurationMillis"] = "FAILED", "2.5s", "8000"
			case "@@ext+//:ext_test":
				delete(p, "testAttemptDuration")
				p["testAttemptDurationMillis"] = "1250"
			case "//:reports_test":
				p["cachedLocally"] = true
				p["testAttemptDuration"] = "99s"
			}
		}
		return true
	})
	remote := alterNative(t, timing, func(e map[string]any) bool {
		if id := nativeID(e, "testResult"); id != nil && id["label"] == "@@ext+//:ext_test" {
			e["testResult"].(map[string]any)["executionInfo"] = map[string]any{"cachedRemotely": true}
		}
		return true
	})
	missingDuration := alterNative(t, timing, func(e map[string]any) bool {
		if id := nativeID(e, "testResult"); id != nil && id["label"] == "@@ext+//:ext_test" {
			p := e["testResult"].(map[string]any)
			delete(p, "testAttemptDurationMillis")
		}
		return true
	})
	missingResult := alterNative(t, timing, func(e map[string]any) bool {
		id := nativeID(e, "testResult")
		return id == nil || id["label"] != "@@ext+//:ext_test"
	})
	noStatus := alterNative(t, timing, func(e map[string]any) bool {
		if id := nativeID(e, "testResult"); id != nil && id["label"] == "@@ext+//:ext_test" {
			delete(e["testResult"].(map[string]any), "status")
		}
		return true
	})
	retries := alterNative(t, nativeFixture(t, "flaky"), func(e map[string]any) bool {
		if id := nativeID(e, "testResult"); id != nil {
			p := e["testResult"].(map[string]any)
			if id["attempt"] == float64(1) {
				p["testAttemptDuration"] = "1s"
			} else {
				p["testAttemptDuration"] = "2s"
			}
		}
		return true
	})
	zeroDuration := alterNative(t, timing, func(e map[string]any) bool {
		if id := nativeID(e, "testResult"); id != nil && id["label"] == "@@ext+//:ext_test" {
			e["testResult"].(map[string]any)["testAttemptDurationMillis"] = "0"
		}
		return true
	})
	var duplicate []byte
	for _, line := range bytes.SplitAfter(timing, []byte("\n")) {
		var event map[string]any
		if json.Unmarshal(line, &event) == nil && nativeID(event, "testResult") != nil {
			twice := append(append([]byte{}, line...), line...)
			duplicate = bytes.Replace(timing, line, twice, 1)
			break
		}
	}
	if duplicate == nil {
		t.Fatal("captured fixture has no result to duplicate")
	}
	rows := []struct {
		name string
		data []byte
		want string
	}{
		{"both duration encodings and local hit", timing, "3.75\n"},
		{"remote hit", remote, "2.5\n"},
		{"captured local hits", nativeFixture(t, "action-cache-hit"), "0\n"},
		{"captured remote hits", nativeFixture(t, "remote-hit"), "0\n"},
		{"distinct failed and passing attempts", retries, "3\n"},
		{"explicit zero milliseconds", zeroDuration, "2.5\n"},
		{"duplicate identity stops the validated prefix", duplicate, "2.5 (partial BEP)\n"},
		{"missing duration", missingDuration, "2.5 (partial BEP)\n"},
		{"missing announced result", missingResult, "2.5 (partial BEP)\n"},
		{"missing status", noStatus, "2.5 (partial BEP)\n"},
		{"truncated after valid events", nativeFailurePrefix(t, timing), "2.5 (partial BEP)\n"},
		{"malformed first event", []byte("{"), "unknown\n"},
		{"empty stream", []byte{}, "unknown\n"},
		{"missing file", nil, "unknown\n"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bep.json")
			if row.data != nil {
				if err := os.WriteFile(path, row.data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			requested := filepath.Join(t.TempDir(), "requested")
			if err := os.WriteFile(requested, []byte("//:pass_test\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			status := execute(context.Background(), []string{"verdict", "--requested", requested, path}, &out, &stderr)
			var report struct {
				TestWork *struct {
					Seconds  *float64 `json:"seconds"`
					Complete bool     `json:"complete"`
				} `json:"test_work"`
			}
			if err := json.Unmarshal(out.Bytes(), &report); err != nil {
				t.Fatalf("exit %d, invalid JSON %q, stderr %q: %v", status, out.String(), stderr.String(), err)
			}
			if report.TestWork == nil {
				t.Fatalf("verdict has no test_work: %s", out.String())
			}
			got := "unknown\n"
			if report.TestWork.Seconds != nil {
				suffix := ""
				if !report.TestWork.Complete {
					suffix = " (partial BEP)"
				}
				got = fmt.Sprintf("%g%s\n", *report.TestWork.Seconds, suffix)
			}
			if status != 0 || got != row.want {
				t.Fatalf("exit %d, work %q, stderr %q; want exit 0, work %q", status, got, stderr.String(), row.want)
			}
		})
	}
}
