//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	specResultsOtherCommit    = "89abcdef0123456789abcdef0123456789abcdef"
	specResultsWorkflowCommit = "fedcba9876543210fedcba9876543210fedcba98"
)

const (
	otherJobsCheck = "second-probe-passes"
	matrixCheck    = "matrix-probe-passes"
)

func specPaddingFile(n, size int) (string, error) {
	term := specgraph.Term{ID: fmt.Sprintf("padding-term%04d", n), Name: "padding", Definition: "a"}
	shortest, err := term.Print()
	if err != nil || size < len(shortest) {
		return "", fmt.Errorf("a padding file of %d bytes: the shortest is %d bytes (%v)", size, len(shortest), err)
	}
	const definition = "definition:\n  - a\n"
	prefix, ok := strings.CutSuffix(shortest, definition)
	if !ok {
		return "", fmt.Errorf("the padding term's print does not end in %q", definition)
	}
	return prefix + "definition:\n  - " + strings.Repeat("a", size-len(shortest)+1) + "\n", nil
}

func specCheckDigest(t *testing.T, id string) string {
	t.Helper()
	files := map[string][]byte{}
	for name, content := range apitest.SpecResultsFiles {
		files[name] = []byte(content)
	}
	tree, problems := specgraph.Judge(files, specgraph.Options{})
	if len(problems) > 0 {
		t.Fatalf("the graph logic refuses the fixture files: %+v", problems)
	}
	check, ok := tree.CheckByID(id)
	if !ok {
		t.Fatalf("the fixture files hold no check %s", id)
	}
	return check.Digest()
}

