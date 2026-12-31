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
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

const (
	v2ResultsList  = "spec-check-results"
	v2RunReadsList = "spec-check-run-reads"
)

func v2SpecPath(project, list string) string { return "/api/v2/projects/" + project + "/" + list }

func postV2Result(t *testing.T, rig *testserver.SpecResultsRig, project, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(rig.Caller.Presenting(t, http.MethodPost, v2SpecPath(project, v2ResultsList), token, body))
}

type v1SpecLists struct {
	Results  []json.RawMessage `json:"results"`
	RunReads []json.RawMessage `json:"run_reads"`
}

func readV1SpecLists(t *testing.T, rig *testserver.SpecResultsRig, project, query string) v1SpecLists {
	t.Helper()
	path := "/api/v1/projects/" + project + "/results?" + query
	response := rig.AsPerson(t, http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[v1SpecLists](t, response)
}

func requireV2Pages(t *testing.T, rig *testserver.SpecResultsRig, project, list, query string, want []json.RawMessage) {
	t.Helper()
	read := func(paging string) core.Page[json.RawMessage] {
		t.Helper()
		path := v2SpecPath(project, list) + "?" + query + paging
		response := rig.AsPerson(t, http.MethodGet, path, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[core.Page[json.RawMessage]](t, response)
		if page.Total != len(want) {
			t.Fatalf("GET %s: total %d, want %d", path, page.Total, len(want))
		}
		return page
	}
	texts := func(items []json.RawMessage) []string {
		all := make([]string, len(items))
		for index, item := range items {
			all[index] = string(item)
		}
		return all
	}
	whole := read("")
	if whole.Limit != 50 || whole.Offset != 0 || !slices.Equal(texts(whole.Items), texts(want)) {
		t.Fatalf("%s?%s answers limit %d, offset %d and\n%s\nwant limit 50, offset 0 and what /api/v1 answers\n%s",
			list, query, whole.Limit, whole.Offset, whole.Items, want)
	}
	const limit = 2
	for offset := 0; offset <= len(want); offset += limit {
		page := read(fmt.Sprintf("&limit=%d&offset=%d", limit, offset))
		part := want[offset:min(offset+limit, len(want))]
		if page.Limit != limit || page.Offset != offset || !slices.Equal(texts(page.Items), texts(part)) {
			t.Fatalf("%s?%s at limit %d from %d answers limit %d, offset %d and\n%s\nwant\n%s",
				list, query, limit, offset, page.Limit, page.Offset, page.Items, part)
		}
	}
}

func specRowOf(t *testing.T, project, check, commit string) specresults.Row {
	t.Helper()
	workflow := ".github/workflows/ci-results.yaml"
	return specresults.Row{
		Project: project, Check: check, ProcedureDigest: specCheckDigest(t, check), Job: "go-checks", Verdict: "pass",
		Run: oauthwire.Run{
			Repository: apitest.SpecResultsRepository, WorkflowRef: apitest.SpecResultsRepository + "/" + workflow + "@refs/heads/main",
			Ref: "refs/heads/main", SHA: commit, JobWorkflowSHA: commit, EventName: "push", RunnerEnvironment: "github-hosted",
			Workflow: workflow, ID: 9, Attempt: 1, CheckRun: 99,
		},
		Test:     model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
		Recorder: model.SpecCheckRecorder{Session: "ci-results:" + apitest.SpecResultsRepository + "/" + workflow, Principal: "workflow-results:" + apitest.SpecResultsRepository + "/" + workflow},
	}
}

func seedSpecRows(t *testing.T, rig *testserver.SpecResultsRig, seed func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error { return seed(ctx, tx) }); err != nil {
		t.Fatalf("seed the project's rows: %v", err)
	}
}

func TestAV2ResultWriteStoresWhatTheV1WriteStores(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)))
	body := apitest.PassOf(apitest.ProbeCheck)
	body["zz_undeclared"] = "a member the route does not declare"
	written := postV2Result(t, rig, apitest.SpecResultsProject, rig.Token(nil), body)
	answered := apitest.Stored201(t, written)

	stored := readV1SpecLists(t, rig, apitest.SpecResultsProject, "commit="+apitest.SpecResultsCommit).Results
	if len(stored) != 2 {
		t.Fatalf("the commit has %d results, want the two writes'", len(stored))
	}
	facts := make([]model.SpecCheckResult, len(stored))
	for index, result := range stored {
		if err := json.Unmarshal(result, &facts[index]); err != nil {
			t.Fatalf("decode the stored result %s: %v", result, err)
		}
		if facts[index].ID == "" || facts[index].Seq == 0 || facts[index].Attestation.Predicate.RecordedAt.IsZero() {
			t.Fatalf("the stored result %s lacks its id, seq or recorded_at", result)
		}
	}
	if !reflect.DeepEqual(answered, facts[0]) {
		t.Errorf("the /api/v2 write answered\n%+v\nand /api/v1 reads it as\n%+v", answered, facts[0])
	}
	for index := range facts {
		facts[index].ID, facts[index].Seq, facts[index].Attestation.Predicate.RecordedAt = "", 0, time.Time{}
	}
	if !reflect.DeepEqual(facts[0], facts[1]) {
		t.Errorf("the /api/v2 write stored\n%+v\nwant what the /api/v1 write of the same run stored\n%+v", facts[0], facts[1])
	}
}

