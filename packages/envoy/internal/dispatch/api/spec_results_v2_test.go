// spec_results_v2_test.go holds POST and GET /api/v2/projects/{key}/spec-check-results, the
// successors of POST and GET /api/v1/projects/{key}/results, to R1 and R2 of
// dispatch://INFRA-6278/spec: the write stores what the /api/v1 write of the same run's result
// stores and answers {id, seq, commit, check, kind, attestation}, every refusal keeps its /api/v1
// status under a declared /api/v2 code but a GitHub read that did not answer, which is one
// condition and one code (502 GITHUB_UNREADABLE), and the read pages the commit's results newest
// first in the envelope.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// v2ResultAnswer is one result as /api/v2 answers it, read as a client reads it: Dispatch's id
// and record number, the commit and the check the result is of, its kind and the in-toto
// statement.
type v2ResultAnswer struct {
	ID          string                     `json:"id"`
	Seq         int64                      `json:"seq"`
	Commit      string                     `json:"commit"`
	Check       string                     `json:"check"`
	Kind        string                     `json:"kind"`
	Attestation model.SpecCheckAttestation `json:"attestation"`
}

// v2ResultsPage is the page GET /api/v2/projects/{key}/spec-check-results answers.
type v2ResultsPage struct {
	Items  []v2ResultAnswer `json:"items"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

// v2ResultsPath is the /api/v2 path of project's spec check results.
func v2ResultsPath(project string) string {
	return "/api/v2/projects/" + project + "/spec-check-results"
}

// postV2 writes body to project's /api/v2 results route under token.
func (r *specResultsRig) postV2(t *testing.T, project, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.serve(r.caller.presenting(t, http.MethodPost, v2ResultsPath(project), token, body))
}

// readV2 is what the /api/v2 read answers a person at query, which names the commit and anything
// else the request sends.
func (r *specResultsRig) readV2(t *testing.T, project, query string) *httptest.ResponseRecorder {
	t.Helper()
	return r.asPerson(t, http.MethodGet, v2ResultsPath(project)+"?"+query, nil)
}

// storedResultColumns is one row of spec_check_results as the writer left it, without the members
// no two writes of one run share: its id, its record number and when it was recorded.
type storedResultColumns struct {
	project, repository, check, commit, digest, job, leg string
	checkRun, run                                        int64
	attempt                                              int
	verdict, session                                     string
}

// storedResultColumnsOf reads the stored row id.
func storedResultColumnsOf(t *testing.T, rig *specResultsRig, id string) storedResultColumns {
	t.Helper()
	var row storedResultColumns
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select project_key, repository, check_id, commit_sha, procedure_digest, job, leg,
			check_run_id, run_id, attempt, verdict, session
		  from spec_check_results where id = $1`, id).Scan(
		&row.project, &row.repository, &row.check, &row.commit, &row.digest, &row.job, &row.leg,
		&row.checkRun, &row.run, &row.attempt, &row.verdict, &row.session,
	); err != nil {
		t.Fatalf("read the stored result %s: %v", id, err)
	}
	return row
}

// stored201V2 decodes a 201 answer of the /api/v2 write, failing the test on any other.
func stored201V2(t *testing.T, response *httptest.ResponseRecorder) v2ResultAnswer {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	return decodeBody[v2ResultAnswer](t, response)
}

