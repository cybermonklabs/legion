package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		}), labels: []string{passLabel}, outcome: nativeIncomplete, reason: "do not cover TestSummary"},
		{name: "synthetic failed configuration survives missing original configuration", data: alterNative(t, failure, func(e map[string]any) bool {
			if id := nativeID(e, "testResult"); id != nil {
				id["configuration"] = map[string]any{"id": "other"}
			}
			return true
		}), labels: []string{failLabel}, outcome: nativeFail},
		{name: "synthetic announced configuration has no completion", data: alterNative(t, cold, func(e map[string]any) bool {
			if id := nativeID(e, "targetConfigured"); id != nil && id["label"] == "//:gen" {
				e["children"] = append(e["children"].([]any), map[string]any{"targetCompleted": map[string]any{"label": "//:gen", "configuration": map[string]any{"id": "other"}}})
			}
			return true
		}), labels: []string{"//:gen"}, outcome: nativeIncomplete, reason: "missing announced TargetCompleted"},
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
			p := e["testSummary"].(map[string]any)
			p["runCount"], p["shardCount"] = 2, 0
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
			got := nativeVerdicts(s, err, tc.labels)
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
				if strings.Contains(tc.name, "configuration") && len(target.Configurations) != 2 {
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
