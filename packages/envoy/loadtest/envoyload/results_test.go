package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const testHarnessCommit = "0123456789abcdef0123456789abcdef01234567"

func testRecorder(store ObjectStore, run, pod string, startedAt time.Time, executor string) *AttemptRecorder {
	return &AttemptRecorder{
		Store:      store,
		RunID:      run,
		PodUID:     pod,
		StartedAt:  startedAt,
		DeadlineAt: startedAt.Add(time.Hour),
		Job:        JobRecord{Namespace: "builds", Name: "envoy-harness-" + run + "-abcde", UID: "job-uid-" + run, PodName: "envoy-harness-" + run + "-abcde-" + pod},
		Run:        RunMeta{File: "runs/test.yaml", FileSHA256: sha256Hex([]byte("run file")), Checks: []string{"h-v-job"}, Observers: []string{"core"}},
		Harness:    HarnessMeta{Commit: testHarnessCommit, LoadgenSHA256: sha256Hex([]byte("loadgen")), GoVersion: "go1.27.3"},
		Execution:  ExecutionRecord{Executor: executor},
		PartSize:   64,
	}
}

func startedRecorder(t *testing.T, store ObjectStore, run, pod string, startedAt time.Time, executor string) *AttemptRecorder {
	t.Helper()
	rec := testRecorder(store, run, pod, startedAt, executor)
	if _, err := rec.WriteStarted(context.Background()); err != nil {
		t.Fatal(err)
	}
	return rec
}

func storedEnd(t *testing.T, store ObjectReader, object string) EndRecord {
	t.Helper()
	var end EndRecord
	if err := readJSON(context.Background(), store, object, "", &end); err != nil {
		t.Fatal(err)
	}
	return end
}

func stepNames(f *FinalizationRecord) []string {
	names := make([]string, len(f.Order))
	for i, s := range f.Order {
		names[i] = s.Step
	}
	return names
}

func failureKinds(failures []FailureRecord) []string {
	kinds := make([]string, len(failures))
	for i, f := range failures {
		kinds[i] = f.Kind
	}
	return kinds
}

func startHelperChild(t *testing.T, rec *AttemptRecorder, id, script string) *ProcessSpool {
	t.Helper()
	s, err := rec.StartChild(context.Background(), "helper", id, exec.Command("/bin/sh", "-c", script))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.Signal(os.Kill)
		s.Abandon()
	})
	return s
}

