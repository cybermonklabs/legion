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
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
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
// apitest.SpecResultsRepository, with check run 97 recorded at apitest.SpecResultsCommit) on the
// server that a deployment mounts, holding apitest.TestReportSettings.
func newTestReportRig(t *testing.T) *testReportRig {
	t.Helper()
	var serving testserver.TestServerOptions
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

// testReportsPath is the address of the test reports of project in the server of newTestReportRig.
func testReportsPath(project string) string {
	return "/api/v2/projects/" + project + "/test-reports"
}

// send posts body to the test reports of the report's project under token.
func (r *testReportRig) send(t *testing.T, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.sendTo(t, apitest.SpecResultsProject, token, body)
}

// sendTo posts body to the test reports of project under token.
func (r *testReportRig) sendTo(t *testing.T, project, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.Serve(r.Caller.Presenting(t, http.MethodPost, testReportsPath(project), token, body))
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
	key, document := r.issueWithDocument(t, project, title, apitest.TourChecks)
	return key, r.revisionOf(t, key, document)
}

// issueWithDocument creates an issue of project, titled title, whose Verification document is
// verification, and answers its key and the document's ID.
func (r *testReportRig) issueWithDocument(t *testing.T, project, title, verification string) (string, string) {
	t.Helper()
	created := r.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title})
	if created.Code != http.StatusCreated {
		t.Fatalf("create an issue: %d %s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	uploaded := r.AsPerson(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": "verification.md", "content": verification})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the Verification document of %s: %d %s", key, uploaded.Code, uploaded.Body.String())
	}
	return key, apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded).Artifact.ID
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
	return r.revisionOfBlock(t, issue, document, "k1")
}

// revisionOfBlock answers the revision of check block once Dispatch has settled document, issue's
// Verification document.
func (r *testReportRig) revisionOfBlock(t *testing.T, issue, document, block string) int {
	t.Helper()
	testserver.AwaitSettled(t, r.Database, document)
	var revision int
	if err := r.Database.Pool.QueryRow(context.Background(),
		`select changed_version from document_blocks where artifact_id = $1 and block_id = $2`, document, block).Scan(&revision); err != nil {
		t.Fatalf("read the revision of %s's check %s: %v", issue, block, err)
	}
	return revision
}

// readCheck reads check of an issue through path, a v1 results read or a v2 checks read, as the
// person who made the rig's projects.
func (r *testReportRig) readCheck(t *testing.T, path, check string) declaredCheck {
	t.Helper()
	return declaredCheckOf(t, path, r.AsPerson(t, http.MethodGet, path, nil), check)
}

// readsOf are the v1 results read and the v2 checks read of issue, each at its current heads and
// at each of commits.
func readsOf(issue string, commits ...string) []string {
	v1, v2 := "/api/v1/issues/"+issue+"/results", "/api/v2/issues/"+issue+"/checks"
	reads := []string{v1, v2}
	for _, commit := range commits {
		reads = append(reads, v1+"?at="+commit, v2+"?at="+commit)
	}
	return reads
}

// bindingsOf answers the bindings of report id as issue#block test@revision, sorted.
func (r *testReportRig) bindingsOf(t *testing.T, id int64) []string {
	t.Helper()
	rows, err := r.Database.Pool.Query(context.Background(),
		`select issue_key || '#' || block_id || ' ' || test_id || '@' || revision from test_report_bindings where report_id = $1 order by 1`, id)
	if err != nil {
		t.Fatalf("read the bindings of report %d: %v", id, err)
	}
	bound, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the bindings of report %d: %v", id, err)
	}
	return bound
}

// refusedOf answers the refused bindings of receipt as issue#block test, sorted.
func refusedOf(receipt testReportReceipt) []string {
	refused := make([]string, 0, len(receipt.Refused))
	for _, refusal := range receipt.Refused {
		refused = append(refused, refusal.Issue+"#"+refusal.Block+" "+refusal.TestID)
	}
	slices.Sort(refused)
	return refused
}

// requireNoGitHubCall fails unless the rig's GitHub stand-in took no request after the first since
// it took. It then sends the stand-in one request itself and fails unless the stand-in's log holds
// it, so a log that cannot see a request does not pass as a route that made none.
func (r *testReportRig) requireNoGitHubCall(t *testing.T, since int, what string) {
	t.Helper()
	taken := r.Github.Taken()
	if len(taken) != since {
		t.Errorf("%s: the GitHub stand-in took %v, want no request", what, taken[since:])
	}
	response, err := http.Get(r.Github.URL + "/repos/" + apitest.SpecResultsRepository + "/installation")
	if err == nil {
		_ = response.Body.Close()
	}
	if after := r.Github.Taken(); err != nil || len(after) != len(taken)+1 {
		t.Errorf("the GitHub stand-in's log took %d requests for the one sent to it (%v): the check of %s could not see a GitHub call",
			len(after)-len(taken), err, what)
	}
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

// stored answers how many reports and bindings the rig holds.
func (r *testReportRig) stored(t *testing.T) (reports, bindings int) {
	t.Helper()
	return r.count(t, "test_reports"), r.count(t, "test_report_bindings")
}

// storedAttempts answers the run attempt of each stored report, oldest first.
func (r *testReportRig) storedAttempts(t *testing.T) []int {
	t.Helper()
	rows, err := r.Database.Pool.Query(context.Background(), `select run_attempt from test_reports order by id`)
	if err != nil {
		t.Fatalf("read the attempts of the stored reports: %v", err)
	}
	attempts, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the attempts of the stored reports: %v", err)
	}
	return attempts
}