// TestAV2ResultWriteStoresWhatTheV1WriteStores: the /api/v2 write of a run's result stores the row
// the /api/v1 write of that same run's result stores - every column but the row's own id, record
// number and recorded_at, and the same in-toto statement - and answers 201 with {id, seq, commit,
// check, kind, attestation}, the commit and the check beside what /api/v1 answers. A body member
// the route does not declare is ignored, as it is on every /api/v2 write (root R4), where /api/v1
// refuses it 400 RESULT_INPUT.
func TestAV2ResultWriteStoresWhatTheV1WriteStores(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	first := stored201(t, rig.post(t, specResultsProject, rig.token(nil), passOf(probeCheck)))

	body := passOf(probeCheck)
	body["zz_undeclared"] = "a member the route does not declare"
	second := stored201V2(t, rig.postV2(t, specResultsProject, rig.token(nil), body))

	if second.ID == "" || second.Seq <= first.Seq || second.Kind != model.SpecCheckResultKindRun {
		t.Fatalf("the /api/v2 write answered id %q, seq %d, kind %q, want a run after the /api/v1 row's seq %d",
			second.ID, second.Seq, second.Kind, first.Seq)
	}
	if second.Commit != specResultsCommit || second.Check != probeCheck {
		t.Fatalf("the /api/v2 write answered commit %q and check %q, want the stored %q and %q",
			second.Commit, second.Check, specResultsCommit, probeCheck)
	}
	wrote, wroteV1 := second.Attestation.Predicate, first.Attestation.Predicate
	// Each write records its own instant, so the two differ in recorded_at alone.
	if wrote.RecordedAt.IsZero() || wrote.RecordedAt.Before(wroteV1.RecordedAt) {
		t.Fatalf("the /api/v2 write recorded the result at %v, want an instant at or after the /api/v1 write's %v", wrote.RecordedAt, wroteV1.RecordedAt)
	}
	wrote.RecordedAt = wroteV1.RecordedAt
	if wrote != wroteV1 {
		t.Fatalf("the /api/v2 write stored the predicate\n%+v\nwant the /api/v1 write's\n%+v", wrote, wroteV1)
	}
	if second.Attestation.Type != first.Attestation.Type || second.Attestation.PredicateType != first.Attestation.PredicateType ||
		len(second.Attestation.Subject) != 1 || second.Attestation.Subject[0].Name != first.Attestation.Subject[0].Name ||
		second.Attestation.Subject[0].Digest["gitCommit"] != first.Attestation.Subject[0].Digest["gitCommit"] {
		t.Fatalf("the /api/v2 statement is %+v, want the /api/v1 statement's type and subject %+v", second.Attestation, first.Attestation)
	}
	if stored, storedV1 := storedResultColumnsOf(t, rig, second.ID), storedResultColumnsOf(t, rig, first.ID); stored != storedV1 {
		t.Fatalf("the /api/v2 write stored\n%+v\nwant the /api/v1 write's\n%+v", stored, storedV1)
	}
	if held := rig.stored(t); held != 2 {
		t.Fatalf("spec_check_results holds %d rows, want the two writes'", held)
	}
}

// TestAV2ResultWriteAnswersGitHubUnreadable: a read of GitHub that did not answer is one
// condition on /api/v2 (root R7), so the check run's, the spec files' and the workflow file's
// each answer 502 GITHUB_UNREADABLE, where /api/v1 answers 503 under a code of its own, and
// nothing is stored.
func TestAV2ResultWriteAnswersGitHubUnreadable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setUp func(*specGitHub)
		v1    string
	}{
		{"the check run", func(g *specGitHub) { g.checkRunStatus = http.StatusBadGateway }, "CHECK_RUN_UNREADABLE"},
		{"the spec files", func(g *specGitHub) { g.filesStatus = http.StatusBadGateway }, "FILES_UNREADABLE"},
		{"the workflow file", func(g *specGitHub) { g.workflowStatus = http.StatusInternalServerError }, "WORKFLOW_UNREADABLE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			row.setUp(rig.github)
			// The build check run is a leg of a matrix job, so the write reads the workflow file.
			refused := rig.postV2(t, specResultsProject, rig.checkRunNamed(61, "build (linux)"), passOf(buildCheck))
			refusal := decodeBody[refusalAnswer](t, refused)
			if refused.Code != http.StatusBadGateway || refusal.Code != apicode.GitHubUnreadable.Name() {
				t.Fatalf("status=%d body=%s, want 502 %s", refused.Code, refused.Body.String(), apicode.GitHubUnreadable.Name())
			}
			if held := rig.stored(t); held != 0 {
				t.Fatalf("the refused write left %d results, want none", held)
			}
			if strings.Contains(refusal.Error, row.v1) {
				t.Fatalf("the refusal %q names %s, the code only /api/v1 answers", refusal.Error, row.v1)
			}
		})
	}
}