func TestFinalResultsRequireEveryOutputEOF(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("complete only once every child has ended", func(t *testing.T) {
		t.Parallel()
		store := newMemoryStore().at(AttemptPrefix("folder", "drain", "pod-1"))
		rec := startedRecorder(t, store, "drain", "pod-1", time.Now().UTC(), ExecutorLoad)
		holder := startHelperChild(t, rec, "holder", `printf 'holder done\n'`)
		follower := startHelperChild(t, rec, "follower", `trap 'printf "term\n"; exit 0' TERM
printf 'ready\n'
while :; do sleep 0.05; done`)
		third := startHelperChild(t, rec, "third", `trap 'sleep 0.3; printf "last words\n"; printf "err tail\n" >&2; exit 0' TERM
printf 'third ready\n'
while :; do sleep 0.05; done`)

		select {
		case <-holder.Done():
		case <-time.After(30 * time.Second):
			t.Fatal("the holder did not end")
		}
		testwait.Eventually(t, "the follower and the third child to handle their stop", func() bool {
			return follower.Output().Streams[0].Bytes > 0 && third.Output().Streams[0].Bytes > 0
		})
		select {
		case <-third.Done():
			t.Fatal("the third child ended before the finalization")
		default:
		}
		if p := third.Output().Problems(); !hasProblem(p, "no Wait result") || !hasProblem(p, "no EOF") {
			t.Fatalf("a live child's output has problems %q, want no Wait result and no EOF: it cannot be complete", p)
		}

		var mu sync.Mutex
		var ran []string
		var sawThirdEnd time.Time
		rec.Finalizers = []Finalizer{
			{Name: "drained", Observer: "core", Run: func(ctx context.Context, in *FinalizationInput) (FinalizerResult, error) {
				mu.Lock()
				defer mu.Unlock()
				ran = append(ran, "drained")
				for _, o := range in.Outputs {
					if p := o.Problems(); len(p) > 0 {
						return FinalizerResult{Verdict: VerdictFail, Record: map[string]any{"problems": p}}, nil
					}
					if o.InstanceID == "third" {
						sawThirdEnd = o.WaitResult.At
						got, err := ReconstructStream(ctx, store, o.Streams[0])
						if err != nil || !strings.HasSuffix(string(got), "last words\n") {
							return FinalizerResult{Verdict: VerdictFail, Record: map[string]any{"stdout": string(got)}}, err
						}
					}
				}
				return FinalizerResult{Verdict: VerdictPass, Record: map[string]any{"outputs": len(in.Outputs)}}, nil
			}},
			{Name: "second", Observer: "core", Run: func(context.Context, *FinalizationInput) (FinalizerResult, error) {
				mu.Lock()
				defer mu.Unlock()
				ran = append(ran, "second")
				return FinalizerResult{Verdict: VerdictPass}, nil
			}},
		}

		end, ref, err := rec.FinalizeAndPublish(ctx, FinalizeConfig{Bound: 20 * time.Second, LoadOffered: true})
		if err != nil {
			t.Fatal(err)
		}
		if end.Status != StatusComplete || len(end.Failures) != 0 || ref.Object != resultsObject {
			t.Fatalf("status %s failures %+v object %s, want a complete results.json", end.Status, end.Failures, ref.Object)
		}
		if !slices.Equal(ran, []string{"drained", "second"}) {
			t.Errorf("finalizers ran %v, want drained then second", ran)
		}
		for _, f := range end.Finalizers {
			if f.Verdict != VerdictPass || f.Record == nil {
				t.Errorf("finalizer %+v, want pass with a record", f)
			}
		}
		if len(end.ProcessOutput) != 3 {
			t.Fatalf("%d process outputs, want 3", len(end.ProcessOutput))
		}
		for _, o := range end.ProcessOutput {
			if p := o.Problems(); len(p) > 0 || !o.WaitResult.Succeeded() {
				t.Errorf("%s: problems %q, wait %+v", o.InstanceID, p, o.WaitResult)
			}
		}
		f := end.Finalization
		if want := []string{"workload_cut", "stop", "collect", "finalize_output", "finalizers", "write_results"}; !slices.Equal(stepNames(f), want) {
			t.Errorf("finalization order %v, want %v", stepNames(f), want)
		}
		if f.TimedOut || f.BoundS != 20 || f.Order[2].At.Before(sawThirdEnd) || sawThirdEnd.IsZero() {
			t.Errorf("finalization %+v: the collection must follow the third child's Wait at %s", f, sawThirdEnd)
		}
		if stored := storedEnd(t, store, resultsObject); stored.Status != StatusComplete || len(stored.ProcessOutput) != 3 {
			t.Errorf("stored results.json: status %s with %d outputs", stored.Status, len(stored.ProcessOutput))
		}
		if _, _, err := rec.FinalizeAndPublish(ctx, FinalizeConfig{}); err == nil {
			t.Error("a second FinalizeAndPublish did not fail")
		}
		if _, _, err := rec.WriteFailedBuild(ctx, []BuildResult{{Program: "listener", Error: new("late")}}, nil); err == nil {
			t.Error("a failed.json after results.json did not fail")
		}
		if names := store.names(); slices.Contains(names, failedObject) {
			t.Errorf("the attempt holds a second end object: %v", names)
		}
	})

	t.Run("a child past the bound", func(t *testing.T) {
		t.Parallel()
		store := newMemoryStore().at(AttemptPrefix("folder", "bound", "pod-1"))
		rec := startedRecorder(t, store, "bound", "pod-1", time.Now().UTC(), ExecutorLoad)
		stubborn := startHelperChild(t, rec, "stubborn", `trap '' TERM; printf 'stubborn\n'; exec sleep 60`)
		testwait.Eventually(t, "the child to start", func() bool { return stubborn.Output().Streams[0].Bytes > 0 })
		ran := false
		rec.Finalizers = []Finalizer{{Name: "never", Observer: "core", Run: func(context.Context, *FinalizationInput) (FinalizerResult, error) {
			ran = true
			return FinalizerResult{Verdict: VerdictPass}, nil
		}}}

		end, ref, err := rec.FinalizeAndPublish(ctx, FinalizeConfig{Bound: 300 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		if end.Status != StatusIncomplete || ref.Object != resultsObject || !slices.Contains(failureKinds(end.Failures), "finalization_timeout") {
			t.Fatalf("status %s object %s failures %+v, want incomplete with a finalization timeout", end.Status, ref.Object, end.Failures)
		}
		if !end.Finalization.TimedOut || ran || end.Finalizers[0].Verdict != VerdictIncomplete {
			t.Errorf("timed out %t, finalizer ran %t, verdict %s: no finalizer runs on incomplete evidence", end.Finalization.TimedOut, ran, end.Finalizers[0].Verdict)
		}
		w := end.ProcessOutput[0].WaitResult
		if w == nil || w.Signal == nil || *w.Signal != "killed" || w.ExitCode != nil {
			t.Errorf("the child past the bound has wait result %+v, want its kill", w)
		}
	})
}

func TestTheRunRecordStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bucket := newMemoryStore()
	now := time.Now().UTC()
	attempt := func(run, pod string) memoryStore { return bucket.at(AttemptPrefix("folder", run, pod)) }
	state := func(run string, jobEnded bool) RunState {
		t.Helper()
		st, err := ReadAttemptState(ctx, bucket, RunPrefix("folder", run), jobEnded)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	line := func(kind string) json.RawMessage {
		return json.RawMessage(`{"at": "` + now.Format(time.RFC3339Nano) + `", "kind": "` + kind + `", "n": 1}`)
	}

	a1 := startedRecorder(t, attempt("a1", "pod-1"), "a1", "pod-1", now, ExecutorLoad)
	if st := state("a1", false).Newest; st.Row != "A1" || st.State != StatusStarted || st.Started == nil || st.Started.Attempt.PodUID != "pod-1" {
		t.Errorf("A1: %+v", st)
	}
	if _, err := a1.WriteStarted(ctx); err == nil {
		t.Error("A1: a second started.json did not fail")
	}

	a2 := startedRecorder(t, attempt("a2", "pod-1"), "a2", "pod-1", now, ExecutorLoad)
	if _, err := a2.WriteEventPart(ctx, 1, []json.RawMessage{line("consumers")}); err == nil {
		t.Error("A2: events-1.jsonl before events-0.jsonl did not fail")
	}
	if _, err := a2.WriteEventPart(ctx, 0, []json.RawMessage{json.RawMessage(`{"at": "` + now.Format(time.RFC3339) + `"}`)}); err == nil {
		t.Error("A2: a line without kind did not fail")
	}
	for i := range 2 {
		if _, err := a2.WriteEventPart(ctx, i, []json.RawMessage{line("consumers"), line("heartbeat")}); err != nil {
			t.Fatal(err)
		}
	}
	if st := state("a2", false).Newest; st.Row != "A2" || !slices.Equal(st.EventParts, []string{"events-0.jsonl", "events-1.jsonl"}) {
		t.Errorf("A2: %+v", st)
	}
	if data, err := attempt("a2", "pod-1").ReadObject(ctx, "events-0.jsonl", ""); err != nil || bytes.Count(data, []byte("\n")) != 2 {
		t.Errorf("A2: events-0.jsonl is %q (%v), want two lines", data, err)
	}

	a3 := startedRecorder(t, attempt("a3", "pod-1"), "a3", "pod-1", now, ExecutorLoad)
	fetched := BuildResult{Program: "dispatch", Requested: BuildRequest{Kind: "commit", Value: testHarnessCommit}, BinarySHA256: new(sha256Hex([]byte("bin")))}
	if _, _, err := a3.WriteFailedBuild(ctx, []BuildResult{fetched}, nil); err == nil {
		t.Error("A3: failed.json with no failed build did not fail")
	}
	missing := BuildResult{Program: "listener", Requested: BuildRequest{Kind: "digest", Value: "registry.invalid/listener@sha256:" + strings.Repeat("0", 64)}, Error: new("manifest unknown")}
	end, ref, err := a3.WriteFailedBuild(ctx, []BuildResult{fetched, missing}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if end.Status != StatusFailed || end.LoadOffered || ref.Object != failedObject || !slices.Equal(failureKinds(end.Failures), []string{"build"}) || len(end.Builds) != 2 {
		t.Errorf("A3: status %s load %t object %s failures %+v", end.Status, end.LoadOffered, ref.Object, end.Failures)
	}
	if st := state("a3", true).Newest; st.Row != "A3" || st.State != StatusFailed || st.EndObject != failedObject || *st.End.Builds[1].Error != "manifest unknown" {
		t.Errorf("A3: %+v", st)
	}
	if _, err := a3.WriteEventPart(ctx, 0, nil); err == nil {
		t.Error("A3: an event part after the end record did not fail")
	}

	a4 := startedRecorder(t, attempt("a4", "pod-1"), "a4", "pod-1", now, ExecutorLoad)
	if end, _, err := a4.FinalizeAndPublish(ctx, FinalizeConfig{Bound: 5 * time.Second, LoadOffered: true}); err != nil || end.Status != StatusComplete {
		t.Fatalf("A4: status %s (%v)", end.Status, err)
	}
	if st := state("a4", true).Newest; st.Row != "A4" || st.State != StatusComplete || st.EndObject != resultsObject {
		t.Errorf("A4: %+v", st)
	}
	a4i := startedRecorder(t, attempt("a4i", "pod-1"), "a4i", "pod-1", now, ExecutorLoad)
	a4i.Finalizers = []Finalizer{{Name: "fails", Observer: "core", Run: func(context.Context, *FinalizationInput) (FinalizerResult, error) {
		return FinalizerResult{Verdict: VerdictFail, Record: map[string]any{"clause": "x"}}, nil
	}}}
	if end, _, err := a4i.FinalizeAndPublish(ctx, FinalizeConfig{Bound: 5 * time.Second}); err != nil || end.Status != StatusIncomplete {
		t.Fatalf("A4 with a failing finalizer: status %s (%v)", end.Status, err)
	}
	if st := state("a4i", true).Newest; st.Row != "A4" || st.State != StatusIncomplete {
		t.Errorf("A4 incomplete: %+v", st)
	}

	startedRecorder(t, attempt("a5", "pod-1"), "a5", "pod-1", now, ExecutorLoad)
	if st := state("a5", false).Newest; st.State != StatusStarted || st.Row != "A1" {
		t.Errorf("A5 while the Job runs: %+v", st)
	}
	if st := state("a5", true).Newest; st.State != "killed" || st.Row != "A5" || st.End != nil {
		t.Errorf("A5: %+v", st)
	}

	startedRecorder(t, attempt("a6", "pod-1"), "a6", "pod-1", now.Add(-10*time.Minute), ExecutorLoad)
	a6 := startedRecorder(t, attempt("a6", "pod-2"), "a6", "pod-2", now, ExecutorLoad)
	if _, _, err := a6.FinalizeAndPublish(ctx, FinalizeConfig{Bound: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	st := state("a6", true)
	if !st.Retried || st.Newest.PodUID != "pod-2" || st.Newest.Row != "A4" || len(st.Earlier) != 1 || st.Earlier[0].PodUID != "pod-1" || st.Earlier[0].Row != "A5" {
		t.Errorf("A6: %+v", st)
	}

	a7 := startedRecorder(t, attempt("a7", "pod-1"), "a7", "pod-1", now, ExecutorLoad)
	end, ref, err = a7.FinalizeAndPublish(ctx, FinalizeConfig{Bound: 5 * time.Second, CutShort: true, LoadOffered: true})
	if err != nil {
		t.Fatal(err)
	}
	if end.Status != StatusCutShort || ref.Object != resultsObject || !slices.Contains(failureKinds(end.Failures), "cut_short") {
		t.Errorf("A7: status %s object %s failures %+v", end.Status, ref.Object, end.Failures)
	}
	if st := state("a7", true).Newest; st.Row != "A7" || st.State != StatusCutShort {
		t.Errorf("A7: %+v", st)
	}

	if _, err := ReadAttemptState(ctx, bucket, RunPrefix("folder", "none"), true); err == nil {
		t.Error("a run with no attempt read with no error")
	}
}

func TestExternalTestExecutionRetainsItsRealExitAndArtifacts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binDir := t.TempDir()
	binary := filepath.Join(binDir, "tool")
	if err := testexec.WriteFile(binary, []byte("binary bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := func(mode, script string) ExternalTestSpec {
		return ExternalTestSpec{
			SourceCommit:      testHarnessCommit,
			Argv:              []string{"/bin/sh", "-c", script},
			Env:               map[string]string{"OUT": "$RUN/out/result.txt", "DSN": "$LEGION_TEST_PG_DSN", "KEEP": "$HOME/$RUNNER ${RUN}x", "LEGION_TEST_PG_DSN": "postgres://another.invalid/shared"},
			MaxDurationS:      60,
			ExpectedArtifacts: []string{"out/result.txt"},
			Mode:              mode,
		}
	}
	const writeArtifact = `[ "$LEGION_TEST_PG_DSN" = "$DSN" ] || exit 17; mkdir -p "$(dirname "$OUT")" && printf 'artifact %s\n' "$DSN" > "$OUT" && printf 'KEEP=%s\n' "$KEEP"`
	type run struct {
		end    EndRecord
		store  memoryStore
		runDir string
	}
	runExternal := func(t *testing.T, name string, s ExternalTestSpec, finalizers ...Finalizer) run {
		t.Helper()
		store := newMemoryStore().at(AttemptPrefix("folder", name, "pod-1"))
		rec := startedRecorder(t, store, name, "pod-1", time.Now().UTC(), ExecutorExternalTest)
		rec.Finalizers = finalizers
		runDir := t.TempDir()
		executor, ok := LookupExecutor(ExecutorExternalTest)
		if !ok {
			t.Fatal("external_test is not a registered executor")
		}
		end, err := executor(ctx, ExecutorInput{Recorder: rec, ExternalTest: ExternalTestConfig{
			Spec:        s,
			Dir:         runDir,
			RunDir:      runDir,
			PostgresDSN: "postgres://test-dsn",
			BaseEnv:     []string{"PATH=" + os.Getenv("PATH"), "HOME=/nowhere", "LEGION_TEST_PG_DSN=postgres://inherited.invalid/shared"},
			Binaries:    []string{binary},
			Bound:       20 * time.Second,
		}})
		if err != nil {
			t.Fatal(err)
		}
		requireStoredRecordSchema(t, store, startedObject)
		object := resultsObject
		if end.Status == StatusFailed {
			object = failedObject
		}
		requireStoredRecordSchema(t, store, object)
		if _, _, err := rec.FinalizeAndPublish(ctx, FinalizeConfig{}); err == nil {
			t.Error("a second end after the external test did not fail")
		}
		return run{end: end, store: store, runDir: runDir}
	}

	if _, ok := LookupExecutor(ExecutorLoad); !ok {
		t.Error("load is not a registered executor")
	}
	if got := ExpandExternalTestEnv(map[string]string{"A": "$RUN/x", "B": "${RUN}", "C": "$RUNNER", "D": "$LEGION_TEST_PG_DSN", "E": "$OTHER"}, "/run", "dsn"); !slices.Equal(got, []string{"A=/run/x", "B=/run", "C=$RUNNER", "D=dsn", "E=$OTHER"}) {
		t.Errorf("expanded env %q", got)
	}

	t.Run("exit 0 with its artifact", func(t *testing.T) {
		t.Parallel()
		r := runExternal(t, "ok", spec("capture", writeArtifact))
		x := r.end.Execution
		if r.end.Status != StatusComplete || !r.end.Succeeded() || len(r.end.Failures) != 0 {
			t.Fatalf("status %s succeeded %t failures %+v, want a complete success", r.end.Status, r.end.Succeeded(), r.end.Failures)
		}
		if x.Exit == nil || x.Exit.Code == nil || *x.Exit.Code != 0 || x.Exit.TimedOut || x.InstanceID == nil || *x.InstanceID != "external-test" {
			t.Errorf("exit %+v instance %v", x.Exit, x.InstanceID)
		}
		if len(x.Artifacts) != 1 || x.Artifacts[0].Path != "out/result.txt" || x.Artifacts[0].Object != "artifacts/out/result.txt" || len(x.MissingArtifacts) != 0 {
			t.Fatalf("artifacts %+v missing %v", x.Artifacts, x.MissingArtifacts)
		}
		if data, err := r.store.ReadObject(ctx, "artifacts/out/result.txt", x.Artifacts[0].ObjectGeneration); err != nil || string(data) != "artifact postgres://test-dsn\n" {
			t.Errorf("stored artifact %q (%v)", data, err)
		}
		if x.ExternalTest.Env["OUT"] != "$RUN/out/result.txt" || x.ExternalTest.Env["DSN"] != "$LEGION_TEST_PG_DSN" || x.ExternalTest.Mode != "capture" {
			t.Errorf("the record keeps env %v mode %s, want each value as written", x.ExternalTest.Env, x.ExternalTest.Mode)
		}
		if len(x.Binaries) != 1 || x.Binaries[0].Name != "tool" || x.Binaries[0].SHA256 != sha256Hex([]byte("binary bytes")) {
			t.Errorf("binaries %+v", x.Binaries)
		}
		stdout, err := ReconstructStream(ctx, r.store, r.end.ProcessOutput[0].Streams[0])
		if want := "KEEP=$HOME/$RUNNER " + r.runDir + "x\n"; err != nil || string(stdout) != want {
			t.Errorf("stdout %q (%v), want %q: only $RUN and $LEGION_TEST_PG_DSN expand", stdout, err, want)
		}
		if stored := storedEnd(t, r.store, resultsObject); !stored.Succeeded() || *stored.Execution.Exit.Code != 0 {
			t.Errorf("the stored record reads %+v", stored.Execution)
		}
	})

	t.Run("exit 0 without its artifact", func(t *testing.T) {
		t.Parallel()
		r := runExternal(t, "missing", spec("normal", `printf 'no artifact\n'`))
		x := r.end.Execution
		if r.end.Succeeded() || r.end.Status == StatusComplete || !slices.Equal(x.MissingArtifacts, []string{"out/result.txt"}) || len(x.Artifacts) != 0 {
			t.Fatalf("status %s succeeded %t missing %v artifacts %+v, want no success", r.end.Status, r.end.Succeeded(), x.MissingArtifacts, x.Artifacts)
		}
		if *x.Exit.Code != 0 || !slices.Contains(failureKinds(r.end.Failures), "missing_artifact") {
			t.Errorf("exit %+v failures %+v", x.Exit, r.end.Failures)
		}
	})

	for _, mode := range []string{"normal", "native_control"} {
		t.Run("a real exit 1 in "+mode, func(t *testing.T) {
			t.Parallel()
			r := runExternal(t, "exit1-"+strings.ReplaceAll(mode, "_", "-"), spec(mode, writeArtifact+"; exit 1"))
			x := r.end.Execution
			if x.Exit == nil || x.Exit.Code == nil || *x.Exit.Code != 1 || x.Exit.Signal != nil || r.end.Succeeded() {
				t.Fatalf("exit %+v succeeded %t, want the actual exit 1", x.Exit, r.end.Succeeded())
			}
			if w := r.end.ProcessOutput[0].WaitResult; w.ExitCode == nil || *w.ExitCode != 1 {
				t.Errorf("wait result %+v, want exit 1", w)
			}
			if r.end.Status != StatusComplete || len(x.Artifacts) != 1 || x.ExternalTest.Mode != mode {
				t.Errorf("status %s artifacts %+v mode %s: the attempt stored its evidence", r.end.Status, x.Artifacts, x.ExternalTest.Mode)
			}
			if stored := storedEnd(t, r.store, resultsObject); *stored.Execution.Exit.Code != 1 || stored.Succeeded() {
				t.Errorf("the stored record reads exit %+v", stored.Execution.Exit)
			}
		})
	}

	t.Run("a failing finalizer", func(t *testing.T) {
		t.Parallel()
		var drained ProcessOutput
		var judgedAt time.Time
		r := runExternal(t, "finalizer", spec("normal", writeArtifact+"; sleep 0.2"), Finalizer{Name: "judge", Observer: "core", Run: func(_ context.Context, in *FinalizationInput) (FinalizerResult, error) {
			drained, judgedAt = in.Outputs[0], time.Now().UTC()
			return FinalizerResult{Verdict: VerdictFail, Record: map[string]any{"why": "planted"}}, nil
		}})
		if r.end.Status == StatusComplete || r.end.Succeeded() || r.end.Finalizers[0].Verdict != VerdictFail || !slices.Contains(failureKinds(r.end.Failures), "finalizer") {
			t.Fatalf("status %s succeeded %t finalizers %+v failures %+v, want no success", r.end.Status, r.end.Succeeded(), r.end.Finalizers, r.end.Failures)
		}
		if p := drained.Problems(); len(p) > 0 || drained.WaitResult == nil || judgedAt.Before(drained.WaitResult.At) {
			t.Errorf("the finalizer judged output with problems %q at %s, before the child's Wait", p, judgedAt)
		}
		if r.end.Finalization.CompletedAt.Before(judgedAt) || *r.end.Execution.Exit.Code != 0 {
			t.Errorf("the record completed at %s, the finalizer judged at %s", r.end.Finalization.CompletedAt, judgedAt)
		}
	})

	t.Run("a command that cannot start", func(t *testing.T) {
		t.Parallel()
		s := spec("normal", "")
		s.Argv = []string{filepath.Join(binDir, "absent")}
		r := runExternal(t, "nostart", s)
		x := r.end.Execution
		if r.end.Status != StatusFailed || x.InstanceID != nil || x.Exit != nil || r.end.Succeeded() {
			t.Fatalf("status %s instance %v exit %+v, want failed with no child", r.end.Status, x.InstanceID, x.Exit)
		}
		data, err := r.store.ReadObject(ctx, failedObject, "")
		if err != nil {
			t.Fatal(err)
		}
		var raw struct {
			Execution map[string]json.RawMessage `json:"execution"`
		}
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		if string(raw.Execution["instance_id"]) != "null" || string(raw.Execution["exit"]) != "null" || string(raw.Execution["artifacts"]) != "[]" {
			t.Errorf("failed.json execution %s: instance_id and exit must be null, never invented", data)
		}
	})

	t.Run("a descriptor that leaves $RUN", func(t *testing.T) {
		t.Parallel()
		s := spec("normal", "true")
		s.ExpectedArtifacts = []string{"../outside"}
		rec := startedRecorder(t, newMemoryStore(), "refused", "pod-1", time.Now().UTC(), ExecutorExternalTest)
		if _, err := rec.RunExternalTest(ctx, ExternalTestConfig{Spec: s, RunDir: t.TempDir()}); err == nil || errors.Is(err, ErrPreconditionFailed) {
			t.Errorf("an artifact outside $RUN: %v, want a refusal", err)
		}
	})
}

func requireStoredRecordSchema(t *testing.T, store ObjectReader, object string) {
	t.Helper()
	if err := storedRecordSchemaError(t, store, object); err != nil {
		t.Fatal(err)
	}
}

func resultsSchema(t *testing.T, fragment string) *jsonschema.Schema {
	t.Helper()
	schemaBytes, err := os.ReadFile("testdata/results-v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaBytes))
	if err != nil {
		t.Fatal(err)
	}
	const location = "urn:envoyload:results-v1"
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(location + fragment)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func storedRecordSchemaError(t *testing.T, store ObjectReader, object string) error {
	t.Helper()
	fragment := ""
	if object == startedObject {
		fragment = "#/$defs/started"
	}
	schema := resultsSchema(t, fragment)
	data, err := store.ReadObject(context.Background(), object, "")
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(value); err != nil {
		return fmt.Errorf("%s violates its serialized record schema:\n%v\n%s", object, err, data)
	}
	return nil
}

func loadTestSections(t *testing.T) LoadSections {
	t.Helper()
	return LoadSections{
		Cluster: runTestJSON(t, map[string]any{
			"nats_server_version": "2.15.3", "chart_archive": map[string]string{"path": "nats/chart.tgz", "sha256": sha256Hex(nil)},
			"config_sha256": sha256Hex(nil), "servers": []any{}, "accounts": []any{}, "streams": []any{},
		}),
		Programs: json.RawMessage("[]"), ProgramsNotRun: json.RawMessage("[]"), Routes: json.RawMessage("[]"),
		NotRun: json.RawMessage("[]"), Phases: json.RawMessage("[]"), Steps: json.RawMessage("[]"), Processes: json.RawMessage("[]"),
		Recipients:    runTestJSON(t, NewRecipientLedger().changes()),
		ConsumerReads: runTestJSON(t, R3ConsumerReads{IntervalS: 10, MaxGapS: new(float64(0)), Streams: map[string]R3StreamReads{}}),
		StoredRows:    json.RawMessage("null"),
		Events:        json.RawMessage("{}"), Faults: json.RawMessage("{}"), Drives: json.RawMessage("{}"),
	}
}

func TestSerializedLoadRecordsIncludeAbsentSections(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status, variant string
		checks          []string
	}{
		{StatusComplete, VariantNormal, []string{"h-v-job"}},
		{StatusIncomplete, VariantNormal, []string{"h-v-job"}},
		{StatusCutShort, VariantNormal, []string{"h-v-job"}},
		{StatusComplete, VariantUnrelayedPlant, []string{"h-v-events"}},
		{StatusComplete, VariantRepairWindow, []string{"h-v-counters"}},
		{StatusComplete, VariantGaugeTwoProcess, []string{"h-v-traffic"}},
		{StatusComplete, VariantGaugeBindingExpiry, []string{"h-v-traffic"}},
	} {
		name := row.status + "-" + row.variant
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := newMemoryStore()
			rec := testRecorder(store, "nullable-"+name, "pod-1", time.Now().UTC(), ExecutorLoad)
			rec.Run.Checks, rec.Run.Variant = row.checks, row.variant
			if _, err := rec.WriteStarted(context.Background()); err != nil {
				t.Fatal(err)
			}
			sections := loadTestSections(t)
			cfg := FinalizeConfig{Load: &sections, CutShort: row.status == StatusCutShort}
			if row.status == StatusIncomplete {
				cfg.Failures = []FailureRecord{{Kind: "workload", Detail: "the workload stopped before completion"}}
			}
			end, _, err := rec.FinalizeAndPublish(context.Background(), cfg)
			if err != nil || end.Status != row.status || end.Run.Variant != row.variant {
				t.Fatalf("status=%s variant=%s error=%v, want %s of variant %s", end.Status, end.Run.Variant, err, row.status, row.variant)
			}
			requireStoredRecordSchema(t, store, startedObject)
			requireStoredRecordSchema(t, store, resultsObject)
		})
	}
}

// A load record's cluster is null only where its attempt observed no cluster. The schema takes a
// null cluster in a cut_short, incomplete or failed record that offered no load, as one whose
// progress watch ended it before its cluster answered, and refuses it in a complete record and in
// one that offered load. Each row's record with its observed cluster is taken, so the null cluster
// alone decides a refusal. A record without its cluster is refused.
func TestTheSchemaTakesANullClusterOnlyFromARecordThatObservedNone(t *testing.T) {
	t.Parallel()
	record := func(t *testing.T, run, status string, offered bool, cluster json.RawMessage) memoryStore {
		t.Helper()
		store := newMemoryStore()
		rec := startedRecorder(t, store, run, "pod-1", time.Now().UTC(), ExecutorLoad)
		sections := loadTestSections(t)
		sections.Cluster = cluster
		cfg := FinalizeConfig{Load: &sections, LoadOffered: offered, CutShort: status == StatusCutShort, Failed: status == StatusFailed}
		if status == StatusIncomplete || status == StatusFailed {
			cfg.Failures = []FailureRecord{{Kind: "workload", Detail: "the workload stopped before completion"}}
		}
		end, _, err := rec.FinalizeAndPublish(context.Background(), cfg)
		if err != nil || end.Status != status || end.LoadOffered != offered {
			t.Fatalf("status=%s load_offered=%t error=%v, want %s with load_offered %t", end.Status, end.LoadOffered, err, status, offered)
		}
		return store
	}
	for _, row := range []struct {
		run     string
		status  string
		offered bool
		takes   bool
	}{
		{"cut-short-without-load", StatusCutShort, false, true},
		{"incomplete-without-load", StatusIncomplete, false, true},
		{"failed-without-load", StatusFailed, false, true},
		{"complete-without-load", StatusComplete, false, false},
		{"complete-with-load", StatusComplete, true, false},
		{"cut-short-with-load", StatusCutShort, true, false},
		{"incomplete-with-load", StatusIncomplete, true, false},
		{"failed-with-load", StatusFailed, true, false},
	} {
		t.Run(row.run, func(t *testing.T) {
			t.Parallel()
			object := resultsObject
			if row.status == StatusFailed {
				object = failedObject
			}
			observed := record(t, row.run+"-observed", row.status, row.offered, loadTestSections(t).Cluster)
			if err := storedRecordSchemaError(t, observed, object); err != nil {
				t.Fatalf("the record with its observed cluster is refused: %v", err)
			}
			null := record(t, row.run+"-null", row.status, row.offered, json.RawMessage("null"))
			switch err := storedRecordSchemaError(t, null, object); {
			case row.takes && err != nil:
				t.Fatalf("a %s record with load_offered %t and a null cluster is refused: %v", row.status, row.offered, err)
			case !row.takes && err == nil:
				t.Fatalf("a %s record with load_offered %t and a null cluster is taken", row.status, row.offered)
			}
		})
	}
	t.Run("cut-short-without-cluster", func(t *testing.T) {
		t.Parallel()
		store := record(t, "cut-short-without-cluster", StatusCutShort, false, nil)
		if err := storedRecordSchemaError(t, store, resultsObject); err == nil {
			t.Fatal("a cut_short load record without its cluster is taken")
		}
	})
}

type finalizationStoreFunc func(context.Context, string, string, []byte) (ObjectRef, error)

func (f finalizationStoreFunc) InsertOnce(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
	return f(ctx, object, contentType, data)
}

type finalizationTestDeadline struct {
	context.Context
	done chan struct{}
	at   time.Time
}

func (c *finalizationTestDeadline) Deadline() (time.Time, bool) { return c.at, true }
func (c *finalizationTestDeadline) Done() <-chan struct{}       { return c.done }
func (c *finalizationTestDeadline) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestFinalizationBoundsShutdownEvidenceAndPublication(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"shutdown", "artifact", "publication"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ctx := &finalizationTestDeadline{Context: context.Background(), done: make(chan struct{}), at: time.Now().Add(time.Hour)}
			defer func() {
				select {
				case <-ctx.done:
				default:
					close(ctx.done)
				}
			}()
			memory := newMemoryStore()
			rec := startedRecorder(t, memory, "bounded-"+phase, "pod-1", time.Now().UTC(), ExecutorExternalTest)
			entered := make(chan context.Context, 1)
			writes := 0
			rec.Store = finalizationStoreFunc(func(writeCtx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
				writes++
				if phase == "publication" || object == "artifacts/stalled" {
					entered <- writeCtx
					<-writeCtx.Done()
					return ObjectRef{}, writeCtx.Err()
				}
				deadline, ok := writeCtx.Deadline()
				if !ok || deadline.After(rec.DeadlineAt) || deadline.After(time.Now().Add(DeadlineReserve)) || writeCtx.Err() != nil {
					return ObjectRef{}, errors.New("failure publication has no live deadline inside the reserve")
				}
				return memory.InsertOnce(writeCtx, object, contentType, data)
			})
			finalizers := 0
			rec.Finalizers = []Finalizer{{Name: "must-not-run", Observer: "core", Run: func(context.Context, *FinalizationInput) (FinalizerResult, error) {
				finalizers++
				return FinalizerResult{Verdict: VerdictPass}, nil
			}}}
			runDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(runDir, "stalled"), []byte("artifact"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := FinalizeConfig{ShutdownEvidence: func(evidenceCtx context.Context, _ []ProcessOutput, _ *ExecutionRecord, _ *LoadSections) []FailureRecord {
				if phase == "shutdown" {
					entered <- evidenceCtx
					<-evidenceCtx.Done()
				} else if phase == "artifact" {
					_, _, failures := rec.storeArtifacts(evidenceCtx, runDir, []string{"stalled"})
					return failures
				}
				return nil
			}}
			type result struct {
				end EndRecord
				err error
			}
			finished := make(chan result, 1)
			go func() {
				end, _, err := rec.FinalizeAndPublish(ctx, cfg)
				finished <- result{end, err}
			}()
			blocked := testwait.Receive(t, "the finalization to reach its held I/O", entered)
			deadline, ok := blocked.Deadline()
			if !ok || deadline.After(time.Now().Add(DefaultFinalizationBound)) {
				t.Errorf("%s has no deadline inside the successful finalization bound", phase)
			}
			close(ctx.done)
			got := testwait.Receive(t, "the held finalization to return after its deadline", finished)
			if !got.end.Finalization.TimedOut || got.end.Status != StatusIncomplete || !slices.Contains(failureKinds(got.end.Failures), "finalization_timeout") {
				t.Errorf("timeout returned status=%s finalization=%+v failures=%+v", got.end.Status, got.end.Finalization, got.end.Failures)
			}
			if phase == "publication" {
				if !errors.Is(got.err, context.DeadlineExceeded) || writes != 1 {
					t.Errorf("ambiguous publication: error=%v writes=%d; want deadline error and no retry", got.err, writes)
				}
				if _, err := memory.ReadObject(context.Background(), resultsObject, ""); !errors.Is(err, ErrNotFound) {
					t.Errorf("a stalled publication unexpectedly stored an end: %v", err)
				}
			} else {
				if got.err != nil || finalizers != 0 || storedEnd(t, memory, resultsObject).Status != StatusIncomplete {
					t.Errorf("failure publication: error=%v finalizers=%d", got.err, finalizers)
				}
			}
		})
	}
}

func TestAFailedEndPublicationIsNotRetried(t *testing.T) {
	t.Parallel()
	rec := startedRecorder(t, newMemoryStore(), "publication-error", "pod-1", time.Now().UTC(), ExecutorExternalTest)
	want := errors.New("ambiguous storage error")
	writes := 0
	rec.Store = finalizationStoreFunc(func(context.Context, string, string, []byte) (ObjectRef, error) {
		writes++
		return ObjectRef{}, want
	})
	if _, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{}); !errors.Is(err, want) || writes != 1 {
		t.Errorf("publication error=%v writes=%d, want the original error and one write", err, writes)
	}
}

func TestExpiredReserveBoundsFailurePublication(t *testing.T) {
	t.Parallel()
	rec := startedRecorder(t, newMemoryStore(), "expired-reserve", "pod-1", time.Now().UTC(), ExecutorExternalTest)
	rec.DeadlineAt = time.Now().Add(-time.Second)
	writes := 0
	rec.Store = finalizationStoreFunc(func(ctx context.Context, _, _ string, _ []byte) (ObjectRef, error) {
		writes++
		<-ctx.Done()
		return ObjectRef{}, ctx.Err()
	})
	end, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{Bound: -time.Second})
	if !errors.Is(err, context.DeadlineExceeded) || writes != 1 || !end.Finalization.TimedOut || end.Status != StatusIncomplete {
		t.Errorf("expired failure publication: error=%v writes=%d status=%s finalization=%+v", err, writes, end.Status, end.Finalization)
	}
}