func TestAV2ResultWriteIsRefusedAsTheV1WriteIs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		setUp   func(t *testing.T, rig *testserver.SpecResultsRig)
		project string
		body    map[string]any
		person  bool
		status  int
		code    apicode.Code
	}{
		{name: "a credential that is no results token", person: true, status: http.StatusForbidden, code: apicode.ResultsScopeRequired},
		{name: "another project's path", project: "OTHER", status: http.StatusForbidden, code: apicode.ProjectScope},
		{name: "a project that does not exist, by the token", project: "NOPE", status: http.StatusForbidden, code: apicode.ProjectScope},
		{
			name: "a commit that is no commit", body: map[string]any{"commit": "nope", "check": apitest.ProbeCheck, "verdict": "pass"},
			status: http.StatusBadRequest, code: apicode.ResultInput,
		},
		{name: "a body with no member", body: map[string]any{}, status: http.StatusBadRequest, code: apicode.ResultInput},
		{
			name: "a blank check", body: map[string]any{"commit": apitest.SpecResultsCommit, "check": "  ", "verdict": "pass"},
			status: http.StatusBadRequest, code: apicode.ResultInput,
		},
		{
			name: "a verdict that is no verdict", body: map[string]any{"commit": apitest.SpecResultsCommit, "check": apitest.ProbeCheck, "verdict": "maybe"},
			status: http.StatusBadRequest, code: apicode.ResultInput,
		},
		{
			name: "a commit that is not the run's", body: map[string]any{"commit": specResultsOtherCommit, "check": apitest.ProbeCheck, "verdict": "pass"},
			status: http.StatusForbidden, code: apicode.CommitNotTheRuns,
		},
		{name: "a run of another repository", setUp: func(t *testing.T, rig *testserver.SpecResultsRig) {
			t.Helper()
			if set := rig.AsPerson(t, http.MethodPut, "/api/v1/projects/"+apitest.SpecResultsProject+"/default-repository",
				map[string]any{"repo": "example-org/another-repo"}); set.Code != http.StatusOK {
				t.Fatalf("set another default repository: status=%d body=%s", set.Code, set.Body.String())
			}
		}, status: http.StatusForbidden, code: apicode.RepositoryNotTheProjects},
		{name: "a check run of another commit", setUp: func(_ *testing.T, rig *testserver.SpecResultsRig) {
			rig.Github.CheckRuns[apitest.SpecResultsCheckRun] = apitest.SpecCheckRunAnswer{Name: "go-checks", HeadSHA: specResultsOtherCommit}
		}, status: http.StatusForbidden, code: apicode.CheckRunNotTheRuns},
		{name: "a check run GitHub does not show", setUp: func(_ *testing.T, rig *testserver.SpecResultsRig) {
			rig.Github.CheckRunStatus = http.StatusNotFound
		}, status: http.StatusForbidden, code: apicode.CheckRunNotShown},
		{name: "spec files the graph logic refuses", setUp: func(_ *testing.T, rig *testserver.SpecResultsRig) {
			files := maps.Clone(apitest.SpecResultsFiles)
			files["broken.yaml"] = "---\ntype: requirement\nid: broken\nkind: behavior\ntext:\n  - No check serves this statement.\n"
			rig.Github.Files[apitest.SpecResultsCommit] = files
		}, status: http.StatusConflict, code: apicode.SpecFilesRefused},
		{
			name: "a check the spec files do not hold", body: map[string]any{"commit": apitest.SpecResultsCommit, "check": "no-such-check", "verdict": "pass"},
			status: http.StatusConflict, code: apicode.CheckNotInFiles,
		},
		{
			name: "a check of another job", body: map[string]any{"commit": apitest.SpecResultsCommit, "check": otherJobsCheck, "verdict": "pass"},
			status: http.StatusConflict, code: apicode.CheckNotThisJobs,
		},
		{name: "a workflow file GitHub does not show", setUp: func(_ *testing.T, rig *testserver.SpecResultsRig) {
			rig.Github.WorkflowStatus = http.StatusNotFound
		}, status: http.StatusConflict, code: apicode.WorkflowNotShown},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			if row.setUp != nil {
				row.setUp(t, rig)
			}
			project := row.project
			if project == "" {
				project = apitest.SpecResultsProject
			}
			var body any = row.body
			if row.body == nil {
				body = apitest.PassOf(apitest.ProbeCheck)
			}
			for path, code := range map[string]string{
				"/api/v1/projects/" + project + "/results": row.code.V1Name(),
				v2SpecPath(project, v2ResultsList):         row.code.Name(),
			} {
				if row.person {
					rig.RefusedWith(t, rig.AsPerson(t, http.MethodPost, path, body), row.status, code)
				} else {
					rig.RefusedWith(t, rig.Serve(rig.Caller.Presenting(t, http.MethodPost, path, rig.Token(nil), body)), row.status, code)
				}
			}
		})
	}
}

