//go:build testhooks

package checks_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/cireport"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// testReportMerge is the merge commit M that a pull request's run tests.
	testReportMerge = "1111111111111111111111111111111111111111"
	// testReportBase is M's first parent, the base branch's commit.
	testReportBase = "2222222222222222222222222222222222222222"
	// testReportPull is the pull request whose merge ref the pull_request run is on.
	testReportPull = 12
)

type testReportReceipt struct {
	ReportID int64 `json:"report_id"`
	Refused  []struct {
		Issue  string `json:"issue"`
		Block  string `json:"block"`
		TestID string `json:"test_id"`
	} `json:"refused"`
	Stale []struct {
		Issue           string `json:"issue"`
		Block           string `json:"block"`
		TestID          string `json:"test_id"`
		Revision        int    `json:"revision"`
		CurrentRevision int    `json:"current_revision"`
	} `json:"stale"`
}

type testReportRig struct {
	*testserver.SpecResultsRig
}

// newTestReportRig is the spec results rig (project ACME, whose default repository is
// apitest.SpecResultsRepository, with check run 97 recorded at apitest.SpecResultsCommit) on a
// server that holds apitest.TestReportSettings.
func newTestReportRig(t *testing.T) *testReportRig {
	t.Helper()
	serving := testserver.TestServerOptions{}
	serving.RepositorySettings = apitest.TestReportSettings()
	return &testReportRig{SpecResultsRig: testserver.NewSpecResultsRigOn(t, serving)}
}

// token is the publisher's results token of a push of commit to main, changed by change.
func (r *testReportRig) token(commit string, change func(*ciphertoken.Introspection)) string {
	return r.Token(func(answer *ciphertoken.Introspection) {
		*answer = apitest.TestReportToken(r.Caller.Jkt, apitest.SpecResultsProject, commit)
		if change != nil {
			change(answer)
		}
	})
}

// send posts body to POST /api/v2/results under token.
func (r *testReportRig) send(t *testing.T, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.Serve(r.Caller.Presenting(t, http.MethodPost, "/api/v2/results", token, body))
}

func (r *testReportRig) count(t *testing.T, table string) int {
	t.Helper()
	var count int
	if err := r.Database.Pool.QueryRow(context.Background(), `select count(*) from `+table).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

// requireNothingStored fails unless the refused report left no report and no binding.
func (r *testReportRig) requireNothingStored(t *testing.T, why string) {
	t.Helper()
	if reports, bindings := r.count(t, "test_reports"), r.count(t, "test_report_bindings"); reports != 0 || bindings != 0 {
		t.Fatalf("%s stored %d reports and %d bindings, want none", why, reports, bindings)
	}
}

// issueWithCheck creates an issue of ACME whose Verification document holds check k1, and answers
// its key and k1's current revision.
func (r *testReportRig) issueWithCheck(t *testing.T) (string, int) {
	t.Helper()
	return r.issueWithCheckIn(t, apitest.SpecResultsProject, "A check a test proves")
}

// issueWithCheckIn creates an issue of project, titled title, whose Verification document holds
// check k1, and answers its key and k1's current revision.
func (r *testReportRig) issueWithCheckIn(t *testing.T, project, title string) (string, int) {
	t.Helper()
	created := r.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title})
	if created.Code != http.StatusCreated {
		t.Fatalf("create an issue: %d %s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	uploaded := r.AsPerson(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": "verification.md", "content": apitest.TourChecks})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the Verification document of %s: %d %s", key, uploaded.Code, uploaded.Body.String())
	}
	return key, r.revisionOf(t, key, apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded).Artifact.ID)
}

// reviseCheck uploads a version of issue's Verification document that changes the words of check
// k1, and answers k1's revision after it.
func (r *testReportRig) reviseCheck(t *testing.T, issue string) int {
	t.Helper()
	uploaded := apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+issue, "verification.md",
		strings.Replace(apitest.TourChecks, "records a result", "records one result", 1))
	return r.revisionOf(t, issue, uploaded.Artifact.ID)
}

// revisionOf answers the revision of check k1 once Dispatch has settled document, issue's
// Verification document.
func (r *testReportRig) revisionOf(t *testing.T, issue, document string) int {
	t.Helper()
	testserver.AwaitSettled(t, r.Database, document)
	var revision int
	if err := r.Database.Pool.QueryRow(context.Background(),
		`select changed_version from document_blocks where artifact_id = $1 and block_id = 'k1'`, document).Scan(&revision); err != nil {
		t.Fatalf("read the revision of %s's check k1: %v", issue, err)
	}
	return revision
}

func pushReport(declared ...apitest.TestReportDeclared) map[string]any {
	return apitest.TestReportBody(apitest.SpecResultsCommit, "main", "push", nil, declared...)
}

// marksOf counts the marks that the issue holds.
func (r *testReportRig) marksOf(t *testing.T, issue string) int {
	t.Helper()
	var marks int
	if err := r.Database.Pool.QueryRow(context.Background(), `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&marks); err != nil {
		t.Fatalf("count the marks of %s: %v", issue, err)
	}
	return marks
}

func (r *testReportRig) clearMarks(t *testing.T, issues ...string) {
	t.Helper()
	for _, issue := range issues {
		if _, err := r.Database.Pool.Exec(context.Background(), `delete from check_states_owed where issue_key = $1`, issue); err != nil {
			t.Fatalf("clear the marks of %s: %v", issue, err)
		}
	}
}

// A stored report marks, in the transaction that stores it, each issue whose check it binds. A
// refused report and an exact replay mark nothing.
func TestATestReportStoresItsAttemptAndMarksInOneTransaction(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	body := pushReport(apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"})
	rig.clearMarks(t, issue)
	rig.RefusedWith(t, rig.send(t, rig.token(specResultsOtherCommit, nil), body), http.StatusForbidden, "COMMIT_NOT_THE_RUNS")
	if marks := rig.marksOf(t, issue); marks != 0 {
		t.Fatalf("a refused report left %d marks on %s, want none", marks, issue)
	}
	token := rig.token(apitest.SpecResultsCommit, nil)
	if answer := rig.send(t, token, body); answer.Code != http.StatusCreated {
		t.Fatalf("the report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	if marks := rig.marksOf(t, issue); marks == 0 {
		t.Fatalf("the stored report left no mark on %s, whose check it binds", issue)
	}
	rig.clearMarks(t, issue)
	if again := rig.send(t, token, body); again.Code != http.StatusCreated {
		t.Fatalf("the same report again answered %d %s, want 201", again.Code, again.Body.String())
	}
	if marks := rig.marksOf(t, issue); marks != 0 {
		t.Fatalf("a replay left %d marks on %s, want none", marks, issue)
	}
}

// A report of a merge bot staging push marks the issue of each member pull request of the
// staging, also an issue none of whose checks the report binds.
func TestAGroupReportMarksEachMembersIssue(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	bound, revision := rig.issueWithCheckIn(t, apitest.SpecResultsProject, "Refunds reach the ledger")
	other, _ := rig.issueWithCheckIn(t, apitest.SpecResultsProject, "Rotate the signing keys nightly")
	const staging = "00000000-0000-4000-8000-000000000003"
	const headA, headB = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	ref := "automation/merge-bot/" + staging + "/1"
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, 21, headA, "open", bound)
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, 22, headB, "open", other)
	if _, err := rig.Database.Pool.Exec(context.Background(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits)
		values ($1, $2, $2, $3, jsonb_build_array(jsonb_build_object('number', 21, 'head', $4::text), jsonb_build_object('number', 22, 'head', $5::text)), $6, '[]')`,
		apitest.SpecResultsRepository, staging, testReportBase, headA, headB, apitest.SpecResultsCommit); err != nil {
		t.Fatalf("record the staging: %v", err)
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `insert into merge_bot_staging_pushes (repo, staging, n, ref, reason) values ($1, $2, 1, $3, 'first')`,
		apitest.SpecResultsRepository, staging, ref); err != nil {
		t.Fatalf("record the staging push: %v", err)
	}
	rig.clearMarks(t, bound, other)
	body := apitest.TestReportBody(apitest.SpecResultsCommit, "group", "push", nil,
		apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: bound, Block: "k1", Revision: revision, Outcome: "pass"})
	token := rig.token(apitest.SpecResultsCommit, func(token *ciphertoken.Introspection) {
		apitest.TestReportOn(token, "push", "refs/heads/"+ref, apitest.TestReportProducer)
	})
	if answer := rig.send(t, token, body); answer.Code != http.StatusCreated {
		t.Fatalf("the staging's report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	for _, issue := range []string{bound, other} {
		if marks := rig.marksOf(t, issue); marks == 0 {
			t.Errorf("the staging's report left no mark on %s, the issue of one of its members", issue)
		}
	}
}

