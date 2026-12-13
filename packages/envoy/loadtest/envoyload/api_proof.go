package envoyload

// api_proof.go is the reader of the own-head proof (COUNTERS.md, "The own-head proof" and "The
// thirty proof controls"): it judges h-v-api-accounting's six clauses from the end record of a run
// of the api_accounting executor (api_proof_job.go), whose finalizer api_accounting.proof keeps the
// native command's ledger, its export's archive, the J9 completeness copies and a control's match,
// and whose execution.extension names its head, mode and control; side A's external-test primitive
// writes no comparison, so this judge reads those two. It turns that record into
// comparison.api.proof, which each *.api-source-proof clause of the load checks reads: a passing
// proof of all ten cases at the record's own consumer head, never a load bound in its place.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// APIProof is comparison.api.proof: the h-v-api-accounting run of the same consumer head, its
// record, its verdict and how many of the ten cases passed.
type APIProof struct {
	SourceCommit string    `json:"source_commit"`
	RunID        string    `json:"run_id"`
	Record       ObjectRef `json:"record"`
	Verdict      string    `json:"verdict"`
	CasesPassed  int       `json:"cases_passed"`
}

// verdict is the proof's verdict: a pass with all ten cases, a fail it gives or a pass with fewer,
// and incomplete where it is missing or incomplete.
func (p *APIProof) verdict() (RowVerdict, string) {
	switch {
	case p == nil:
		return RowIncomplete, "the record holds no same-head native proof"
	case p.Verdict == VerdictPass && p.CasesPassed == len(apiProofJCases):
		return RowPass, fmt.Sprintf("the native proof %s of %s passed all ten cases", p.RunID, p.SourceCommit)
	case p.Verdict == VerdictFail || p.Verdict == VerdictPass:
		return RowFail, fmt.Sprintf("the native proof %s reads %s with %d of ten cases passed", p.RunID, p.Verdict, p.CasesPassed)
	}
	return RowIncomplete, fmt.Sprintf("the native proof %s reads %s", p.RunID, p.Verdict)
}

// apiProofJCases are the ten native cases, without the counts-off rows.
var apiProofJCases = []string{"J1", "J2", "J3", "J4", "J5", "J6", "J7", "J8", "J9", "J10"}

// apiAccountingRun is a run of api_accounting as its end record holds it: the finalizer's record,
// the executor's extension and the record itself.
type apiAccountingRun struct {
	end       *EndRecord
	proof     *apiProofRecord
	extension map[string]any
	missing   string
}

// readAPIAccountingRun reads the finalizer api_accounting.proof's record and the extension of end.
func readAPIAccountingRun(end *EndRecord) apiAccountingRun {
	run := apiAccountingRun{end: end, extension: end.Execution.Extension}
	i := slices.IndexFunc(end.Finalizers, func(f FinalizerResult) bool { return f.Name == apiProofFinalizerName })
	if i < 0 {
		run.missing = "the record holds no finalizer " + apiProofFinalizerName + ": the native command's ledger was never read back"
		return run
	}
	data, err := json.Marshal(end.Finalizers[i].Record)
	var rec apiProofRecord
	if err == nil {
		err = json.Unmarshal(data, &rec)
	}
	if err != nil || rec.Schema != 1 {
		run.missing = fmt.Sprintf("the finalizer's record does not read (schema %d, %v)", rec.Schema, err)
		return run
	}
	run.proof = &rec
	return run
}

// extensionString is a string field of the executor's extension, "" where it has none.
func (r apiAccountingRun) extensionString(key string) string {
	s, _ := r.extension[key].(string)
	return s
}

// clause is one clause verdict of the run.
func clause(id string, status ClauseStatus, format string, args ...any) ClauseVerdict {
	return ClauseVerdict{ID: id, Status: status, Detail: fmt.Sprintf(format, args...)}
}