func TestAV2ResultWriteAnswersOneCodeForAGitHubReadThatFailed(t *testing.T) {
	t.Parallel()
	for name, setUp := range map[string]func(*apitest.SpecGitHub){
		"the check run":     func(g *apitest.SpecGitHub) { g.CheckRunStatus = http.StatusBadGateway },
		"the spec files":    func(g *apitest.SpecGitHub) { g.FilesStatus = http.StatusBadGateway },
		"the workflow file": func(g *apitest.SpecGitHub) { g.WorkflowStatus = http.StatusInternalServerError },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewSpecResultsRig(t)
			setUp(rig.Github)
			refused := postV2Result(t, rig, apitest.SpecResultsProject, rig.CheckRunNamed(61, "build (linux)"), apitest.PassOf(apitest.BuildCheck))
			rig.RefusedWith(t, refused, http.StatusBadGateway, apicode.GitHubUnreadable.Name())
		})
	}
}

func TestAResultsTokenCallsTheV2ResultWriteAndNeitherV2Read(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	named := apitest.LiveNamedToken(rig.Caller.Jkt)
	named.Projects = []string{apitest.SpecResultsProject}
	const session = "a-session-token-of-the-project"
	rig.Broker.Says(session, named)
	rig.RefusedWith(t, postV2Result(t, rig, apitest.SpecResultsProject, session, apitest.PassOf(apitest.ProbeCheck)),
		http.StatusForbidden, apicode.ResultsScopeRequired.Name())
	for _, list := range []string{v2ResultsList, v2RunReadsList} {
		path := v2SpecPath(apitest.SpecResultsProject, list) + "?commit=" + apitest.SpecResultsCommit
		response := rig.Serve(rig.Caller.Presenting(t, http.MethodGet, path, rig.Token(nil), nil))
		if why := apitest.NotTheGatesRefusal(response, apicode.ResultsOnlyToken.Name(), ""); why != "" {
			t.Errorf("GET %s %s, want 403 %s", path, why, apicode.ResultsOnlyToken.Name())
		}
	}
	apitest.Stored201(t, postV2Result(t, rig, apitest.SpecResultsProject, rig.Token(nil), apitest.PassOf(apitest.ProbeCheck)))
}