func TestShutdownEvidenceRefreshesLoadBeforeFinalizersWithoutReopeningTheRecorder(t *testing.T) {
	t.Parallel()
	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprintf("broken-%t", broken), func(t *testing.T) {
			t.Parallel()
			store := newMemoryStore()
			rec := startedRecorder(t, store, fmt.Sprintf("shutdown-load-%t", broken), "pod-1", time.Now().UTC(), ExecutorLoad)
			load := LoadSections{Programs: json.RawMessage(`[{"ended_at":null}]`)}
			calls, finalizers := 0, 0
			var lateWrite error
			rec.Finalizers = []Finalizer{{Name: "shutdown-load", Observer: "core", Run: func(_ context.Context, in *FinalizationInput) (FinalizerResult, error) {
				finalizers++
				if in.Load == nil || string(in.Load.Programs) != `[{"ended_at":"stopped"}]` || len(in.Execution.Artifacts) != 1 {
					return FinalizerResult{}, fmt.Errorf("finalizer got stale shutdown evidence: %+v", in)
				}
				in.Load.Programs[0] = '!'
				return FinalizerResult{Verdict: VerdictPass}, nil
			}}}
			cfg := FinalizeConfig{Load: &load, ShutdownEvidence: func(ctx context.Context, _ []ProcessOutput, execution *ExecutionRecord, sections *LoadSections) []FailureRecord {
				calls++
				sections.Programs = json.RawMessage(`[{"ended_at":"stopped"}]`)
				_, lateWrite = rec.WriteEventPart(ctx, 0, []json.RawMessage{workloadRaw(workloadEventLine{At: time.Now().UTC(), Kind: "late_event"})})
				ref, err := rec.Store.InsertOnce(ctx, "artifacts/shutdown.json", "application/json", []byte(`{"stopped":true}`))
				if err != nil {
					return []FailureRecord{{Kind: "artifact", Detail: err.Error()}}
				}
				execution.Artifacts = append(execution.Artifacts, ArtifactRef{Path: "shutdown.json", ObjectRef: ref})
				if broken {
					return []FailureRecord{{Kind: "shutdown", Detail: "cleanup failed"}}
				}
				return nil
			}}
			end, _, err := rec.FinalizeAndPublish(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if lateWrite == nil || !strings.Contains(lateWrite.Error(), "after the attempt's end began") {
				t.Errorf("ordinary late event write answered %v, want the recorder's ending refusal", lateWrite)
			}
			wantFinalizers, wantStatus := 1, StatusComplete
			if broken {
				wantFinalizers, wantStatus = 0, StatusIncomplete
			}
			if calls != 1 || finalizers != wantFinalizers || end.Status != wantStatus || string(end.Programs) != `[{"ended_at":"stopped"}]` {
				t.Errorf("shutdown calls %d, finalizers %d, status %s, programs %s, failures %+v", calls, finalizers, end.Status, end.Programs, end.Failures)
			}
			if _, _, err := rec.FinalizeAndPublish(context.Background(), cfg); err == nil || calls != 1 {
				t.Errorf("repeated finalization answered %v after %d shutdown calls", err, calls)
			}
			if stored := storedEnd(t, store, resultsObject); string(stored.Programs) != string(end.Programs) || len(stored.Execution.Artifacts) != 1 {
				t.Errorf("stored shutdown evidence differs: %+v", stored)
			}
		})
	}
}