// TestEachV2ResultWriteRefusalKeepsItsV1Status: every refusal of the write but a GitHub read that
// did not answer keeps the status its /api/v1 row answers, under a code /api/v2 declares. Each row
// is sent to both versions, on a rig of its own, and the two statuses must match; the rows
// /api/v1 has no counterpart for - a project that does not exist, which /api/v1 never reads
// before it refuses a credential that is no results token - name no /api/v1 code.
func TestEachV2ResultWriteRefusalKeepsItsV1Status(t *testing.T) {
	t.Parallel()
	brokenSpecFile := func(t *testing.T, rig *specResultsRig) {
		t.Helper()
		files := map[string]string{}
		for name, content := range specResultsFiles {
			files[name] = content
		}
		files["broken.yaml"] = "---\ntype: requirement\nid: broken\nkind: behavior\ntext:\n  - No check serves this statement.\n"
		rig.github.files[specResultsCommit] = files
	}
	for _, row := range []struct {
		name    string
		setUp   func(t *testing.T, rig *specResultsRig)
		project string
		body    map[string]any
		// person sends the row as a signed-in person rather than as the run's results token.
		person bool
		status int
		code   apicode.Code
		// v1 is false for a row /api/v1 answers otherwise, which its own test holds.
		v1 bool
	}{
		{name: "a credential that is no results token", person: true, status: http.StatusForbidden, code: apicode.ResultsScopeRequired, v1: true},
		{name: "another project's path", project: "OTHER", status: http.StatusForbidden, code: apicode.ProjectScope, v1: true},
		{name: "a commit that is no commit", body: map[string]any{"commit": "nope", "check": probeCheck, "verdict": "pass"},
			status: http.StatusBadRequest, code: apicode.ResultInput, v1: true},
		{name: "a blank check", body: map[string]any{"commit": specResultsCommit, "check": "  ", "verdict": "pass"},
			status: http.StatusBadRequest, code: apicode.ResultInput, v1: true},
		{name: "a verdict that is no verdict", body: map[string]any{"commit": specResultsCommit, "check": probeCheck, "verdict": "maybe"},
			status: http.StatusBadRequest, code: apicode.ResultInput, v1: true},
		{name: "a commit that is not the run's", body: map[string]any{"commit": specResultsOtherCommit, "check": probeCheck, "verdict": "pass"},
			status: http.StatusForbidden, code: apicode.CommitNotTheRuns, v1: true},
		{name: "a run of another repository", setUp: func(t *testing.T, rig *specResultsRig) {
			t.Helper()
			if cleared := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+specResultsProject+"/default-repository",
				map[string]any{"repo": "example-org/another-repo"}); cleared.Code != http.StatusOK {
				t.Fatalf("set another default repository: %d %s", cleared.Code, cleared.Body.String())
			}
		}, status: http.StatusForbidden, code: apicode.RepositoryNotTheProjects, v1: true},
		{name: "a check run GitHub names for another commit", setUp: func(_ *testing.T, rig *specResultsRig) {
			rig.github.checkRuns[specResultsCheckRun] = specCheckRunAnswer{name: "go-checks", headSHA: specResultsOtherCommit}
		}, status: http.StatusForbidden, code: apicode.CheckRunNotTheRuns, v1: true},
		{name: "a check run GitHub does not show", setUp: func(_ *testing.T, rig *specResultsRig) {
			rig.github.checkRunStatus = http.StatusNotFound
		}, status: http.StatusForbidden, code: apicode.CheckRunNotShown, v1: true},
		{name: "spec files the graph logic refuses", setUp: brokenSpecFile, status: http.StatusConflict, code: apicode.SpecFilesRefused, v1: true},
		{name: "a check the spec files do not hold", body: map[string]any{"commit": specResultsCommit, "check": "no-such-check", "verdict": "pass"},
			status: http.StatusConflict, code: apicode.CheckNotInFiles, v1: true},
		{name: "a check of another job", body: map[string]any{"commit": specResultsCommit, "check": otherJobsCheck, "verdict": "pass"},
			status: http.StatusConflict, code: apicode.CheckNotThisJobs, v1: true},
		{name: "a workflow file GitHub does not show", setUp: func(_ *testing.T, rig *specResultsRig) {
			rig.github.workflowStatus = http.StatusNotFound
		}, status: http.StatusConflict, code: apicode.WorkflowNotShown, v1: true},
		{name: "a project that does not exist", project: "NOPE", person: true, status: http.StatusNotFound, code: apicode.ProjectNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSpecResultsRig(t)
			if row.setUp != nil {
				row.setUp(t, rig)
			}
			project := cmpOr(row.project, specResultsProject)
			body := any(row.body)
			if row.body == nil {
				body = passOf(probeCheck)
			}
			send := func(path string) *httptest.ResponseRecorder {
				if row.person {
					return rig.asPerson(t, http.MethodPost, path, body)
				}
				return rig.serve(rig.caller.presenting(t, http.MethodPost, path, rig.token(nil), body))
			}
			v2 := send(v2ResultsPath(project))
			refusal := decodeBody[refusalAnswer](t, v2)
			if v2.Code != row.status || refusal.Code != row.code.Name() {
				t.Fatalf("/api/v2 answered %d %s, want %d %s", v2.Code, v2.Body.String(), row.status, row.code.Name())
			}
			if !declaredV2Refusal(t, row.code) {
				t.Fatalf("%s is no declared refusal of POST /api/v2/projects/{key}/spec-check-results", row.code.Name())
			}
			if held := rig.stored(t); held != 0 {
				t.Fatalf("the refused write left %d results, want none", held)
			}
			if !row.v1 {
				return
			}
			v1 := send("/api/v1/projects/" + project + "/results")
			if v1Refusal := decodeBody[refusalAnswer](t, v1); v1.Code != row.status || v1Refusal.Code != row.code.V1Name() {
				t.Fatalf("/api/v1 answered %d %s, want %d %s, the status /api/v2 answers", v1.Code, v1.Body.String(), row.status, row.code.V1Name())
			}
		})
	}
}