func TestTheSpecFileRouteTakesTheCheckRunFromDispatchsRecord(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	rig.Github.Workflows = map[string]map[string]string{
		specResultsWorkflowCommit: {apitest.SpecResultsWorkflowPath: apitest.SpecResultsWorkflow},
	}
	const checkRunID = 98
	token := rig.Token(func(answer *ciphertoken.Introspection) {
		answer.CI.CheckRunID = "98"
		answer.CI.JobWorkflowSHA = specResultsWorkflowCommit
	})
	body := apitest.PassOf(apitest.ProbeCheck)
	submit := func() *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, testserver.SpecCheckResultsPath(apitest.SpecResultsProject), token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, "same-spec-result")
		return rig.Serve(request)
	}

	rig.RefusedWith(t, submit(), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	at := time.Now()
	failedRead := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: apitest.SpecResultsRepository, ObjectID: checkRunID,
		Need: "1", HeadSHA: apitest.SpecResultsCommit, Reason: contracts.RepairOverdue,
		BoundaryEpoch: at.UnixMicro(), ReadAt: at, Status: http.StatusServiceUnavailable, Phase: contracts.RepairPhaseObject,
	})
	record, err := json.Marshal(failedRead)
	if err != nil {
		t.Fatal(err)
	}
	cieventstest.Apply(t, rig.Database.Pool, cievents.Raw{
		Subject: failedRead.Topic, Data: record, StreamEpoch: at.UnixMicro(), StreamSeq: 1, PublishedAt: at,
	})
	var stub bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select stub from ci_check_runs where check_run_id = $1`, checkRunID).Scan(&stub); err != nil || !stub {
		t.Fatalf("the failed repair left stub=%t, err=%v for check run %d", stub, err, checkRunID)
	}
	rig.RefusedWith(t, submit(), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	nameless := apitest.SpecResultCheckRun(checkRunID+1, "", apitest.SpecResultsCommit)
	rig.CI.Runs(nameless)
	namelessToken := rig.Token(func(answer *ciphertoken.Introspection) {
		answer.CI.CheckRunID = strconv.FormatInt(nameless.ID, 10)
	})
	rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, namelessToken, body), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	other := apitest.SpecResultCheckRun(checkRunID+2, "go-checks", apitest.SpecResultsCommit)
	other.Repo = "other-org/other-repo"
	rig.CI.Runs(other)
	otherToken := rig.Token(func(answer *ciphertoken.Introspection) {
		answer.CI.CheckRunID = strconv.FormatInt(other.ID, 10)
	})
	rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, otherToken, body), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	rig.CI.Runs(apitest.SpecResultCheckRun(checkRunID, "go-checks", apitest.SpecResultsCommit))
	written := apitest.Stored201(t, submit())
	if p := written.Attestation.Predicate; p.Run.CheckRunID != "98" || p.Job != "go-checks" || p.Check != apitest.ProbeCheck {
		t.Fatalf("stored result is for check run %q, job %q and check %q", p.Run.CheckRunID, p.Job, p.Check)
	}
	if held := rig.Read(t, apitest.SpecResultsCommit, ""); len(held) != 1 || held[0].ID != written.ID {
		t.Fatalf("stored results are %+v, want the one result from the retry", held)
	}
	rig.Github.Mu.Lock()
	treeReads, blobReads := rig.Github.TreeReads, rig.Github.BlobReads
	rig.Github.Mu.Unlock()
	if treeReads == 0 || blobReads == 0 {
		t.Fatalf("GitHub spec reads: %d trees and %d blobs, want both at the token's commit", treeReads, blobReads)
	}
	if asked, want := rig.WorkflowsAsked(), []string{specResultsWorkflowCommit + " " + apitest.SpecResultsWorkflowPath}; !slices.Equal(asked, want) {
		t.Fatalf("GitHub was asked for workflows %q, want %q", asked, want)
	}
}

func TestOnlyTheNamedJobOrLegWritesASpecCheck(t *testing.T) {
	t.Parallel()
	const otherWorkflow = ".github/workflows/other.yaml"
	for _, row := range []struct {
		label, runName, workflow, check, wantJob, wantLeg string
		id                                                int64
	}{
		{label: "sibling job", runName: "envoy-go", workflow: apitest.SpecResultsWorkflowPath, check: apitest.ProbeCheck, id: 101},
		{label: "leg of a job that does not run the check", runName: "m (b)", workflow: apitest.SpecResultsWorkflowPath, check: apitest.ProbeCheck, id: 102},
		{label: "run of a workflow without the named matrix job", runName: "m (a)", workflow: otherWorkflow, check: matrixCheck, id: 103},
		{label: "named job", runName: "go-checks", workflow: apitest.SpecResultsWorkflowPath, check: apitest.ProbeCheck, id: 104, wantJob: "go-checks"},
		{label: "leg of the named matrix job", runName: "m (a)", workflow: apitest.SpecResultsWorkflowPath, check: matrixCheck, id: 105, wantJob: "m", wantLeg: "a"},
	} {
		t.Run(row.label, func(t *testing.T) {
			rig := testserver.NewSpecResultsRig(t)
			rig.Github.Workflows[apitest.SpecResultsCommit][otherWorkflow] = "jobs:\n" + job("other", "    name: m (a)\n")
			rig.CI.Runs(apitest.SpecResultCheckRun(row.id, row.runName, apitest.SpecResultsCommit))
			token := rig.Token(func(answer *ciphertoken.Introspection) {
				workflow := apitest.SpecResultsRepository + "/" + row.workflow
				answer.Session = "ci-results:" + workflow
				answer.CI.WorkflowRef = workflow + "@" + answer.CI.Ref
				answer.CI.CheckRunID = strconv.FormatInt(row.id, 10)
			})
			response := rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(row.check))
			if row.wantJob == "" {
				rig.RefusedWith(t, response, http.StatusConflict, "CHECK_NOT_THIS_JOBS")
				return
			}
			result := apitest.Stored201(t, response)
			if p := result.Attestation.Predicate; p.Check != row.check || p.Job != row.wantJob || p.Leg != row.wantLeg {
				t.Fatalf("stored result is for check %q, job %q and leg %q, want %q, %q and %q", p.Check, p.Job, p.Leg, row.check, row.wantJob, row.wantLeg)
			}
			if held := rig.Stored(t); held != 1 {
				t.Fatalf("stored %d results, want one", held)
			}
		})
	}
}

func TestAJobsResultIsStoredAsAnAttestationOfItsRun(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)))

	statement := result.Attestation
	if statement.Type != "https://in-toto.io/Statement/v1" ||
		statement.PredicateType != "https://github.com/cybermonklabs/legion/attestations/spec-check-result/v1" {
		t.Fatalf("the statement is %q of %q, want an in-toto Statement v1 of a spec check result", statement.Type, statement.PredicateType)
	}
	if len(statement.Subject) != 1 || statement.Subject[0].Name != "git+https://github.com/"+apitest.SpecResultsRepository ||
		statement.Subject[0].Digest["gitCommit"] != apitest.SpecResultsCommit {
		t.Fatalf("the subject is %+v, want the repository at the token's commit", statement.Subject)
	}
	predicate := statement.Predicate
	want := model.SpecCheckPredicate{
		Project: apitest.SpecResultsProject, Check: apitest.ProbeCheck, ProcedureDigest: specCheckDigest(t, apitest.ProbeCheck),
		Test:    model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
		Verdict: "pass", Observed: "ok  \texample.com/m/p\t0.01s", Job: "go-checks", Leg: "",
		Run: model.SpecCheckRun{
			Repository: apitest.SpecResultsRepository, WorkflowRef: apitest.SpecResultsRepository + "/.github/workflows/ci-results.yaml@refs/heads/topic",
			Ref: "refs/heads/topic", EventName: "push", RunID: "7", Attempt: 1, CheckRunID: "97", RunnerEnvironment: "github-hosted",
		},
		Recorder: model.SpecCheckRecorder{
			Session:   "ci-results:" + apitest.SpecResultsRepository + "/.github/workflows/ci-results.yaml",
			Principal: "workflow-results:" + apitest.SpecResultsRepository + "/.github/workflows/ci-results.yaml",
		},
		RecordedAt: predicate.RecordedAt,
	}
	if predicate != want || predicate.RecordedAt.IsZero() {
		t.Fatalf("the predicate is\n%+v\nwant\n%+v", predicate, want)
	}
	if result.Kind != "run" || result.Seq <= 0 || result.ID == "" {
		t.Fatalf("the row is kind %q, seq %d, id %q, want a run with Dispatch's record number and an id", result.Kind, result.Seq, result.ID)
	}
	read := rig.Read(t, apitest.SpecResultsCommit, apitest.ProbeCheck)
	if len(read) != 1 || read[0].ID != result.ID || read[0].Seq != result.Seq || read[0].Attestation.Predicate != predicate {
		t.Fatalf("the read answered %+v, want the one row the write answered", read)
	}
}

func TestAResultNamesItsRunAndNoPerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	person := apitest.ResultsOnlyToken(rig.Caller.Jkt, apitest.SpecResultsProject).Person
	written := rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck))
	result := apitest.Stored201(t, written)
	read := rig.ReadResponse(t, apitest.SpecResultsCommit, "")
	for _, text := range []struct{ what, text string }{
		{"the write's answer", written.Body.String()},
		{"the stored row", storedRow(t, rig, result.ID)},
		{"the read's answer", read.Body.String()},
	} {
		if strings.Contains(text.text, person) {
			t.Errorf("%s names the result entry's person %s: %s", text.what, person, text.text)
		}
	}
	want := map[string]any{
		"kind": "agent", "session": "ci-results:" + apitest.SpecResultsRepository + "/" + apitest.SpecResultsWorkflowPath,
		"project": apitest.SpecResultsProject, "project_scope": cipheroauth.ProjectScopeResults,
		"scopes": []any{}, "sign_in_required": false,
	}
	refused := rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), map[string]any{})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("the permitted POST with a refused body answered %d %s, want 400", refused.Code, refused.Body.String())
	}
	direct := rig.Serve(rig.Caller.Presenting(t, http.MethodGet, "/api/v2/me", rig.Token(nil), nil))
	if direct.Code != http.StatusForbidden || apitest.GateRefusalOf(direct).Code != "RESULTS_ONLY_TOKEN" {
		t.Fatalf("the direct authenticated read answered %d %s, want 403 RESULTS_ONLY_TOKEN", direct.Code, direct.Body.String())
	}
	for name, response := range map[string]*httptest.ResponseRecorder{
		"the successful POST": written, "the refused POST body": refused, "the direct route refusal": direct,
	} {
		if problem := callerheadertest.Difference(response.Header().Values(callerheadertest.Header), want); problem != "" {
			t.Errorf("%s: %s", name, problem)
		}
		if strings.Contains(response.Body.String(), person) {
			t.Errorf("%s names the result entry's person in its body", name)
		}
	}
	if held := rig.Stored(t); held != 1 {
		t.Errorf("the refusals left %d results, want the successful POST's one result", held)
	}
}

func TestTheRecorderIsThePrincipalTheBrokerAuthenticated(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, path, ref string }{
		{"a plain path on a plain branch", ".github/workflows/ci-results.yaml", "refs/heads/topic"},
		{"a workflow file whose name holds an @", ".github/workflows/ci@probe.yaml", "refs/heads/topic"},
		{"a branch whose name holds an @", ".github/workflows/ci-results.yaml", "refs/heads/legion/a@b"},
		{"both at one time", ".github/workflows/ci@probe.yaml", "refs/heads/legion/a@b"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			rig.Github.Workflows[apitest.SpecResultsCommit][row.path] = apitest.SpecResultsWorkflow
			workflow := apitest.SpecResultsRepository + "/" + row.path
			token := rig.Token(func(answer *ciphertoken.Introspection) {
				answer.Session = "ci-results:" + workflow
				answer.CI.WorkflowRef, answer.CI.Ref = workflow+"@"+row.ref, row.ref
			})
			result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(apitest.ProbeCheck)))
			want := model.SpecCheckRecorder{Session: "ci-results:" + workflow, Principal: "workflow-results:" + workflow}
			if got := result.Attestation.Predicate.Recorder; got != want {
				t.Fatalf("the recorder is %+v, want %+v", got, want)
			}
			if read := rig.Read(t, apitest.SpecResultsCommit, apitest.ProbeCheck); len(read) != 1 || read[0].Attestation.Predicate.Recorder != want {
				t.Fatalf("the read answered %+v, want the one row with the recorder %+v", read, want)
			}
		})
	}
}

func seedHistoricalRunRead(t *testing.T, ctx context.Context, tx pgx.Tx, read specresults.RunRead, outcome, code, words string, count int) {
	t.Helper()
	if _, err := tx.Exec(ctx, `
		insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha,
			outcome, reason_code, reason, results)
		values ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9, ''), nullif($10, ''), $11)`,
		strings.ToLower(read.Repository), read.RunID, read.Attempt, read.Project, read.WorkflowPath,
		read.Event, read.HeadSHA, outcome, code, words, count,
	); err != nil {
		t.Fatalf("seed historical read for run %d attempt %d: %v", read.RunID, read.Attempt, err)
	}
}

func seedHistoricalSpecResult(t *testing.T, ctx context.Context, tx pgx.Tx, read specresults.RunRead, row specresults.Row) model.SpecCheckResult {
	t.Helper()
	seedHistoricalRunRead(t, ctx, tx, read, "recorded", "", "", 1)
	row.Recorder = model.SpecCheckRecorder{
		Session: "dispatch:ci-results-read", Principal: "workflow-results:" + row.Run.Repository + "/" + row.Run.Workflow,
		Read: model.SpecCheckRead{
			Repository: strings.ToLower(read.Repository), RunID: strconv.FormatInt(read.RunID, 10), Attempt: int(read.Attempt),
		},
	}
	result, err := specresults.Insert(ctx, tx, row)
	if err != nil {
		t.Fatalf("seed a result of run %d attempt %d: %v", read.RunID, read.Attempt, err)
	}
	return result
}

func TestAResultDispatchsReadWroteIsReadWithItsRecorder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewSpecResultsRig(t)
	token := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)))
	workflow := ".github/workflows/ci-results.yaml"
	read := specresults.RunRead{
		RunKey:  specresults.RunKey{Repository: apitest.SpecResultsRepository, RunID: 8, Attempt: 1},
		Project: apitest.SpecResultsProject, WorkflowPath: ".github/workflows/ci-results-push.yaml", Event: "push", HeadSHA: apitest.SpecResultsCommit,
	}
	row := specresults.Row{
		Project: apitest.SpecResultsProject, Check: apitest.ProbeCheck, ProcedureDigest: specCheckDigest(t, apitest.ProbeCheck), Job: "go-checks",
		Run: cipheroauth.Run{
			Repository: apitest.SpecResultsRepository, WorkflowRef: apitest.SpecResultsRepository + "/" + workflow + "@refs/heads/main",
			Ref: "refs/heads/topic", SHA: apitest.SpecResultsCommit, JobWorkflowSHA: specResultsWorkflowCommit, EventName: "push",
			RunnerEnvironment: "github-hosted", Workflow: workflow, ID: 8, Attempt: 1, CheckRun: 98,
		},
		Verdict: "pass", Test: model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
	}
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	written := seedHistoricalSpecResult(t, ctx, tx, read, row)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	byRead := model.SpecCheckRecorder{
		Session: "dispatch:ci-results-read", Principal: "workflow-results:" + apitest.SpecResultsRepository + "/" + workflow,
		Read: model.SpecCheckRead{Repository: apitest.SpecResultsRepository, RunID: "8", Attempt: 1},
	}
	byToken := model.SpecCheckRecorder{
		Session:   "ci-results:" + apitest.SpecResultsRepository + "/" + workflow,
		Principal: "workflow-results:" + apitest.SpecResultsRepository + "/" + workflow,
	}
	results := rig.Read(t, apitest.SpecResultsCommit, apitest.ProbeCheck)
	if len(results) != 2 || results[0].ID != written.ID || results[0].Attestation.Predicate.Recorder != byRead ||
		results[1].ID != token.ID || results[1].Attestation.Predicate.Recorder != byToken {
		t.Fatalf("the read answered %+v, want the read's result with recorder %+v, then the token's with %+v", results, byRead, byToken)
	}
	if tokens := storedRow(t, rig, token.ID); strings.Contains(tokens, `"read"`) {
		t.Fatalf("the token's stored row names a read: %s", tokens)
	}

	response := rig.ReadResponse(t, apitest.SpecResultsCommit, "")
	type knownRecorder struct {
		Session   string `json:"session"`
		Principal string `json:"principal"`
	}
	known := apitest.DecodeBody[struct {
		Items []struct {
			Attestation struct {
				Predicate struct {
					Recorder knownRecorder `json:"recorder"`
				} `json:"predicate"`
			} `json:"attestation"`
		} `json:"items"`
	}](t, response).Items
	if len(known) != 2 || known[0].Attestation.Predicate.Recorder != (knownRecorder{byRead.Session, byRead.Principal}) ||
		known[1].Attestation.Predicate.Recorder != (knownRecorder{byToken.Session, byToken.Principal}) {
		t.Fatalf("a reader of the session and principal alone reads %+v, want each result's own two", known)
	}
}

func TestAnotherCommitIsRefusedNamingBoth(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	body := apitest.PassOf(apitest.ProbeCheck)
	body["commit"] = specResultsOtherCommit
	rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), body), http.StatusForbidden, "COMMIT_NOT_THE_RUNS")
}

func TestAnIdentityFieldInTheBodyIsIgnoredAndRoleIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("role", func(t *testing.T) {
		rig := testserver.NewSpecResultsRig(t)
		body := apitest.PassOf(apitest.ProbeCheck)
		body["role"] = "role-chosen-by-the-caller"
		rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), body), http.StatusBadRequest, "RESULT_INPUT")
	})

	rig := testserver.NewSpecResultsRig(t)
	proven := apitest.ResultsOnlyToken(rig.Caller.Jkt, apitest.SpecResultsProject)
	subject := []model.AttestationSubject{{
		Name: "git+https://github.com/" + proven.CI.Repository, Digest: map[string]string{"gitCommit": proven.CI.SHA},
	}}
	want := model.SpecCheckPredicate{
		Project: apitest.SpecResultsProject, Check: apitest.ProbeCheck, ProcedureDigest: specCheckDigest(t, apitest.ProbeCheck),
		Test:    model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
		Verdict: "pass", Observed: "ok  \texample.com/m/p\t0.01s", Job: "go-checks", Leg: "",
		Run: model.SpecCheckRun{
			Repository: proven.CI.Repository, WorkflowRef: proven.CI.WorkflowRef, Ref: proven.CI.Ref, EventName: proven.CI.EventName,
			RunID: proven.CI.RunID, Attempt: 1, CheckRunID: proven.CI.CheckRunID, RunnerEnvironment: proven.CI.RunnerEnvironment,
		},
		Recorder: model.SpecCheckRecorder{
			Session:   proven.Session,
			Principal: "workflow-results:" + apitest.SpecResultsRepository + "/" + apitest.SpecResultsWorkflowPath,
		},
	}
	for _, sent := range []struct {
		name, field string
		value       any
	}{
		{"actor", "actor", "actor-chosen-by-the-caller"},
		{"job", "job", "job-chosen-by-the-caller"},
		{"leg", "leg", "leg-chosen-by-the-caller"},
		{"attempt", "attempt", 987654321},
		{"session", "session", "session-chosen-by-the-caller"},
		{"repository", "repository", "example-org/repository-chosen-by-the-caller"},
		{"run_id", "run_id", "987654322"},
		{"check_run_id", "check_run_id", "987654323"},
		{"procedure_digest", "procedure_digest", "digest-chosen-by-the-caller"},
		{"subject", "subject", "subject-chosen-by-the-caller"},
		{"actor, an object", "actor", map[string]string{"kind": "session", "id": "actor-chosen-by-the-caller"}},
		{"subject, a list", "subject", []model.AttestationSubject{{
			Name: "git+https://github.com/example-org/chosen-by-the-caller", Digest: map[string]string{"gitCommit": specResultsOtherCommit},
		}}},
	} {
		t.Run(sent.name, func(t *testing.T) {
			body := apitest.PassOf(apitest.ProbeCheck)
			body[sent.field] = sent.value
			written := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), body))
			stored := rig.Read(t, apitest.SpecResultsCommit, "")
			if len(stored) == 0 || stored[0].ID != written.ID {
				t.Fatalf("the stored results are %+v, want the write's %s first", stored, written.ID)
			}
			statement := stored[0].Attestation
			want.RecordedAt = statement.Predicate.RecordedAt
			if statement.Predicate != want || !reflect.DeepEqual(statement.Subject, subject) {
				t.Errorf("the body named %s, and the stored result is\n%+v of %+v\nwant the token's\n%+v of %+v",
					sent.field, statement.Predicate, statement.Subject, want, subject)
			}
			if row := storedRow(t, rig, written.ID); strings.Contains(row, fmt.Sprint(sent.value)) || strings.Contains(row, "chosen-by-the-caller") {
				t.Errorf("the stored row holds the body's %s %v: %s", sent.field, sent.value, row)
			}
		})
	}
}

func TestACheckTheFilesDoNotHoldIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf("no-such-check")), http.StatusConflict, "CHECK_NOT_IN_FILES")
}

func TestSpecFilesTheGraphLogicRefusesAreRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, file, content string
	}{
		{
			name: "a statement no check serves, in another file", file: "broken.yaml",
			content: "---\ntype: requirement\nid: broken\nkind: behavior\ntext:\n  - No check serves this statement.\n",
		},
		{
			name: "a check without its failing example", file: "probe.yaml",
			content: strings.Replace(apitest.SpecResultsFiles["probe.yaml"], "failing_example:\n  - A probe test that fails.\n", "", 1),
		},
		{name: "a spec file that holds a NUL byte", file: "nul.yaml", content: "# A heading\n\x00\n"},
		{name: "a spec file over the size bound", file: "big.yaml", content: strings.Repeat("\n", notes.MaxFileSize+1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			files := maps.Clone(apitest.SpecResultsFiles)
			files[row.file] = row.content
			rig.Github.Files[apitest.SpecResultsCommit] = files
			rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)), http.StatusConflict, "SPEC_FILES_REFUSED")
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestEachFileOverTheBoundIsAProblem(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	files := maps.Clone(apitest.SpecResultsFiles)
	files["big-b.yaml"] = strings.Repeat("\n", notes.MaxFileSize+2)
	files["big-a.yaml"] = strings.Repeat("\n", notes.MaxFileSize+1)
	rig.Github.Files[apitest.SpecResultsCommit] = files
	refusal := rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)), http.StatusConflict, "SPEC_FILES_REFUSED")
	const want = "have 2 problems, so they hold no check to write a result for. The first: file too large: .dispatch/spec/big-a.yaml is 1048577 bytes (limit 1048576)"
	if !strings.Contains(refusal.Error, want) {
		t.Fatalf("the refusal %q does not say %q", refusal.Error, want)
	}
}

func TestASpecDirectoryOverASetBoundIsRefusedBeforeAnyFileIsRead(t *testing.T) {
	t.Parallel()
	type paddingKey struct{ n, size int }
	var mu sync.Mutex
	prints := map[paddingKey]func() (string, error){}
	paddingFile := func(t *testing.T, n, size int) string {
		t.Helper()
		mu.Lock()
		printOnce, ok := prints[paddingKey{n, size}]
		if !ok {
			printOnce = sync.OnceValues(func() (string, error) { return specPaddingFile(n, size) })
			prints[paddingKey{n, size}] = printOnce
		}
		mu.Unlock()
		file, err := printOnce()
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	padded := func(t *testing.T, count int) map[string]string {
		files := maps.Clone(apitest.SpecResultsFiles)
		for i := 0; len(files) < count; i++ {
			files[fmt.Sprintf("n%04d.yaml", i)] = paddingFile(t, i, 100)
		}
		return files
	}
	summing := func(t *testing.T, total int) map[string]string {
		files := maps.Clone(apitest.SpecResultsFiles)
		left := total - len(files["probe.yaml"])
		for i := 0; left > 0; i++ {
			size := min(left, notes.MaxFileSize)
			files[fmt.Sprintf("padding-%02d.yaml", i)] = paddingFile(t, i, size)
			left -= size
		}
		return files
	}
	for _, row := range []struct {
		name  string
		files func(*testing.T) map[string]string
	}{
		{name: "one file over MaxFiles", files: func(t *testing.T) map[string]string { return padded(t, notes.MaxFiles+1) }},
		{name: "one byte over MaxSetSize", files: func(t *testing.T) map[string]string { return summing(t, notes.MaxSetSize+1) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			rig.Github.Files[apitest.SpecResultsCommit] = row.files(t)
			rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)), http.StatusConflict, "SPEC_FILES_REFUSED")
			rig.Github.Mu.Lock()
			defer rig.Github.Mu.Unlock()
			if rig.Github.BlobReads != 0 {
				t.Errorf("GitHub was asked for %d files, want none: the listing refuses the set", rig.Github.BlobReads)
			}
		})
	}
	for _, row := range []struct {
		name          string
		count, listed int
	}{
		{name: "MaxFiles files", count: notes.MaxFiles},
		{name: "files listed as MaxSetSize", count: notes.MaxSetSize / notes.MaxFileSize, listed: notes.MaxFileSize},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			rig.Github.Files[apitest.SpecResultsCommit], rig.Github.ListedSize = padded(t, row.count), row.listed
			apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)))
		})
	}
}

func TestASpecDirectoryGitHubCannotListWholeIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setUp func(*apitest.SpecGitHub)
	}{
		{name: "a truncated listing", setUp: func(g *apitest.SpecGitHub) { g.Truncated = true }},
		{name: "a listing over 1 MiB", setUp: func(g *apitest.SpecGitHub) { g.Padding = 4000 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			row.setUp(rig.Github)
			for range 2 {
				rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)), http.StatusConflict, "SPEC_FILES_REFUSED")
			}
			rig.Github.Mu.Lock()
			defer rig.Github.Mu.Unlock()
			if rig.Github.BlobReads != 0 {
				t.Errorf("GitHub was asked for %d files, want none", rig.Github.BlobReads)
			}
		})
	}
}

func TestACheckOfAnotherJobIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(otherJobsCheck)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
}

func TestAnExactNameThatALegOfAMatrixJobMakesSaysNoJob(t *testing.T) {
	t.Parallel()
	const check = "unit-probe-passes"
	files := maps.Clone(apitest.SpecResultsFiles)
	files["probe.yaml"] += "---\ntype: check\nid: " + check + "\nserves: the-probe-holds\nsubject: code\nprocedure: program\n" +
		"test:\n  runner: go\n  selector: example.com/m/p TestU\n  job: test (unit)\n" +
		"claim: The unit probe test passes.\nprocedure_text:\n  - The program runs the unit probe test one time.\n" +
		"failing_example:\n  - A unit probe test that fails.\n"
	workflow := func(matrixJob string) string {
		return "jobs:\n" +
			job(matrixJob, "    strategy:\n      matrix:\n        suite: [unit]\n") +
			job("other", "    name: test (unit)\n")
	}
	rigWith := func(t *testing.T, matrixJob string) *testserver.SpecResultsRig {
		rig := testserver.NewSpecResultsRig(t)
		rig.Github.Files[apitest.SpecResultsCommit] = files
		rig.Github.Workflows[apitest.SpecResultsCommit][apitest.SpecResultsWorkflowPath] = workflow(matrixJob)
		return rig
	}
	t.Run("a matrix job test beside the plain job test (unit)", func(t *testing.T) {
		t.Parallel()
		rig := rigWith(t, "test")
		rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(71, "test (unit)"), apitest.PassOf(check)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
	})
	t.Run("the control: the matrix job named tests", func(t *testing.T) {
		t.Parallel()
		rig := rigWith(t, "tests")
		result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(71, "test (unit)"), apitest.PassOf(check)))
		if p := result.Attestation.Predicate; p.Job != "test (unit)" || p.Leg != "" {
			t.Fatalf("the result is of job %q, leg %q; want the job %q and no leg", p.Job, p.Leg, "test (unit)")
		}
	})
}

func TestALegOfAMatrixJobWritesItsJobsCheck(t *testing.T) {
	t.Parallel()
	t.Run("a matrix of values", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewSpecResultsRig(t)
		for i, leg := range []string{"linux", "linux (arm)"} {
			result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(int64(41+i), "build ("+leg+")"), apitest.PassOf(apitest.BuildCheck)))
			if p := result.Attestation.Predicate; p.Job != "build" || p.Leg != leg {
				t.Fatalf("the result is of job %q, leg %q; want the job build and the leg %q", p.Job, p.Leg, leg)
			}
		}
		if asked, want := rig.WorkflowsAsked(), []string{apitest.SpecResultsCommit + " " + apitest.SpecResultsWorkflowPath}; !slices.Equal(asked, want) {
			t.Fatalf("GitHub was asked for the workflow files %q, want %q, once", asked, want)
		}
	})
	t.Run("a matrix written as an expression", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewSpecResultsRig(t)
		rig.Github.Workflows[apitest.SpecResultsCommit][apitest.SpecResultsWorkflowPath] = "jobs:\n" + job("build", "    strategy:\n      matrix: ${{ fromJSON(needs.setup.outputs.legs) }}\n")
		result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(41, "build (linux)"), apitest.PassOf(apitest.BuildCheck)))
		if p := result.Attestation.Predicate; p.Job != "build" || p.Leg != "linux" {
			t.Fatalf("the result is of job %q, leg %q; want the job build and the leg linux", p.Job, p.Leg)
		}
	})
}

func job(id, body string) string {
	return "  " + id + ":\n" + body + "    runs-on: ubuntu-latest\n    steps:\n      - run: go test ./...\n"
}

const linuxMatrix = "    strategy:\n      matrix:\n        os: [linux]\n"

func TestANameThatOnlyStartsWithAJobsNameIsNoLegOfIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, workflow string
	}{
		{name: "the job build has no matrix", workflow: "jobs:\n" + job("build", "")},
		{name: "the job build has an empty matrix", workflow: "jobs:\n" + job("build", "    strategy:\n      matrix: {}\n")},
		{name: "no job is named build", workflow: "jobs:\n" + job("test", linuxMatrix)},
		{name: "the job's name is an expression", workflow: "jobs:\n" + job("build", "    name: ${{ 'build' }}\n"+linuxMatrix)},
		{name: "a job named build (linux) with no matrix beside the matrix job build", workflow: "jobs:\n" + job("build", linuxMatrix) + job("other", "    name: build (linux)\n")},
		{
			name:     "a workflow file over the size bound",
			workflow: "jobs:\n" + job("build", linuxMatrix) + strings.Repeat("#", notes.MaxFileSize+1-len("jobs:\n"+job("build", linuxMatrix))),
		},
		{name: "a file that does not read as a workflow file", workflow: "jobs: [\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			rig.Github.Workflows[apitest.SpecResultsCommit][apitest.SpecResultsWorkflowPath] = row.workflow
			rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(51, "build (linux)"), apitest.PassOf(apitest.BuildCheck)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
		})
	}
}

func TestALegNameThatAnotherMatrixJobCanMakeSaysNoLeg(t *testing.T) {
	t.Parallel()
	build := job("build", linuxMatrix)
	for _, row := range []struct {
		name, workflow, checkRun string
	}{
		{
			name:     "the matrix job build (linux) beside the matrix job build",
			workflow: "jobs:\n" + build + job("other", "    name: build (linux)\n    strategy:\n      matrix:\n        arch: [x64]\n"),
			checkRun: "build (linux) (x64)",
		},
		{
			name:     "a second matrix job named build",
			workflow: "jobs:\n" + build + job("other", "    name: build\n    strategy:\n      matrix:\n        arch: [x64]\n"),
			checkRun: "build (linux)",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			rig.Github.Workflows[apitest.SpecResultsCommit][apitest.SpecResultsWorkflowPath] = row.workflow
			rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(61, row.checkRun), apitest.PassOf(apitest.BuildCheck)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
		})
	}
	t.Run("the control: build is the one matrix job that can make the name", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewSpecResultsRig(t)
		rig.Github.Workflows[apitest.SpecResultsCommit][apitest.SpecResultsWorkflowPath] = "jobs:\n" + build + job("other", "    name: test\n    strategy:\n      matrix:\n        arch: [x64]\n")
		result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(61, "build (linux) (x64)"), apitest.PassOf(apitest.BuildCheck)))
		if p := result.Attestation.Predicate; p.Job != "build" || p.Leg != "linux) (x64" {
			t.Fatalf("the result is of job %q, leg %q; want the job build and the leg %q", p.Job, p.Leg, "linux) (x64")
		}
	})
}

func TestTheWorkflowFileReadIsTheOneTheJobRan(t *testing.T) {
	t.Parallel()
	rigOf := func(t *testing.T) *testserver.SpecResultsRig {
		rig := testserver.NewSpecResultsRig(t)
		rig.Github.Workflows[apitest.SpecResultsCommit][apitest.SpecResultsWorkflowPath] = "jobs:\n" + job("envoy-go", "")
		rig.Github.Workflows[specResultsWorkflowCommit] = map[string]string{apitest.SpecResultsWorkflowPath: "jobs:\n" + job("go-checks", "")}
		return rig
	}
	ranThere := func(answer *ciphertoken.Introspection) { answer.CI.JobWorkflowSHA = specResultsWorkflowCommit }
	t.Run("a job of the copy that ran", func(t *testing.T) {
		t.Parallel()
		rig := rigOf(t)
		result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(ranThere), apitest.PassOf(apitest.ProbeCheck)))
		if p := result.Attestation.Predicate; p.Job != "go-checks" || p.Leg != "" {
			t.Fatalf("the result is of job %q, leg %q; want the job go-checks and no leg", p.Job, p.Leg)
		}
		if asked, want := rig.WorkflowsAsked(), []string{specResultsWorkflowCommit + " " + apitest.SpecResultsWorkflowPath}; !slices.Equal(asked, want) {
			t.Fatalf("GitHub was asked for the workflow files %q, want %q, once", asked, want)
		}
	})
	t.Run("a job of the run's commit's copy alone", func(t *testing.T) {
		t.Parallel()
		rig := rigOf(t)
		rig.CI.Runs(apitest.SpecResultCheckRun(98, "envoy-go", apitest.SpecResultsCommit))
		token := rig.Token(func(answer *ciphertoken.Introspection) {
			ranThere(answer)
			answer.CI.CheckRunID = "98"
		})
		refusal := rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(otherJobsCheck)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
		if says := "no job with no matrix in " + apitest.SpecResultsWorkflowPath + " at " + specResultsWorkflowCommit + ` is named "envoy-go"`; !strings.Contains(refusal.Error, says) {
			t.Fatalf("the refusal %q does not say %q", refusal.Error, says)
		}
	})
}

func TestAJobOfACalledWorkflowWritesItsCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, checkRun, workflow, check, job, leg string
	}{
		{name: "a job", checkRun: "push / go-checks", check: apitest.ProbeCheck, job: "go-checks"},
		{name: "a job called by a leg of a matrix job", checkRun: "push (linux) / go-checks", check: apitest.ProbeCheck, job: "go-checks"},
		{name: `a job called by a job whose name holds " / "`, checkRun: "ci / push / go-checks", check: apitest.ProbeCheck, job: "go-checks"},
		{
			name:     "a leg of a matrix job",
			checkRun: "push / go-checks (1.25)",
			workflow: "jobs:\n" + job("go-checks", "    strategy:\n      matrix:\n        go: ['1.25']\n"),
			check:    apitest.ProbeCheck, job: "go-checks", leg: "1.25",
		},
		{name: `a leg whose matrix value holds " / "`, checkRun: "push / build (linux / arm64)", check: apitest.BuildCheck, job: "build", leg: "linux / arm64"},
		{name: `a leg whose matrix value holds " / ", of a job that was not called`, checkRun: "build (linux / arm64)", check: apitest.BuildCheck, job: "build", leg: "linux / arm64"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			if row.workflow != "" {
				rig.Github.Workflows[apitest.SpecResultsCommit][apitest.SpecResultsWorkflowPath] = row.workflow
			}
			result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(81, row.checkRun), apitest.PassOf(row.check)))
			if p := result.Attestation.Predicate; p.Job != row.job || p.Leg != row.leg {
				t.Fatalf("the result is of job %q, leg %q; want the job %q and the leg %q", p.Job, p.Leg, row.job, row.leg)
			}
		})
	}
}

func TestANameThatReadsAsTwoCheckRunsSaysNoJob(t *testing.T) {
	t.Parallel()
	plain := "jobs:\n" + job("go-checks", "")
	slashed := plain + job("other", "    name: a / go-checks\n")
	for _, row := range []struct {
		name, workflow, checkRun, check string
	}{
		{name: `a job named "a / go-checks"`, workflow: slashed, checkRun: "p / a / go-checks", check: apitest.ProbeCheck},
		{name: `a matrix job build, whose leg can hold " / "`, workflow: apitest.SpecResultsWorkflow, checkRun: "caller / build (x / m (q)", check: matrixCheck},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			rig.Github.Workflows[apitest.SpecResultsCommit][apitest.SpecResultsWorkflowPath] = row.workflow
			rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(91, row.checkRun), apitest.PassOf(row.check)), http.StatusConflict, "CHECK_NOT_THIS_JOBS")
		})
	}
	for _, row := range []struct{ name, workflow, checkRun, check, job, leg string }{
		{name: `the control: no job named "a / go-checks"`, workflow: plain, checkRun: "p / a / go-checks", check: apitest.ProbeCheck, job: "go-checks"},
		{name: `the control: a name with no " / "`, workflow: slashed, checkRun: "go-checks", check: apitest.ProbeCheck, job: "go-checks"},
		{name: "the control: no matrix job build", workflow: "jobs:\n" + job("m", linuxMatrix), checkRun: "caller / build (x / m (q)", check: matrixCheck, job: "m", leg: "q"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			rig.Github.Workflows[apitest.SpecResultsCommit][apitest.SpecResultsWorkflowPath] = row.workflow
			result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(91, row.checkRun), apitest.PassOf(row.check)))
			if p := result.Attestation.Predicate; p.Job != row.job || p.Leg != row.leg {
				t.Fatalf("the result is of job %q, leg %q; want the job %q and the leg %q", p.Job, p.Leg, row.job, row.leg)
			}
		})
	}
}

func TestACheckRunOfAnotherCommitIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	rig.CI.Runs(apitest.SpecResultCheckRun(98, "go-checks", specResultsOtherCommit))
	token := rig.Token(func(answer *ciphertoken.Introspection) { answer.CI.CheckRunID = "98" })
	rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, "CHECK_RUN_NOT_THE_RUNS")
}

func TestAForgedAccessTokenIsRefusedAtTheRoute(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, "a-token-the-broker-never-issued", apitest.PassOf(apitest.ProbeCheck)), http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
}

func TestOnlyAResultsTokenWritesTheRoute(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	named := apitest.LiveNamedToken(rig.Caller.Jkt)
	named.Projects = []string{apitest.SpecResultsProject}
	const session = "a-session-token-of-the-project"
	rig.Broker.Says(session, named)
	rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, session, apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, "RESULTS_SCOPE_REQUIRED")
	rig.RefusedWith(t, rig.AsPerson(t, http.MethodPost, testserver.SpecCheckResultsPath(apitest.SpecResultsProject), apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, "RESULTS_SCOPE_REQUIRED")

	routes := testserver.ServedRoutes(rig.Served)
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Method == http.MethodPost && route.Pattern == testserver.SpecCheckResultsPath("{key}")
	})
	if at < 0 {
		t.Fatalf("the server serves no POST %s", testserver.SpecCheckResultsPath("{key}"))
	}
	write := routes[at].Handler
	for name, caller := range map[string]core.ResolvedCallerForTest{
		"the shared token":     *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: core.ScopelessCredentialForTest}}),
		"no credential at all": *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "session", ID: "s-1"}}),
		"a credential that names a run and is no results token": *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Owner: new("alice@example.com"),
			Credential: &model.Credential{CI: &cipheroauth.Run{Repository: "example-org/example-repo", CheckRun: 1}}}}),
	} {
		request := apitest.BrokerRequest(t, http.MethodPost, testserver.SpecCheckResultsPath(apitest.SpecResultsProject), apitest.PassOf(apitest.ProbeCheck), "", "")
		request.SetPathValue("key", apitest.SpecResultsProject)
		request = request.WithContext(context.WithValue(request.Context(), core.AdmittedCallerKeyForTest{}, caller))
		response := httptest.NewRecorder()
		api.WithAPIVersionForTest(core.ApiV2ForTest, write)(response, request)
		rig.RefusedWith(t, response, http.StatusForbidden, "RESULTS_SCOPE_REQUIRED")
		t.Logf("the handler refused %s: %d %s", name, response.Code, strings.TrimSpace(response.Body.String()))
	}
}

func TestAProjectNotTheTokensIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("a public project", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewSpecResultsRig(t)
		rig.RefusedWith(t, rig.Post(t, "OTHER", rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, apicode.ProjectScope.Name())
	})
	t.Run("a public project whose default repository is the run's", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewSpecResultsRig(t)
		for _, set := range []struct{ project, repository string }{{apitest.SpecResultsProject, "example-org/another-repo"}, {"OTHER", apitest.SpecResultsRepository}} {
			if written := rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/"+set.project, map[string]any{"default_repository": set.repository}); written.Code != http.StatusOK {
				t.Fatalf("set %s's default repository to %s: status=%d body=%s", set.project, set.repository, written.Code, written.Body.String())
			}
		}
		rig.RefusedWith(t, rig.Post(t, "OTHER", rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, apicode.ProjectScope.Name())
	})
}

func TestARepositoryTheProjectDoesNotMapIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("another repository", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewSpecResultsRig(t)
		token := rig.Token(func(answer *ciphertoken.Introspection) {
			answer.CI.Repository = "example-org/another-repo"
			answer.CI.WorkflowRef = "example-org/another-repo/.github/workflows/ci-results.yaml@refs/heads/topic"
		})
		rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, "REPOSITORY_NOT_THE_PROJECTS")
	})
	t.Run("a project with no default repository", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewSpecResultsRig(t)
		if cleared := rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/"+apitest.SpecResultsProject, map[string]any{"default_repository": nil}); cleared.Code != http.StatusOK {
			t.Fatalf("clear %s's default repository: status=%d body=%s", apitest.SpecResultsProject, cleared.Code, cleared.Body.String())
		}
		rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, "REPOSITORY_NOT_THE_PROJECTS")
	})
	t.Run("the default repository of another project", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewSpecResultsRig(t)
		for _, set := range []struct{ project, repository string }{{apitest.SpecResultsProject, "example-org/another-repo"}, {"OTHER", apitest.SpecResultsRepository}} {
			if written := rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/"+set.project, map[string]any{"default_repository": set.repository}); written.Code != http.StatusOK {
				t.Fatalf("set %s's default repository to %s: status=%d body=%s", set.project, set.repository, written.Code, written.Body.String())
			}
		}
		rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, "REPOSITORY_NOT_THE_PROJECTS")
	})
}

func TestARepositorySpelledWithCapitalsIsTheProjectsRepository(t *testing.T) {
	t.Parallel()
	const repository = "Example-Org/Example-Repo"
	rig := testserver.NewSpecResultsRig(t)
	token := rig.Token(func(answer *ciphertoken.Introspection) {
		answer.Session = "ci-results:" + repository + "/.github/workflows/ci-results.yaml"
		answer.CI.Repository = repository
		answer.CI.WorkflowRef = repository + "/.github/workflows/ci-results.yaml@refs/heads/topic"
	})
	result := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(apitest.ProbeCheck)))
	if got := result.Attestation.Predicate.Run.Repository; got != repository {
		t.Fatalf("the result is stored under the repository %q, want %q as the run names it", got, repository)
	}
}

const (
	specFilesRead    = specresults.Dir + " of " + apitest.SpecResultsRepository + " at " + apitest.SpecResultsCommit
	workflowFileRead = apitest.SpecResultsWorkflowPath + " of " + apitest.SpecResultsRepository + " at " + apitest.SpecResultsCommit + ", the workflow file the job ran"
)

func TestGitHubUnreadableIsAServiceError(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		setUp  func(*apitest.SpecGitHub)
		status int
		code   string
		read   string
	}{
		{name: "the files, GitHub answering 502", setUp: func(g *apitest.SpecGitHub) { g.FilesStatus = http.StatusBadGateway }, status: http.StatusBadGateway, code: "GITHUB_UNREADABLE", read: specFilesRead},
		{name: "the workflow file, GitHub answering 500", setUp: func(g *apitest.SpecGitHub) { g.WorkflowStatus = http.StatusInternalServerError }, status: http.StatusBadGateway, code: "GITHUB_UNREADABLE", read: workflowFileRead},
		{name: "the workflow file, GitHub answering 404", setUp: func(g *apitest.SpecGitHub) { g.WorkflowStatus = http.StatusNotFound }, status: http.StatusConflict, code: "WORKFLOW_NOT_SHOWN"},
		{name: "the workflow file, GitHub answering 403", setUp: func(g *apitest.SpecGitHub) { g.WorkflowStatus = http.StatusForbidden }, status: http.StatusConflict, code: "WORKFLOW_NOT_SHOWN"},
		{name: "a workflow file the commit does not hold", setUp: func(g *apitest.SpecGitHub) { g.Workflows = nil }, status: http.StatusConflict, code: "WORKFLOW_NOT_SHOWN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			row.setUp(rig.Github)
			refusal := rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(61, "build (linux)"), apitest.PassOf(apitest.BuildCheck)), row.status, row.code)
			if row.read != "" && !strings.Contains(refusal.Error, "GitHub did not answer the read of "+row.read+",") {
				t.Errorf("the refusal reads %q, want it to name the read of %s", refusal.Error, row.read)
			}
		})
	}
}

func storedRow(t *testing.T, rig *testserver.SpecResultsRig, id string) string {
	t.Helper()
	var row string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select row_to_json(r)::text from spec_check_results r where id = $1`, id).Scan(&row); err != nil {
		t.Fatalf("read row %s: %v", id, err)
	}
	return row
}