// A complete report of a push to main is stored with a binding for each declaration of a check it
// may prove. A declaration of no check is refused, and so is one of a revision above the check's,
// which no text of the check has had yet; one of an older revision is kept and named stale. The
// same report sent again answers its first receipt and stores nothing more; another report of the
// same attempt is stored beside it.
func TestATestReportOfAPushToTheDefaultBranchIsStoredWithItsBindings(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, first := rig.issueWithCheck(t)
	revision := rig.reviseCheck(t, issue)
	if revision <= first {
		t.Fatalf("check k1 is at revision %d after its words changed, want a revision above %d", revision, first)
	}
	body := pushReport(
		apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"},
		apitest.TestReportDeclared{TestID: "//pkg:missing_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k9", Revision: 1, Outcome: "pass"},
		apitest.TestReportDeclared{TestID: "//other:stale_test", File: "other/BUILD.bazel", Issue: issue, Block: "k1", Revision: first},
		apitest.TestReportDeclared{TestID: "//other:ahead_test", File: "other/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision + 1, Outcome: "pass"},
	)
	token := rig.token(apitest.SpecResultsCommit, nil)
	answer := rig.send(t, token, body)
	if answer.Code != http.StatusCreated {
		t.Fatalf("the report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	receipt := apitest.DecodeBody[testReportReceipt](t, answer)
	refused := map[string]string{}
	for _, refusal := range receipt.Refused {
		refused[refusal.TestID] = refusal.Block
	}
	if receipt.ReportID <= 0 || len(refused) != 2 || refused["//pkg:missing_test"] != "k9" || refused["//other:ahead_test"] != "k1" ||
		len(receipt.Stale) != 1 || receipt.Stale[0].TestID != "//other:stale_test" || receipt.Stale[0].Revision != first || receipt.Stale[0].CurrentRevision != revision {
		t.Fatalf("the receipt is %s, want a report that refuses k9 and k1 at revision %d, and names //other:stale_test stale at %d, k1's revision %d",
			answer.Body.String(), revision+1, first, revision)
	}
	var commit, tested, kind, branch, workflow, publisher string
	var repositoryID int64
	var pullRequest *int64
	if err := rig.Database.Pool.QueryRow(context.Background(), `select commit_sha, tested_sha, run_kind, branch, workflow, publisher, repository_id, pull_request
		from test_reports where id = $1`, receipt.ReportID).Scan(&commit, &tested, &kind, &branch, &workflow, &publisher, &repositoryID, &pullRequest); err != nil {
		t.Fatalf("read the stored report: %v", err)
	}
	if commit != apitest.SpecResultsCommit || tested != apitest.SpecResultsCommit || kind != "main" || branch != apitest.TestReportDefaultBranch ||
		workflow != apitest.TestReportProducer || publisher != apitest.TestReportPublisher || repositoryID != apitest.TestReportRepositoryID || pullRequest != nil {
		t.Fatalf("stored commit %s tested %s kind %s branch %s workflow %s publisher %s repository %d pull request %v, want the token's push to main",
			commit, tested, kind, branch, workflow, publisher, repositoryID, pullRequest)
	}
	var bound, ahead int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*), count(*) filter (where test_id = '//other:ahead_test') from test_report_bindings
		where report_id = $1 and issue_key = $2 and block_id = 'k1' and branch = $3`, receipt.ReportID, issue, apitest.TestReportDefaultBranch).Scan(&bound, &ahead); err != nil ||
		bound != 2 || ahead != 0 {
		t.Fatalf("the report holds %d bindings of k1 on main, %d of them of the refused test (%v), want 2 and none", bound, ahead, err)
	}

	again := rig.send(t, token, body)
	if again.Code != http.StatusCreated || again.Body.String() != answer.Body.String() {
		t.Fatalf("the same report again answered %d %s, want 201 with its first receipt %s", again.Code, again.Body.String(), answer.Body.String())
	}
	if reports := rig.count(t, "test_reports"); reports != 1 {
		t.Fatalf("the same report sent twice is stored %d times, want once", reports)
	}
	other := pushReport(apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "fail"})
	if conflicting := rig.send(t, token, other); conflicting.Code != http.StatusCreated ||
		apitest.DecodeBody[testReportReceipt](t, conflicting).ReportID == receipt.ReportID {
		t.Fatalf("another report of the same attempt answered %d %s, want 201 with a report of its own", conflicting.Code, conflicting.Body.String())
	}
	if reports := rig.count(t, "test_reports"); reports != 2 {
		t.Fatalf("two different reports of one attempt are stored as %d, want 2", reports)
	}
}

// A report for another commit than the token's run tested is 403 COMMIT_NOT_THE_RUNS and stores
// nothing.
func TestATestReportOfAnotherCommitIsRefusedAndStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	body := apitest.TestReportBody(specResultsOtherCommit, "main", "push", nil,
		apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"})
	rig.RefusedWith(t, rig.send(t, rig.token(apitest.SpecResultsCommit, nil), body), http.StatusForbidden, "COMMIT_NOT_THE_RUNS")
	rig.requireNothingStored(t, "a report of another commit")
}

// A report whose run, attempt, event or repository differs from its token's claims is 403
// REPORT_NOT_THE_RUNS: a publisher never sends another attempt's report.
func TestATestReportOfAnotherAttemptIsRefused(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	token := rig.token(apitest.SpecResultsCommit, nil)
	for name, change := range map[string]func(map[string]any){
		"attempt 2 under attempt 1's token": func(body map[string]any) { body["run_attempt"] = 2 },
		"another run":                       func(body map[string]any) { body["run_id"] = 8 },
		"another event":                     func(body map[string]any) { body["event"] = "workflow_dispatch" },
		"another repository":                func(body map[string]any) { body["repository"] = "example-org/other" },
		"another kind of run":               func(body map[string]any) { body["run_kind"] = "group" },
	} {
		body := pushReport()
		change(body)
		answer := rig.send(t, token, body)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusForbidden || refusal.Code != "REPORT_NOT_THE_RUNS" {
			t.Errorf("%s: answered %d %s, want 403 REPORT_NOT_THE_RUNS", name, answer.Code, answer.Body.String())
		}
	}
	rig.requireNothingStored(t, "a report of another attempt")
}

// A report with no declaration list, or one whose counts, tree or files do not hold, or one that
// names a test longer than 1,024 bytes, is 400 REPORT_DECLARATIONS_INCOMPLETE and stores nothing:
// Dispatch never reads it as an empty list, and its answer does not repeat the long name. A file
// list of the wrong JSON type does not fit the schema, so it is 400 INVALID_JSON.
func TestAnIncompleteDeclarationListIsRefusedAndStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	token := rig.token(apitest.SpecResultsCommit, nil)
	inventory := func(body map[string]any) map[string]any { return body["inventory"].(map[string]any) }
	for name, change := range map[string]func(map[string]any){
		"no declaration list":         func(body map[string]any) { delete(body, "inventory") },
		"a declaration count too low": func(body map[string]any) { inventory(body)["declaration_count"] = 0 },
		"a file count too high":       func(body map[string]any) { inventory(body)["file_count"] = 2 },
		"no tree":                     func(body map[string]any) { delete(inventory(body), "tree") },
		"no file list":                func(body map[string]any) { delete(inventory(body), "files") },
		"an outcome of no declared test": func(body map[string]any) {
			body["outcomes"] = []map[string]string{{"test_id": "//pkg:undeclared_test", "outcome": "pass"}}
		},
	} {
		body := pushReport(apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"})
		change(body)
		answer := rig.send(t, token, body)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusBadRequest || refusal.Code != "REPORT_DECLARATIONS_INCOMPLETE" {
			t.Errorf("%s: answered %d %s, want 400 REPORT_DECLARATIONS_INCOMPLETE", name, answer.Code, answer.Body.String())
		}
	}
	longName := "//pkg:" + strings.Repeat("x", 1024)
	long := rig.send(t, token, pushReport(apitest.TestReportDeclared{TestID: longName, File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"}))
	rig.RefusedWith(t, long, http.StatusBadRequest, "REPORT_DECLARATIONS_INCOMPLETE")
	if strings.Contains(long.Body.String(), longName) {
		t.Errorf("the refusal of a test id of %d bytes repeats it", len(longName))
	}
	body := pushReport(apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"})
	inventory(body)["files"] = "pkg/BUILD.bazel"
	rig.RefusedWith(t, rig.send(t, token, body), http.StatusBadRequest, "INVALID_JSON")
	rig.requireNothingStored(t, "an incomplete report")
}

// A results token reaches only its own project, so its report binds no check of another project,
// even one that is not private: the declaration is refused, and its receipt names no revision of
// that check. The same report's declaration of its own project's check is bound.
func TestATestReportBindsOnlyItsOwnProjectsChecks(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	own, revision := rig.issueWithCheck(t)
	const other = "OTHERS"
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": other, "name": "Another project"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", other, created.Code, created.Body.String())
	}
	var visibility string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select visibility from projects where key = $1`, other).Scan(&visibility); err != nil || visibility == "private" {
		t.Fatalf("project %s is %q (%v), want a project that is not private", other, visibility, err)
	}
	theirs, theirRevision := rig.issueWithCheckIn(t, other, "Another project's check")
	answer := rig.send(t, rig.token(apitest.SpecResultsCommit, nil), pushReport(
		apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: own, Block: "k1", Revision: revision, Outcome: "pass"},
		apitest.TestReportDeclared{TestID: "//pkg:theirs_test", File: "pkg/BUILD.bazel", Issue: theirs, Block: "k1", Revision: theirRevision, Outcome: "pass"},
	))
	if answer.Code != http.StatusCreated {
		t.Fatalf("the report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	receipt := apitest.DecodeBody[testReportReceipt](t, answer)
	if len(receipt.Refused) != 1 || receipt.Refused[0].Issue != theirs || len(receipt.Stale) != 0 {
		t.Fatalf("the receipt is %s, want a report that refuses %s's check and names no revision of it", answer.Body.String(), theirs)
	}
	var bound []string
	rows, err := rig.Database.Pool.Query(context.Background(), `select issue_key from test_report_bindings where report_id = $1`, receipt.ReportID)
	if err == nil {
		for rows.Next() {
			var key string
			if err = rows.Scan(&key); err != nil {
				break
			}
			bound = append(bound, key)
		}
		rows.Close()
	}
	if err != nil || len(bound) != 1 || bound[0] != own {
		t.Fatalf("the report binds %v (%v), want %s's check alone", bound, err, own)
	}
}

// Only the repository's publisher at its default branch, called by a producer the repository's
// settings name, under the repository's GitHub ID, reports; and only from a push to the default
// branch, a recorded merge bot staging push, a pull request's merge ref or a merge group the
// settings allow. Every other run is 403 REPORT_SOURCE_REFUSED and stores nothing.
func TestOnlyTheRepositorysPublisherReportsTheRunsTheSettingsName(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	repo := apitest.SpecResultsRepository
	for name, row := range map[string]struct {
		change      func(*ciphertoken.Introspection)
		kind, event string
	}{
		"the publisher's copy on another branch": {change: func(token *ciphertoken.Introspection) {
			token.CI.WorkflowRef = repo + "/" + apitest.TestReportPublisher + "@refs/heads/topic"
		}},
		"another reusable workflow": {change: func(token *ciphertoken.Introspection) {
			token.Session = "ci-results:" + repo + "/.github/workflows/ci-results.yaml"
			token.CI.WorkflowRef = repo + "/.github/workflows/ci-results.yaml@refs/heads/main"
		}},
		"a calling workflow that is no producer": {change: func(token *ciphertoken.Introspection) {
			token.CI.CallingWorkflowRef = repo + "/.github/workflows/nightly.yaml@refs/heads/main"
		}},
		"another repository ID": {change: func(token *ciphertoken.Introspection) { token.CI.RepositoryID = "4243" }},
		"a token with no repository ID": {change: func(token *ciphertoken.Introspection) {
			token.CI.RepositoryID, token.CI.RepositoryOwnerID, token.CI.CallingWorkflowRef = "", "", ""
		}},
		"a workflow_dispatch run on main": {change: func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "workflow_dispatch", "refs/heads/main", apitest.TestReportProducer)
		}, event: "workflow_dispatch"},
		"a push to another branch": {change: func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "push", "refs/heads/topic", apitest.TestReportProducer)
		}},
		"a merge group run of a producer the settings keep from merge groups": {change: func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "merge_group", "refs/heads/gh-readonly-queue/main/pr-12-"+testReportBase, apitest.TestReportProducer)
		}, kind: "group", event: "merge_group"},
		"a push to a merge bot staging branch the bot did not record": {change: func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "push", "refs/heads/automation/merge-bot/00000000-0000-4000-8000-000000000001/1", apitest.TestReportProducer)
		}, kind: "group"},
	} {
		body := apitest.TestReportBody(apitest.SpecResultsCommit, cmp.Or(row.kind, "main"), cmp.Or(row.event, "push"), nil)
		answer := rig.send(t, rig.token(apitest.SpecResultsCommit, row.change), body)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusForbidden || refusal.Code != "REPORT_SOURCE_REFUSED" {
			t.Errorf("%s: answered %d %s, want 403 REPORT_SOURCE_REFUSED", name, answer.Code, answer.Body.String())
		}
	}
	rig.requireNothingStored(t, "a report of a run the settings do not name")
}