// declaredV2Refusal reports whether the /api/v2 write declares code: among the refusals its row
// states, or among the codes the layers in front of it answer, which the document lists for the
// operation (openAPIOperationCodes).
func declaredV2Refusal(t *testing.T, code apicode.Code) bool {
	t.Helper()
	for _, route := range servedAt(apiV2, (&server{}).routes()) {
		if route.Method != http.MethodPost || route.Pattern != "/api/v2/projects/{key}/spec-check-results" {
			continue
		}
		_, declared := openAPIOperationCodes(route)[code.Name()]
		return declared
	}
	t.Fatal("the table mounts no POST /api/v2/projects/{key}/spec-check-results")
	return false
}

// TestTheV2ResultsReadPagesNewestFirst: the read answers the commit's results newest first by
// Dispatch's record number, in the envelope, within the limit the request names (1 to 200, 50 by
// default), and keeps the results of ?check= alone where it names one.
func TestTheV2ResultsReadPagesNewestFirst(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	first := stored201V2(t, rig.postV2(t, specResultsProject, rig.token(nil), passOf(probeCheck)))
	rig.github.checkRuns[31] = specCheckRunAnswer{name: "foo (bar)", headSHA: specResultsCommit}
	other := rig.token(func(answer *ciphertoken.Introspection) { answer.CI.CheckRunID = "31" })
	second := stored201V2(t, rig.postV2(t, specResultsProject, other, passOf(parenthesizedCheck)))

	page := decodeBody[v2ResultsPage](t, mustRead(t, rig, "commit="+specResultsCommit))
	if page.Total != 2 || len(page.Items) != 2 || page.Limit != defaultListLimit || page.Offset != 0 {
		t.Fatalf("the read answered %+v, want both rows at limit %d from 0", page, defaultListLimit)
	}
	if page.Items[0].ID != second.ID || page.Items[1].ID != first.ID {
		t.Fatalf("the read answered the rows %s then %s, want the newest first: %s then %s",
			page.Items[0].ID, page.Items[1].ID, second.ID, first.ID)
	}
	if page.Items[0].Commit != specResultsCommit || page.Items[0].Check != parenthesizedCheck {
		t.Fatalf("the newest row reads commit %q check %q, want %q and %q",
			page.Items[0].Commit, page.Items[0].Check, specResultsCommit, parenthesizedCheck)
	}

	one := decodeBody[v2ResultsPage](t, mustRead(t, rig, "commit="+specResultsCommit+"&limit=1"))
	if one.Total != 2 || len(one.Items) != 1 || one.Items[0].ID != second.ID || one.Limit != 1 {
		t.Fatalf("at limit 1 the read answered %+v, want the newest row of two", one)
	}
	next := decodeBody[v2ResultsPage](t, mustRead(t, rig, "commit="+specResultsCommit+"&limit=1&offset=1"))
	if next.Total != 2 || len(next.Items) != 1 || next.Items[0].ID != first.ID || next.Offset != 1 {
		t.Fatalf("at limit 1 from 1 the read answered %+v, want the older row", next)
	}
	filtered := decodeBody[v2ResultsPage](t, mustRead(t, rig, "commit="+specResultsCommit+"&check="+probeCheck))
	if filtered.Total != 1 || len(filtered.Items) != 1 || filtered.Items[0].ID != first.ID {
		t.Fatalf("?check=%s answered %+v, want the one row of that check", probeCheck, filtered)
	}
	if most := rig.readV2(t, specResultsProject, "commit="+specResultsCommit+"&limit=200"); most.Code != http.StatusOK {
		t.Fatalf("at limit 200 the read answered %d %s, want 200", most.Code, most.Body.String())
	}
	past := rig.readV2(t, specResultsProject, "commit="+specResultsCommit+"&limit=201")
	if refusal := decodeBody[refusalAnswer](t, past); past.Code != http.StatusBadRequest || refusal.Code != apicode.InvalidLimit.Name() {
		t.Fatalf("at limit 201 the read answered %d %s, want 400 %s", past.Code, past.Body.String(), apicode.InvalidLimit.Name())
	}
}