// apiAccountingVerdicts are h-v-api-accounting's six clauses from end, the stored export read from
// attempt (nil where the judge has no reader of the attempt's store):
//   - head: the record's harness commit is a full commit, and the finalizer's and the extension's
//     source commit are that same consumer head;
//   - cases: J1 to J10 and the counts-off rows all executed in go test's output and the export,
//     none skipped or absent, and the named test ran;
//   - native-exact: the native command exited 0, its root test and every case passed, and no
//     native assertion failed;
//   - completeness: the J9 completeness copies on the actual native cuts: the run's own, a source
//     control's unmodified run's, and an input copy's, which fails where its named check does;
//   - controls: a normal run applies no control; a control run passes only when its named control
//     matched, its target case run and its named assertion failed, so an unrelated failure never
//     satisfies its expected failure;
//   - artifacts: the export archive stored, the export complete, every expected artifact stored, and
//     the export's binary records and the S evidence of every case.
func apiAccountingVerdicts(ctx context.Context, end *EndRecord, attempt ObjectReader) []ClauseVerdict {
	ids := []string{"api-accounting.head", "api-accounting.cases", apiClauseNativeExact, apiClauseCompleteness, "api-accounting.controls", "api-accounting.artifacts"}
	run := readAPIAccountingRun(end)
	if run.proof == nil {
		out := make([]ClauseVerdict, 0, len(ids))
		for _, id := range ids {
			out = append(out, clause(id, ClauseIncomplete, "%s", run.missing))
		}
		return out
	}
	p := run.proof
	head := end.Harness.Commit
	out := []ClauseVerdict{}
	switch ext := run.extensionString("source_commit"); {
	case !commitPattern.MatchString(head):
		out = append(out, clause(ids[0], ClauseIncomplete, "the record's harness commit %q is not a full commit", head))
	case p.SourceCommit != head || ext != head:
		out = append(out, clause(ids[0], ClauseFail, "the proof ran at %q (its extension names %q), not the consumer head %s: another head's result is never this check's evidence", p.SourceCommit, ext, head))
	default:
		out = append(out, clause(ids[0], ClausePass, "the proof ran at the consumer head %s", head))
	}
	out = append(out, apiProofCasesClause(ids[1], p.Native), apiProofNativeClause(p.Native), apiProofCompletenessClause(p),
		apiProofControlsClause(p, run), apiProofArtifactsClause(ctx, p, end, attempt))
	return out
}

// apiProofEvidenceMissing is why a run's evidence cannot be read at all, "" where it can: no exit,
// or an export that never started.
func apiProofEvidenceMissing(r apiProofRunResult) string {
	switch {
	case r.Exit == nil:
		return "the native command has no exit"
	case r.Exit.TimedOut || r.Exit.Signal != nil || r.Exit.Code == nil:
		return "the native command did not exit of itself"
	case !r.Export.Started:
		return "the native command's export never started"
	}
	return ""
}

// apiProofCasesClause is the cases clause of r: every case executed, unskipped, in both go test's output
// and the export, and the named root test ran.
func apiProofCasesClause(id string, r apiProofRunResult) ClauseVerdict {
	if why := apiProofEvidenceMissing(r); why != "" {
		return clause(id, ClauseIncomplete, "%s", why)
	}
	var issues issueList
	if r.TestsRun == 0 || r.Root == "absent" {
		issues.addf("go test ran no %s: a successful exit with no tests is a failure of this check", apiProofTest)
	}
	for _, c := range apiProofCases {
		i := slices.IndexFunc(r.Cases, func(x apiProofCaseResult) bool { return x.Case == c.id })
		switch {
		case i < 0:
			issues.addf("case %s is absent from the ledger", c.id)
		case r.Cases[i].Skipped || r.Cases[i].Go == "skip":
			issues.addf("case %s (%s) was skipped", c.id, c.test)
		case !r.Cases[i].executed():
			issues.addf("case %s (%s) did not run to its end: go test says %s, the export started %t and finished %t", c.id, c.test, r.Cases[i].Go, r.Cases[i].Started, r.Cases[i].Finished)
		}
	}
	if len(issues) > 0 {
		return clause(id, ClauseFail, "%s", joinIssues(issues))
	}
	return clause(id, ClausePass, "all %d cases and counts-off rows executed, none skipped", len(apiProofCases))
}

