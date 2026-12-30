package pace

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

var measuredArrangement = fanouttest.Arrangement{Name: "measured", Sets: 1, Span: 2 * time.Minute, Paced: true, Bars: fanouttest.CopyBars}

func boundRun(a fanouttest.Arrangement) Result {
	r := Result{Arrangement: a, Limits: boundLimits(), Servers: Servers{SyncAlways: true, Minutes: []fanouttest.MinuteUse{{Container: 0.5, Machine: 0.2}, {Container: 0.6, Machine: 0.2}}, Wait: fanouttest.StreamEntries{Entries: 90, Messages: 500, Seconds: 1}}}
	for slice := range 8 {
		r.Run.Slices = append(r.Run.Slices, fanouttest.SliceRun{Slice: slice, Done: true})
		r.Judged.Slices = append(r.Judged.Slices, fanouttest.SliceJudged{Slice: slice})
	}
	return r
}

func TestSettleGivesEachRunItsOutcome(t *testing.T) {
	const missed = "slice 0 read 120.0 messages a second, want at least 290"
	for _, c := range []struct {
		name  string
		spoil func(*Result)
		want  string
		names string
	}{
		{"a run that kept every bar", func(*Result) {}, Passed, ""},
		{"a run that missed a bar", func(r *Result) { r.Judged.Failures = []string{missed} }, Missed, missed},
		{"a replica killed for its memory", func(r *Result) { r.Replica = Replica{ExitCode: 137, OOMKilled: true} }, Missed, "137"},
		{"a loader that was late and a missed bar", func(r *Result) {
			r.Judged.SentLate, r.Judged.Failures = "the loader sent 9 of 100 messages late", []string{missed}
		}, NoResult, "the loader sent 9"},
		{"messages stored late on a machine with room", func(r *Result) { r.Judged.LoggedLate = "the log stored 9 of 100 messages late" }, OnceMore, "the log stored 9"},
		{"the same for the second time in the window", func(r *Result) {
			r.Judged.LoggedLate, r.Repeated = "the log stored 9 of 100 messages late", true
		}, Missed, "second time"},
		{"messages stored late with room, and a bar missed from when they were sent", func(r *Result) {
			r.Judged.LoggedLate, r.Judged.FailuresFromSent = "the log stored 9 of 100 messages late", []string{missed}
		}, Missed, missed},
		{"messages stored late with room in a run that was stopped", func(r *Result) {
			r.Judged.LoggedLate, r.Run.Stopped = "the log stored 9 of 100 messages late", "the machine went away"
		}, NoResult, "the machine went away"},
		{"a bar missed only from when the messages were sent, with none stored late", func(r *Result) { r.Judged.FailuresFromSent = []string{missed} }, Passed, ""},
		{"messages stored late on a machine without room", func(r *Result) {
			r.Judged.LoggedLate, r.Servers.Minutes[1].Container = "the log stored 9 of 100 messages late", 0.81
		}, NoResult, "81%"},
		{"a missed bar and messages stored late without room", func(r *Result) {
			r.Judged.LoggedLate, r.Servers.Minutes[1].Machine = "the log stored 9 of 100 messages late", 0.81
			r.Judged.Failures = []string{missed}
		}, Missed, missed},
		{"a record without the machine's CPU in a minute", func(r *Result) { r.Servers.Minutes = r.Servers.Minutes[:1] }, NoResult, "the machine's CPU for 1 minutes"},
		{"a missed bar in a record without the machine's CPU in a minute", func(r *Result) {
			r.Servers.Minutes, r.Judged.Failures = r.Servers.Minutes[:1], []string{missed}
		}, Missed, missed},
		{"messages stored late in a record without the machine's CPU in a minute", func(r *Result) {
			r.Servers.Minutes, r.Judged.LoggedLate = r.Servers.Minutes[:1], "the log stored 9 of 100 messages late"
		}, NoResult, "the machine's CPU for 1 minutes"},
		{"a server that ended by itself", func(r *Result) {
			r.Servers.Ended, r.Run.Stopped = []string{"n2: exit status 1"}, "the log gave no answer"
		}, Missed, "n2: exit status 1"},
		{"a run that was stopped", func(r *Result) { r.Run.Stopped, r.Limits.After, r.Servers.Minutes = "the machine went away", nil, nil }, NoResult, "the machine went away"},
		{"a run that was stopped after it missed a bar", func(r *Result) {
			r.Run.Stopped, r.Judged.Failures, r.Limits.After = "the machine went away", []string{missed}, nil
		}, Missed, missed},
		{"a run that ended before it was judged", func(r *Result) { r.Ended = "the rig is gone" }, NoResult, "the rig is gone"},
		{"a missed bar with no bound of memory in the record", func(r *Result) { r.Limits.Before.MemoryMax = "max"; r.Judged.Failures = []string{missed} }, NoResult, "memory.max"},
		{"a record without a server's GOMAXPROCS", func(r *Result) { delete(r.Limits.Procs, runProcesses[1]) }, NoResult, "GOMAXPROCS"},
		{"a record without the servers' sync", func(r *Result) { r.Servers.SyncAlways = false }, NoResult, "sync each write"},
		{"a record without the leader's wait", func(r *Result) { r.Servers.Wait = fanouttest.StreamEntries{} }, NoResult, "leaders wait"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := boundRun(measuredArrangement)
			c.spoil(&r)
			err := r.Settle(runProcesses)
			if r.Outcome != c.want || (err == nil) != (c.want == Passed) {
				t.Fatalf("outcome %q with error %v, want %q", r.Outcome, err, c.want)
			}
			if err != nil && !strings.Contains(err.Error(), c.names) {
				t.Fatalf("the error %v does not name %q", err, c.names)
			}
		})
	}
}