// A report of a repository that is not the project's default one is 403
// REPOSITORY_NOT_THE_PROJECTS, and a credential that is no results token is 403
// RESULTS_SCOPE_REQUIRED.
func TestATestReportComesFromTheProjectsRepositoryAndAResultsToken(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	if set := rig.AsPerson(t, http.MethodPut, "/api/v1/projects/"+apitest.SpecResultsProject+"/default-repository",
		map[string]any{"repo": "example-org/other"}); set.Code != http.StatusOK {
		t.Fatalf("move ACME's default repository: %d %s", set.Code, set.Body.String())
	}
	rig.RefusedWith(t, rig.send(t, rig.token(apitest.SpecResultsCommit, nil), pushReport()), http.StatusForbidden, "REPOSITORY_NOT_THE_PROJECTS")
	person := rig.AsPerson(t, http.MethodPost, "/api/v2/results", pushReport())
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, person); person.Code != http.StatusForbidden || refusal.Code != "RESULTS_SCOPE_REQUIRED" {
		t.Fatalf("a person's report answered %d %s, want 403 RESULTS_SCOPE_REQUIRED", person.Code, person.Body.String())
	}
	rig.requireNothingStored(t, "a report from outside the project's repository")
}

// requireRefusedNaming fails unless answer is status and code, with a message that names field.
func requireRefusedNaming(t *testing.T, what string, answer *httptest.ResponseRecorder, status int, code, field string) {
	t.Helper()
	var refusal apitest.RefusalAnswer
	decodeErr := json.Unmarshal(answer.Body.Bytes(), &refusal)
	if answer.Code != status || decodeErr != nil || refusal.Code != code || !strings.Contains(refusal.Error, field) {
		t.Errorf("%s: answered %d %s, want %d %s with a message that names %q", what, answer.Code, answer.Body.String(), status, code, field)
	}
}