func TestAResultIsAppendedAndNeverEdited(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	first := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)))
	before := storedRow(t, rig, first.ID)
	failed := apitest.PassOf(apitest.ProbeCheck)
	failed["verdict"] = "fail"
	second := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), failed))
	if second.ID == first.ID || second.Seq <= first.Seq {
		t.Fatalf("the second result is id %s seq %d beside the first's %s %d, want a new row after it", second.ID, second.Seq, first.ID, first.Seq)
	}
	if after := storedRow(t, rig, first.ID); after != before {
		t.Fatalf("the first row changed:\n%s\nto\n%s", before, after)
	}
	if held := rig.Stored(t); held != 2 {
		t.Fatalf("spec_check_results holds %d rows, want 2", held)
	}
	rig.Github.Mu.Lock()
	defer rig.Github.Mu.Unlock()
	workflow := []string{apitest.SpecResultsCommit + " " + apitest.SpecResultsWorkflowPath}
	if rig.Github.TreeReads != 1 || !slices.Equal(rig.Github.WorkflowsAsked, workflow) {
		t.Fatalf("GitHub was read %d times for the spec files and for the workflow files %q, want once and %q once",
			rig.Github.TreeReads, rig.Github.WorkflowsAsked, workflow)
	}
}

func TestTheReadIsInRecordOrderNewestFirst(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	var wrote []int64
	for range 3 {
		wrote = append(wrote, apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck))).Seq)
	}
	ctx := context.Background()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	workflow := ".github/workflows/ci-results.yaml"
	run := cipheroauth.Run{
		Repository: apitest.SpecResultsRepository, WorkflowRef: apitest.SpecResultsRepository + "/" + workflow + "@refs/heads/topic",
		Ref: "refs/heads/topic", SHA: apitest.SpecResultsCommit, JobWorkflowSHA: apitest.SpecResultsCommit, EventName: "push", RunnerEnvironment: "github-hosted",
		Workflow: workflow, ID: 7, Attempt: 1, CheckRun: apitest.SpecResultsCheckRun,
	}
	for range 2 {
		row := specresults.Row{
			Project: apitest.SpecResultsProject, Check: apitest.ProbeCheck, ProcedureDigest: specCheckDigest(t, apitest.ProbeCheck),
			Job: "go-checks", Run: run, Verdict: "pass",
			Recorder: model.SpecCheckRecorder{
				Session:   "ci-results:" + apitest.SpecResultsRepository + "/" + workflow,
				Principal: "workflow-results:" + apitest.SpecResultsRepository + "/" + workflow,
			},
		}
		stored, err := specresults.Insert(ctx, tx, row)
		if err != nil {
			t.Fatalf("insert in one transaction: %v", err)
		}
		wrote = append(wrote, stored.Seq)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	read := rig.Read(t, apitest.SpecResultsCommit, "")
	if len(read) != len(wrote) {
		t.Fatalf("the read answered %d rows, want %d", len(read), len(wrote))
	}
	for i, result := range read {
		if want := wrote[len(wrote)-1-i]; result.Seq != want {
			t.Fatalf("row %d of the read is seq %d, want %d: the rows newest first are %v", i, result.Seq, want, wrote)
		}
	}
}

