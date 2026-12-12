package envoyload

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/testexec"
)

// apiProofT0 is the fake export's clock: each time it writes is an offset of it in seconds.
var apiProofT0 = time.Date(2026, 12, 12, 8, 14, 0, 0, time.UTC)

func apiProofAt(offset float64) string {
	return apiProofT0.Add(time.Duration(offset * float64(time.Second))).Format(time.RFC3339Nano)
}

func apiProofSec(offset float64) float64 { return float64(apiProofT0.Unix()) + offset }

// apiProofPrivateDSN is the fake private Postgres of the Job, and apiProofAttemptDSN the
// attempt's own, which the native command must never be given.
const (
	apiProofPrivateDSN = "postgres://postgres@localhost:55434/postgres?host=%2Fprivate&sslmode=disable"
	apiProofAttemptDSN = "postgres://postgres@localhost:55433/postgres?host=%2Fattempt&sslmode=disable"
)

// fakeAPIProofCut is one /metrics answer or registry text of the fake bank: its four lifetime
// parts as served (an empty one left out), its lifetime start and cut time as offsets of
// apiProofT0, one family's attempts, answers and balance, and cut_valid.
type fakeAPIProofCut struct {
	parts                      [4]string
	start, at                  float64
	attempts, answers, balance int
	valid                      string
}

func (c fakeAPIProofCut) text() string {
	var b strings.Builder
	b.WriteString("# TYPE envoy_jetstream_api_lifetime_id gauge\n")
	for i, p := range c.parts {
		if p != "" {
			fmt.Fprintf(&b, "envoy_jetstream_api_lifetime_id{part=\"%d\"} %s\n", i, p)
		}
	}
	seconds := func(offset float64) string { return strconv.FormatFloat(apiProofSec(offset), 'e', -1, 64) }
	fmt.Fprintf(&b, "# TYPE envoy_jetstream_api_lifetime_start_seconds gauge\nenvoy_jetstream_api_lifetime_start_seconds %s\n", seconds(c.start))
	fmt.Fprintf(&b, "# TYPE envoy_jetstream_api_attempts_total counter\nenvoy_jetstream_api_attempts_total{family=\"STREAM.INFO\",origin=\"sdk\",caller=\"none\"} %d\n", c.attempts)
	fmt.Fprintf(&b, "# TYPE envoy_jetstream_api_answers_total counter\nenvoy_jetstream_api_answers_total{family=\"STREAM.INFO\",origin=\"sdk\",caller=\"none\",code=\"none\"} %d\n", c.answers)
	fmt.Fprintf(&b, "# TYPE envoy_jetstream_api_unresolved_balance gauge\nenvoy_jetstream_api_unresolved_balance{family=\"INFO\"} 0\nenvoy_jetstream_api_unresolved_balance{family=\"STREAM.INFO\"} %d\n", c.balance)
	fmt.Fprintf(&b, "# TYPE envoy_jetstream_api_cut_timestamp_seconds gauge\nenvoy_jetstream_api_cut_timestamp_seconds %s\n", seconds(c.at))
	fmt.Fprintf(&b, "# TYPE envoy_jetstream_api_cut_valid gauge\nenvoy_jetstream_api_cut_valid %s\n", c.valid)
	return b.String()
}

// fakeAPIProofRun is what a fake native command leaves: the export as
// cmd/dispatch/jsapi_proof_export_test.go writes it, go test -v's output and the exit. omit drops
// a case from both, omitGo its verdict line from the output alone; skip finishes a case skipped;
// fail fails one step, its case and the test; old and closing are J9's restart cuts.
type fakeAPIProofRun struct {
	omit, omitGo, skip, fail            string
	noExport, noTests, exportIncomplete bool
	old, closing                        fakeAPIProofCut
	exit                                int
}

func passingAPIProofRun() fakeAPIProofRun {
	return fakeAPIProofRun{
		old:     fakeAPIProofCut{parts: [4]string{"11", "12", "13", "14"}, start: 0.5, at: 1.0005, attempts: 3, answers: 3, balance: 0, valid: "1"},
		closing: fakeAPIProofCut{parts: [4]string{"21", "22", "23", "4294967295"}, start: 2.5, at: 3.0005, attempts: 2, answers: 1, balance: 1, valid: "1"},
	}
}

// apiProofFakeSteps are the steps of a fake case after its setup step; a case not listed has
// one step of its own. The listed ones are the real names a control names.
var apiProofFakeSteps = map[string][]string{
	"J1":         {"J1 native coded answers and direct-header fixtures: closing cut", "J1 native coded answers and direct-header fixtures: exact delta"},
	"J5":         {"J5 draining legacy: exact delta"},
	"J9":         {apiProofClosingCut, "J9 restart: fresh-prefix bounds"},
	"counts_off": {"J5_J6 counts-on/off native parity"},
}

func apiProofFakeStepsOf(id string) []string {
	if steps, ok := apiProofFakeSteps[id]; ok {
		return steps
	}
	return []string{id + " fake step: exact delta"}
}