// POST /api/v2/results takes one kind of result yet, test_report. A body that names no kind, or
// names another one, is 400 RESULT_INPUT with a message that names the field kind, and stores
// nothing. check and spec_check, which the route is to take later, are refused alike for now.
func TestAResultOfNoKindOrAnotherKindIsRefusedNamingKind(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	token := rig.token(apitest.SpecResultsCommit, nil)
	for name, change := range map[string]func(map[string]any){
		"no kind":                    func(body map[string]any) { delete(body, "kind") },
		"an empty kind":              func(body map[string]any) { body["kind"] = "" },
		"a kind spelt with a hyphen": func(body map[string]any) { body["kind"] = "test-report" },
		"an unknown kind":            func(body map[string]any) { body["kind"] = "coverage" },
		"the kind check":             func(body map[string]any) { body["kind"] = "check" },
		"the kind spec_check":        func(body map[string]any) { body["kind"] = "spec_check" },
	} {
		body := pushReport()
		change(body)
		requireRefusedNaming(t, name, rig.send(t, token, body), http.StatusBadRequest, "RESULT_INPUT", "kind")
	}
	rig.requireNothingStored(t, "a result of no kind or of another kind")
}

// A report names its project in its body, and a results token writes only its own project: a
// project that it may not write is 403 PROJECT_SCOPE, and a project that does not exist, or a
// private one that the token's person does not see, is 404 PROJECT_NOT_FOUND. A body that names
// no project is 400 RESULT_INPUT with a message that names the field project. Each refusal comes
// before the report's repository is held to the project's, and stores nothing.
func TestAReportNamesItsProjectInItsBody(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	const other, hidden = "OTHERS", "HIDDEN"
	for _, key := range []string{other, hidden} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
		}
	}
	if _, err := rig.Database.Pool.Exec(context.Background(),
		`update projects set owner = 'stranger@example.com', visibility = 'private' where key = $1`, hidden); err != nil {
		t.Fatalf("make %s a private project of another person: %v", hidden, err)
	}
	token := rig.token(apitest.SpecResultsCommit, nil)
	for _, row := range []struct {
		name   string
		change func(map[string]any)
		status int
		code   string
		field  string
	}{
		{"another project that is not private", func(body map[string]any) { body["project"] = other }, http.StatusForbidden, "PROJECT_SCOPE", ""},
		{"a project that does not exist", func(body map[string]any) { body["project"] = "NOPE" }, http.StatusNotFound, "PROJECT_NOT_FOUND", ""},
		{"a private project the token's person does not see", func(body map[string]any) { body["project"] = hidden }, http.StatusNotFound, "PROJECT_NOT_FOUND", ""},
		{"no project", func(body map[string]any) { delete(body, "project") }, http.StatusBadRequest, "RESULT_INPUT", "project"},
		{"an empty project", func(body map[string]any) { body["project"] = " " }, http.StatusBadRequest, "RESULT_INPUT", "project"},
	} {
		body := pushReport()
		row.change(body)
		requireRefusedNaming(t, row.name, rig.send(t, token, body), row.status, row.code, row.field)
	}
	rig.requireNothingStored(t, "a report of a project its token may not write")
}

// reversedJSON is body as JSON with its members in the reverse of the order json.Marshal writes them.
func reversedJSON(t *testing.T, body map[string]any) json.RawMessage {
	t.Helper()
	keys := slices.Sorted(maps.Keys(body))
	slices.Reverse(keys)
	var out bytes.Buffer
	out.WriteByte('{')
	for index, key := range keys {
		if index > 0 {
			out.WriteByte(',')
		}
		name, err := json.Marshal(key)
		if err != nil {
			t.Fatalf("encode the member name %s: %v", key, err)
		}
		value, err := json.Marshal(body[key])
		if err != nil {
			t.Fatalf("encode the member %s: %v", key, err)
		}
		out.Write(name)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes()
}

// The digest that finds a report sent again leaves out kind and project: the same report sent
// again with its members in another order and its project in lower case answers its first receipt
// and stores nothing more. The stored report is of the project's key, and its payload holds
// neither member.
func TestTheSameReportInAnotherOrderAndCaseAnswersItsFirstReceipt(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	token := rig.token(apitest.SpecResultsCommit, nil)
	first := rig.send(t, token, pushReport(provesK1(issue, revision, "pass")))
	if first.Code != http.StatusCreated {
		t.Fatalf("the report answered %d %s, want 201", first.Code, first.Body.String())
	}
	again := pushReport(provesK1(issue, revision, "pass"))
	again["project"] = strings.ToLower(apitest.SpecResultsProject)
	raw := reversedJSON(t, again)
	if !bytes.HasPrefix(raw, []byte(`{"run_kind":`)) || !bytes.Contains(raw, []byte(`"project":"acme"`)) {
		t.Fatalf("the report sent again is %s, want its members in reverse order and its project in lower case", raw)
	}
	resent := rig.send(t, token, raw)
	if resent.Code != http.StatusCreated || resent.Body.String() != first.Body.String() {
		t.Fatalf("the same report in another order and case answered %d %s, want 201 with its first receipt %s",
			resent.Code, resent.Body.String(), first.Body.String())
	}
	if reports := rig.count(t, "test_reports"); reports != 1 {
		t.Fatalf("the same report sent twice is stored %d times, want once", reports)
	}
	var project string
	var holdsKind, holdsProject bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `select project, payload ? 'kind', payload ? 'project' from test_reports`).
		Scan(&project, &holdsKind, &holdsProject); err != nil {
		t.Fatalf("read the stored report: %v", err)
	}
	if project != apitest.SpecResultsProject || holdsKind || holdsProject {
		t.Fatalf("the stored report is of project %q, and its payload holds kind %t and project %t; want %s and neither member",
			project, holdsKind, holdsProject, apitest.SpecResultsProject)
	}
}