func TestTheReadAnswersEachRecordedReadOfTheCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewSpecResultsRig(t)
	const pushWorkflow, code = ".github/workflows/ci-results-push.yaml", "CALLER_NOT_THE_SHAPE"
	words := func(run, attempt int64) string {
		return fmt.Sprintf("run %d attempt %d: ci-results-push.yaml holds 2 jobs, and the caller holds one job, ci-results", run, attempt)
	}
	readOf := func(project, repository, commit string, run, attempt int64) specresults.RunRead {
		return specresults.RunRead{
			RunKey:  specresults.RunKey{Repository: repository, RunID: run, Attempt: attempt},
			Project: project, WorkflowPath: pushWorkflow, Event: "push", HeadSHA: commit,
		}
	}
	committed := func(write func(tx pgx.Tx)) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error {
			write(tx)
			return nil
		}); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}

	workflow := ".github/workflows/ci-results.yaml"
	recorded := readOf(apitest.SpecResultsProject, apitest.SpecResultsRepository, apitest.SpecResultsCommit, 9, 1)
	row := specresults.Row{
		Project: apitest.SpecResultsProject, Check: apitest.ProbeCheck, ProcedureDigest: specCheckDigest(t, apitest.ProbeCheck), Job: "go-checks",
		Run: cipheroauth.Run{
			Repository: apitest.SpecResultsRepository, WorkflowRef: apitest.SpecResultsRepository + "/" + workflow + "@refs/heads/main",
			Ref: "refs/heads/main", SHA: apitest.SpecResultsCommit, JobWorkflowSHA: apitest.SpecResultsCommit, EventName: "push",
			RunnerEnvironment: "github-hosted", Workflow: workflow, ID: 9, Attempt: 1, CheckRun: 99,
		},
		Verdict: "pass", Test: model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
	}
	var written model.SpecCheckResult
	committed(func(tx pgx.Tx) {
		written = seedHistoricalSpecResult(t, ctx, tx, recorded, row)
	})
	refused := []specresults.RunRead{
		readOf(apitest.SpecResultsProject, apitest.SpecResultsRepository, apitest.SpecResultsCommit, 3, 1),
		readOf(apitest.SpecResultsProject, apitest.SpecResultsRepository, apitest.SpecResultsCommit, 8, 1),
		readOf(apitest.SpecResultsProject, "Example-Org/Example-Repo", apitest.SpecResultsCommit, 8, 2),
	}
	elsewhere := readOf(apitest.SpecResultsProject, apitest.SpecResultsRepository, specResultsOtherCommit, 6, 1)
	otherProjects := readOf("OTHER", apitest.SpecResultsRepository, apitest.SpecResultsCommit, 5, 1)
	committed(func(tx pgx.Tx) {
		for _, read := range append(slices.Clone(refused), elsewhere, otherProjects) {
			seedHistoricalRunRead(t, ctx, tx, read, "refused", code, words(read.RunID, read.Attempt), 0)
		}
	})

	setReadAt := func(read specresults.RunRead, at time.Time) {
		t.Helper()
		tag, err := rig.Database.Pool.Exec(ctx,
			`update spec_check_run_reads set read_at = $1 where repository = $2 and run_id = $3 and attempt = $4`,
			at, strings.ToLower(read.Repository), read.RunID, read.Attempt)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set read_at of %+v: rows=%d err=%v, want 1 row updated", read.RunKey, tag.RowsAffected(), err)
		}
	}
	recordedAt := time.Date(2026, 12, 3, 10, 0, 0, 500_000_000, time.UTC)
	refusedAt := time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC)
	elsewhereAt := time.Date(2026, 12, 3, 10, 10, 0, 0, time.UTC)
	otherProjectsAt := time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC)
	setReadAt(recorded, recordedAt)
	for _, read := range refused {
		setReadAt(read, refusedAt)
	}
	setReadAt(elsewhere, elsewhereAt)
	setReadAt(otherProjects, otherProjectsAt)

	entry := func(read specresults.RunRead, outcome, reasonCode, reason string, results int, at time.Time) apitest.WireRunRead {
		return apitest.WireRunRead{
			Repository: apitest.SpecResultsRepository, RunID: strconv.FormatInt(read.RunID, 10), Attempt: int(read.Attempt),
			WorkflowPath: pushWorkflow, Event: "push", Outcome: outcome, ReasonCode: reasonCode, Reason: reason, Results: results,
			ReadAt: at.UTC().Format(time.RFC3339Nano),
		}
	}
	refusal := func(read specresults.RunRead, at time.Time) apitest.WireRunRead {
		return entry(read, specresults.ReadRefused, code, words(read.RunID, read.Attempt), 0, at)
	}
	want := []apitest.WireRunRead{
		refusal(refused[2], refusedAt), refusal(refused[1], refusedAt), refusal(refused[0], refusedAt),
		entry(recorded, specresults.ReadRecorded, "", "", 1, recordedAt),
	}

	if reads := rig.ReadRunReads(t, apitest.SpecResultsProject, apitest.SpecResultsCommit); !slices.Equal(reads, want) {
		t.Fatalf("the run reads at the commit are\n%+v\nwant\n%+v", reads, want)
	}
	results := rig.Read(t, apitest.SpecResultsCommit, "")
	if len(results) != 1 || results[0].ID != written.ID || results[0].Seq != written.Seq ||
		results[0].Attestation.Predicate.Check != apitest.ProbeCheck {
		t.Fatalf("results at the commit is %+v, want the recorded read's one result %s", results, written.ID)
	}
	for _, check := range []struct {
		name    string
		results int
	}{{apitest.ProbeCheck, 1}, {otherJobsCheck, 0}} {
		if narrowed := rig.Read(t, apitest.SpecResultsCommit, check.name); len(narrowed) != check.results {
			t.Fatalf("?check=%s answers %d results, want %d", check.name, len(narrowed), check.results)
		}
	}

	if others := rig.ReadRunReads(t, apitest.SpecResultsProject, specResultsOtherCommit); !slices.Equal(others, []apitest.WireRunRead{refusal(elsewhere, elsewhereAt)}) {
		t.Fatalf("the run reads at the other commit are %+v, want its one read, run %d", others, elsewhere.RunID)
	}
	if others := rig.ReadRunReads(t, "OTHER", apitest.SpecResultsCommit); !slices.Equal(others, []apitest.WireRunRead{refusal(otherProjects, otherProjectsAt)}) {
		t.Fatalf("the run reads of OTHER at the commit are %+v, want its one read, run %d", others, otherProjects.RunID)
	}

	noReads, none := rig.ReadRunReads(t, apitest.SpecResultsProject, strings.Repeat("c", 40)), rig.Read(t, strings.Repeat("c", 40), "")
	if noReads == nil || len(noReads) != 0 || len(none) != 0 {
		t.Fatalf("a commit with no read answers the run reads %#v and %d results, want an empty list and none", noReads, len(none))
	}
}