// A report whose run, attempt, event or repository differs from its token's claims is 403
// REPORT_NOT_THE_RUNS and stores nothing: a publisher sends only its own attempt's report, so a
// payload of one attempt sent with another attempt's token is refused, whichever attempt is the
// earlier, and no workflow_dispatch run reports.
func TestAReportIsTakenOnlyForItsTokensAttempt(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	for _, row := range []struct {
		name  string
		token func(*ciphertoken.Introspection)
		body  func(map[string]any)
	}{
		{name: "attempt 2 under attempt 1's token", body: func(body map[string]any) { body["run_attempt"] = 2 }},
		{name: "attempt 1 under attempt 2's token", token: func(token *ciphertoken.Introspection) { token.CI.RunAttempt = "2" }},
		{name: "another run", body: func(body map[string]any) { body["run_id"] = 8 }},
		{name: "another event", body: func(body map[string]any) { body["event"] = "workflow_dispatch" }},
		{name: "another repository", body: func(body map[string]any) { body["repository"] = "example-org/other" }},
		{name: "another kind of run", body: func(body map[string]any) { body["run_kind"] = "group" }},
	} {
		body := pushReport()
		if row.body != nil {
			row.body(body)
		}
		answer := rig.send(t, rig.token(apitest.SpecResultsCommit, row.token), body)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusForbidden || refusal.Code != "REPORT_NOT_THE_RUNS" {
			t.Errorf("%s: answered %d %s, want 403 REPORT_NOT_THE_RUNS", row.name, answer.Code, answer.Body.String())
		}
		if reports, bindings := rig.stored(t); reports != 0 || bindings != 0 {
			t.Errorf("%s: the rig holds %d reports of attempts %v and %d bindings, want none", row.name, reports, rig.storedAttempts(t), bindings)
		}
	}
	rig.requireNothingStored(t, "a report of another attempt")
}

// A report counts only from the run that its results token's GitHub claims name, with no GitHub
// read: another attempt, a credential that is no results token (a person's or an agent's), a group
// run that no staging record names, and a report whose own repository, run, attempt, event or
// tested commit differs from the token's claims each store nothing; and so does a token whose
// repository ID is not the one that the repository's settings name, or that names none.
func TestATestReportIsTakenOnlyFromItsVerifiedRun(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	path := testReportsPath(apitest.SpecResultsProject)
	fromRun := func(change func(*ciphertoken.Introspection), edit func(map[string]any)) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			body := pushReport(provesK1(issue, revision, "pass"))
			if edit != nil {
				edit(body)
			}
			return rig.send(t, rig.token(apitest.SpecResultsCommit, change), body)
		}
	}
	agent := rig.AgentOf(t, apitest.BrokerTestPerson, apitest.SpecResultsProject)
	github := len(rig.Github.Taken())
	for _, row := range []struct {
		name   string
		send   func() *httptest.ResponseRecorder
		status int
		code   string
	}{
		{"another attempt", fromRun(nil, func(body map[string]any) { body["run_attempt"] = 2 }), http.StatusForbidden, "REPORT_NOT_THE_RUNS"},
		{"a person's credential", func() *httptest.ResponseRecorder {
			return rig.AsPerson(t, http.MethodPost, path, pushReport(provesK1(issue, revision, "pass")))
		}, http.StatusForbidden, "RESULTS_SCOPE_REQUIRED"},
		{"an agent's credential", func() *httptest.ResponseRecorder {
			return agent(http.MethodPost, path, pushReport(provesK1(issue, revision, "pass")))
		}, http.StatusForbidden, "RESULTS_SCOPE_REQUIRED"},
		{"a group run that no staging record names", fromRun(func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "push", "refs/heads/automation/merge-bot/00000000-0000-4000-8000-000000000001/1", apitest.TestReportProducer)
		}, func(body map[string]any) { body["run_kind"] = "group" }), http.StatusForbidden, "REPORT_SOURCE_REFUSED"},
		{"another repository in the report", fromRun(nil, func(body map[string]any) { body["repository"] = "example-org/other" }), http.StatusForbidden, "REPORT_NOT_THE_RUNS"},
		{"another run in the report", fromRun(nil, func(body map[string]any) { body["run_id"] = 8 }), http.StatusForbidden, "REPORT_NOT_THE_RUNS"},
		{"another event in the report", fromRun(nil, func(body map[string]any) { body["event"] = "merge_group" }), http.StatusForbidden, "REPORT_NOT_THE_RUNS"},
		{"another tested commit in the report", fromRun(nil, func(body map[string]any) { body["commit"] = specResultsOtherCommit }), http.StatusForbidden, "COMMIT_NOT_THE_RUNS"},
		{"another repository ID", fromRun(func(token *ciphertoken.Introspection) { token.CI.RepositoryID = "4243" }, nil), http.StatusForbidden, "REPORT_SOURCE_REFUSED"},
		{"a token with no repository ID", fromRun(func(token *ciphertoken.Introspection) {
			token.CI.RepositoryID, token.CI.RepositoryOwnerID, token.CI.CallingWorkflowRef = "", "", ""
		}, nil), http.StatusForbidden, "REPORT_SOURCE_REFUSED"},
	} {
		answer := row.send()
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != row.status || refusal.Code != row.code {
			t.Errorf("%s: answered %d %s, want %d %s", row.name, answer.Code, answer.Body.String(), row.status, row.code)
		}
		if reports, bindings := rig.stored(t); reports != 0 || bindings != 0 {
			t.Errorf("%s: the rig holds %d reports and %d bindings, want none", row.name, reports, bindings)
		}
	}
	rig.requireNoGitHubCall(t, github, "a report refused for its run")
}