// A test report has no dry run. dry_run in the query is 400 QUERY_KEY_UNKNOWN naming it, since the
// route declares no query, and dry_run in the body, true or false, is 400 RESULT_INPUT naming it.
// Neither stores anything.
func TestATestReportRefusesADryRun(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	token := rig.token(apitest.SpecResultsCommit, nil)
	query := rig.Serve(rig.Caller.Presenting(t, http.MethodPost, "/api/v2/results?dry_run=true", token, pushReport()))
	requireRefusedNaming(t, "dry_run=true in the query", query, http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "dry_run")
	for _, value := range []bool{true, false} {
		body := pushReport()
		body["dry_run"] = value
		requireRefusedNaming(t, fmt.Sprintf("dry_run %t in the body", value), rig.send(t, token, body), http.StatusBadRequest, "RESULT_INPUT", "dry_run")
	}
	rig.requireNothingStored(t, "a report that asks for a dry run")
}

// A pull request's report is bound to H, the tested merge commit's second parent, only when
// Dispatch recorded the token's check run on H and H as a head of the pull request: until the
// check run is recorded it is 503 CHECK_RUN_UNREADABLE, a check run on another commit is 403
// CHECK_RUN_NOT_THE_RUNS, and a head Dispatch has not recorded is 503 REPORT_NOT_BOUND.
func TestAPullRequestsReportIsBoundToItsCheckRunsHead(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	pullToken := func(checkRun string) string {
		return rig.token(testReportMerge, func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "pull_request", "refs/pull/12/merge", apitest.TestReportProducer)
			token.CI.CheckRunID = checkRun
		})
	}
	report := func(head string) map[string]any {
		return apitest.TestReportBody(testReportMerge, "pull_request", "pull_request", []string{testReportBase, head},
			apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"})
	}

	rig.RefusedWith(t, rig.send(t, pullToken("98"), report(apitest.SpecResultsCommit)), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	rig.RefusedWith(t, rig.send(t, pullToken("97"), report(specResultsOtherCommit)), http.StatusForbidden, "CHECK_RUN_NOT_THE_RUNS")
	rig.RefusedWith(t, rig.send(t, pullToken("97"), report(apitest.SpecResultsCommit)), http.StatusServiceUnavailable, "REPORT_NOT_BOUND")
	rig.RefusedWith(t, rig.send(t, pullToken("97"), apitest.TestReportBody(testReportMerge, "pull_request", "pull_request", []string{apitest.SpecResultsCommit})),
		http.StatusBadRequest, "RESULT_INPUT")
	rig.RefusedWith(t, rig.send(t, pullToken("97"), apitest.TestReportBody(testReportMerge, "main", "pull_request", nil)),
		http.StatusForbidden, "REPORT_NOT_THE_RUNS")
	rig.requireNothingStored(t, "a pull request's report that is not bound")

	if _, err := rig.Database.Pool.Exec(context.Background(), `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at)
		values ($1, $2, $3, 'legion/work', 'main', 'open', now(), now())`, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit); err != nil {
		t.Fatalf("record the head of pull request %d: %v", testReportPull, err)
	}
	answer := rig.send(t, pullToken("97"), report(apitest.SpecResultsCommit))
	if answer.Code != http.StatusCreated {
		t.Fatalf("the bound report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	var commit, tested, kind, branch string
	var pullRequest int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select commit_sha, tested_sha, run_kind, branch, pull_request from test_reports where id = $1`,
		apitest.DecodeBody[testReportReceipt](t, answer).ReportID).Scan(&commit, &tested, &kind, &branch, &pullRequest); err != nil {
		t.Fatalf("read the stored report: %v", err)
	}
	if commit != apitest.SpecResultsCommit || tested != testReportMerge || kind != "pull_request" || branch != "legion/work" || pullRequest != testReportPull {
		t.Fatalf("stored commit %s tested %s kind %s branch %s pull request %d, want H %s tested at M %s on legion/work for pull request %d",
			commit, tested, kind, branch, pullRequest, apitest.SpecResultsCommit, testReportMerge, testReportPull)
	}

	// Dispatch prunes the head of a closed pull request: the same report sent again still answers
	// its first receipt, which it reads before the records it was bound by.
	if _, err := rig.Database.Pool.Exec(context.Background(), `delete from pull_request_heads where repo = $1 and number = $2`,
		apitest.SpecResultsRepository, testReportPull); err != nil {
		t.Fatalf("prune the head of pull request %d: %v", testReportPull, err)
	}
	if again := rig.send(t, pullToken("97"), report(apitest.SpecResultsCommit)); again.Code != http.StatusCreated || again.Body.String() != answer.Body.String() {
		t.Fatalf("the same report after its head was pruned answered %d %s, want 201 with its first receipt %s", again.Code, again.Body.String(), answer.Body.String())
	}
	if reports := rig.count(t, "test_reports"); reports != 1 {
		t.Fatalf("the replayed report is stored %d times, want once", reports)
	}
}

// A push to a merge bot staging branch reports only at the staging commit the bot recorded for
// that push, and a merge group run only at a merge group commit Dispatch recorded from GitHub's
// merge_group event for the run's ref: a group that only the merge queue's read recorded, with
// no ref, binds nothing. Each refusal stores nothing.
func TestAGroupReportNeedsTheCommitDispatchRecorded(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	const staging = "00000000-0000-4000-8000-000000000002"
	ref := "automation/merge-bot/" + staging + "/1"
	if _, err := rig.Database.Pool.Exec(context.Background(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits)
		values ($1, $2, $2, $3, '[]', $4, '[]')`, apitest.SpecResultsRepository, staging, testReportBase, apitest.SpecResultsCommit); err != nil {
		t.Fatalf("record the staging: %v", err)
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `insert into merge_bot_staging_pushes (repo, staging, n, ref, reason) values ($1, $2, 1, $3, 'first')`,
		apitest.SpecResultsRepository, staging, ref); err != nil {
		t.Fatalf("record the staging push: %v", err)
	}
	stagingPushTo := func(ref string) func(*ciphertoken.Introspection) {
		return func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "push", "refs/heads/"+ref, apitest.TestReportProducer)
		}
	}
	stagingReport := apitest.TestReportBody(apitest.SpecResultsCommit, "group", "push", nil)
	rig.RefusedWith(t, rig.send(t, rig.token(specResultsOtherCommit, stagingPushTo(ref)),
		apitest.TestReportBody(specResultsOtherCommit, "group", "push", nil)), http.StatusForbidden, "REPORT_SOURCE_REFUSED")
	rig.RefusedWith(t, rig.send(t, rig.token(apitest.SpecResultsCommit, stagingPushTo("automation/merge-bot/"+staging+"/2")), stagingReport),
		http.StatusForbidden, "REPORT_SOURCE_REFUSED")
	rig.requireNothingStored(t, "a group report of a staging push the bot did not record")
	if answer := rig.send(t, rig.token(apitest.SpecResultsCommit, stagingPushTo(ref)), stagingReport); answer.Code != http.StatusCreated {
		t.Fatalf("the staging commit's report answered %d %s, want 201", answer.Code, answer.Body.String())
	}

	queueRef := "refs/heads/gh-readonly-queue/main/pr-12-" + testReportBase
	mergeGroup := func(token *ciphertoken.Introspection) {
		apitest.TestReportOn(token, "merge_group", queueRef, apitest.TestReportMergeGroupProducer)
		token.CI.RunID = "8"
	}
	groupReport := apitest.TestReportBody(testReportMerge, "group", "merge_group", nil)
	groupReport["run_id"] = 8
	refusedUnbound := func(why string) {
		t.Helper()
		rig.RefusedWith(t, rig.send(t, rig.token(testReportMerge, mergeGroup), groupReport), http.StatusServiceUnavailable, "REPORT_NOT_BOUND")
		if reports, bindings := rig.count(t, "test_reports"), rig.count(t, "test_report_bindings"); reports != 1 || bindings != 0 {
			t.Fatalf("%s left %d reports and %d bindings, want the staging report alone", why, reports, bindings)
		}
	}
	refusedUnbound("a merge group report with no record of the group")
	// The merge queue's read records a group it sees with no ref, before any merge_group event.
	if _, err := rig.Database.Pool.Exec(context.Background(), `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, '', $3)`,
		apitest.SpecResultsRepository, testReportMerge, testReportBase); err != nil {
		t.Fatalf("record the merge queue's read of the group: %v", err)
	}
	refusedUnbound("a merge group report that only the merge queue's read recorded")
	recordEvent := func(headRef string) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(context.Background(), `update merge_window_merge_groups set head_ref = $3 where repo = $1 and head_sha = $2`,
			apitest.SpecResultsRepository, testReportMerge, headRef); err != nil {
			t.Fatalf("record the merge_group event: %v", err)
		}
	}
	recordEvent("refs/heads/gh-readonly-queue/main/pr-13-" + testReportBase)
	refusedUnbound("a merge group report whose commit Dispatch recorded for another ref")
	recordEvent(queueRef)
	if answer := rig.send(t, rig.token(testReportMerge, mergeGroup), groupReport); answer.Code != http.StatusCreated {
		t.Fatalf("the recorded merge group's report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
}

// reportEvents answers the report_id of each test_report.recorded event on issue, oldest first.
func (r *testReportRig) reportEvents(t *testing.T, issue string) []int64 {
	t.Helper()
	rows, err := r.Database.Pool.Query(context.Background(),
		`select (payload->>'report_id')::bigint from events where issue_key = $1 and type = 'test_report.recorded' order by id`, issue)
	if err != nil {
		t.Fatalf("read the test_report.recorded events of %s: %v", issue, err)
	}
	reports, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the test_report.recorded events of %s: %v", issue, err)
	}
	return reports
}