func TestEveryAttemptAndLegIsKept(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	runs := []struct {
		id      int64
		name    string
		attempt string
		verdict string
	}{{21, "m (a)", "1", "fail"}, {22, "m (b)", "1", "pass"}, {23, "m (a)", "2", "pass"}}
	for _, run := range runs {
		rig.CI.Runs(apitest.SpecResultCheckRun(run.id, run.name, apitest.SpecResultsCommit))
		token := rig.Token(func(answer *ciphertoken.Introspection) {
			answer.CI.CheckRunID, answer.CI.RunAttempt = fmt.Sprint(run.id), run.attempt
		})
		body := apitest.PassOf(matrixCheck)
		body["verdict"] = run.verdict
		apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, token, body))
	}
	read := rig.Read(t, apitest.SpecResultsCommit, matrixCheck)
	type kept struct {
		job, leg, verdict string
		attempt           int
	}
	var got []kept
	for _, result := range read {
		p := result.Attestation.Predicate
		got = append(got, kept{p.Job, p.Leg, p.Verdict, p.Run.Attempt})
	}
	want := []kept{{"m", "a", "pass", 2}, {"m", "b", "pass", 1}, {"m", "a", "fail", 1}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the read answered %v, want %v newest first", got, want)
	}
	if asked := rig.WorkflowsAsked(); len(asked) != 1 {
		t.Fatalf("GitHub was asked for the workflow files %q, want one read for the commit", asked)
	}
}

