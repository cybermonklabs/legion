package pace

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
)

const twoFilePatch = `diff --git a/.bazelrc b/.bazelrc
--- a/.bazelrc
+++ b/.bazelrc
@@ -1,2 +1,2 @@
 test:ci --config=ci-test-env
-test:ci --test_timeout=60,300,900,4200
+test:ci --test_timeout=60,300,900,14700
diff --git a/pkg/BUILD.bazel b/pkg/BUILD.bazel
--- a/pkg/BUILD.bazel
+++ b/pkg/BUILD.bazel
@@ -1,3 +1,3 @@
 go_test(
-    size = "small",
+    size = "enormous",
     deadline = 60,
`

func reader(files map[string]string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		content, ok := files[path]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(content), nil
	}
}

func TestAppliedFindsEveryLineThePatchAddsInTheFileItNames(t *testing.T) {
	patched := map[string]string{
		".bazelrc":        "test:ci --config=ci-test-env\ntest:ci --test_timeout=60,300,900,14700\n",
		"pkg/BUILD.bazel": "go_test(\n    size = \"enormous\",\n    deadline = 60,\n",
	}
	if applied, err := Applied([]byte(twoFilePatch), reader(patched)); err != nil || !applied {
		t.Fatalf("Applied to a tree that holds both changes: %v, %v; want true", applied, err)
	}
	half := map[string]string{".bazelrc": patched[".bazelrc"], "pkg/BUILD.bazel": "go_test(\n    size = \"small\",\n    deadline = 60,\n"}
	if applied, err := Applied([]byte(twoFilePatch), reader(half)); err != nil || applied {
		t.Fatalf("Applied to a tree that holds one of its two changes: %v, %v; want false", applied, err)
	}
	if _, err := Applied([]byte(twoFilePatch), reader(map[string]string{".bazelrc": patched[".bazelrc"]})); err == nil {
		t.Fatal("Applied to a tree without pkg/BUILD.bazel gave no error")
	}
	if _, err := Applied([]byte("--- a/x\n+++ b/x\n@@ -1 +0,0 @@\n-gone\n"), reader(patched)); err == nil {
		t.Fatal("Applied of a patch that adds no line gave no error")
	}
}

func doneRun() fanouttest.ReplicaRun {
	var run fanouttest.ReplicaRun
	for n := range 8 {
		run.Slices = append(run.Slices, fanouttest.SliceRun{Slice: n, Done: true})
	}
	return run
}

func settled(t *testing.T, r Result) (Result, error) {
	t.Helper()
	err := r.Settle(runProcesses)
	return r, err
}

func TestSettleTakesASmokeWhoseSlicesAllPassedUnderTheBound(t *testing.T) {
	r, err := settled(t, Result{Mode: SmokeMode, Limits: boundLimits(), Run: doneRun(), Judged: fanouttest.Judged{Failures: []string{"slice 0 busiest_2m: 10 messages a second against 700"}}})
	if err != nil || !r.Pass || r.Expected != ExpectPass || len(r.Failures) != 0 {
		t.Fatalf("a smoke whose slices passed under the bound: %v, pass %v, expected %q, failures %q; want a pass that ignores the pace bars", err, r.Pass, r.Expected, r.Failures)
	}
}

func TestSettleRefusesASmokeWithASliceThatDidNotPass(t *testing.T) {
	run := doneRun()
	run.Slices[3].Done, run.Slices[3].Err = false, "context deadline exceeded"
	r, err := settled(t, Result{Mode: SmokeMode, Limits: boundLimits(), Run: run})
	if err == nil || r.Pass || !strings.Contains(strings.Join(r.Failures, "\n"), "slice 3") {
		t.Fatalf("a smoke with slice 3 unfinished: %v, pass %v, failures %q; want a failure naming slice 3", err, r.Pass, r.Failures)
	}
}