// A stored report appends test_report.recorded on the issue of the open pull request head it is
// bound to where the head's declaration list, or the run, attempt and tests that decide one of its
// declared checks, changed: the first report, and a newer run with the same declarations and the
// same outcome. The same report again, and an older run's report that decides nothing, append
// nothing.
func TestAnEvidenceChangeAtAnOpenHeadAppendsTheIssuesEvent(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)
	send := func(run int) int64 {
		t.Helper()
		token := rig.token(testReportMerge, func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "pull_request", "refs/pull/12/merge", apitest.TestReportProducer)
			token.CI.RunID = strconv.Itoa(run)
		})
		body := apitest.TestReportBody(testReportMerge, "pull_request", "pull_request", []string{testReportBase, apitest.SpecResultsCommit},
			apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"})
		body["run_id"] = run
		answer := rig.send(t, token, body)
		if answer.Code != http.StatusCreated {
			t.Fatalf("the report of run %d answered %d %s, want 201", run, answer.Code, answer.Body.String())
		}
		return apitest.DecodeBody[testReportReceipt](t, answer).ReportID
	}
	first := send(7)
	if events := rig.reportEvents(t, issue); !slices.Equal(events, []int64{first}) {
		t.Fatalf("after the first report at the open head, %s holds test_report.recorded of reports %v, want [%d]", issue, events, first)
	}
	send(7)
	if events := rig.reportEvents(t, issue); !slices.Equal(events, []int64{first}) {
		t.Fatalf("after the same report again, %s holds test_report.recorded of reports %v, want [%d]", issue, events, first)
	}
	newer := send(8)
	if events := rig.reportEvents(t, issue); !slices.Equal(events, []int64{first, newer}) {
		t.Fatalf("after run 8 with the same declarations and outcome, %s holds test_report.recorded of reports %v, want [%d %d]",
			issue, events, first, newer)
	}
	send(6)
	if events := rig.reportEvents(t, issue); !slices.Equal(events, []int64{first, newer}) {
		t.Fatalf("after run 6, which decides nothing at the head, %s holds test_report.recorded of reports %v, want [%d %d]",
			issue, events, first, newer)
	}
}