// mustRead is the /api/v2 read at query, which must answer 200.
func mustRead(t *testing.T, rig *specResultsRig, query string) *httptest.ResponseRecorder {
	t.Helper()
	response := rig.readV2(t, specResultsProject, query)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s?%s answered %d %s, want 200", v2ResultsPath(specResultsProject), query, response.Code, response.Body.String())
	}
	return response
}

// TestTheV2ResultsReadRefusesABadCommitAndAMissingProject: the read is of one commit, named as 40
// lowercase hex characters, and of a project that exists.
func TestTheV2ResultsReadRefusesABadCommitAndAMissingProject(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	for _, row := range []struct{ name, query string }{
		{"no commit at all", ""},
		{"a commit of 39 characters", "commit=" + specResultsCommit[:39]},
		{"a commit in capitals", "commit=" + strings.ToUpper(specResultsCommit)},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.readV2(t, specResultsProject, row.query)
			if refusal := decodeBody[refusalAnswer](t, response); response.Code != http.StatusBadRequest || refusal.Code != apicode.InvalidQuery.Name() {
				t.Fatalf("answered %d %s, want 400 %s", response.Code, response.Body.String(), apicode.InvalidQuery.Name())
			}
		})
	}
	missing := rig.readV2(t, "NOPE", "commit="+specResultsCommit)
	if refusal := decodeBody[refusalAnswer](t, missing); missing.Code != http.StatusNotFound || refusal.Code != apicode.ProjectNotFound.Name() {
		t.Fatalf("a project that does not exist answered %d %s, want 404 %s",
			missing.Code, missing.Body.String(), apicode.ProjectNotFound.Name())
	}
}

// TestAReadOnlyTokenReadsTheV2Results: the read is a read of the read class, so a read-only token
// is served it, as it is served every read /api/v2 classes as one.
func TestAReadOnlyTokenReadsTheV2Results(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	written := stored201V2(t, rig.postV2(t, specResultsProject, rig.token(nil), passOf(probeCheck)))
	reader := newBrokerCaller(t)
	const token = "a-read-only-token-of-the-read-entry"
	rig.broker.Says(token, readOnlyToken(reader.jkt))

	path := fmt.Sprintf("%s?commit=%s", v2ResultsPath(specResultsProject), specResultsCommit)
	response := rig.serve(reader.presenting(t, http.MethodGet, path, token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("a read-only token's read answered %d %s, want 200", response.Code, response.Body.String())
	}
	if page := decodeBody[v2ResultsPage](t, response); page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != written.ID {
		t.Fatalf("a read-only token read %+v, want the one stored row %s", page, written.ID)
	}
}