func TestAKeyOfOneRunNeverAnswersAnotherRun(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	first := rig.Token(nil)
	other := rig.CheckRunNamed(11, "go-checks")
	keyed := func(token string) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, testserver.SpecCheckResultsPath(apitest.SpecResultsProject), token, apitest.PassOf(apitest.ProbeCheck))
		request.Header.Set(contracts.IdempotencyKeyHeader, "one-key")
		return rig.Serve(request)
	}
	written := keyed(first)
	if written.Code != http.StatusCreated || apitest.Replayed(written) {
		t.Fatalf("the first run's write: status=%d replayed=%v body=%s, want 201 written", written.Code, apitest.Replayed(written), written.Body.String())
	}
	if another := keyed(other); another.Code != http.StatusCreated || apitest.Replayed(another) {
		t.Fatalf("the other run's write under the same key: status=%d replayed=%v body=%s, want 201 of its own", another.Code, apitest.Replayed(another), another.Body.String())
	}
	if again := keyed(first); !apitest.Replayed(again) || again.Body.String() != written.Body.String() {
		t.Fatalf("the first run's repeat: replayed=%v body=%s, want the first answer %s", apitest.Replayed(again), again.Body.String(), written.Body.String())
	}
	if held := rig.Stored(t); held != 2 {
		t.Fatalf("spec_check_results holds %d rows, want one for each run", held)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnObservedTextPastTheBoundIsCutAndSaysSo(t *testing.T) {
	t.Parallel()
	const start, end, note = contracts.SpecCheckObservedStart, contracts.SpecCheckObservedEnd, contracts.SpecCheckObservedCutNote
	for _, row := range []struct {
		name, sent, kept string
	}{
		{"a text of the bound", strings.Repeat("é", contracts.SpecCheckObservedMax), strings.Repeat("é", contracts.SpecCheckObservedMax)},
		{"a text one past the bound", "s" + strings.Repeat("é", contracts.SpecCheckObservedMax-1) + "e",
			"s" + strings.Repeat("é", start-1) + note + strings.Repeat("é", end-1) + "e"},
		{"a text outside the basic plane", strings.Repeat("🙂", 2500), strings.Repeat("🙂", start) + note + strings.Repeat("🙂", end)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			body := apitest.PassOf(apitest.ProbeCheck)
			body["observed"] = row.sent
			observed := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), body)).Attestation.Predicate.Observed
			if observed != row.kept || utf8.RuneCountInString(observed) != contracts.SpecCheckObservedMax {
				t.Fatalf("observed holds %d runes, starting %q and ending %q; want %d, starting %q and ending %q",
					utf8.RuneCountInString(observed), observed[:min(len(observed), 60)], observed[max(0, len(observed)-160):],
					contracts.SpecCheckObservedMax, row.kept[:min(len(row.kept), 60)], row.kept[max(0, len(row.kept)-160):])
			}
		})
	}
}