// pullRequestReport sends the report of pull request 12's run 7 at head apitest.SpecResultsCommit,
// whose list is declared and whose tree is tree, and answers the stored report's ID.
func (r *testReportRig) pullRequestReport(t *testing.T, tree string, declared ...apitest.TestReportDeclared) int64 {
	t.Helper()
	token := r.token(testReportMerge, func(token *ciphertoken.Introspection) {
		apitest.TestReportOn(token, "pull_request", "refs/pull/12/merge", apitest.TestReportProducer)
	})
	body := apitest.TestReportBody(testReportMerge, "pull_request", "pull_request", []string{testReportBase, apitest.SpecResultsCommit}, declared...)
	body["inventory"].(map[string]any)["tree"] = tree
	answer := r.send(t, token, body)
	if answer.Code != http.StatusCreated {
		t.Fatalf("the pull request's report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[testReportReceipt](t, answer).ReportID
}

// A pull request's report marks the issue of the pull request's row and each issue that holds the
// pull request by a link alone, from another repository, as check_states_pull_request_issues names
// them, and appends test_report.recorded on each of them whose evidence at the open head it
// changed: the linking issue whose check it declares, and not the row's issue, whose list stays
// empty, nor a linking issue whose checks it does not declare, which it only marks. (Review
// 6582373853.)
func TestAPullRequestsReportReachesAnIssueThatOnlyLinksIt(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	holder, _ := rig.issueWithCheckIn(t, apitest.SpecResultsProject, "Refunds reach the ledger")
	linker, revision := rig.issueWithCheckIn(t, apitest.SpecResultsProject, "Rotate the signing keys nightly")
	bystander, _ := rig.issueWithCheckIn(t, apitest.SpecResultsProject, "Document the key rotation")
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", holder)
	// Links are unique by their text, so the bystander links the same pull request under an
	// upper-case spelling of its repository, which check_states_link_holders reads as the same.
	links := map[string]string{
		linker:    fmt.Sprintf("https://github.com/%s/pull/%d", apitest.SpecResultsRepository, testReportPull),
		bystander: fmt.Sprintf("https://github.com/%s/pull/%d", strings.ToUpper(apitest.SpecResultsRepository), testReportPull),
	}
	for _, issue := range []string{linker, bystander} {
		if _, err := rig.Database.Pool.Exec(context.Background(), `update issues set repo = 'acme/docs' where key = $1`, issue); err != nil {
			t.Fatalf("move %s to acme/docs: %v", issue, err)
		}
		if _, err := rig.Database.Pool.Exec(context.Background(), `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			issue, links[issue]); err != nil {
			t.Fatalf("link %s to pull request %d as %s: %v", issue, testReportPull, links[issue], err)
		}
	}
	rig.clearMarks(t, holder, linker, bystander)
	id := rig.pullRequestReport(t, apitest.TestReportTree,
		apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: linker, Block: "k1", Revision: revision, Outcome: "pass"})
	for _, issue := range []string{holder, linker, bystander} {
		if marks := rig.marksOf(t, issue); marks == 0 {
			t.Errorf("the pull request's report left no mark on %s", issue)
		}
	}
	if events := rig.reportEvents(t, linker); !slices.Equal(events, []int64{id}) {
		t.Errorf("%s, which links the pull request and whose check the report declares, holds test_report.recorded of reports %v, want [%d]", linker, events, id)
	}
	for _, issue := range []string{holder, bystander} {
		if events := rig.reportEvents(t, issue); len(events) != 0 {
			t.Errorf("%s, whose list at the head stays empty, holds test_report.recorded of reports %v, want none", issue, events)
		}
	}
}

// The first report at a new head whose list removes the last declaration that an older head's
// list holds, since its declaring file changed, changes the declaration list at the head, which
// folds the pull request's heads, and so appends test_report.recorded. (Review 6582373853.)
func TestAFirstReportThatRemovesAnOlderHeadsDeclarationAppendsTheIssuesEvent(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	older := strings.Repeat("c", 40)
	payload, err := json.Marshal(map[string]any{"inventory": map[string]any{
		"tree":         strings.Repeat("e", 40),
		"files":        []map[string]string{{"path": "pkg/BUILD.bazel", "blob": apitest.TestReportBlob("pkg/BUILD.bazel")}},
		"declarations": []map[string]string{{"test_id": "//pkg:proves_test", "file": "pkg/BUILD.bazel"}},
	}})
	if err != nil {
		t.Fatalf("encode the older head's report: %v", err)
	}
	if _, _, err := cireport.Insert(context.Background(), rig.Database.Pool, cireport.Report{
		Project: apitest.SpecResultsProject, Repository: apitest.SpecResultsRepository, RepositoryID: 1, RepositoryOwnerID: 2,
		Commit: older, TestedCommit: testReportMerge, Workflow: ".github/workflows/ci.yaml", Publisher: ".github/workflows/test-report.yaml",
		Event: "pull_request", Ref: "refs/pull/12/merge", CheckRunID: 5, RunID: 5, RunAttempt: 1, RunKind: "pull_request",
		Branch: "legion/work", PullRequest: testReportPull, PayloadSHA256: strings.Repeat("5", 64), Payload: payload,
	}, []cireport.Binding{{Issue: issue, Block: "k1", Revision: revision, TestID: "//pkg:proves_test", Outcome: "pass", Branch: "legion/work"}}); err != nil {
		t.Fatalf("store the older head's report: %v", err)
	}
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)
	if _, err := rig.Database.Pool.Exec(context.Background(), `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, now())`,
		apitest.SpecResultsRepository, testReportPull, older); err != nil {
		t.Fatalf("record the older head: %v", err)
	}
	id := rig.pullRequestReport(t, strings.Repeat("d", 40))
	if events := rig.reportEvents(t, issue); !slices.Equal(events, []int64{id}) {
		t.Fatalf("after the new head's first report removed the older head's declaration, %s holds test_report.recorded of reports %v, want [%d]",
			issue, events, id)
	}
}

// A main report appends test_report.recorded on the issue of each pull request whose recorded
// merge commit it tested, also where it binds none of that issue's checks, and on no issue whose
// pull request merged at another commit. The same report again appends nothing.
func TestAMainReportAtAMergeCommitAppendsTheIssuesEvent(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	merged, _ := rig.issueWithCheckIn(t, apitest.SpecResultsProject, "Refunds reach the ledger")
	elsewhere, _ := rig.issueWithCheckIn(t, apitest.SpecResultsProject, "Rotate the signing keys nightly")
	declaring, revision := rig.issueWithCheckIn(t, apitest.SpecResultsProject, "Cache the tenant list")
	for _, head := range []struct {
		number             int
		sha, issue, commit string
	}{
		{21, strings.Repeat("a", 40), merged, apitest.SpecResultsCommit},
		{22, strings.Repeat("b", 40), elsewhere, specResultsOtherCommit},
	} {
		apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, head.number, head.sha, "merged", head.issue)
		if _, err := rig.Database.Pool.Exec(context.Background(), `update pull_request_heads set merge_commit_sha = $3 where repo = $1 and number = $2`,
			apitest.SpecResultsRepository, head.number, head.commit); err != nil {
			t.Fatalf("record the merge commit of pull request %d: %v", head.number, err)
		}
	}
	body := pushReport(apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: declaring, Block: "k1", Revision: revision, Outcome: "pass"})
	token := rig.token(apitest.SpecResultsCommit, nil)
	answer := rig.send(t, token, body)
	if answer.Code != http.StatusCreated {
		t.Fatalf("the main report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	id := apitest.DecodeBody[testReportReceipt](t, answer).ReportID
	if events := rig.reportEvents(t, merged); !slices.Equal(events, []int64{id}) {
		t.Fatalf("%s, whose pull request merged at the tested commit, holds test_report.recorded of reports %v, want [%d]", merged, events, id)
	}
	if events := rig.reportEvents(t, elsewhere); len(events) != 0 {
		t.Fatalf("%s, whose pull request merged at another commit, holds test_report.recorded of reports %v, want none", elsewhere, events)
	}
	if again := rig.send(t, token, body); again.Code != http.StatusCreated {
		t.Fatalf("the same main report again answered %d %s, want 201", again.Code, again.Body.String())
	}
	if events := rig.reportEvents(t, merged); !slices.Equal(events, []int64{id}) {
		t.Fatalf("after the same report again, %s holds test_report.recorded of reports %v, want [%d]", merged, events, id)
	}
}

// A report's write opens its transaction in its turn (store.Pool.BeginInTurn), and its opening
// takes the lock of its repository's test reports and then the lock of each issue the report can
// append test_report.recorded on. So a report that meets a write holding such an issue waits for
// its turn with no connection and no lock, and once that write ends it stores the report and
// appends the issue's event.
func TestATestReportWaitsItsTurnForTheIssuesItAppendsTo(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)
	token := rig.token(testReportMerge, func(token *ciphertoken.Introspection) {
		apitest.TestReportOn(token, "pull_request", "refs/pull/12/merge", apitest.TestReportProducer)
	})
	body := apitest.TestReportBody(testReportMerge, "pull_request", "pull_request", []string{testReportBase, apitest.SpecResultsCommit},
		apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"})
	request := rig.Caller.Presenting(t, http.MethodPost, "/api/v2/results", token, body)
	pool := rig.Deps.Store.Pool
	holder, err := pool.BeginInTurn(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(issue))
	})
	if err != nil {
		t.Fatalf("hold the lock of %s: %v", issue, err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	lockWaits := func() int {
		t.Helper()
		var waits int
		if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waits); err != nil {
			t.Fatalf("count the backends that wait for a lock: %v", err)
		}
		return waits
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Serve(request) }()
	testwait.Eventually(t, "the report to wait for the lock of "+issue, func() bool {
		return pool.WritersInMemoryForTest() != 0 || lockWaits() != 0
	})
	if inMemory, inPostgres := pool.WritersInMemoryForTest(), lockWaits(); inMemory == 0 || inPostgres != 0 {
		t.Errorf("while %s is held, %d writers wait for their turn with no connection and %d backends wait in Postgres for a lock; "+
			"want the report to wait for its turn, with no connection", issue, inMemory, inPostgres)
	}
	var free bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `select pg_try_advisory_xact_lock(hashtextextended('test-report:' || lower($1), 0))`,
		apitest.SpecResultsRepository).Scan(&free); err != nil {
		t.Fatalf("try the lock of %s's test reports: %v", apitest.SpecResultsRepository, err)
	}
	if !free {
		t.Errorf("the report holds the lock of %s's test reports while it waits for %s; want its opening to take both locks or neither",
			apitest.SpecResultsRepository, issue)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("end the write that holds %s: %v", issue, err)
	}
	answer := testwait.Receive(t, "the report's answer once the write that holds "+issue+" ends", answered)
	if answer.Code != http.StatusCreated {
		t.Fatalf("the report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	id := apitest.DecodeBody[testReportReceipt](t, answer).ReportID
	if events := rig.reportEvents(t, issue); !slices.Equal(events, []int64{id}) {
		t.Fatalf("%s holds test_report.recorded of reports %v, want [%d]", issue, events, id)
	}
}

// sendAtHead sends the pull request's report of run, which declares declared, and answers its
// report ID and the body of its answer. It fails unless the report was stored.
func (r *testReportRig) sendAtHead(t *testing.T, run int, declared ...apitest.TestReportDeclared) (int64, string) {
	t.Helper()
	token := r.token(testReportMerge, func(token *ciphertoken.Introspection) {
		apitest.TestReportOn(token, "pull_request", "refs/pull/12/merge", apitest.TestReportProducer)
		token.CI.RunID = strconv.Itoa(run)
	})
	body := apitest.TestReportBody(testReportMerge, "pull_request", "pull_request", []string{testReportBase, apitest.SpecResultsCommit}, declared...)
	body["run_id"] = run
	answer := r.send(t, token, body)
	if answer.Code != http.StatusCreated {
		t.Fatalf("the report of run %d answered %d %s, want 201", run, answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[testReportReceipt](t, answer).ReportID, answer.Body.String()
}

func provesK1(issue string, revision int, outcome string) apitest.TestReportDeclared {
	return apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: outcome}
}

// An older run's failure that arrives late turns the head's pass into unknown, which changes the
// head's evidence and so appends the event.
func TestALateFailureOfAnOlderRunAppendsTheEvent(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)
	first, _ := rig.sendAtHead(t, 8, provesK1(issue, revision, "pass"))
	late, _ := rig.sendAtHead(t, 7, provesK1(issue, revision, "fail"))
	if events := rig.reportEvents(t, issue); !slices.Equal(events, []int64{first, late}) {
		t.Fatalf("events %v, want [%d %d]: the late failure made the check unknown", events, first, late)
	}
}

// A report binds only checks of its own project, so an issue of another project at the head gets
// no event of it.
func TestAnIssueOfAnotherProjectGetsNoEventOfAReport(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "OTHER", "name": "Another project"}); created.Code/100 != 2 && created.Code != http.StatusConflict {
		t.Fatalf("create the project: %d %s", created.Code, created.Body.String())
	}
	issue, _ := rig.issueWithCheckIn(t, "OTHER", "Another project's work in this repository")
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)
	rig.sendAtHead(t, 8)
	if events := rig.reportEvents(t, issue); len(events) != 0 {
		t.Fatalf("%s holds test_report.recorded of reports %v of project %s, want none", issue, events, apitest.SpecResultsProject)
	}
}

// No report and an accepted list that declares nothing are the same evidence: a first report that
// declares nothing appends no event on an issue with no test-declared check.
func TestAnEmptyFirstReportAppendsNoEvent(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, _ := rig.issueWithCheck(t)
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)
	rig.sendAtHead(t, 8)
	if events := rig.reportEvents(t, issue); len(events) != 0 {
		t.Fatalf("%s, which has no test-declared check, holds test_report.recorded of reports %v, want none", issue, events)
	}
}

// Check states are kept at each head of an open pull request, so a report at a former head that
// leaves out the check's declaration marks the issue, as it does at the current head.
func TestAnOmissionAtAFormerHeadMarksTheIssue(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("moved=%t", moved), func(t *testing.T) {
			t.Parallel()
			rig := newTestReportRig(t)
			issue, revision := rig.issueWithCheck(t)
			repo := apitest.SpecResultsRepository
			apitest.WriteHeadOf(t, rig.Database, repo, testReportPull, issue, apitest.PrEventOf("opened", apitest.SpecResultsCommit, 0))
			rig.sendAtHead(t, 7, provesK1(issue, revision, "pass"))
			if moved {
				apitest.WriteHeadOf(t, rig.Database, repo, testReportPull, issue, apitest.PushOf(apitest.SpecResultsCommit, strings.Repeat("9", 40), 1))
			}
			rig.clearMarks(t, issue)
			rig.sendAtHead(t, 8)
			if marks := rig.marksOf(t, issue); marks == 0 {
				t.Fatalf("the report that leaves the declaration out at %s left no mark on %s", apitest.SpecResultsCommit, issue)
			}
		})
	}
}

// The answer names the event that the write appended and published.
func TestTheAnswerNamesTheEventItAppended(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)
	_, body := rig.sendAtHead(t, 7, provesK1(issue, revision, "pass"))
	if events := rig.reportEvents(t, issue); len(events) != 1 {
		t.Fatalf("%s holds test_report.recorded of reports %v, want one", issue, events)
	}
	if !strings.Contains(body, `"event_ids":[`) || strings.Contains(body, `"event_ids":[]`) {
		t.Errorf("the answer does not name the event the write appended: %s", body)
	}
}
