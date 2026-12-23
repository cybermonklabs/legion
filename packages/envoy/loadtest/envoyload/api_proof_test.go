package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// apiProofLines are the contract capture's export records, each as an object.
func apiProofLines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range bytes.Lines(capturedUnzipped(t, apiContract+"/api-proof.jsonl.gz")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// apiProofExport writes an export directory of lines with the committed objects its J9 cuts name:
// the coherent cuts' registry texts and the restart's two /metrics answers.
func apiProofExport(t *testing.T, lines []map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	var stream bytes.Buffer
	for _, l := range lines {
		data, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		stream.Write(append(data, '\n'))
	}
	write := func(name string, data []byte) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(apiProofStream, stream.Bytes())
	cuts, err := filepath.Glob(filepath.Join("testdata", "captured", apiContract, "cuts", "*.prom"))
	if err != nil || len(cuts) != 3 {
		t.Fatalf("the contract capture holds %d J9 registry texts (%v)", len(cuts), err)
	}
	for _, c := range cuts {
		write("cuts/"+filepath.Base(c), capturedBytes(t, apiContract+"/cuts/"+filepath.Base(c)))
	}
	for _, m := range []string{"000871", "000872"} {
		write("metrics/"+m+".prom", capturedUnzipped(t, apiContract+"/metrics/"+m+".prom.gz"))
	}
	return dir
}

var (
	apiProofRunLine     = regexp.MustCompile(`^=== RUN\s+(\S+)`)
	apiProofVerdictLine = regexp.MustCompile(`^(\s*--- )(PASS|FAIL|SKIP)(: )<removed>( \(.*)$`)
)

// apiProofOutput is the contract capture's go test -v output of the native command with each
// verdict line's test name, which the scrub removed, put back from its "=== RUN" line, the two in
// the same order; verdicts changes a test's verdict word, and DROP removes the test and its
// subtests.
func apiProofOutput(t *testing.T, verdicts map[string]string) []byte {
	t.Helper()
	text := string(capturedBytes(t, apiContract+"/go-test/jetstream-request-observations.txt"))
	var runs []string
	for line := range strings.Lines(text) {
		if m := apiProofRunLine.FindStringSubmatch(strings.TrimRight(line, "\n")); m != nil {
			runs = append(runs, m[1])
		}
	}
	dropped := func(name string) bool {
		for test, v := range verdicts {
			if v == "DROP" && (name == apiProofTest+"/"+test || strings.HasPrefix(name, apiProofTest+"/"+test+"/")) {
				return true
			}
		}
		return false
	}
	var out []string
	i := 0
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\n")
		if m := apiProofRunLine.FindStringSubmatch(line); m != nil && dropped(m[1]) {
			continue
		}
		if m := apiProofVerdictLine.FindStringSubmatch(line); m != nil {
			if i >= len(runs) {
				t.Fatal("the captured output holds more verdict lines than tests it ran")
			}
			name := runs[i]
			i++
			if dropped(name) {
				continue
			}
			word := m[2]
			if v, ok := verdicts[strings.TrimPrefix(name, apiProofTest+"/")]; ok {
				word = v
			}
			line = m[1] + word + m[3] + name + m[4]
		}
		out = append(out, line)
	}
	if i != len(runs) {
		t.Fatalf("the captured output names %d tests and holds %d verdict lines", len(runs), i)
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

// apiProofRun is the ledger of one run of the native command on lines and output.
func apiProofRun(t *testing.T, lines []map[string]any, output []byte, code int) apiProofRunResult {
	t.Helper()
	return judgeAPIProofRun(apiProofEvidence{exit: &ChildExit{Code: new(code)}, output: output, dir: apiProofExport(t, lines)}, testHarnessCommit)
}

// apiProofStore is an attempt's store holding objects by name.
type apiProofStore map[string][]byte

func (s apiProofStore) ReadObject(_ context.Context, object, _ string) ([]byte, error) {
	data, ok := s[object]
	if !ok {
		return nil, errors.New("no object " + object)
	}
	return data, nil
}

func (s apiProofStore) ListObjects(context.Context, string) ([]ObjectInfo, error) { return nil, nil }

// apiProofEnd is the end record of a run of h-v-api-accounting whose finalizer read rec, with the
// executor's extension of mode and head, and the attempt's store holding the archive of lines.
func apiProofEnd(t *testing.T, rec apiProofRecord, head string, lines []map[string]any, change func(m jobj)) (*EndRecord, apiProofStore) {
	t.Helper()
	data, err := apiProofArchiveOf(apiProofExport(t, lines))
	if err != nil {
		t.Fatal(err)
	}
	ref := ObjectRef{Object: "artifacts/" + apiProofArchive, Bytes: uint64(len(data)), SHA256: sha256Hex(data), ObjectGeneration: "1"}
	if rec.Archive == nil {
		rec.Archive = &ref
	}
	record, err := apiProofRecordMap(rec)
	if err != nil {
		t.Fatal(err)
	}
	m := judgeBase(apiProofCheck)
	ext := jobj{"schema": 1, "check": apiProofCheck, "mode": rec.Mode, "source_commit": head}
	if rec.Control != nil {
		ext["control"] = jobj{"id": rec.Control.ID, "kind": rec.Control.Kind, "file": jobj{"path": rec.Control.File, "sha256": jsha('c')},
			"owning_case": rec.Control.OwningCase, "step": rec.Control.Step, "expected_clause": rec.Control.ExpectedClause, "base_commit": head}
		m["run"].(jobj)["expect_fail"] = jlist(rec.Control.ExpectedClause)
		m["run"].(jobj)["must_pass"] = false
		m["run"].(jobj)["knobs"] = jobj{knobAPIProofControl: rec.Control.File, knobAPIProofCase: rec.Control.OwningCase, knobAPIProofStep: rec.Control.Step}
	}
	code := 0
	if rec.Native.Exit != nil && rec.Native.Exit.Code != nil {
		code = *rec.Native.Exit.Code
	}
	execution := judgeExternal(code, jlist(apiProofArtifacts(rec.Mode)...), ext)
	execution["executor"] = ExecutorAPIAccounting
	descriptor := execution["external_test"].(jobj)
	descriptor["argv"], descriptor["env"], descriptor["mode"] = apiProofArgv, apiProofEnv, rec.Mode
	m["execution"] = execution
	m["finalizers"] = []any{jobj{"name": apiProofFinalizerName, "observer": ExecutorAPIAccounting, "verdict": rec.Verdict, "record": record}}
	if change != nil {
		change(m)
	}
	return judgeRecordOf(t, m), apiProofStore{ref.Object: data}
}

// apiProofRecordOfRun is a normal run's finalizer record of native at head.
func apiProofRecordOfRun(native apiProofRunResult, head string) apiProofRecord {
	return apiProofRecord{Schema: 1, Mode: apiProofModeNormal, SourceCommit: head, Native: native, Problems: []string{}, Verdict: native.Verdict}
}

// apiAccountingReport judges end as h-v-api-accounting with store as its attempt's.
func apiAccountingReport(t *testing.T, end *EndRecord, store ObjectReader) (JudgeReport, map[string]ClauseVerdict) {
	t.Helper()
	report, err := JudgeRecord(context.Background(), apiProofCheck, end, JudgeOptions{Attempt: store})
	if err != nil {
		t.Fatalf("judge %s: %v", apiProofCheck, err)
	}
	verdicts := map[string]ClauseVerdict{}
	for _, v := range report.Clauses {
		verdicts[v.ID] = v
	}
	return report, verdicts
}

// h-v-api-accounting is judged from the real exported captures of the contract capture's native
// command: its finalizer's ledger of all ten cases and the counts-off rows, the J9 completeness
// copies on its actual native cuts, the stored export with its binaries and S evidence, and the
// consumer head. Each of its six clauses passes, and the proof it gives comparison.api passes all
// ten cases. A case missing from the output and the export, a skipped case, a failed native
// assertion, a case with no S evidence, another head's result, a normal run that applies a control,
// no reader of the attempt's store and no finalizer are no pass, each in its clause; and a load
// check's api-source-proof clause holds comparison.api.proof to its own record's head.
func TestAPIProofRequiresEveryNativeCaseAndArtifact(t *testing.T) {
	t.Parallel()
	lines := apiProofLines(t)
	native := apiProofRun(t, lines, apiProofOutput(t, nil), 0)
	if native.Verdict != VerdictPass {
		t.Fatalf("the captured native run reads %s: %v %v", native.Verdict, native.Problems, native.Failures)
	}
	end, store := apiProofEnd(t, apiProofRecordOfRun(native, testHarnessCommit), testHarnessCommit, lines, nil)
	report, verdicts := apiAccountingReport(t, end, store)
	if !report.Passed {
		t.Fatalf("the captured proof reads %s (%s): %+v", report.Status, report.Error, report.Clauses)
	}
	proof := APIProofOf(context.Background(), end, ObjectRef{Object: "results.json", Bytes: 10, SHA256: jsha('f'), ObjectGeneration: "1"}, store)
	if proof.Verdict != VerdictPass || proof.CasesPassed != 10 || proof.SourceCommit != testHarnessCommit {
		t.Errorf("the proof reads %+v, want a pass of all ten cases at the head", proof)
	}
	_ = verdicts

	without := func(keep func(map[string]any) bool) []map[string]any {
		return slices.DeleteFunc(slices.Clone(lines), func(l map[string]any) bool { return !keep(l) })
	}
	skipped := slices.Clone(lines)
	for i, l := range skipped {
		if l["case"] == "J7" && l["record"] == "case_finished" && l["nested"] != true {
			c := maps.Clone(l)
			c["skipped"], c["verdict"] = true, "skipped"
			skipped[i] = c
		}
	}
	failed := slices.Clone(lines)
	for i, l := range failed {
		if l["record"] == "assertion" && l["id"] == "J1 native coded answers and direct-header fixtures: closing cut" {
			c := maps.Clone(l)
			c["result"] = "failed"
			failed[i] = c
		}
	}
	for _, row := range []struct {
		name   string
		lines  []map[string]any
		output []byte
		code   int
		head   string
		change func(m jobj)
		store  bool
		clause string
		want   ClauseStatus
	}{
		{"a case missing from the output and the export", without(func(l map[string]any) bool { return l["case"] != "J4" }), apiProofOutput(t, map[string]string{"J4/permission_sets": "DROP"}),
			0, testHarnessCommit, nil, true, "api-accounting.cases", ClauseFail},
		{"a skipped case", skipped, apiProofOutput(t, map[string]string{"J7/late_answer": "SKIP"}), 0, testHarnessCommit, nil, true, "api-accounting.cases", ClauseFail},
		{"a failed native assertion", failed, apiProofOutput(t, map[string]string{"J1/coded_answers": "FAIL"}), 1, testHarnessCommit, nil, true, apiClauseNativeExact, ClauseFail},
		{"a case with no S evidence", without(func(l map[string]any) bool { return !(l["record"] == "s_evidence" && l["case"] == "J5") }), apiProofOutput(t, nil),
			0, testHarnessCommit, nil, true, "api-accounting.artifacts", ClauseFail},
		{"another head's result", lines, apiProofOutput(t, nil), 0, strings.Repeat("e", 40), nil, true, "api-accounting.head", ClauseFail},
		{"a normal run that applies a control", lines, apiProofOutput(t, nil), 0, testHarnessCommit,
			func(m jobj) {
				m["run"].(jobj)["knobs"] = jobj{knobAPIProofControl: "controls/api-proof-double-answer.patch"}
			}, true, "api-accounting.controls", ClauseFail},
		{"no reader of the attempt's store", lines, apiProofOutput(t, nil), 0, testHarnessCommit, nil, false, "api-accounting.artifacts", ClauseIncomplete},
		{"no finalizer", lines, apiProofOutput(t, nil), 0, testHarnessCommit, func(m jobj) { m["finalizers"] = []any{} }, true, "api-accounting.cases", ClauseIncomplete},
	} {
		run := apiProofRun(t, row.lines, row.output, row.code)
		rec := apiProofRecordOfRun(run, row.head)
		end, store := apiProofEnd(t, rec, row.head, row.lines, row.change)
		var reader ObjectReader
		if row.store {
			reader = store
		}
		report, got := apiAccountingReport(t, end, reader)
		if got[row.clause].Status != row.want || report.Passed {
			t.Errorf("%s: %s reads %s (%s), the report %s, want %s and no pass", row.name, row.clause, got[row.clause].Status, got[row.clause].Detail, report.Status, row.want)
		}
	}

	ev := apiTrafficEvidence(t, testHarnessCommit)
	for _, row := range []struct {
		name  string
		proof APIProof
		want  ClauseStatus
	}{
		{"the head's passing proof", ev.Proof, ClausePass},
		{"another head's passing proof", APIProof{SourceCommit: strings.Repeat("e", 40), RunID: "r", Record: ev.Proof.Record, Verdict: VerdictPass, CasesPassed: 10}, ClauseFail},
		{"a proof of nine cases", APIProof{SourceCommit: testHarnessCommit, RunID: "r", Record: ev.Proof.Record, Verdict: VerdictPass, CasesPassed: 9}, ClauseFail},
		{"an incomplete proof", APIProof{SourceCommit: testHarnessCommit, RunID: "r", Record: ev.Proof.Record, Verdict: VerdictIncomplete, CasesPassed: 10}, ClauseIncomplete},
	} {
		verdicts := fieldVerdicts(t, "h-v-counters", func(rec *ComparisonRecord) {
			e := *ev
			e.Proof = row.proof
			raw, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			rec.API = raw
		})
		requireStatuses(t, row.name, verdicts, map[string]ClauseStatus{"counters.api-source-proof": row.want}, "")
	}
	verdicts = fieldVerdicts(t, "h-v-counters", func(*ComparisonRecord) {})
	requireStatuses(t, "no comparison.api", verdicts, map[string]ClauseStatus{"counters.api-source-proof": ClauseIncomplete}, "api_proof.go")
}

// A source control of h-v-api-accounting passes only where its named control matched: the
// unmodified run passed, the case of its named step ran, that step failed and the command exited
// other than 0. For every native control, a matched run passes with its one expected failure,
// and a compile failure with no export, an unrelated assertion's failure and a failed unmodified
// run never satisfy it: the controls clause does not pass, so the report fails or stays
// incomplete.
func TestAPIProofRejectsAnUnmatchedControlFailure(t *testing.T) {
	t.Parallel()
	lines := apiProofLines(t)
	original := apiProofRun(t, lines, apiProofOutput(t, nil), 0)
	if original.Verdict != VerdictPass {
		t.Fatalf("the captured native run reads %s: %v", original.Verdict, original.Problems)
	}
	caseTest := map[string]string{}
	for _, c := range apiProofCases {
		caseTest[c.id] = c.test
	}
	failStep := func(step string) ([]map[string]any, []byte, bool) {
		out := slices.Clone(lines)
		stepCase := ""
		for i, l := range out {
			if l["record"] == "assertion" && l["id"] == step {
				c := maps.Clone(l)
				c["result"] = "failed"
				out[i] = c
				stepCase, _ = l["case"].(string)
			}
		}
		if stepCase == "" {
			return nil, nil, false
		}
		for i, l := range out {
			if l["record"] == "case_finished" && l["case"] == stepCase && l["nested"] != true {
				c := maps.Clone(l)
				c["verdict"] = "failed"
				out[i] = c
			}
		}
		return out, apiProofOutput(t, map[string]string{apiProofTest: "FAIL", caseTest[stepCase]: "FAIL"}), true
	}
	ids := slices.Sorted(maps.Keys(apiProofControls))
	sources := 0
	for _, id := range ids {
		if slices.Contains(apiProofInputControls, id) {
			continue
		}
		sources++
		file := "controls/api-proof-" + id + ".patch"
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var step string
		for line := range strings.Lines(string(data)) {
			if s, ok := strings.CutPrefix(strings.TrimSpace(line), "Required failing step:"); ok {
				step = strings.TrimSuffix(strings.TrimSpace(s), ".")
			}
		}
		plan := apiProofControlPlan{ID: id, Kind: "source", File: file, OwningCase: apiProofControls[id], Step: step, ExpectedClause: apiClauseNativeExact}
		judge := func(first, patched apiProofRunResult, exported []map[string]any) JudgeReport {
			match := matchAPIProofSourceControl(plan, first, patched)
			rec := apiProofRecord{Schema: 1, Mode: apiProofModeSource, SourceCommit: testHarnessCommit, Native: patched, Original: &first, Control: &match,
				Problems: []string{}, Verdict: match.Verdict}
			end, store := apiProofEnd(t, rec, testHarnessCommit, exported, nil)
			report, _ := apiAccountingReport(t, end, store)
			return report
		}
		failing, output, ok := failStep(step)
		if !ok {
			t.Errorf("%s: the export holds no assertion %q", id, step)
			continue
		}
		patched := apiProofRun(t, failing, output, 1)
		if r := judge(original, patched, failing); !r.Passed {
			t.Errorf("%s: the matched control reads %s (%s), want a pass with its one expected failure", id, r.Status, r.Error)
		}
		compile := judgeAPIProofRun(apiProofEvidence{exit: &ChildExit{Code: new(2)}, output: []byte("# github.com/sjawhar/envoy/internal/bus\nsyntax error\nFAIL\n"), dir: t.TempDir()}, testHarnessCommit)
		other := "J4 accepted and denied API sets: exact delta"
		if apiProofControls[id] == "J4" {
			other = "J1 native coded answers and direct-header fixtures: exact delta"
		}
		unrelatedLines, unrelatedOutput, _ := failStep(other)
		for _, row := range []struct {
			name           string
			first, patched apiProofRunResult
			exported       []map[string]any
		}{
			{"a compile failure with no export", original, compile, nil},
			{"an unrelated assertion's failure", original, apiProofRun(t, unrelatedLines, unrelatedOutput, 1), unrelatedLines},
			{"a failed unmodified run", patched, patched, failing},
		} {
			if r := judge(row.first, row.patched, row.exported); r.Passed {
				t.Errorf("%s: %s passes the control", id, row.name)
			}
		}
	}
	if sources != 28 {
		t.Errorf("judged %d source controls, want the 28 of the thirty that are not saved-input copies", sources)
	}
}

func TestAPIProofKeepsAnAbortedWindowsOwnExport(t *testing.T) {
	t.Parallel()
	lines := apiProofLines(t)
	original := apiProofRun(t, lines, apiProofOutput(t, nil), 0)
	const step = "J8 late raw refusal: exact delta"
	const test = apiProofTest + "/J8/late_raw_refusal"
	var scripted map[string]any
	for _, line := range lines {
		if line["record"] == "s_evidence" && line["test"] == test {
			scripted = line
		}
	}
	if scripted == nil || scripted["source"] != "fixture_accepted_publish" {
		t.Fatal("the capture has no J8 scripted fixture S input")
	}
	for _, row := range []struct {
		name     string
		before   bool
		source   string
		artifact ClauseStatus
	}{
		{"the scripted input survives a fatal inside its window", true, "fixture_accepted_publish", ClausePass},
		{"a fatal before the old S sink discards that record", false, "fixture_accepted_publish", ClauseFail},
		{"an undeclared source is not S evidence", true, "unknown", ClauseFail},
	} {
		t.Run(row.name, func(t *testing.T) {
			var exported []map[string]any
			aborted := false
			for _, line := range lines {
				if line["test"] != test {
					exported = append(exported, line)
					continue
				}
				if line["record"] == "case_finished" {
					finished := maps.Clone(line)
					finished["verdict"] = "failed"
					exported = append(exported, finished)
					continue
				}
				if aborted {
					if line["record"] == "recorder" {
						exported = append(exported, line)
					}
					continue
				}
				if line["record"] == "s_evidence" && row.before {
					continue
				}
				if line["record"] == "assertion" && line["id"] == step {
					failed := maps.Clone(line)
					failed["result"] = "failed"
					exported = append(exported, failed)
					aborted = true
					continue
				}
				exported = append(exported, line)
				if line["record"] == "case_started" && row.before {
					input := maps.Clone(scripted)
					input["source"] = row.source
					exported = append(exported, input)
				}
			}
			if !aborted {
				t.Fatal("the export held no exact-delta assertion to abort")
			}
			patched := apiProofRun(t, exported, apiProofOutput(t, map[string]string{apiProofTest: "FAIL", "J8/late_raw_refusal": "FAIL"}), 1)
			plan := apiProofControlPlan{ID: "drop-late-refusal", Kind: "source", File: "controls/api-proof-drop-late-refusal.patch",
				OwningCase: "J8", Step: step, ExpectedClause: apiClauseNativeExact}
			matched := matchAPIProofSourceControl(plan, original, patched)
			rec := apiProofRecord{Schema: 1, Mode: apiProofModeSource, SourceCommit: testHarnessCommit, Native: patched, Original: &original,
				Control: &matched, Verdict: matched.Verdict, Problems: []string{}}
			end, store := apiProofEnd(t, rec, testHarnessCommit, exported, nil)
			report, clauses := apiAccountingReport(t, end, store)
			j8, _ := patched.caseOf("J8")
			if j8.Verdict != "failed" || j8.Go != "fail" || len(j8.Failed) != 1 || j8.Failed[0].Assertion != step ||
				clauses[apiClauseNativeExact].Status != ClauseFail || clauses["api-accounting.artifacts"].Status != row.artifact ||
				report.Passed != (row.artifact == ClausePass) {
				t.Fatalf("J8 %+v; report %+v: a scripted input never completes an aborted window", j8, report)
			}
			for _, line := range exported {
				if line["test"] == test && (line["record"] == "s_evidence" || line["record"] == "assertion" || line["record"] == "case_finished") {
					data, _ := json.Marshal(line)
					t.Logf("%s", data)
				}
			}
		})
	}
}

func TestTheJudgeKeepsAMatchedNativeControlsFailingExit(t *testing.T) {
	t.Parallel()
	lines := apiProofLines(t)
	original := apiProofRun(t, lines, apiProofOutput(t, nil), 0)
	failing := slices.Clone(lines)
	const step = "J6 no requests-in-flight series"
	for i, line := range failing {
		switch {
		case line["record"] == "assertion" && line["id"] == step:
			failing[i] = maps.Clone(line)
			failing[i]["result"] = "failed"
		case line["record"] == "case_finished" && line["case"] == "J6":
			failing[i] = maps.Clone(line)
			failing[i]["verdict"] = "failed"
		}
	}
	patched := apiProofRun(t, failing, apiProofOutput(t, map[string]string{apiProofTest: "FAIL", "J6/unclear_ends": "FAIL"}), 1)
	plan := apiProofControlPlan{ID: "balance-as-inflight", Kind: "source", File: "controls/api-proof-balance-as-inflight.patch",
		OwningCase: "J6", Step: step, ExpectedClause: apiClauseNativeExact}
	for _, row := range []struct {
		name   string
		proof  func(*apiProofRecord)
		end    func(*EndRecord)
		passed bool
	}{
		{"the matched native control", nil, nil, true},
		{"an unmatched failing child", func(p *apiProofRecord) { p.Control.Matched, p.Control.Verdict = false, VerdictFail }, nil, false},
		{"an incomplete export", func(p *apiProofRecord) { p.Native.Export.Complete = false }, nil, false},
		{"a normal command with a failing exit", nil, func(e *EndRecord) { e.Execution.ExternalTest.Mode = apiProofModeNormal }, false},
		{"an unregistered external control", nil, func(e *EndRecord) { e.Execution.Executor = ExecutorExternalTest }, false},
		{"a different child exit", nil, func(e *EndRecord) { e.Execution.Exit.Code = new(2) }, false},
		{"a timed-out child", nil, func(e *EndRecord) { e.Execution.Exit.TimedOut = true }, false},
		{"a missing artifact", nil, func(e *EndRecord) { e.Execution.Artifacts = e.Execution.Artifacts[:1] }, false},
		{"another execution failure", nil, func(e *EndRecord) {
			e.Failures = append(e.Failures, FailureRecord{Kind: "execution", Detail: "capture failed"})
		}, false},
		{"another failed finalizer", nil, func(e *EndRecord) {
			e.Finalizers = append(e.Finalizers, FinalizerResult{Name: "another", Observer: "core", Verdict: VerdictFail})
		}, false},
		{"an incomplete attempt", nil, func(e *EndRecord) { e.Status = StatusIncomplete }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			matched := matchAPIProofSourceControl(plan, original, patched)
			proof := apiProofRecord{Schema: 1, Mode: apiProofModeSource, SourceCommit: testHarnessCommit, Native: patched, Original: &original,
				Control: &matched, Verdict: VerdictPass, Problems: []string{}}
			if row.proof != nil {
				row.proof(&proof)
			}
			end, store := apiProofEnd(t, proof, testHarnessCommit, failing, nil)
			if row.end != nil {
				row.end(end)
			}
			report, _ := apiAccountingReport(t, end, store)
			if report.Passed != row.passed {
				t.Fatalf("passed %t (%s), want %t: %s", report.Passed, report.Status, row.passed, report.Error)
			}
			if end.Succeeded() || *end.Execution.Exit.Code == 0 {
				t.Fatal("the control's real failing child was relabelled a successful execution")
			}
		})
	}
}