func TestTheV2ResultsAreTheV1ResultsPageByPage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	seedSpecRows(t, rig, func(ctx context.Context, tx pgx.Tx) error {
		for _, seed := range []struct{ project, check, commit string }{
			{apitest.SpecResultsProject, apitest.ProbeCheck, apitest.SpecResultsCommit},
			{apitest.SpecResultsProject, otherJobsCheck, apitest.SpecResultsCommit},
			{apitest.SpecResultsProject, apitest.ProbeCheck, apitest.SpecResultsCommit},
			{apitest.SpecResultsProject, apitest.ProbeCheck, specResultsOtherCommit},
			{"OTHER", apitest.ProbeCheck, apitest.SpecResultsCommit},
			{apitest.SpecResultsProject, apitest.ProbeCheck, apitest.SpecResultsCommit},
			{apitest.SpecResultsProject, otherJobsCheck, apitest.SpecResultsCommit},
		} {
			if _, err := specresults.Insert(ctx, tx, specRowOf(t, seed.project, seed.check, seed.commit)); err != nil {
				return err
			}
		}
		return nil
	})
	for _, read := range []struct {
		project, query string
		results        int
	}{
		{apitest.SpecResultsProject, "commit=" + apitest.SpecResultsCommit, 5},
		{apitest.SpecResultsProject, "commit=" + apitest.SpecResultsCommit + "&check=" + apitest.ProbeCheck, 3},
		{apitest.SpecResultsProject, "commit=" + specResultsOtherCommit, 1},
		{"OTHER", "commit=" + apitest.SpecResultsCommit, 1},
		{apitest.SpecResultsProject, "commit=" + strings.Repeat("c", 64), 0},
	} {
		want := readV1SpecLists(t, rig, read.project, read.query).Results
		if len(want) != read.results {
			t.Fatalf("/api/v1 answers %d results of %s at ?%s, want %d", len(want), read.project, read.query, read.results)
		}
		requireV2Pages(t, rig, read.project, v2ResultsList, read.query, want)
	}
}