func TestSettleTakesASmokeOfServersThatDoNotWait(t *testing.T) {
	r := boundRun(fanouttest.Arrangement{Name: fanouttest.Smoke, Sets: 1})
	r.Servers.Wait = fanouttest.StreamEntries{}
	if err := r.Settle(runProcesses); err != nil || r.Outcome != Passed {
		t.Fatalf("a smoke on servers whose leaders do not wait: %q, %v; want a pass", r.Outcome, err)
	}
}

func TestSettleTakesAFaultsMeasuredRunOnlyAsAMiss(t *testing.T) {
	r := boundRun(measuredArrangement)
	r.Fault, r.Judged.Failures = "one-copy-in-flight", []string{"slice 0 read 120.0 messages a second, want at least 290"}
	if err := r.Settle(runProcesses); err != nil || r.Outcome != Missed || r.Expected != Missed {
		t.Fatalf("the fault's run that missed the pace: %v, outcome %q, expected %q; want the expected miss", err, r.Outcome, r.Expected)
	}
	r.Judged.Failures = nil
	if err := r.Settle(runProcesses); err == nil || !strings.Contains(err.Error(), "one-copy-in-flight") {
		t.Fatalf("the fault's run that kept the pace: %v, want an error naming the fault", err)
	}
	r = boundRun(measuredArrangement)
	r.Fault, r.Judged.Failures, r.Limits.Before.MemoryMax = "one-copy-in-flight", []string{"slice 0 missed"}, "max"
	if err := r.Settle(runProcesses); err == nil {
		t.Fatal("the fault's run with no bound of memory was taken as the expected miss")
	}
}

func TestSummarizeGivesTheOutcomeTheBoundAndEachReason(t *testing.T) {
	r := boundRun(measuredArrangement)
	r.Fault, r.Judged.Failures = "one-copy-in-flight", []string{"slice 0 read 120.0 messages a second, want at least 290"}
	_ = r.Settle(runProcesses)
	summary := Summarize(r)
	for _, want := range []string{"pace MISS (expected: miss)", "fault one-copy-in-flight", "cpu.max 200000 100000", "memory.max 8589934592", "1.50 cores", "missed: slice 0 read 120.0 messages a second, want at least 290"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary lacks %q:\n%s", want, summary)
		}
	}
}

func TestWriteKeepsTheSummaryAndTheRecordInTheOutputs(t *testing.T) {
	r := boundRun(fanouttest.Arrangement{Name: fanouttest.Smoke, Sets: 1})
	r.Excluded = []Excluded{{Patch: "p.patch", Reason: "a measured run's"}}
	_ = r.Settle(runProcesses)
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
	if err := json.Unmarshal(data, &back); err != nil || back.Outcome != Passed || len(back.Excluded) != 1 || back.Limits.Before.CPUMax != "200000 100000" {
		t.Fatalf("result.json reads back as %+v, %v; want the passed smoke with its excluded patch and its bound", back, err)
	}
}