// apiProofNativeClause is the native-exact clause of r: exit 0, the root test and every case passed, no
// native assertion failed.
func apiProofNativeClause(r apiProofRunResult) ClauseVerdict {
	if why := apiProofEvidenceMissing(r); why != "" {
		return clause(apiClauseNativeExact, ClauseIncomplete, "%s", why)
	}
	var issues issueList
	if *r.Exit.Code != 0 {
		issues.addf("the native command exited %d", *r.Exit.Code)
	}
	if r.Root != "pass" {
		issues.addf("go test says %s of %s", r.Root, apiProofTest)
	}
	for _, c := range r.Cases {
		if c.Go != "pass" {
			issues.addf("case %s: go test says %s", c.Case, c.Go)
		}
	}
	for _, f := range r.Failures {
		issues.addf("case %s failed %q: %s", f.Case, f.Assertion, f.Message)
	}
	if len(issues) > 0 {
		return clause(apiClauseNativeExact, ClauseFail, "%s", joinIssues(issues))
	}
	return clause(apiClauseNativeExact, ClausePass, "every native assertion of the %d cases passed", len(r.Cases))
}

// completenessStatus is the clause status of a completeness verdict.
func completenessStatus(verdict string) ClauseStatus {
	switch verdict {
	case VerdictPass:
		return ClausePass
	case VerdictFail:
		return ClauseFail
	}
	return ClauseIncomplete
}

// apiProofCompletenessClause is the completeness clause: the J9 copies on the run's own native
// cuts, a source control's unmodified run's, or an input copy's, whose named check failing fails it.
func apiProofCompletenessClause(p *apiProofRecord) ClauseVerdict {
	switch p.Mode {
	case apiProofModeSource:
		if p.Original == nil {
			return clause(apiClauseCompleteness, ClauseIncomplete, "the source control's unmodified run is not in the record")
		}
		return clause(apiClauseCompleteness, completenessStatus(p.Original.Completeness.Verdict), "the J9 copies on the unmodified run's native cuts read %s", p.Original.Completeness.Verdict)
	case apiProofModeInput:
		if p.Copy == nil || p.Control == nil {
			return clause(apiClauseCompleteness, ClauseIncomplete, "the input copy or its control is not in the record")
		}
		for _, row := range p.Copy.Completeness.Rows {
			if row.Check == p.Control.Step && row.Verdict != VerdictPass {
				return clause(apiClauseCompleteness, ClauseFail, "the J9 copies on the copy %s read its check %s %s: %s", p.Control.ID, row.Check, row.Verdict, row.Detail)
			}
		}
		return clause(apiClauseCompleteness, ClausePass, "the J9 copies on the copy %s pass its check %s", p.Control.ID, p.Control.Step)
	}
	return clause(apiClauseCompleteness, completenessStatus(p.Native.Completeness.Verdict), "the J9 copies on the native cuts read %s", p.Native.Completeness.Verdict)
}

// apiProofControlsClause is the controls clause: a normal run applies no control; a control run
// passes only when its named control matched.
func apiProofControlsClause(p *apiProofRecord, run apiAccountingRun) ClauseVerdict {
	const id = "api-accounting.controls"
	_, named := run.extension["control"]
	knobbed := slices.ContainsFunc(sortedKeys(run.end.Run.Knobs), func(k string) bool { return strings.HasPrefix(k, "api_proof_") })
	if p.Mode == apiProofModeNormal {
		if p.Control != nil || named || knobbed {
			return clause(id, ClauseFail, "the normal run applies a control")
		}
		return clause(id, ClausePass, "the normal run applies no control")
	}
	c := p.Control
	switch {
	case c == nil:
		return clause(id, ClauseIncomplete, "the %s run's control match is not in the record", p.Mode)
	case c.Verdict == VerdictPass && c.Matched:
		return clause(id, ClausePass, "control %s matched: %s", c.ID, c.Detail)
	case c.Verdict == VerdictIncomplete:
		return clause(id, ClauseIncomplete, "control %s: %s", c.ID, c.Detail)
	}
	return clause(id, ClauseFail, "control %s did not match: %s", c.ID, c.Detail)
}