func TestTheV2RunReadsAreTheV1RunReadsPageByPage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	early, late := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC)
	seedSpecRows(t, rig, func(ctx context.Context, tx pgx.Tx) error {
		for _, seed := range []struct {
			project, repository, commit string
			run, attempt                int64
			at                          time.Time
			row                         *specresults.Row
		}{
			{project: apitest.SpecResultsProject, repository: apitest.SpecResultsRepository, commit: apitest.SpecResultsCommit, run: 9, attempt: 1, at: early,
				row: new(specRowOf(t, apitest.SpecResultsProject, apitest.ProbeCheck, apitest.SpecResultsCommit))},
			{project: apitest.SpecResultsProject, repository: apitest.SpecResultsRepository, commit: apitest.SpecResultsCommit, run: 3, attempt: 1, at: late},
			{project: apitest.SpecResultsProject, repository: apitest.SpecResultsRepository, commit: apitest.SpecResultsCommit, run: 8, attempt: 1, at: late},
			{project: apitest.SpecResultsProject, repository: apitest.SpecResultsRepository, commit: apitest.SpecResultsCommit, run: 8, attempt: 2, at: late},
			{project: apitest.SpecResultsProject, repository: "example-org/another-repo", commit: apitest.SpecResultsCommit, run: 8, attempt: 2, at: late},
			{project: apitest.SpecResultsProject, repository: apitest.SpecResultsRepository, commit: specResultsOtherCommit, run: 6, attempt: 1, at: late},
			{project: "OTHER", repository: apitest.SpecResultsRepository, commit: apitest.SpecResultsCommit, run: 5, attempt: 1, at: late},
		} {
			read := specresults.RunRead{
				RunKey:  specresults.RunKey{Repository: seed.repository, RunID: seed.run, Attempt: seed.attempt},
				Project: seed.project, WorkflowPath: ".github/workflows/ci-results-push.yaml", Event: "push", HeadSHA: seed.commit,
			}
			var err error
			if seed.row != nil {
				_, _, err = specresults.RecordRead(ctx, tx, read, []specresults.Row{*seed.row})
			} else {
				_, err = specresults.RefuseRead(ctx, tx, read, "CALLER_NOT_THE_SHAPE", "the caller holds one job, ci-results")
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update spec_check_run_reads set read_at = $1 where repository = $2 and run_id = $3 and attempt = $4`,
				seed.at, seed.repository, seed.run, seed.attempt); err != nil {
				return err
			}
		}
		return nil
	})
	for _, read := range []struct {
		project, commit string
		reads           int
	}{
		{apitest.SpecResultsProject, apitest.SpecResultsCommit, 5},
		{apitest.SpecResultsProject, specResultsOtherCommit, 1},
		{"OTHER", apitest.SpecResultsCommit, 1},
		{apitest.SpecResultsProject, strings.Repeat("c", 64), 0},
	} {
		query := "commit=" + read.commit
		want := readV1SpecLists(t, rig, read.project, query).RunReads
		if len(want) != read.reads {
			t.Fatalf("/api/v1 answers %d run_reads of %s at ?%s, want %d", len(want), read.project, query, read.reads)
		}
		requireV2Pages(t, rig, read.project, v2RunReadsList, query, want)
	}
}

func TestTheV2SpecReadsRefuseWhatTheV1ReadRefuses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRig(t)
	commit := "commit=" + apitest.SpecResultsCommit
	for _, list := range []string{v2ResultsList, v2RunReadsList} {
		for _, row := range []struct {
			name, project, query string
			status               int
			code                 apicode.Code
			v2Alone              bool
		}{
			{name: "no commit", status: http.StatusBadRequest, code: apicode.InvalidQuery},
			{name: "a commit of 39 characters", query: "commit=" + apitest.SpecResultsCommit[:39], status: http.StatusBadRequest, code: apicode.InvalidQuery},
			{name: "a commit in capitals", query: "commit=" + strings.ToUpper(apitest.SpecResultsCommit), status: http.StatusBadRequest, code: apicode.InvalidQuery},
			{name: "a project that does not exist", project: "NOPE", query: commit, status: http.StatusNotFound, code: apicode.ProjectNotFound, v2Alone: true},
			{name: "a limit past the most", query: commit + "&limit=201", status: http.StatusBadRequest, code: apicode.InvalidLimit, v2Alone: true},
		} {
			project := row.project
			if project == "" {
				project = apitest.SpecResultsProject
			}
			answers := map[string]string{v2SpecPath(project, list): row.code.Name()}
			if !row.v2Alone {
				answers["/api/v1/projects/"+project+"/results"] = row.code.V1Name()
			}
			for path, code := range answers {
				response := rig.AsPerson(t, http.MethodGet, path+"?"+row.query, nil)
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != row.status || refusal.Code != code {
					t.Errorf("%s: GET %s answered %d %s, want %d %s", row.name, path, response.Code, response.Body.String(), row.status, code)
				}
			}
		}
	}
}