// The one bound of an attempt's end counts from the workload cut, whatever ran between the cut and
// the finalization's start: the shutdown evidence and the end's upload both get that deadline, and
// an end whose stop used it up admits no finalizer and says so.
func TestTheFinalizationsDeadlineCountsFromTheWorkloadCut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		since  time.Duration
		status string
	}{
		{"part of the bound is spent", 50 * time.Second, StatusComplete},
		{"the whole bound is spent", DefaultFinalizationBound + time.Second, StatusIncomplete},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				memory := newMemoryStore()
				rec := startedRecorder(t, memory, "cut-deadline", "pod-1", time.Now().UTC(), ExecutorLoad)
				var published time.Time
				rec.Store = finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
					published, _ = ctx.Deadline()
					return memory.InsertOnce(ctx, object, contentType, data)
				})
				ran := 0
				rec.Finalizers = []Finalizer{{Name: "counted", Observer: ObserverCore, Run: func(context.Context, *FinalizationInput) (FinalizerResult, error) {
					ran++
					return FinalizerResult{Verdict: VerdictPass}, nil
				}}}
				cut := time.Now().Add(-row.since)
				var evidence time.Time
				end, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{WorkloadCutAt: cut, LoadOffered: true,
					ShutdownEvidence: func(ctx context.Context, _ []ProcessOutput, _ *ExecutionRecord, _ *LoadSections) []FailureRecord {
						evidence, _ = ctx.Deadline()
						return nil
					}})
				if err != nil {
					t.Fatal(err)
				}
				want := cut.Add(DefaultFinalizationBound)
				if !evidence.Equal(want) {
					t.Errorf("the shutdown evidence has the deadline %v, want %v: the bound from the cut", evidence, want)
				}
				spent := row.status == StatusIncomplete
				if end.Status != row.status || end.Finalization.TimedOut != spent || (ran == 0) != spent {
					t.Errorf("status %s, timed out %t, %d finalizers ran; want %s", end.Status, end.Finalization.TimedOut, ran, row.status)
				}
				if spent {
					want = cut.Add(DeadlineReserve)
				}
				if !published.Equal(want) {
					t.Errorf("the end's upload has the deadline %v, want %v", published, want)
				}
			})
		})
	}
}