// sortedKeys is m's keys, sorted.
func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// apiProofArtifactsClause is the artifacts clause: the archive stored, the export complete, every
// expected artifact stored, and in the stored export a binary record of the listener and Dispatch
// and of the counts-off listener, each hashed before cleanup, and S evidence of every case.
func apiProofArtifactsClause(ctx context.Context, p *apiProofRecord, end *EndRecord, attempt ObjectReader) ClauseVerdict {
	const id = "api-accounting.artifacts"
	var issues issueList
	if p.Archive == nil {
		issues.addf("the export's archive was not stored")
	}
	if e := p.Native.Export; !e.Started || !e.Finished || !e.Complete {
		issues.addf("the export started %t, finished %t, complete %t", e.Started, e.Finished, e.Complete)
	}
	if missing := end.Execution.MissingArtifacts; len(missing) > 0 {
		issues.addf("the expected artifacts %v were not stored", missing)
	}
	if len(issues) > 0 {
		return clause(id, ClauseFail, "%s", joinIssues(issues))
	}
	if attempt == nil {
		return clause(id, ClauseIncomplete, "the judge has no reader of the attempt's store, so the stored export cannot be read")
	}
	stream, err := apiProofStreamOf(ctx, attempt, *p.Archive)
	if err != nil {
		return clause(id, ClauseIncomplete, "the stored export does not read: %v", err)
	}
	binaries := map[string]bool{}
	evidence := map[string]bool{}
	for line := range strings.Lines(string(stream)) {
		var l struct {
			Record              string `json:"record"`
			Case                string `json:"case"`
			Source              string `json:"source"`
			Program             string `json:"program"`
			Build               string `json:"build"`
			SHA256              string `json:"sha256"`
			HashedBeforeCleanup bool   `json:"hashed_before_cleanup"`
		}
		if json.Unmarshal([]byte(line), &l) != nil {
			continue
		}
		switch l.Record {
		case "binary":
			if l.HashedBeforeCleanup && sha256Pattern.MatchString(l.SHA256) {
				binaries[l.Program+"/"+l.Build] = true
			}
		case "s_evidence":
			if l.Source == "fixture_accepted_publish" || l.Source == "recorder_requests" {
				evidence[l.Case] = true
			}
		}
	}
	for _, b := range []string{"listener/" + apiProofListenerBuild, "dispatch/normal", "listener/counts_off"} {
		if !binaries[b] {
			issues.addf("the export holds no binary record of %s hashed before cleanup", b)
		}
	}
	for _, c := range apiProofJCases {
		if !evidence[c] {
			issues.addf("the export holds no S evidence of case %s", c)
		}
	}
	if len(issues) > 0 {
		return clause(id, ClauseFail, "%s", joinIssues(issues))
	}
	return clause(id, ClausePass, "the export is stored whole with its binaries and the S evidence of every case")
}

// apiProofAcceptsControlExit admits only the nonzero exit that the API executor's source-control
// matcher proved. It does not relabel the child or bypass any clause, artifact or finalizer.
func apiProofAcceptsControlExit(end *EndRecord, expected []string) bool {
	x := &end.Execution
	if x.Executor != ExecutorAPIAccounting || x.ExternalTest == nil || x.ExternalTest.Mode != apiProofModeSource ||
		end.Status != StatusComplete || len(end.Failures) != 0 || !slices.Equal(expected, []string{apiClauseNativeExact}) {
		return false
	}
	if x.Exit == nil || x.Exit.Code == nil || *x.Exit.Code == 0 || x.Exit.Signal != nil || x.Exit.TimedOut ||
		len(x.MissingArtifacts) != 0 || len(x.Artifacts) == 0 || len(x.Artifacts) != len(x.ExternalTest.ExpectedArtifacts) {
		return false
	}
	for _, f := range end.Finalizers {
		if f.Verdict != VerdictPass {
			return false
		}
	}
	plan, err := apiProofPlanOf(apiProofRunView{Checks: end.Run.Checks, Knobs: end.Run.Knobs, ExpectFail: end.Run.ExpectFail,
		MustPass: end.Run.MustPass, Argv: x.ExternalTest.Argv, Env: x.ExternalTest.Env, Artifacts: x.ExternalTest.ExpectedArtifacts, Mode: x.ExternalTest.Mode})
	if err != nil || plan == nil {
		return false
	}
	p := readAPIAccountingRun(end).proof
	if p == nil || p.Mode != apiProofModeSource || p.Control == nil || p.Original == nil || p.Original.Verdict != VerdictPass {
		return false
	}
	c := p.Control
	if c.apiProofControlPlan != *plan || c.Verdict != VerdictPass || !c.Matched || !c.OriginalPassed || !c.TargetExecuted || !c.TargetFailed ||
		apiProofEvidenceMissing(p.Native) != "" || *p.Native.Exit.Code != *x.Exit.Code {
		return false
	}
	target, ok := p.Native.caseOf(c.StepCase)
	return ok && target.executed() && target.Go == "fail" && slices.ContainsFunc(p.Native.Failures, func(f apiProofFailure) bool {
		return f.Case == c.StepCase && f.Assertion == c.Step
	})
}