func TestSettleRefusesAReplicaThatExitedWithAnError(t *testing.T) {
	r, err := settled(t, Result{Mode: SmokeMode, Limits: boundLimits(), Run: doneRun(), Replica: Replica{ExitCode: 137, OOMKilled: true}})
	if err == nil || r.Pass || !strings.Contains(strings.Join(r.Failures, "\n"), "137") {
		t.Fatalf("a replica killed for its memory: %v, pass %v, failures %q; want a failure naming exit 137", err, r.Pass, r.Failures)
	}
}

func TestSettleTakesTheDaysPaceBarsOutsideTheSmoke(t *testing.T) {
	miss := fanouttest.Judged{Failures: []string{"replica day: 120.0 messages a second against 290"}}
	if r, err := settled(t, Result{Mode: DayMode, Limits: boundLimits(), Run: doneRun(), Judged: miss}); err == nil || r.Pass {
		t.Fatalf("a whole day that missed the pace: %v, pass %v; want a failure", err, r.Pass)
	}
	if r, err := settled(t, Result{Mode: DayMode, Limits: boundLimits(), Run: doneRun()}); err != nil || !r.Pass {
		t.Fatalf("a whole day that kept the pace under the bound: %v, pass %v; want a pass", err, r.Pass)
	}
}

func TestSettleTakesAFaultsWholeDayOnlyAsAMissOfThePaceUnderTheBound(t *testing.T) {
	miss := fanouttest.Judged{Failures: []string{"replica day: 120.0 messages a second against 290"}}
	r, err := settled(t, Result{Mode: DayMode, Fault: "one-copy-in-flight", Limits: boundLimits(), Run: doneRun(), Judged: miss})
	if err != nil || r.Pass || r.Expected != ExpectFail {
		t.Fatalf("the fault's day that missed the pace: %v, pass %v, expected %q; want the expected fail", err, r.Pass, r.Expected)
	}
	if _, err := settled(t, Result{Mode: DayMode, Fault: "one-copy-in-flight", Limits: boundLimits(), Run: doneRun()}); err == nil || !strings.Contains(err.Error(), "one-copy-in-flight") {
		t.Fatalf("the fault's day that kept the pace: %v, want an error naming the fault", err)
	}
	unbound := boundLimits()
	unbound.Before.MemoryMax = "max"
	if _, err := settled(t, Result{Mode: DayMode, Fault: "one-copy-in-flight", Limits: unbound, Run: doneRun(), Judged: miss}); err == nil {
		t.Fatal("the fault's day that missed the pace with no memory bound was taken as the expected fail")
	}
}

func TestSummarizeGivesTheVerdictTheBoundAndEachFailure(t *testing.T) {
	r, _ := settled(t, Result{Mode: DayMode, Fault: "one-copy-in-flight", Limits: boundLimits(), Run: doneRun(), Judged: fanouttest.Judged{Failures: []string{"replica day: 120.0 messages a second against 290"}}})
	summary := Summarize(r)
	for _, want := range []string{"pace FAIL (expected: fail)", "fault one-copy-in-flight", "cpu.max 200000 100000", "memory.max 8589934592", "1.50 cores", "failed: replica day: 120.0 messages a second against 290"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary lacks %q:\n%s", want, summary)
		}
	}
}

func TestWriteKeepsTheSummaryAndTheRecordInTheOutputs(t *testing.T) {
	r, _ := settled(t, Result{Mode: SmokeMode, Limits: boundLimits(), Run: doneRun(), Excluded: []Excluded{{Patch: "p.patch", Reason: "a measured run's"}}})
	dir := t.TempDir()
	summary, err := Write(r, dir)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	text, err := os.ReadFile(filepath.Join(dir, "summary.txt"))
	if err != nil || string(text) != summary || !strings.HasPrefix(summary, "pace PASS") {
		t.Fatalf("summary.txt %q, %v; want the summary Write gave, %q", text, err, summary)
	}
	data, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var back Result
	if err := json.Unmarshal(data, &back); err != nil || !back.Pass || len(back.Excluded) != 1 || back.Limits.Before.CPUMax != "200000 100000" {
		t.Fatalf("result.json reads back as %+v, %v; want the passed smoke with its excluded patch and its bound", back, err)
	}
}