func TestACouldNotRunResultIsStored(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	body := apitest.PassOf(apitest.ProbeCheck)
	body["verdict"] = "could_not_run"
	if verdict := apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), body)).Attestation.Predicate.Verdict; verdict != "could_not_run" {
		t.Fatalf("the stored verdict is %q, want could_not_run", verdict)
	}
}

func TestTheReadIsRefusedToAResultsToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	response := rig.Serve(rig.Caller.Presenting(t, http.MethodGet, testserver.SpecCheckResultsPath(apitest.SpecResultsProject)+"?commit="+apitest.SpecResultsCommit, rig.Token(nil), nil))
	if why := apitest.NotTheGatesRefusal(response, apicode.ResultsOnlyToken.Name(), ""); why != "" {
		t.Fatalf("the read %s, want 403 %s", why, apicode.ResultsOnlyToken.Name())
	}
}

// A result whose read of its spec files or its workflow file GitHub refuses or does not answer is
// refused in Dispatch's own words, and its one log line names the code the answer carries and the
// route, beside the error's fields; where GitHub's words reach the error, they reach neither the
// refusal nor the log.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAGitHubReadRefusalKeepsGitHubsWordsOutOfItsAnswerAndLog(t *testing.T) {
	logged := apitest.CaptureLog(t)
	const canary = "canary-spec-results-github-words"
	for _, row := range []struct {
		name    string
		setUp   func(*apitest.SpecGitHub)
		status  int
		code    string
		read    string
		reaches bool
	}{
		{name: "the files, GitHub answering 502", setUp: func(g *apitest.SpecGitHub) { g.FilesStatus = http.StatusBadGateway }, status: http.StatusBadGateway, code: "GITHUB_UNREADABLE", read: specFilesRead, reaches: true},
		{name: "the workflow file, GitHub answering 500", setUp: func(g *apitest.SpecGitHub) { g.WorkflowStatus = http.StatusInternalServerError }, status: http.StatusBadGateway, code: "GITHUB_UNREADABLE", read: workflowFileRead, reaches: true},
		{name: "the workflow file, GitHub answering 404", setUp: func(g *apitest.SpecGitHub) { g.WorkflowStatus = http.StatusNotFound }, status: http.StatusConflict, code: "WORKFLOW_NOT_SHOWN"},
		{name: "the files, GitHub refusing the App's token", setUp: func(g *apitest.SpecGitHub) {
			g.TokenAnswer = githubtest.ServeHTTPFixture(t, "refused-token-mint-401.txt", "Bad credentials", canary)
		}, status: http.StatusBadGateway, code: "GITHUB_UNREADABLE", read: specFilesRead, reaches: true},
		{name: "the files, GitHub answering a rate limit", setUp: func(g *apitest.SpecGitHub) {
			g.FilesAnswer = githubtest.ServeHTTPFixture(t, "refused-search-rate-limit-403.txt", "API rate limit exceeded", canary)
		}, status: http.StatusBadGateway, code: "GITHUB_UNREADABLE", read: specFilesRead, reaches: true},
		{name: "the files, GitHub answering 200 with an error", setUp: func(g *apitest.SpecGitHub) {
			g.FilesAnswer = githubtest.ServeHTTPFixture(t, "graphql-error-200.txt", "Could not resolve to a Repository", canary)
		}, status: http.StatusBadGateway, code: "GITHUB_UNREADABLE", read: specFilesRead, reaches: true},
		{name: "the files, GitHub answering 200 with plain text", setUp: func(g *apitest.SpecGitHub) {
			g.FilesAnswer = githubtest.ServeHTTPFixture(t, "plain-text-200.txt", "Anything added dilutes everything else", canary)
		}, status: http.StatusBadGateway, code: "GITHUB_UNREADABLE", read: specFilesRead, reaches: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{}, func(g *apitest.SpecGitHub) {
				g.TokenExpires = time.Now().UTC().Format(time.RFC3339)
			})
			rig.Github.GithubWords = " " + canary
			row.setUp(rig.Github)
			before := len(logged.String())
			response := rig.Post(t, apitest.SpecResultsProject, rig.CheckRunNamed(61, "build (linux)"), apitest.PassOf(apitest.BuildCheck))
			refusal := rig.RefusedWith(t, response, row.status, row.code)
			if row.read != "" && !strings.Contains(refusal.Error, "GitHub did not answer the read of "+row.read+",") {
				t.Errorf("the refusal reads %q, want it to name the read of %s", refusal.Error, row.read)
			}
			if row.reaches && strings.Contains(response.Body.String(), canary) {
				t.Errorf("the refusal holds GitHub's words: %s", response.Body.String())
			}
			var lines []string
			for _, line := range strings.Split(logged.String()[before:], "\n") {
				if strings.Contains(line, "a read that a result needs") {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 || !strings.Contains(lines[0], " code="+row.code+" ") || !strings.Contains(lines[0], ` read="`+row.read) ||
				!strings.Contains(lines[0], `operation="POST `+testserver.SpecCheckResultsPath("{key}")+`"`) {
				t.Errorf("want one read log line naming code=%s, the route and the read of %q, got %q", row.code, row.read, lines)
			}
		})
	}
	if logs := logged.String(); strings.Contains(logs, canary) {
		t.Errorf("the log holds GitHub's words:\n%s", logs)
	}
}