// apiProofListenerBuild is the build of the listener the native test observes.
const apiProofListenerBuild = "envoy_observation_test"

// apiProofStreamOf is api-proof.jsonl of the stored export archive ref.
func apiProofStreamOf(ctx context.Context, attempt ObjectReader, ref ObjectRef) ([]byte, error) {
	data, err := attempt.ReadObject(ctx, ref.Object, ref.ObjectGeneration)
	if err != nil {
		return nil, err
	}
	if sha256Hex(data) != ref.SHA256 {
		return nil, fmt.Errorf("%s holds SHA-256 %s, its record names %s", ref.Object, sha256Hex(data), ref.SHA256)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s holds no %s/%s", ref.Object, apiProofExportDir, apiProofStream)
		}
		if err != nil {
			return nil, err
		}
		if h.Name == apiProofExportDir+"/"+apiProofStream {
			return io.ReadAll(tr)
		}
	}
}

// APIProofOf is comparison.api.proof of an h-v-api-accounting end record stored as record: its
// head, its verdict, the worst of its six clauses, and how many of J1 to J10 passed in both go
// test's output and the export.
func APIProofOf(ctx context.Context, end *EndRecord, record ObjectRef, attempt ObjectReader) APIProof {
	proof := APIProof{SourceCommit: end.Harness.Commit, RunID: end.RunID, Record: record, Verdict: VerdictPass}
	rank := map[ClauseStatus]int{ClausePass: 0, ClauseIncomplete: 1, ClauseFail: 2}
	worst := ClausePass
	for _, v := range apiAccountingVerdicts(ctx, end, attempt) {
		if rank[v.Status] > rank[worst] {
			worst = v.Status
		}
	}
	proof.Verdict = map[ClauseStatus]string{ClausePass: VerdictPass, ClauseIncomplete: VerdictIncomplete, ClauseFail: VerdictFail}[worst]
	if run := readAPIAccountingRun(end); run.proof != nil {
		proof.SourceCommit = run.proof.SourceCommit
		for _, c := range run.proof.Native.Cases {
			if slices.Contains(apiProofJCases, c.Case) && c.Go == "pass" && c.Verdict == "passed" {
				proof.CasesPassed++
			}
		}
	}
	return proof
}

// judgeAPIAccounting is the judge of h-v-api-accounting's clauses.
func judgeAPIAccounting(ctx context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
	return apiAccountingVerdicts(ctx, in.Record, in.Attempt), nil
}

// readSourceProof is a reader of an *.api-source-proof clause: comparison.api.proof passing all ten
// cases at the record's own consumer head.
func readSourceProof(rec *ComparisonRecord) ClauseVerdict {
	ev, bad := apiSection(rec, "api_proof.go, which reads comparison.api.proof,")
	if bad != nil {
		return *bad
	}
	p := ev.Proof
	switch {
	case rec.consumerHead == "":
		return ClauseVerdict{Status: ClauseIncomplete, Detail: "the record names no consumer head to hold the native proof to"}
	case p.SourceCommit != rec.consumerHead:
		return ClauseVerdict{Status: ClauseFail, Detail: fmt.Sprintf("the native proof ran at %q, not this record's head %s: another head's result is never this evidence", p.SourceCommit, rec.consumerHead)}
	}
	v, why := p.verdict()
	status, _ := rowStatus(v)
	return ClauseVerdict{Status: status, Detail: why}
}

func init() {
	RegisterCheckClausesJudge(apiProofCheck, SideB, judgeAPIAccounting)
	RegisterControlExit(ExecutorAPIAccounting, apiProofAcceptsControlExit)
	RegisterEvidenceClassRule(ClassOwnHeadJSourceProof, apiRowRule("api_proof.go", func(row APIRowEvidence) (RowVerdict, string) {
		return row.Proof.verdict()
	}))
	for _, id := range []string{"counters.api-source-proof", "recipients.api-source-proof", "traffic.api-source-proof", "probe.api-source-proof"} {
		RegisterCountersClauseReader(id, readSourceProof)
	}
}