// write writes the run under dir: export/ (unless noExport), output and exit.
func (r fakeAPIProofRun) write(t *testing.T, dir string) {
	t.Helper()
	export := filepath.Join(dir, "export")
	objects := 0
	object := func(name, text string) map[string]any {
		path := filepath.Join(export, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		objects++
		return map[string]any{"object": name, "bytes": len(text), "sha256": sha256Hex([]byte(text))}
	}
	if err := os.MkdirAll(export, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []map[string]any{{"record": "export_started", "schema": 1, "test": apiProofTest, "at": apiProofAt(0), "sources": []any{}, "catalogue": map[string]any{"series": listenertest.APIMetricNames}}}
	var out, summary strings.Builder
	out.WriteString("=== RUN   " + apiProofTest + "\n")
	failed := false
	for _, c := range apiProofCases {
		if c.id == r.omit {
			continue
		}
		test := apiProofTest + "/" + c.test
		_, subtest, _ := strings.Cut(c.test, "/")
		fmt.Fprintf(&out, "=== RUN   %s\n", test)
		lines = append(lines, map[string]any{"record": "case_started", "case": c.id, "test": test, "nested": false, "subtest": subtest, "started_at": apiProofAt(0.01)})
		caseFailed := false
		for _, step := range append([]string{c.test + ": setup"}, apiProofFakeStepsOf(c.id)...) {
			result := "passed"
			if step == r.fail {
				result, caseFailed = "failed", true
				fmt.Fprintf(&out, "    jsapi_live_test.go:1: %s: planted failure\n", step)
			}
			lines = append(lines, map[string]any{"record": "assertion", "case": c.id, "test": test, "id": step, "result": result, "message": "", "opened_at": apiProofAt(0.01), "closed_at": apiProofAt(0.02), "cuts": nil, "cuts_read": 0})
		}
		if c.id == "J9" {
			texts := map[string]any{}
			for name, cut := range map[string]fakeAPIProofCut{
				"initial": {parts: [4]string{"31", "32", "33", "34"}, start: 0.1, at: 0.2, attempts: 1, answers: 0, balance: 1, valid: "1"},
				"normal":  {parts: [4]string{"31", "32", "33", "34"}, start: 0.1, at: 0.25, attempts: 1, answers: 0, balance: 1, valid: "1"},
				"final":   {parts: [4]string{"31", "32", "33", "34"}, start: 0.1, at: 0.3, attempts: 2, answers: 2, balance: 0, valid: "1"},
			} {
				texts[name] = object("cuts/fake-J9-"+name+".prom", cut.text())
			}
			metricsCut := func(label string, index int, host string, cut fakeAPIProofCut, from, to float64) map[string]any {
				return map[string]any{"record": "cut", "case": "J9", "test": test, "label": label, "source": "metrics_response", "host": host, "response_index": index,
					"response": object(fmt.Sprintf("metrics/%06d.prom", index), cut.text()), "request_started_at": apiProofAt(from), "response_completed_at": apiProofAt(to),
					"recorder_before": nil, "recorder_after": nil, "background_before": nil, "background_after": nil}
			}
			lines = append(lines,
				map[string]any{"record": "cut", "case": "J9", "test": test, "label": c.test + ": setup", "source": "registry_text", "texts": texts, "events_before": []any{}, "events_after": []any{}},
				metricsCut(apiProofOldCut, 1, "127.0.0.1:41000", r.old, 1.0, 1.001),
				map[string]any{"record": "host_time", "case": "J9", "test": test, "label": apiProofHostBefore, "seconds": apiProofSec(2), "at": apiProofAt(2)},
				metricsCut(apiProofClosingCut, 2, "127.0.0.1:42000", r.closing, 3.0, 3.001),
				map[string]any{"record": "host_time", "case": "J9", "test": test, "label": apiProofHostAfter, "seconds": apiProofSec(4), "at": apiProofAt(4)},
			)
		}
		verdict, word := "passed", "PASS"
		if caseFailed {
			verdict, word, failed = "failed", "FAIL", true
		}
		if c.id == r.skip {
			word = "SKIP"
		}
		lines = append(lines, map[string]any{"record": "case_finished", "case": c.id, "test": test, "nested": false, "finished_at": apiProofAt(0.03), "verdict": verdict, "skipped": c.id == r.skip})
		if c.id != r.omitGo {
			fmt.Fprintf(&summary, "    --- %s: %s (0.01s)\n", word, test)
		}
	}
	var failures []string
	if r.exportIncomplete {
		failures = []string{"write metrics/000003.prom: no space left on device"}
	}
	lines = append(lines, map[string]any{"record": "export_finished", "at": apiProofAt(5), "test_failed": failed, "complete": !r.exportIncomplete, "failures": failures, "objects": objects})
	root := "PASS"
	if failed {
		root = "FAIL"
	}
	fmt.Fprintf(&out, "--- %s: %s (1.00s)\n%s%s\n", root, apiProofTest, summary.String(), root)
	if r.noTests {
		out.Reset()
		out.WriteString("testing: warning: no tests to run\nPASS\n")
	}
	if !r.noExport {
		var stream bytes.Buffer
		for _, l := range lines {
			data, err := json.Marshal(l)
			if err != nil {
				t.Fatal(err)
			}
			stream.Write(append(data, '\n'))
		}
		if err := os.WriteFile(filepath.Join(export, apiProofStream), stream.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	} else if err := os.RemoveAll(export); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"output": out.String(), "exit": strconv.Itoa(r.exit)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// fakeAPIProofResult is one run of the executor with a fake go on PATH.
type fakeAPIProofResult struct {
	end         EndRecord
	store       memoryStore
	runDir      string
	source      string
	invocations []string
}

// runFakeAPIProof runs the api_accounting executor for one attempt with a fake go first on PATH,
// which logs each invocation (its arguments, directory, export setting and database) and leaves
// run's evidence, and a fake private Postgres. The source checkout holds the committed control
// inputs. It sets PATH, so its test runs alone.
func runFakeAPIProof(t *testing.T, name, mode string, knobs map[string]any, expectFail []string, run fakeAPIProofRun) fakeAPIProofResult {
	t.Helper()
	bin, fixture, source, runDir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	run.write(t, fixture)
	log := filepath.Join(fixture, "invocations")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s|%%s|%%s|%%s\n' "$*" "$PWD" "$ENVOY_API_PROOF_DIR" "$DISPATCH_TEST_DATABASE_URL" >> '%[1]s'
if [ -d '%[2]s/export' ]; then mkdir -p "$ENVOY_API_PROOF_DIR" && cp -R '%[2]s/export/.' "$ENVOY_API_PROOF_DIR/"; fi
cat '%[2]s/output'
exit "$(cat '%[2]s/exit')"
`, log, fixture)
	if err := testexec.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	inputs, err := filepath.Glob("controls/api-proof-*.json")
	if err != nil {
		t.Fatal(err)
	}
	controls := filepath.Join(controlsRoot(source), "controls")
	if err := os.MkdirAll(controls, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, in := range inputs {
		data, err := os.ReadFile(in)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(controls, filepath.Base(in)), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	store := newMemoryStore().at(AttemptPrefix("folder", name, "pod-1"))
	rec := testRecorder(store, name, "pod-1", time.Now().UTC(), ExecutorAPIAccounting)
	rec.Run.Checks, rec.Run.Knobs, rec.Run.ExpectFail = []string{apiProofCheck}, knobs, expectFail
	spec := ExternalTestSpec{SourceCommit: testHarnessCommit, Argv: slices.Clone(apiProofArgv), Env: maps.Clone(apiProofEnv), MaxDurationS: 600, ExpectedArtifacts: apiProofArtifacts(mode), Mode: mode}
	rec.Execution.ExternalTest = new(spec.clone())
	if _, err := rec.WriteStarted(ctx); err != nil {
		t.Fatal(err)
	}
	x := apiProofExecutor{
		postgres: func(context.Context, *AttemptRecorder, string) (apiProofPostgres, error) {
			return apiProofPostgres{DSN: apiProofPrivateDSN, Settings: "postgres -c max_connections=1030", Dir: "/private"}, nil
		},
		toolchain: func(context.Context, string) (string, error) { return "go1.fake", nil },
		source: func(context.Context, *AttemptRecorder, string, string, string) (string, error) {
			return "", errors.New("no source copy is made in this test")
		},
	}
	end, err := x.run(ctx, ExecutorInput{Recorder: rec, Bound: 20 * time.Second, ExternalTest: ExternalTestConfig{
		Spec: spec, Dir: source, RunDir: runDir, PostgresDSN: apiProofAttemptDSN, Bound: 20 * time.Second,
	}})
	if err != nil {
		t.Fatal(err)
	}
	object := resultsObject
	if end.Status == StatusFailed {
		object = failedObject
	}
	requireStoredRecordSchema(t, store, object)
	var invocations []string
	if data, err := os.ReadFile(log); err == nil {
		invocations = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return fakeAPIProofResult{end: end, store: store, runDir: runDir, source: source, invocations: invocations}
}

// apiProofRecordOf is the executor finalizer's verdict and its record.
func apiProofRecordOf(t *testing.T, end EndRecord) (apiProofRecord, string) {
	t.Helper()
	for _, f := range end.Finalizers {
		if f.Name != apiProofFinalizerName {
			continue
		}
		data, err := json.Marshal(f.Record)
		if err != nil {
			t.Fatal(err)
		}
		var rec apiProofRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		return rec, f.Verdict
	}
	t.Fatalf("the record has no finalizer %s: %+v", apiProofFinalizerName, end.Finalizers)
	return apiProofRecord{}, ""
}

func apiProofCaseOf(t *testing.T, r apiProofRunResult, id string) apiProofCaseResult {
	t.Helper()
	i := slices.IndexFunc(r.Cases, func(c apiProofCaseResult) bool { return c.Case == id })
	if i < 0 {
		t.Fatalf("the ledger has no case %s: %+v", id, r.Cases)
	}
	return r.Cases[i]
}

func apiProofHasProblem(problems []string, about string) bool {
	return slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, about) })
}

// The executor runs H10A's one native command, once, from the head's packages/envoy with the
// export setting and the Job's private Postgres, keeps the command's real exit and each case's
// verdict, stores the export whole, and passes only a run whose every case passed.
func TestTheAPIProofExecutorRunsTheNativeCommandOnceAndKeepsItsCases(t *testing.T) {
	ctx := context.Background()
	t.Run("every case passes", func(t *testing.T) {
		r := runFakeAPIProof(t, "passing", apiProofModeNormal, nil, nil, passingAPIProofRun())
		if len(r.invocations) != 1 {
			t.Fatalf("go ran %d times %q, want the native command once", len(r.invocations), r.invocations)
		}
		got := strings.Split(r.invocations[0], "|")
		if want := []string{strings.Join(apiProofArgv[1:], " "), r.source, filepath.Join(r.runDir, apiProofExportDir), apiProofPrivateDSN}; !slices.Equal(got, want) {
			t.Errorf("go ran as %q, want %q: the native command from packages/envoy with the export setting and the private database", got, want)
		}
		x := r.end.Execution
		if r.end.Status != StatusComplete || !r.end.Succeeded() || x.Executor != ExecutorAPIAccounting || x.Exit == nil || x.Exit.Code == nil || *x.Exit.Code != 0 {
			t.Fatalf("status %s succeeded %t executor %s exit %+v failures %+v, want a complete success", r.end.Status, r.end.Succeeded(), x.Executor, x.Exit, r.end.Failures)
		}
		if x.ExternalTest == nil || !slices.Equal(x.ExternalTest.Argv, apiProofArgv) || !maps.Equal(x.ExternalTest.Env, apiProofEnv) {
			t.Errorf("the record's descriptor %+v, want the native command as written", x.ExternalTest)
		}
		if x.Extension["mode"] != apiProofModeNormal || x.Extension["source_commit"] != testHarnessCommit || x.Extension["schema"] == nil {
			t.Errorf("extension %v, want the mode and the exact head", x.Extension)
		}
		if len(x.Artifacts) != 1 || x.Artifacts[0].Path != apiProofExportDir+"/"+apiProofStream {
			t.Errorf("artifacts %+v, want the export's stream", x.Artifacts)
		}
		proof, verdict := apiProofRecordOf(t, r.end)
		if verdict != VerdictPass || proof.Verdict != VerdictPass || len(proof.Native.Problems) > 0 {
			t.Fatalf("the finalizer's verdict %s, record %s, problems %q, want pass", verdict, proof.Verdict, proof.Native.Problems)
		}
		if proof.Native.TestsRun != 1 || proof.Native.Root != "pass" || proof.Native.Exit == nil || *proof.Native.Exit.Code != 0 {
			t.Errorf("tests run %d, root %s, exit %+v", proof.Native.TestsRun, proof.Native.Root, proof.Native.Exit)
		}
		for _, c := range apiProofCases {
			got := apiProofCaseOf(t, proof.Native, c.id)
			if got.Go != "pass" || got.Verdict != "passed" || !got.Started || !got.Finished || got.Skipped || got.Assertions == 0 {
				t.Errorf("case %s: %+v, want it run and passed in both go's output and the export", c.id, got)
			}
		}
		if proof.Archive == nil {
			t.Fatal("the record names no archive of the export")
		}
		data, err := r.store.ReadObject(ctx, proof.Archive.Object, proof.Archive.ObjectGeneration)
		if err != nil {
			t.Fatal(err)
		}
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for tr := tar.NewReader(zr); ; {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, h.Name)
		}
		for _, want := range []string{"api-proof/api-proof.jsonl", "api-proof/metrics/000002.prom", "api-proof/cuts/fake-J9-final.prom"} {
			if !slices.Contains(names, want) {
				t.Errorf("the archive holds %q, want %s", names, want)
			}
		}
	})

	t.Run("a failing case keeps its exit 1", func(t *testing.T) {
		run := passingAPIProofRun()
		run.fail, run.exit = "J4 fake step: exact delta", 1
		r := runFakeAPIProof(t, "failing", apiProofModeNormal, nil, nil, run)
		x := r.end.Execution
		if x.Exit == nil || x.Exit.Code == nil || *x.Exit.Code != 1 || r.end.Succeeded() || r.end.Status == StatusComplete {
			t.Fatalf("exit %+v succeeded %t status %s, want the real exit 1 and no success", x.Exit, r.end.Succeeded(), r.end.Status)
		}
		proof, verdict := apiProofRecordOf(t, r.end)
		if verdict != VerdictFail || proof.Verdict != VerdictFail {
			t.Errorf("verdict %s, record %s, want fail", verdict, proof.Verdict)
		}
		if got := apiProofCaseOf(t, proof.Native, "J4"); got.Go != "fail" || got.Verdict != "failed" || len(got.Failed) != 1 || got.Failed[0].Assertion != run.fail {
			t.Errorf("case J4 %+v, want its failed step kept", got)
		}
		if got := apiProofCaseOf(t, proof.Native, "J5"); got.Go != "pass" {
			t.Errorf("case J5 %+v, want the other cases kept as they ran", got)
		}
	})
}

// A run whose native output or export lacks a case, skips one, ran no test, or whose export is
// incomplete or absent is incomplete, never a pass.
func TestTheAPIProofExecutorRefusesNativeOutputThatLacksACaseOrAnArtifact(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*fakeAPIProofRun)
		about  string
	}{
		{"a case absent from the export and the output", func(r *fakeAPIProofRun) { r.omit = "J7" }, "J7"},
		{"a case absent from go's output", func(r *fakeAPIProofRun) { r.omitGo = "J3" }, "J3"},
		{"a skipped case", func(r *fakeAPIProofRun) { r.skip = "J6" }, "J6"},
		{"an incomplete export", func(r *fakeAPIProofRun) { r.exportIncomplete = true }, "export"},
		{"no test ran", func(r *fakeAPIProofRun) { r.noTests = true }, "no test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := passingAPIProofRun()
			tc.change(&run)
			r := runFakeAPIProof(t, "refused", apiProofModeNormal, nil, nil, run)
			proof, verdict := apiProofRecordOf(t, r.end)
			if verdict != VerdictIncomplete || proof.Verdict != VerdictIncomplete || r.end.Succeeded() || r.end.Status == StatusComplete {
				t.Fatalf("verdict %s, record %s, succeeded %t, status %s: want incomplete", verdict, proof.Verdict, r.end.Succeeded(), r.end.Status)
			}
			if !apiProofHasProblem(proof.Native.Problems, tc.about) {
				t.Errorf("problems %q name nothing of %s", proof.Native.Problems, tc.about)
			}
		})
	}

	t.Run("no export", func(t *testing.T) {
		run := passingAPIProofRun()
		run.noExport = true
		r := runFakeAPIProof(t, "noexport", apiProofModeNormal, nil, nil, run)
		x := r.end.Execution
		if r.end.Succeeded() || r.end.Status == StatusComplete || !slices.Equal(x.MissingArtifacts, []string{apiProofExportDir + "/" + apiProofStream}) {
			t.Fatalf("status %s missing %v, want the missing export's incomplete attempt", r.end.Status, x.MissingArtifacts)
		}
		if _, verdict := apiProofRecordOf(t, r.end); verdict != VerdictIncomplete {
			t.Errorf("the finalizer's verdict %s, want incomplete", verdict)
		}
		if len(r.invocations) != 1 {
			t.Errorf("go ran %d times, want once", len(r.invocations))
		}
	})
}

// The executor runs side B's J9 completeness copies on the native cuts it stored: each check
// passes on a coherent export, fails on an incoherent cut, and a saved-input control's copy fails
// its named check while the unmodified export passes.
func TestTheAPIProofExecutorRunsTheJ9CopiesOnTheNativeArtifacts(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{apiLifetimeIDMetric, apiLifetimeStartMetric} {
		if !slices.Contains(listenertest.APIMetricNames, name) {
			t.Errorf("%s is not among listenertest.APIMetricNames %q", name, listenertest.APIMetricNames)
		}
	}
	rowsOf := func(c apiProofCompleteness, check string) []apiProofCompletenessRow {
		var rows []apiProofCompletenessRow
		for _, r := range c.Rows {
			if r.Check == check {
				rows = append(rows, r)
			}
		}
		return rows
	}

	t.Run("the native cuts", func(t *testing.T) {
		r := runFakeAPIProof(t, "j9", apiProofModeNormal, nil, nil, passingAPIProofRun())
		proof, _ := apiProofRecordOf(t, r.end)
		c := proof.Native.Completeness
		if c.Verdict != VerdictPass || c.ReaderCommit != testHarnessCommit {
			t.Fatalf("completeness %s by %s, rows %+v, want pass by the head's reader", c.Verdict, c.ReaderCommit, c.Rows)
		}
		for _, check := range apiProofChecks {
			rows := rowsOf(c, check)
			if len(rows) == 0 {
				t.Errorf("no %s row", check)
			}
			for _, row := range rows {
				if row.Verdict != VerdictPass {
					t.Errorf("row %+v, want pass", row)
				}
			}
		}
	})

	for _, tc := range []struct {
		name    string
		change  func(*fakeAPIProofCut)
		check   string
		verdict string
	}{
		{"a stored balance other than A - R - F", func(c *fakeAPIProofCut) { c.balance = 5 }, apiCheckBalance, VerdictIncomplete},
		{"an invalid cut", func(c *fakeAPIProofCut) { c.valid = "0" }, apiCheckBalance, VerdictIncomplete},
		{"a part out of the uint32 range", func(c *fakeAPIProofCut) { c.parts[1] = "4294967296" }, apiCheckFourParts, VerdictIncomplete},
		{"a cut time before the lifetime's start", func(c *fakeAPIProofCut) { c.start = 3.2 }, apiCheckTimeOrder, VerdictIncomplete},
		{"a served time past host_after", func(c *fakeAPIProofCut) { c.start, c.at = 4.5, 4.6 }, apiCheckHostBracket, VerdictFail},
		{"a restart that keeps the old lifetime", func(c *fakeAPIProofCut) { c.parts = [4]string{"11", "12", "13", "14"} }, apiCheckOneLifetime, VerdictFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := passingAPIProofRun()
			tc.change(&run.closing)
			r := runFakeAPIProof(t, "j9-bad", apiProofModeNormal, nil, nil, run)
			proof, verdict := apiProofRecordOf(t, r.end)
			c := proof.Native.Completeness
			if c.Verdict == VerdictPass || verdict == VerdictPass || r.end.Succeeded() {
				t.Fatalf("completeness %s, verdict %s: the incoherent closing cut passed", c.Verdict, verdict)
			}
			if !slices.ContainsFunc(rowsOf(c, tc.check), func(row apiProofCompletenessRow) bool { return row.Verdict == tc.verdict }) {
				t.Errorf("rows %+v, want a %s row %s", c.Rows, tc.check, tc.verdict)
			}
		})
	}

	for _, id := range apiProofInputControls {
		t.Run(id, func(t *testing.T) {
			data, err := os.ReadFile("controls/api-proof-" + id + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var input apiProofInput
			if err := json.Unmarshal(data, &input); err != nil {
				t.Fatal(err)
			}
			knobs := map[string]any{knobAPIProofControl: "controls/api-proof-" + id + ".json", knobAPIProofCase: "J9", knobAPIProofStep: input.RequiredFailure.Check}
			r := runFakeAPIProof(t, id, apiProofModeInput, knobs, []string{apiClauseCompleteness}, passingAPIProofRun())
			if len(r.invocations) != 1 {
				t.Fatalf("go ran %d times, want the native command once: the copy reads its artifacts", len(r.invocations))
			}
			proof, verdict := apiProofRecordOf(t, r.end)
			if verdict != VerdictPass || proof.Control == nil || !proof.Control.Matched || !proof.Control.OriginalPassed || !proof.Control.TargetExecuted || !proof.Control.TargetFailed {
				t.Fatalf("verdict %s control %+v problems %q, want the copy matched", verdict, proof.Control, proof.Problems)
			}
			if proof.Native.Completeness.Verdict != VerdictPass || proof.Copy == nil {
				t.Fatalf("the original's completeness %s, copy %+v", proof.Native.Completeness.Verdict, proof.Copy)
			}
			if !slices.ContainsFunc(rowsOf(proof.Copy.Completeness, input.RequiredFailure.Check), func(row apiProofCompletenessRow) bool { return row.Verdict != VerdictPass }) {
				t.Errorf("the copy's rows %+v, want its %s to fail", proof.Copy.Completeness.Rows, input.RequiredFailure.Check)
			}
			stored, err := r.store.ReadObject(ctx, proof.Copy.Stream.Object, proof.Copy.Stream.ObjectGeneration)
			if err != nil {
				t.Fatal(err)
			}
			closingCuts := 0
			for line := range strings.Lines(string(stored)) {
				if strings.Contains(line, `"label":"`+apiProofClosingCut+`"`) && strings.Contains(line, `"record":"cut"`) {
					closingCuts++
				}
			}
			switch input.Transformation.Op {
			case "remove_record":
				if closingCuts != 0 {
					t.Errorf("the stored copy still holds the closing cut")
				}
			case "remove_sample":
				if closingCuts != 1 || proof.Copy.Object == nil {
					t.Fatalf("the stored copy holds %d closing cuts and object %+v", closingCuts, proof.Copy.Object)
				}
				changed, err := r.store.ReadObject(ctx, proof.Copy.Object.Object, proof.Copy.Object.ObjectGeneration)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(changed), `part="2"`) || !strings.Contains(string(changed), `part="3"`) {
					t.Errorf("the copy's /metrics answer %q, want part 2 alone removed", changed)
				}
			}
			if proof.Copy.SourceSHA256 == "" || proof.Copy.Transformation.Op != input.Transformation.Op {
				t.Errorf("the copy keeps source %q and transformation %+v", proof.Copy.SourceSHA256, proof.Copy.Transformation)
			}
		})
	}
}

// A source control's patch is checked and applied in a git worktree of the exact head, apart from
// the source checkout, each step a recorded child; a patch that does not apply is refused at its
// check and patches nothing. It sets TMPDIR, where the worktrees go, so it runs alone.
func TestASourceControlPatchesAWorktreeOfTheHeadAlone(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	ctx := context.Background()
	repo := newBaselineRepo(t)
	const file = "packages/envoy/internal/bus/jsapi.go"
	head := repo.commit("the head's source", file)
	source := filepath.Join(repo.dir, "packages", "envoy")
	patch := func(t *testing.T, from string) string {
		path := filepath.Join(t.TempDir(), "control.patch")
		body := "control header line\ndiff --git a/" + file + " b/" + file + "\n--- a/" + file + "\n+++ b/" + file + "\n@@ -1 +1 @@\n-" + from + "\n+the control's source\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	read := func(t *testing.T, path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	children := func(t *testing.T, rec *AttemptRecorder) []string {
		end, _, err := rec.FinalizeAndPublish(ctx, FinalizeConfig{Bound: 20 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, o := range end.ProcessOutput {
			if !o.WaitResult.Succeeded() {
				ids = append(ids, o.InstanceID+" failed")
				continue
			}
			ids = append(ids, o.InstanceID)
		}
		return ids
	}

	t.Run("a patch that applies", func(t *testing.T) {
		rec := startedRecorder(t, newMemoryStore(), "worktree", "pod-1", time.Now().UTC(), ExecutorAPIAccounting)
		dir, err := prepareAPIProofSource(ctx, rec, source, head, patch(t, "the head's source"))
		if err != nil {
			t.Fatal(err)
		}
		if dir == source || !strings.HasSuffix(dir, filepath.Join("packages", "envoy")) {
			t.Fatalf("the control's packages/envoy is %s, want a worktree's apart from %s", dir, source)
		}
		if got := read(t, filepath.Join(dir, "internal", "bus", "jsapi.go")); got != "the control's source\n" {
			t.Errorf("the worktree holds %q, want the patched source", got)
		}
		if got := read(t, filepath.Join(source, "internal", "bus", "jsapi.go")); got != "the head's source\n" {
			t.Errorf("the source checkout holds %q: it was patched", got)
		}
		if got := repo.git("-C", dir, "rev-parse", "HEAD"); got != head {
			t.Errorf("the worktree is at %s, want the head %s", got, head)
		}
		if got, want := children(t, rec), []string{"api-proof-worktree", "api-proof-apply-check", "api-proof-apply"}; !slices.Equal(got, want) {
			t.Errorf("recorded children %q, want %q", got, want)
		}
	})

	t.Run("a patch that does not apply", func(t *testing.T) {
		rec := startedRecorder(t, newMemoryStore(), "noapply", "pod-1", time.Now().UTC(), ExecutorAPIAccounting)
		dir, err := prepareAPIProofSource(ctx, rec, source, head, patch(t, "another source"))
		if err == nil || dir != "" || !strings.Contains(err.Error(), "api-proof-apply-check") {
			t.Fatalf("dir %q, error %v: want the check's refusal", dir, err)
		}
		if got := read(t, filepath.Join(source, "internal", "bus", "jsapi.go")); got != "the head's source\n" {
			t.Errorf("the source checkout holds %q: it was patched", got)
		}
		if got, want := children(t, rec), []string{"api-proof-worktree", "api-proof-apply-check failed"}; !slices.Equal(got, want) {
			t.Errorf("recorded children %q, want %q", got, want)
		}
	})
}

// judgeFakeAPIProof is the ledger the finalizer makes of one fake run of the native command.
func judgeFakeAPIProof(t *testing.T, run fakeAPIProofRun) apiProofRunResult {
	t.Helper()
	dir := t.TempDir()
	run.write(t, dir)
	out, err := os.ReadFile(filepath.Join(dir, "output"))
	if err != nil {
		t.Fatal(err)
	}
	code := run.exit
	return judgeAPIProofRun(apiProofEvidence{exit: &ChildExit{Code: &code}, output: out, dir: filepath.Join(dir, "export")}, testHarnessCommit)
}

// A source control is matched only where its named step failed in the case that holds it while
// the unmodified command passed; another failure, a no-op, a failed original or a case that never
// ran is no match.
func TestAnAPIProofSourceControlMatchesOnlyItsNamedFailure(t *testing.T) {
	t.Parallel()
	doubleAnswer := apiProofControlPlan{ID: "double-answer", Kind: "source", OwningCase: "J1", Step: "J1 native coded answers and direct-header fixtures: closing cut", ExpectedClause: apiClauseNativeExact}
	observer := apiProofControlPlan{ID: "observer-refuses-native", Kind: "source", OwningCase: "J5", Step: "J5_J6 counts-on/off native parity", ExpectedClause: apiClauseNativeExact}
	patched := func(change func(*fakeAPIProofRun)) fakeAPIProofRun {
		run := passingAPIProofRun()
		change(&run)
		return run
	}
	failing := func(step string) fakeAPIProofRun {
		return patched(func(r *fakeAPIProofRun) { r.fail, r.exit = step, 1 })
	}
	for _, tc := range []struct {
		name              string
		plan              apiProofControlPlan
		original, control fakeAPIProofRun
		matched           bool
		verdict           string
	}{
		{"its named step fails", doubleAnswer, passingAPIProofRun(), failing(doubleAnswer.Step), true, VerdictPass},
		{"the counts-off step fails", observer, passingAPIProofRun(), failing(observer.Step), true, VerdictPass},
		{"another step fails", doubleAnswer, passingAPIProofRun(), failing("J1 native coded answers and direct-header fixtures: exact delta"), false, VerdictFail},
		{"no step fails", doubleAnswer, passingAPIProofRun(), passingAPIProofRun(), false, VerdictFail},
		{"the original failed", doubleAnswer, failing("J2 fake step: exact delta"), failing(doubleAnswer.Step), false, VerdictFail},
		{"its case never ran", doubleAnswer, passingAPIProofRun(), patched(func(r *fakeAPIProofRun) { r.omit, r.exit = "J1", 1 }), false, VerdictIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := matchAPIProofSourceControl(tc.plan, judgeFakeAPIProof(t, tc.original), judgeFakeAPIProof(t, tc.control))
			if got.Matched != tc.matched || got.Verdict != tc.verdict {
				t.Fatalf("matched %t verdict %s (%s), want %t %s", got.Matched, got.Verdict, got.Detail, tc.matched, tc.verdict)
			}
			if tc.matched && !slices.ContainsFunc(got.ActualFailures, func(f apiProofFailure) bool { return f.Assertion == tc.plan.Step }) {
				t.Errorf("actual failures %+v, want the named step among them", got.ActualFailures)
			}
		})
	}
}

// patchHeader is the value of a control patch's header line that starts with key.
func patchHeader(t *testing.T, patch []byte, key string) string {
	t.Helper()
	head, _, _ := bytes.Cut(patch, []byte("\ndiff --git "))
	for line := range strings.Lines(string(head)) {
		if v, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), key); ok {
			return v
		}
	}
	t.Fatalf("the patch's header has no line %q", key)
	return ""
}

// The normal run and each of the thirty control runs parse with the real run parser, plan with
// the render's planner and its run rules, and name a committed control whose own header or input
// names the same owning case and failing step; the rule refuses a run that changes the command,
// the mode's artifacts, the control or its expected clause.
func TestEveryAPIProofRunFileParsesAndNamesItsControl(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("runs/h-v-api-accounting.yaml")
	if err != nil {
		t.Fatal(err)
	}
	eff, err := planJob(data, testHarnessCommit, nil)
	if err != nil {
		t.Fatalf("the render refuses runs/h-v-api-accounting.yaml: %v", err)
	}
	if eff.Executor != ExecutorAPIAccounting || eff.ExternalTest.Mode != apiProofModeNormal || eff.ExternalTest.SourceCommit != testHarnessCommit ||
		!slices.Equal(eff.ExternalTest.Argv, apiProofArgv) || !maps.Equal(eff.ExternalTest.Env, apiProofEnv) || len(eff.Run.ExpectFail) != 0 {
		t.Errorf("the normal run plans as %+v %+v", eff.Executor, eff.ExternalTest)
	}

	runs, err := filepath.Glob("runs/controls/api-proof-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	patches, _ := filepath.Glob("controls/api-proof-*.patch")
	inputs, _ := filepath.Glob("controls/api-proof-*.json")
	if len(runs) != 30 || len(patches)+len(inputs) != 30 || len(apiProofControls) != 30 {
		t.Fatalf("%d control runs, %d patches and %d inputs, %d known controls: want thirty of each", len(runs), len(patches), len(inputs), len(apiProofControls))
	}
	idOf := func(file, prefix, ext string) string {
		return strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(file), prefix), ext)
	}
	var runIDs, controlIDs []string
	for _, f := range runs {
		runIDs = append(runIDs, idOf(f, "runs/controls/api-proof-", ".yaml"))
	}
	for _, f := range append(slices.Clone(patches), inputs...) {
		controlIDs = append(controlIDs, idOf(f, "controls/api-proof-", filepath.Ext(f)))
	}
	if slices.Sort(runIDs); !slices.Equal(runIDs, slices.Sorted(slices.Values(controlIDs))) || !slices.Equal(runIDs, slices.Sorted(maps.Keys(apiProofControls))) {
		t.Fatalf("control runs %q, controls %q, known %q: want one run for each control", runIDs, controlIDs, slices.Sorted(maps.Keys(apiProofControls)))
	}
	for _, file := range runs {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			id := idOf(file, "runs/controls/api-proof-", ".yaml")
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			rf, err := ParseRunFile(data)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := planJob(data, testHarnessCommit, nil); err != nil {
				t.Fatalf("the render refuses the run: %v", err)
			}
			control, _ := rf.Knobs[knobAPIProofControl].(string)
			owning, _ := rf.Knobs[knobAPIProofCase].(string)
			step, _ := rf.Knobs[knobAPIProofStep].(string)
			body, err := os.ReadFile(control)
			if err != nil {
				t.Fatalf("knobs.%s %q: %v", knobAPIProofControl, control, err)
			}
			if owning != apiProofControls[id] {
				t.Errorf("knobs.%s %q, want %s's owning case %s", knobAPIProofCase, owning, id, apiProofControls[id])
			}
			switch filepath.Ext(control) {
			case ".patch":
				header, _, _ := strings.Cut(patchHeader(t, body, "Owning case: "), " ")
				if control != "controls/api-proof-"+id+".patch" || rf.ExternalTest.Mode != apiProofModeSource || header != owning ||
					step != patchHeader(t, body, "Required failing step: ") || !slices.Equal(rf.ExpectFail, []string{apiClauseNativeExact}) {
					t.Errorf("control %s mode %s case %s step %q expect_fail %v; the patch's header names case %s and step %q",
						control, rf.ExternalTest.Mode, owning, step, rf.ExpectFail, header, patchHeader(t, body, "Required failing step: "))
				}
			case ".json":
				var input apiProofInput
				if err := json.Unmarshal(body, &input); err != nil {
					t.Fatal(err)
				}
				if control != "controls/api-proof-"+id+".json" || rf.ExternalTest.Mode != apiProofModeInput || input.ID != id || input.OwningCase != owning ||
					step != input.RequiredFailure.Check || !slices.Equal(rf.ExpectFail, []string{apiClauseCompleteness}) {
					t.Errorf("control %s mode %s case %s step %q expect_fail %v; the input names %s, case %s, check %q",
						control, rf.ExternalTest.Mode, owning, step, rf.ExpectFail, input.ID, input.OwningCase, input.RequiredFailure.Check)
				}
			default:
				t.Errorf("knobs.%s %q names no patch and no input", knobAPIProofControl, control)
			}
		})
	}

	t.Run("the run rule", func(t *testing.T) {
		t.Parallel()
		normal, err := ParseRunFile(data)
		if err != nil {
			t.Fatal(err)
		}
		control, err := os.ReadFile("runs/controls/api-proof-double-answer.yaml")
		if err != nil {
			t.Fatal(err)
		}
		source, err := ParseRunFile(control)
		if err != nil {
			t.Fatal(err)
		}
		clone := func(rf *RunFile) *RunFile {
			c := *rf
			et := *rf.ExternalTest
			et.Argv, et.Env, et.ExpectedArtifacts = slices.Clone(et.Argv), maps.Clone(et.Env), slices.Clone(et.ExpectedArtifacts)
			c.ExternalTest, c.Knobs, c.ExpectFail = &et, maps.Clone(rf.Knobs), slices.Clone(rf.ExpectFail)
			c.Harness.Commit = testHarnessCommit
			return &c
		}
		for _, tc := range []struct {
			name   string
			base   *RunFile
			change func(*RunFile)
		}{
			{"another test", normal, func(rf *RunFile) { rf.ExternalTest.Argv[5] = "^TestSomethingElse$" }},
			{"no -v", normal, func(rf *RunFile) { rf.ExternalTest.Argv = slices.Delete(rf.ExternalTest.Argv, 2, 3) }},
			{"a shared database", normal, func(rf *RunFile) {
				rf.ExternalTest.Env["DISPATCH_TEST_DATABASE_URL"] = "postgres://shared.invalid/sessions"
			}},
			{"no export setting", normal, func(rf *RunFile) { delete(rf.ExternalTest.Env, "ENVOY_API_PROOF_DIR") }},
			{"a capture", normal, func(rf *RunFile) { rf.ExternalTest.Mode = "capture" }},
			{"no stored export", normal, func(rf *RunFile) { rf.ExternalTest.ExpectedArtifacts = []string{"other.txt"} }},
			{"another commit", normal, func(rf *RunFile) { rf.ExternalTest.SourceCommit = strings.Repeat("e", 40) }},
			{"a build", normal, func(rf *RunFile) { rf.Builds = []RunBuild{{Program: "listener", Commit: "head"}} }},
			{"a harness patch", normal, func(rf *RunFile) { rf.Harness.Controls = []string{"controls/api-proof-double-answer.patch"} }},
			{"a control knob on the normal run", normal, func(rf *RunFile) { rf.Knobs = maps.Clone(source.Knobs) }},
			{"another check", normal, func(rf *RunFile) { rf.Checks = []string{"h-v-traffic"} }},
			{"another owning case", source, func(rf *RunFile) { rf.Knobs[knobAPIProofCase] = "J2" }},
			{"an unknown control", source, func(rf *RunFile) { rf.Knobs[knobAPIProofControl] = "controls/api-proof-nothing.patch" }},
			{"an input in native_control", source, func(rf *RunFile) { rf.Knobs[knobAPIProofControl] = "controls/api-proof-missing-endpoint.json" }},
			{"no failing step", source, func(rf *RunFile) { delete(rf.Knobs, knobAPIProofStep) }},
			{"another clause", source, func(rf *RunFile) { rf.ExpectFail = []string{apiClauseCompleteness} }},
			{"must_pass", source, func(rf *RunFile) { rf.ExpectFail, rf.MustPass = nil, true }},
			{"another executor", source, func(rf *RunFile) { rf.Executor = ExecutorExternalTest }},
		} {
			rf := clone(tc.base)
			if _, err := ValidateRunFile(rf, nil); err != nil {
				t.Fatalf("%s: the unchanged run is refused: %v", tc.name, err)
			}
			tc.change(rf)
			if _, err := ValidateRunFile(rf, nil); err == nil {
				t.Errorf("%s: the run rule accepted it", tc.name)
			}
		}
	})
}