// A declaration list is complete only with its tree ID, the count of its declarations, and each
// file it read with that file's blob ID, and their count. A report whose list's counts or outcomes
// do not hold, one of whose files names an empty blob ID, or that names a test longer than 1,024
// bytes, is 400 REPORT_DECLARATIONS_INCOMPLETE and stores nothing, and its answer does not repeat
// the long name. A report with no declaration list, no tree, no file list or a file with no blob
// ID, or whose file list is not a list, does not fit the schema, so it is 400 INVALID_INPUT naming
// the member, and stores nothing either: Dispatch never reads a missing list as an empty one.
func TestADeclarationListIsCompleteOnlyWithItsTreeCountsAndBlobs(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	token := rig.token(apitest.SpecResultsCommit, nil)
	inventory := func(body map[string]any) map[string]any { return body["inventory"].(map[string]any) }
	file := func(body map[string]any) map[string]string { return inventory(body)["files"].([]map[string]string)[0] }
	for name, change := range map[string]func(map[string]any){
		"a declaration count too low": func(body map[string]any) { inventory(body)["declaration_count"] = 0 },
		"a file count too high":       func(body map[string]any) { inventory(body)["file_count"] = 2 },
		"an outcome of no declared test": func(body map[string]any) {
			body["outcomes"] = []map[string]string{{"test_id": "//pkg:undeclared_test", "outcome": "pass"}}
		},
		"a file whose blob ID is empty": func(body map[string]any) { file(body)["blob"] = "" },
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
	for _, row := range []struct {
		name, member string
		change       func(map[string]any)
	}{
		{"no declaration list", "inventory", func(body map[string]any) { delete(body, "inventory") }},
		{"no tree", "tree", func(body map[string]any) { delete(inventory(body), "tree") }},
		{"no file list", "files", func(body map[string]any) { delete(inventory(body), "files") }},
		{"a file list that is not a list", "files", func(body map[string]any) { inventory(body)["files"] = "pkg/BUILD.bazel" }},
		{"a file with no blob ID", "blob", func(body map[string]any) { delete(file(body), "blob") }},
	} {
		body := pushReport(apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: revision, Outcome: "pass"})
		row.change(body)
		requireRefusedNaming(t, row.name, rig.send(t, token, body), http.StatusBadRequest, "INVALID_INPUT", row.member)
	}
	rig.requireNothingStored(t, "an incomplete report")
}

// elsewhereRepositoryCheck is a Verification document whose check k1 applies to another repository
// than apitest.SpecResultsRepository alone (ci_repo).
const elsewhereRepositoryCheck = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" ci_repo=\"example-org/other\"}\n" +
	"Another repository records a result against a check.\n:::\n"