// A child's output that storage never takes ends with the finalization's bound, as every other
// upload does: the upload is ended, and the end says that the output is incomplete.
func TestTheFinalizationEndsAChildsStalledUpload(t *testing.T) {
	t.Parallel()
	memory := newMemoryStore()
	rec := testRecorder(memory, "stalled-output", "pod-1", time.Now().UTC(), ExecutorLoad)
	uploads := make(chan context.Context, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	rec.Store = finalizationStoreFunc(func(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
		if !strings.HasPrefix(object, "output/") {
			return memory.InsertOnce(ctx, object, contentType, data)
		}
		uploads <- ctx
		select {
		case <-ctx.Done():
			return ObjectRef{}, ctx.Err()
		case <-release:
			return ObjectRef{}, errors.New("the upload outlived its attempt")
		}
	})
	if _, err := rec.WriteStarted(context.Background()); err != nil {
		t.Fatal(err)
	}
	startHelperChild(t, rec, "stalled", `printf 'last words\n'`)
	upload := testwait.Receive(t, "the child's output to reach storage", uploads)
	end, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{Bound: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if upload.Err() == nil {
		t.Error("the child's upload still waits on storage after the attempt's end")
	}
	if end.Status != StatusIncomplete || !slices.Contains(failureKinds(end.Failures), "process_output") || end.ProcessOutput[0].Streams[0].Flushed {
		t.Errorf("status %s, failures %v, output %+v; want an incomplete attempt whose output was not flushed", end.Status, end.Failures, end.ProcessOutput)
	}
}