// A binding counts only in its check's scope, and a declaration that is no check's binding is
// refused beside the valid ones. A results token reaches only its own project, so its report binds
// no check of another project, even one that is not private; a check whose ci_repo names another
// repository leaves the report's repository out of its scope; and a block that the issue does not
// hold is no check. Each of those declarations is refused: the receipt names each of them in
// refused[] and names no revision of them. The same report's declaration of its own project's
// check, in scope, is bound.
func TestAnOutOfScopeBindingIsRefusedAndItsValidSiblingIsKept(t *testing.T) {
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
	elsewhere, elsewhereDocument := rig.issueWithDocument(t, apitest.SpecResultsProject, "A check of another repository", elsewhereRepositoryCheck)
	elsewhereRevision := rig.revisionOf(t, elsewhere, elsewhereDocument)
	answer := rig.send(t, rig.token(apitest.SpecResultsCommit, nil), pushReport(
		apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: own, Block: "k1", Revision: revision, Outcome: "pass"},
		apitest.TestReportDeclared{TestID: "//pkg:theirs_test", File: "pkg/BUILD.bazel", Issue: theirs, Block: "k1", Revision: theirRevision, Outcome: "pass"},
		apitest.TestReportDeclared{TestID: "//pkg:elsewhere_test", File: "pkg/BUILD.bazel", Issue: elsewhere, Block: "k1", Revision: elsewhereRevision, Outcome: "pass"},
		apitest.TestReportDeclared{TestID: "//pkg:missing_test", File: "pkg/BUILD.bazel", Issue: own, Block: "k9", Revision: 1, Outcome: "pass"},
	))
	if answer.Code != http.StatusCreated {
		t.Fatalf("the report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	receipt := apitest.DecodeBody[testReportReceipt](t, answer)
	want := []string{theirs + "#k1 //pkg:theirs_test", elsewhere + "#k1 //pkg:elsewhere_test", own + "#k9 //pkg:missing_test"}
	slices.Sort(want)
	if refused := refusedOf(receipt); !slices.Equal(refused, want) || len(receipt.Stale) != 0 {
		t.Fatalf("the receipt is %s, want a report that refuses %v and names no revision of them", answer.Body.String(), want)
	}
	if bound := rig.bindingsOf(t, receipt.ReportID); !slices.Equal(bound, []string{fmt.Sprintf("%s#k1 //pkg:proves_test@%d", own, revision)}) {
		t.Fatalf("the report binds %v, want %s's check k1 alone", bound, own)
	}
}

// jobNamedChecks is a Verification document whose check k1 a CI job proves (ci_check), beside a
// check k2 that no job proves.
const jobNamedChecks = ":::check{#k1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\n" +
	"The server builds at the head.\n:::\n\n" +
	":::check{#k2 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result against a check.\n:::\n"

// Until ci_check's removal, a binding to a check that still carries ci_check is refused and listed
// in refused[], and the rest of the report stands: its binding of another check is stored. Once a
// new revision of the check drops ci_check, a tag that names that revision binds, and a tag that
// names the revision before the removal is kept, named in stale[], and gives the check no pass.
func TestABindingToAJobNamedCheckIsRefusedAndTheRestStands(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, document := rig.issueWithDocument(t, apitest.SpecResultsProject, "A check a job proves", jobNamedChecks)
	named, sibling := rig.revisionOfBlock(t, issue, document, "k1"), rig.revisionOfBlock(t, issue, document, "k2")
	answer := rig.send(t, rig.token(specResultsOtherCommit, nil), apitest.TestReportBody(specResultsOtherCommit, "main", "push", nil,
		apitest.TestReportDeclared{TestID: "//pkg:job_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: named, Outcome: "pass"},
		apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k2", Revision: sibling, Outcome: "pass"},
	))
	if answer.Code != http.StatusCreated {
		t.Fatalf("the report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	receipt := apitest.DecodeBody[testReportReceipt](t, answer)
	if refused := refusedOf(receipt); !slices.Equal(refused, []string{issue + "#k1 //pkg:job_test"}) || len(receipt.Stale) != 0 {
		t.Fatalf("the receipt is %s, want a report that refuses %s's k1, which carries ci_check, and names no revision", answer.Body.String(), issue)
	}
	if bound := rig.bindingsOf(t, receipt.ReportID); !slices.Equal(bound, []string{fmt.Sprintf("%s#k2 //pkg:proves_test@%d", issue, sibling)}) {
		t.Fatalf("the report binds %v, want %s's k2 alone", bound, issue)
	}

	removed := rig.revisionOf(t, issue, apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md",
		strings.Replace(jobNamedChecks, ` ci_check="go-checks"`, "", 1)).Artifact.ID)
	if removed <= named {
		t.Fatalf("check k1 is at revision %d after ci_check's removal, want a revision above %d", removed, named)
	}
	apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)
	id, body := rig.sendAtHead(t, 8,
		apitest.TestReportDeclared{TestID: "//pkg:new_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: removed, Outcome: "pass"},
		apitest.TestReportDeclared{TestID: "//pkg:old_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: named, Outcome: "pass"},
	)
	var after testReportReceipt
	if err := json.Unmarshal([]byte(body), &after); err != nil {
		t.Fatalf("decode the receipt %s: %v", body, err)
	}
	if len(after.Refused) != 0 || len(after.Stale) != 1 || after.Stale[0].TestID != "//pkg:old_test" || after.Stale[0].Revision != named ||
		after.Stale[0].CurrentRevision != removed {
		t.Fatalf("the receipt after the removal is %s, want no refusal, and //pkg:old_test named stale at %d, k1's revision %d", body, named, removed)
	}
	wantBound := []string{fmt.Sprintf("%s#k1 //pkg:new_test@%d", issue, removed), fmt.Sprintf("%s#k1 //pkg:old_test@%d", issue, named)}
	if bound := rig.bindingsOf(t, id); !slices.Equal(bound, wantBound) {
		t.Fatalf("the report after the removal binds %v, want %v", bound, wantBound)
	}
	wantTests := []declaredTest{
		{TestID: "//pkg:new_test", Outcome: "pass", Revision: removed, Freshness: "fresh"},
		{TestID: "//pkg:old_test", Outcome: "pass", Revision: named, Freshness: "stale"},
	}
	for _, path := range readsOf(issue, apitest.SpecResultsCommit) {
		k1 := rig.readCheck(t, path, "k1")
		if k1.PassStands.Answer == "yes" || k1.Report == nil || k1.Report.State != "stale" || !slices.Equal(k1.Report.Tests, wantTests) {
			t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want no pass, and a stale report with tests %+v", path, k1.PassStands, k1.Report, wantTests)
		}
	}
}

// A merge_group run of a producer that the repository's settings let report merge groups reports
// only at a merge group commit that Dispatch recorded from GitHub's merge_group event for the run's
// ref. There its binding to a check that declares a test and names no CI job is stored; its binding
// to a check that carries ci_check is refused and named in refused[], so at the member pull
// request's head that check has no report answer and still needs its CI job's pass. The same
// report at a group commit that Dispatch did not record is 503 REPORT_NOT_BOUND and stores nothing.
func TestAMergeGroupReportIsTakenOnlyAtARecordedGroupCommitAndLeavesAJobNamedCheckToItsMembersHead(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	repo := apitest.SpecResultsRepository
	if producer, held := rig.Deps.RepositorySettings[repo].Producer(apitest.TestReportMergeGroupProducer); !held || !producer.MergeGroup {
		t.Fatalf("the settings of %s name %s as %+v (%t), want a producer that reports merge groups", repo, apitest.TestReportMergeGroupProducer, producer, held)
	}
	issue, document := rig.issueWithDocument(t, apitest.SpecResultsProject, "A check a job proves", jobNamedChecks)
	named, declaring := rig.revisionOfBlock(t, issue, document, "k1"), rig.revisionOfBlock(t, issue, document, "k2")
	apitest.WriteHead(t, rig.Database, repo, testReportPull, apitest.SpecResultsCommit, "open", issue)
	queueRef := "refs/heads/gh-readonly-queue/main/pr-12-" + testReportBase
	if _, err := rig.Database.Pool.Exec(context.Background(), `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, $3, $4)`,
		repo, testReportMerge, queueRef, testReportBase); err != nil {
		t.Fatalf("record the merge_group event: %v", err)
	}
	groupAt := func(commit string, run int) (string, map[string]any) {
		token := rig.token(commit, func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "merge_group", queueRef, apitest.TestReportMergeGroupProducer)
			token.CI.RunID = strconv.Itoa(run)
		})
		body := apitest.TestReportBody(commit, "group", "merge_group", nil,
			apitest.TestReportDeclared{TestID: "//pkg:job_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k1", Revision: named, Outcome: "pass"},
			apitest.TestReportDeclared{TestID: "//pkg:proves_test", File: "pkg/BUILD.bazel", Issue: issue, Block: "k2", Revision: declaring, Outcome: "pass"},
		)
		body["run_id"] = run
		return token, body
	}

	token, body := groupAt(testReportMerge, 8)
	answer := rig.send(t, token, body)
	if answer.Code != http.StatusCreated {
		t.Fatalf("the report at the recorded group commit answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	receipt := apitest.DecodeBody[testReportReceipt](t, answer)
	var commit, kind string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select commit_sha, run_kind from test_reports where id = $1`, receipt.ReportID).Scan(&commit, &kind); err != nil {
		t.Fatalf("read the stored report: %v", err)
	}
	if commit != testReportMerge || kind != "group" {
		t.Fatalf("stored commit %s kind %s, want the group commit %s of a group run", commit, kind, testReportMerge)
	}
	if bound := rig.bindingsOf(t, receipt.ReportID); !slices.Equal(bound, []string{fmt.Sprintf("%s#k2 //pkg:proves_test@%d", issue, declaring)}) {
		t.Fatalf("the group report binds %v, want %s's k2 alone, which declares a test and names no CI job", bound, issue)
	}
	if refused := refusedOf(receipt); !slices.Equal(refused, []string{issue + "#k1 //pkg:job_test"}) || len(receipt.Stale) != 0 {
		t.Fatalf("the receipt is %s, want a report that refuses %s's k1, which carries ci_check, and names no revision", answer.Body.String(), issue)
	}
	for _, path := range readsOf(issue, apitest.SpecResultsCommit) {
		if k1 := rig.readCheck(t, path, "k1"); k1.PassStands.Answer == "yes" || k1.Report != nil {
			t.Errorf("%s: k1 at the member's head answers pass_stands %+v and report %+v, want no report answer and no pass: it still needs its CI job's pass",
				path, k1.PassStands, k1.Report)
		}
	}

	reports, bindings := rig.stored(t)
	const unrecorded = "3333333333333333333333333333333333333333"
	token, body = groupAt(unrecorded, 9)
	rig.RefusedWith(t, rig.send(t, token, body), http.StatusServiceUnavailable, "REPORT_NOT_BOUND")
	if afterReports, afterBindings := rig.stored(t); afterReports != reports || afterBindings != bindings {
		t.Fatalf("the report at a group commit Dispatch did not record left %d reports and %d bindings, want the %d and %d held before it",
			afterReports, afterBindings, reports, bindings)
	}
}

// nameProducer adds workflow to the producers that the settings of apitest.SpecResultsRepository
// name, as a change of DISPATCH_REPOSITORY_SETTINGS alone does.
func (r *testReportRig) nameProducer(workflow string) {
	settings := r.Deps.RepositorySettings
	repository := settings[apitest.SpecResultsRepository]
	producer := repository.Producers[0]
	producer.Workflow, producer.MergeGroup = workflow, false
	repository.Producers = append(slices.Clone(repository.Producers), producer)
	settings[apitest.SpecResultsRepository] = repository
}

// Only the repository's publisher at its default branch, called by a producer the repository's
// settings name, reports; and only from a push to the default branch, a recorded merge bot staging
// push, a pull request's merge ref or a merge group the settings allow. Every other run is 403
// REPORT_SOURCE_REFUSED and stores nothing; the same report of a calling workflow that the settings
// do not name is taken once a change of the settings alone names it. A merge group commit that
// Dispatch did not record is refused with a retry answer and stores nothing, and the same report
// is taken once Dispatch recorded it, of a producer the settings let report merge groups. The route
// makes no GitHub call. At a pull request head, two publisher jobs of one attempt that send
// different reports conflict, so neither gives a pass; and a declaring test with no outcome reads
// not_run and does not withhold another attempt's pass at that head.
func TestTheReportRouteTakesOnlyTheProducersTheSettingsName(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	repo := apitest.SpecResultsRepository
	const nightly = ".github/workflows/nightly.yaml"
	fromNightly := func(token *ciphertoken.Introspection) {
		token.CI.CallingWorkflowRef = repo + "/" + nightly + "@refs/heads/main"
	}
	github := len(rig.Github.Taken())
	for _, row := range []struct {
		name        string
		change      func(*ciphertoken.Introspection)
		kind, event string
	}{
		{name: "a calling workflow that is no producer", change: fromNightly},
		{name: "the publisher's copy on another branch", change: func(token *ciphertoken.Introspection) {
			token.CI.WorkflowRef = repo + "/" + apitest.TestReportPublisher + "@refs/heads/topic"
		}},
		{name: "another reusable workflow", change: func(token *ciphertoken.Introspection) {
			token.Session = "ci-results:" + repo + "/.github/workflows/ci-results.yaml"
			token.CI.WorkflowRef = repo + "/.github/workflows/ci-results.yaml@refs/heads/main"
		}},
		{name: "a workflow_dispatch run on main", change: func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "workflow_dispatch", "refs/heads/main", apitest.TestReportProducer)
		}, event: "workflow_dispatch"},
		{name: "a push to another branch", change: func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "push", "refs/heads/topic", apitest.TestReportProducer)
		}},
		{name: "a merge group run of a producer the settings keep from merge groups", change: func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "merge_group", "refs/heads/gh-readonly-queue/main/pr-12-"+testReportBase, apitest.TestReportProducer)
		}, kind: "group", event: "merge_group"},
		{name: "a push to a merge bot staging branch the bot did not record", change: func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "push", "refs/heads/automation/merge-bot/00000000-0000-4000-8000-000000000001/1", apitest.TestReportProducer)
		}, kind: "group"},
	} {
		body := apitest.TestReportBody(apitest.SpecResultsCommit, cmp.Or(row.kind, "main"), cmp.Or(row.event, "push"), nil)
		answer := rig.send(t, rig.token(apitest.SpecResultsCommit, row.change), body)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusForbidden || refusal.Code != "REPORT_SOURCE_REFUSED" {
			t.Errorf("%s: answered %d %s, want 403 REPORT_SOURCE_REFUSED", row.name, answer.Code, answer.Body.String())
		}
		if reports, bindings := rig.stored(t); reports != 0 || bindings != 0 {
			t.Errorf("%s: the rig holds %d reports and %d bindings, want none", row.name, reports, bindings)
		}
	}
	rig.requireNothingStored(t, "a report of a run the settings do not name")

	queueRef := "refs/heads/gh-readonly-queue/main/pr-12-" + testReportBase
	mergeGroup := func(token *ciphertoken.Introspection) {
		apitest.TestReportOn(token, "merge_group", queueRef, apitest.TestReportMergeGroupProducer)
		token.CI.RunID = "8"
	}
	groupReport := apitest.TestReportBody(testReportMerge, "group", "merge_group", nil)
	groupReport["run_id"] = 8
	rig.RefusedWith(t, rig.send(t, rig.token(testReportMerge, mergeGroup), groupReport), http.StatusServiceUnavailable, "REPORT_NOT_BOUND")
	rig.requireNothingStored(t, "a merge group report of a commit Dispatch did not record")
	if _, err := rig.Database.Pool.Exec(context.Background(), `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, $3, $4)`,
		repo, testReportMerge, queueRef, testReportBase); err != nil {
		t.Fatalf("record the merge_group event: %v", err)
	}
	if answer := rig.send(t, rig.token(testReportMerge, mergeGroup), groupReport); answer.Code != http.StatusCreated {
		t.Errorf("the recorded merge group's report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	rig.nameProducer(nightly)
	if answer := rig.send(t, rig.token(apitest.SpecResultsCommit, fromNightly), pushReport()); answer.Code != http.StatusCreated {
		t.Errorf("the report of %s, once the settings alone name it a producer, answered %d %s, want 201", nightly, answer.Code, answer.Body.String())
	}
	rig.requireNoGitHubCall(t, github, "the report route")

	t.Run("two publisher jobs of one attempt that send different reports", func(t *testing.T) {
		t.Parallel()
		rig := newTestReportRig(t)
		issue, revision := rig.issueWithCheck(t)
		apitest.WriteHead(t, rig.Database, repo, testReportPull, apitest.SpecResultsCommit, "open", issue)
		github := len(rig.Github.Taken())
		rig.pullRequestReport(t, apitest.TestReportTree, provesK1(issue, revision, "pass"))
		rig.pullRequestReport(t, strings.Repeat("d", 40), provesK1(issue, revision, "pass"))
		for _, path := range readsOf(issue, apitest.SpecResultsCommit) {
			k1 := rig.readCheck(t, path, "k1")
			if k1.PassStands.Answer == "yes" || k1.Report == nil || k1.Report.State != "unknown" || k1.Report.RunID != 7 {
				t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want no pass: run 7's attempt 1 sent two different reports", path, k1.PassStands, k1.Report)
			}
		}
		rig.requireNoGitHubCall(t, github, "two reports of one attempt")
	})
	t.Run("a declaring test with no outcome", func(t *testing.T) {
		t.Parallel()
		rig := newTestReportRig(t)
		issue, revision := rig.issueWithCheck(t)
		apitest.WriteHead(t, rig.Database, repo, testReportPull, apitest.SpecResultsCommit, "open", issue)
		github := len(rig.Github.Taken())
		attempt := func(n int, outcome string) {
			t.Helper()
			token := rig.token(testReportMerge, func(token *ciphertoken.Introspection) {
				apitest.TestReportOn(token, "pull_request", "refs/pull/12/merge", apitest.TestReportProducer)
				token.CI.RunAttempt = strconv.Itoa(n)
			})
			body := apitest.TestReportBody(testReportMerge, "pull_request", "pull_request", []string{testReportBase, apitest.SpecResultsCommit}, provesK1(issue, revision, outcome))
			body["run_attempt"] = n
			if answer := rig.send(t, token, body); answer.Code != http.StatusCreated {
				t.Fatalf("the report of attempt %d answered %d %s, want 201", n, answer.Code, answer.Body.String())
			}
		}
		attempt(2, "")
		notRun := []declaredTest{{TestID: "//pkg:proves_test", Outcome: "not_run", Revision: revision, Freshness: "fresh"}}
		for _, path := range readsOf(issue, apitest.SpecResultsCommit) {
			k1 := rig.readCheck(t, path, "k1")
			if k1.PassStands.Answer == "yes" || k1.Report == nil || k1.Report.State != "not_run" || k1.Report.RunAttempt != 2 || !slices.Equal(k1.Report.Tests, notRun) {
				t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want attempt 2's not_run with tests %+v", path, k1.PassStands, k1.Report, notRun)
			}
		}
		attempt(1, "pass")
		for _, path := range readsOf(issue, apitest.SpecResultsCommit) {
			k1 := rig.readCheck(t, path, "k1")
			if k1.PassStands.Answer != "yes" || k1.Report == nil || k1.Report.State != "pass" || k1.Report.RunAttempt != 1 {
				t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want attempt 1's pass, which attempt 2's test with no outcome does not withhold", path, k1.PassStands, k1.Report)
			}
		}
		rig.requireNoGitHubCall(t, github, "a report with a declaring test that has no outcome")
	})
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
	person := rig.AsPerson(t, http.MethodPost, testReportsPath(apitest.SpecResultsProject), pushReport())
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

// The project of a report is the path's. A body that names kind or project, members that a report
// does not declare, is 400 INVALID_INPUT with a message that names the member, and stores nothing.
func TestAReportThatNamesKindOrProjectIsRefusedNamingTheMember(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	token := rig.token(apitest.SpecResultsCommit, nil)
	for member, value := range map[string]any{"kind": "test_report", "project": apitest.SpecResultsProject} {
		body := pushReport()
		body[member] = value
		requireRefusedNaming(t, member+" in the body", rig.send(t, token, body), http.StatusBadRequest, "INVALID_INPUT", member)
	}
	rig.requireNothingStored(t, "a report that names kind or project")
}

// A results token writes the reports of its own project alone: another project's path, whether or not
// that project exists or is private, is 403 PROJECT_SCOPE, before the report's repository is held to
// the project's, and stores nothing.
func TestAReportGoesToItsTokensProjectAlone(t *testing.T) {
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
	for name, project := range map[string]string{
		"another project that is not private":               other,
		"a project that does not exist":                     "NOPE",
		"a private project the token's person does not see": hidden,
	} {
		t.Run(name, func(t *testing.T) {
			rig.RefusedWith(t, rig.sendTo(t, project, token, pushReport()), http.StatusForbidden, "PROJECT_SCOPE")
		})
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

// The same report sent again with its members in another order answers its first receipt and stores
// nothing more. The stored report is of the path's project.
func TestTheSameReportInAnotherOrderAnswersItsFirstReceipt(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	token := rig.token(apitest.SpecResultsCommit, nil)
	first := rig.send(t, token, pushReport(provesK1(issue, revision, "pass")))
	if first.Code != http.StatusCreated {
		t.Fatalf("the report answered %d %s, want 201", first.Code, first.Body.String())
	}
	raw := reversedJSON(t, pushReport(provesK1(issue, revision, "pass")))
	if !bytes.HasPrefix(raw, []byte(`{"run_kind":`)) {
		t.Fatalf("the report sent again is %s, want its members in reverse order", raw)
	}
	resent := rig.send(t, token, raw)
	if resent.Code != http.StatusCreated || resent.Body.String() != first.Body.String() {
		t.Fatalf("the same report in another order answered %d %s, want 201 with its first receipt %s",
			resent.Code, resent.Body.String(), first.Body.String())
	}
	if reports := rig.count(t, "test_reports"); reports != 1 {
		t.Fatalf("the same report sent twice is stored %d times, want once", reports)
	}
	var project string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select project from test_reports`).Scan(&project); err != nil {
		t.Fatalf("read the stored report: %v", err)
	}
	if project != apitest.SpecResultsProject {
		t.Fatalf("the stored report is of project %q, want %s", project, apitest.SpecResultsProject)
	}
}

// A test report has no dry run. dry_run in the query is 400 QUERY_KEY_UNKNOWN naming it, since the
// route declares no query, and dry_run in the body, true or false, is 400 INVALID_INPUT naming it.
// Neither stores anything.
func TestATestReportRefusesADryRun(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	token := rig.token(apitest.SpecResultsCommit, nil)
	query := rig.Serve(rig.Caller.Presenting(t, http.MethodPost, testReportsPath(apitest.SpecResultsProject)+"?dry_run=true", token, pushReport()))
	requireRefusedNaming(t, "dry_run=true in the query", query, http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "dry_run")
	for _, value := range []bool{true, false} {
		body := pushReport()
		body["dry_run"] = value
		requireRefusedNaming(t, fmt.Sprintf("dry_run %t in the body", value), rig.send(t, token, body), http.StatusBadRequest, "INVALID_INPUT", "dry_run")
	}
	rig.requireNothingStored(t, "a report that asks for a dry run")
}

// A pull request run's report of merge commit M decides head H, M's second parent (spec R11a
// (1)). The report is bound to H only when Dispatch recorded the token's check run on H and H as a
// head of the pull request: until the check run is recorded it is 503 CHECK_RUN_UNREADABLE, and the
// same report is taken once it is; a check run on another commit is 403 CHECK_RUN_NOT_THE_RUNS, and
// a head Dispatch has not recorded is 503 REPORT_NOT_BOUND. H makes the declaring test pass alone:
// the run of the former head X tested H, the merge commit of X, and passed. M, the merge of H into
// the base, makes it fail, so the check fails at H, and the read at H names M as the tested commit.
func TestAPullRequestReportOfTheMergeCommitDecidesItsHead(t *testing.T) {
	t.Parallel()
	rig := newTestReportRig(t)
	issue, revision := rig.issueWithCheck(t)
	head, former := apitest.SpecResultsCommit, specResultsOtherCommit
	pullToken := func(tested string, run int, checkRun string) string {
		return rig.token(tested, func(token *ciphertoken.Introspection) {
			apitest.TestReportOn(token, "pull_request", "refs/pull/12/merge", apitest.TestReportProducer)
			token.CI.RunID, token.CI.CheckRunID = strconv.Itoa(run), checkRun
		})
	}
	report := func(tested string, run int, parent, outcome string) map[string]any {
		body := apitest.TestReportBody(tested, "pull_request", "pull_request", []string{testReportBase, parent}, provesK1(issue, revision, outcome))
		body["run_id"] = run
		return body
	}

	rig.RefusedWith(t, rig.send(t, pullToken(testReportMerge, 8, "98"), report(testReportMerge, 8, head, "fail")), http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
	rig.RefusedWith(t, rig.send(t, pullToken(testReportMerge, 7, "97"), report(testReportMerge, 7, former, "fail")), http.StatusForbidden, "CHECK_RUN_NOT_THE_RUNS")
	rig.RefusedWith(t, rig.send(t, pullToken(testReportMerge, 7, "97"), report(testReportMerge, 7, head, "fail")), http.StatusServiceUnavailable, "REPORT_NOT_BOUND")
	rig.RefusedWith(t, rig.send(t, pullToken(testReportMerge, 7, "97"), apitest.TestReportBody(testReportMerge, "pull_request", "pull_request", []string{head})),
		http.StatusBadRequest, "INVALID_INPUT")
	rig.RefusedWith(t, rig.send(t, pullToken(testReportMerge, 7, "97"), apitest.TestReportBody(testReportMerge, "main", "pull_request", nil)),
		http.StatusForbidden, "REPORT_NOT_THE_RUNS")
	rig.requireNothingStored(t, "a pull request's report that is not bound")

	apitest.WriteHeadOf(t, rig.Database, apitest.SpecResultsRepository, testReportPull, issue, apitest.PrEventOf("opened", former, 0))
	apitest.WriteHeadOf(t, rig.Database, apitest.SpecResultsRepository, testReportPull, issue, apitest.PushOf(former, head, 10))
	answer := rig.send(t, pullToken(testReportMerge, 7, "97"), report(testReportMerge, 7, head, "fail"))
	if answer.Code != http.StatusCreated {
		t.Fatalf("the bound report answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	firstBody := answer.Body.String()
	var commit, tested, kind, branch string
	var pullRequest int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select commit_sha, tested_sha, run_kind, branch, pull_request from test_reports where id = $1`,
		apitest.DecodeBody[testReportReceipt](t, answer).ReportID).Scan(&commit, &tested, &kind, &branch, &pullRequest); err != nil {
		t.Fatalf("read the stored report: %v", err)
	}
	if commit != head || tested != testReportMerge || kind != "pull_request" || branch != "legion/work" || pullRequest != testReportPull {
		t.Fatalf("stored commit %s tested %s kind %s branch %s pull request %d, want H %s tested at M %s on legion/work for pull request %d",
			commit, tested, kind, branch, pullRequest, head, testReportMerge, testReportPull)
	}
	rig.CI.Runs(apitest.SpecResultCheckRun(98, "go-checks", head))
	if retried := rig.send(t, pullToken(testReportMerge, 8, "98"), report(testReportMerge, 8, head, "fail")); retried.Code != http.StatusCreated {
		t.Fatalf("the report refused before its check run was recorded answered %d %s once it was, want 201", retried.Code, retried.Body.String())
	}
	// The run of the former head X tested H, the merge commit of X, and passed: a report whose
	// tested commit is H, bound to X.
	rig.CI.Runs(cieventstest.Run{Repo: apitest.SpecResultsRepository, SHA: former, ID: 96, SuiteID: 6, Name: "go-checks", Status: "in_progress"})
	if alone := rig.send(t, pullToken(head, 6, "96"), report(head, 6, former, "pass")); alone.Code != http.StatusCreated {
		t.Fatalf("the report of X's run, which tested H, answered %d %s, want 201", alone.Code, alone.Body.String())
	}
	for _, path := range readsOf(issue, head) {
		k1 := rig.readCheck(t, path, "k1")
		if k1.PassStands.Answer != "no" || k1.Report == nil || k1.Report.State != "fail" || k1.Report.Commit != head || k1.Report.TestedCommit != testReportMerge {
			t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want no, and M's failure at H, which names M %.7s as the tested commit",
				path, k1.PassStands, k1.Report, testReportMerge)
		}
	}
	for _, path := range readsOf(issue, former)[2:] {
		if k1 := rig.readCheck(t, path, "k1"); k1.Report == nil || k1.Report.State != "pass" || k1.Report.Commit != former || k1.Report.TestedCommit != head {
			t.Errorf("%s: k1's report at X is %+v, want the pass of X's run, which names H %.7s as the tested commit", path, k1.Report, head)
		}
	}

	// Dispatch prunes the head of a closed pull request: the same report sent again still answers
	// its first receipt, which it reads before the records it was bound by. The replay appends no
	// event, so the write recipients its answer names can differ from the first answer's; the
	// receipt, its report, refusals and stale bindings, is the same.
	reports := rig.count(t, "test_reports")
	if _, err := rig.Database.Pool.Exec(context.Background(), `delete from pull_request_heads where repo = $1 and number = $2`,
		apitest.SpecResultsRepository, testReportPull); err != nil {
		t.Fatalf("prune the head of pull request %d: %v", testReportPull, err)
	}
	again := rig.send(t, pullToken(testReportMerge, 7, "97"), report(testReportMerge, 7, head, "fail"))
	var first, replayed testReportReceipt
	if err := json.Unmarshal([]byte(firstBody), &first); err != nil {
		t.Fatalf("decode the first receipt %s: %v", firstBody, err)
	}
	if err := json.Unmarshal(again.Body.Bytes(), &replayed); again.Code != http.StatusCreated || err != nil || replayed.ReportID != first.ReportID ||
		!slices.Equal(refusedOf(replayed), refusedOf(first)) || fmt.Sprint(replayed.Stale) != fmt.Sprint(first.Stale) {
		t.Fatalf("the same report after its head was pruned answered %d %s (%v), want 201 with the report, refusals and stale bindings of its first receipt %s",
			again.Code, again.Body.String(), err, firstBody)
	}
	if after := rig.count(t, "test_reports"); after != reports {
		t.Fatalf("the replayed report left %d reports, want the %d held before it", after, reports)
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
	request := rig.Caller.Presenting(t, http.MethodPost, testReportsPath(apitest.SpecResultsProject), token, body)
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
