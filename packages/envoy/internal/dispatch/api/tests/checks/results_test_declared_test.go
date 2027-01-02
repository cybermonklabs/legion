//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/cireport"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// declaringTest is the test that the seeded reports declare for check k1 of ACME-1.
	declaringTest      = "//pkg:proves_test"
	declaringWorkflow  = ".github/workflows/ci.yaml"
	declaringPublisher = ".github/workflows/test-report.yaml"
)

type declaredTest struct {
	TestID    string `json:"test_id"`
	Outcome   string `json:"outcome"`
	Revision  int    `json:"revision"`
	Freshness string `json:"freshness"`
}

type declaredReport struct {
	Commit       string         `json:"commit"`
	PullRequest  int            `json:"pull_request"`
	State        string         `json:"state"`
	Reason       string         `json:"reason"`
	RunID        int64          `json:"run_id"`
	RunAttempt   int            `json:"run_attempt"`
	RunKind      string         `json:"run_kind"`
	Workflow     string         `json:"workflow"`
	Publisher    string         `json:"publisher"`
	TestedCommit string         `json:"tested_commit"`
	RunURL       string         `json:"run_url"`
	Tests        []declaredTest `json:"tests"`
	MissingTests []string       `json:"missing_tests"`
}

type declaredCheck struct {
	BlockID    string                       `json:"block_id"`
	Results    []displaymodel.CheckResult   `json:"results"`
	PassStands displaymodel.CheckPassStands `json:"pass_stands"`
	Report     *declaredReport              `json:"report"`
}

// seedDeclaringReport stores a test report of pull request 70 of acme/widgets at head, from run
// run, whose one test declares check k1 of ACME-1 at revision with outcome, and marks ACME-1's
// check states owed as the report intake does.
func seedDeclaringReport(t *testing.T, database *store.Store, head string, run int64, revision int, outcome string) {
	t.Helper()
	seedDeclaringReportOf(t, database, 70, "legion/work", head, run, revision, outcome)
}

// seedDeclaringReportOf is seedDeclaringReport of pull request pull, on branch.
func seedDeclaringReportOf(t *testing.T, database *store.Store, pull int, branch, head string, run int64, revision int, outcome string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"inventory": map[string]any{
		"tree":         strings.Repeat("e", 40),
		"files":        []map[string]string{{"path": "pkg/BUILD.bazel", "blob": strings.Repeat("f", 40)}},
		"declarations": []map[string]string{{"test_id": declaringTest, "file": "pkg/BUILD.bazel"}},
	}})
	if err != nil {
		t.Fatalf("encode the report payload: %v", err)
	}
	report := cireport.Report{
		Project: apitest.MarksProject, Repository: apitest.MarksOwnRepo, RepositoryID: 7001, RepositoryOwnerID: 7002,
		Commit: head, TestedCommit: testReportMerge, Workflow: declaringWorkflow, Publisher: declaringPublisher,
		Event: "pull_request", Ref: fmt.Sprintf("refs/pull/%d/merge", pull), CheckRunID: run, RunID: run, RunAttempt: 1, RunKind: "pull_request",
		Branch: branch, PullRequest: int64(pull), PayloadSHA256: fmt.Sprintf("%064x", run), Payload: payload,
	}
	binding := cireport.Binding{Issue: apitest.CarryIssue, Block: "k1", Revision: revision, TestID: declaringTest, Outcome: outcome, Branch: branch}
	if _, _, err := cireport.Insert(t.Context(), database.Pool, report, []cireport.Binding{binding}); err != nil {
		t.Fatalf("store the report of run %d at %.7s: %v", run, head, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `select check_states_owe($1)`, apitest.CarryIssue); err != nil {
		t.Fatalf("mark %s owed: %v", apitest.CarryIssue, err)
	}
}

// revisionOfK1 answers the revision of check k1 of ACME-1 once its Verification document settled.
func revisionOfK1(t *testing.T, r *testserver.MarksRig) int {
	t.Helper()
	testserver.AwaitSettledDocuments(t, r.Database)
	return apitest.CheckOf(t, apitest.ReadResults(t, r.Handler, apitest.CarryIssue), "k1").Version
}

// declaredCheckAt reads check of ACME-1 through path, a v1 results read or a v2 checks read.
func declaredCheckAt(t *testing.T, handler http.Handler, path, check string) declaredCheck {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Checks []declaredCheck `json:"checks"`
		Items  []declaredCheck `json:"items"`
	}](t, response)
	for _, held := range append(read.Checks, read.Items...) {
		if held.BlockID == check {
			return held
		}
	}
	t.Fatalf("GET %s holds no check %s: %s", path, check, response.Body.String())
	return declaredCheck{}
}

func resultOf(t *testing.T, check declaredCheck, id string) displaymodel.CheckResult {
	t.Helper()
	for _, result := range check.Results {
		if result.ID == id {
			return result
		}
	}
	t.Fatalf("check %s holds no result %s: %+v", check.BlockID, id, check.Results)
	return displaymodel.CheckResult{}
}

// The carry of an agent's pass refuses a check that a test declares, at the earlier commit or
// at the new one: CI's test reports decide such a check at each commit, and nothing is stored.
func TestACarryOfACheckATestDeclaresIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, reported string }{
		{name: "declared at the earlier commit", reported: apitest.FormerA},
		{name: "declared at the new commit", reported: apitest.FormerB},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := testserver.NewCarryRig(t, apitest.MarksVerification)
			revision := revisionOfK1(t, r)
			r.CarrySourceResult(t, apitest.FormerA, "pass")
			r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
			seedDeclaringReport(t, r.Database, row.reported, 901, revision, "pass")
			for _, path := range []string{carryWritePath, "/api/v2/issues/" + apitest.CarryIssue + "/result-carries"} {
				for _, suffix := range []string{"/dry-run", ""} {
					res := apitest.BearerRequest(t, r.Handler, http.MethodPost, path+suffix, carryBody(apitest.FormerA, apitest.FormerB))
					apitest.RequireRefused(t, res, http.StatusConflict, "CHECK_DECLARED_BY_TEST", "k1", declaringTest)
					r.RequireNoCarryWrite(t)
				}
			}
		})
	}
}

// While a test declares a check, Dispatch keeps an agent's result of it but does not count it,
// and says why; a check that no test declares still counts the agent's pass.
func TestAnAgentResultIsKeptButNotCountedWhileDeclared(t *testing.T) {
	t.Parallel()
	r := testserver.NewCarryRig(t, apitest.MarksVerification)
	revision := revisionOfK1(t, r)
	seedDeclaringReport(t, r.Database, apitest.FormerA, 401, revision, "not_run")
	declared := apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", "pass", apitest.FormerA, nil))
	if !strings.Contains(declared.NotCounted, declaringTest) {
		t.Errorf("the recorded pass of k1 answers not_counted %q, want a reason that names %s", declared.NotCounted, declaringTest)
	}
	undeclared := apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k2", "pass", apitest.FormerA, nil))
	if undeclared.NotCounted != "" {
		t.Errorf("the recorded pass of k2, which no test declares, answers not_counted %q", undeclared.NotCounted)
	}
	for _, path := range []string{carryPath, "/api/v2/issues/" + apitest.CarryIssue + "/checks"} {
		k1 := declaredCheckAt(t, r.Handler, path, "k1")
		if kept := resultOf(t, k1, declared.ID); !strings.Contains(kept.NotCounted, declaringTest) {
			t.Errorf("%s: the kept pass of k1 answers not_counted %q, want a reason that names %s", path, kept.NotCounted, declaringTest)
		}
		if k1.PassStands.Answer != "no" || slices.Contains(k1.PassStands.Results, declared.ID) {
			t.Errorf("%s: k1 answers pass_stands %+v, want no from the report whose test did not run", path, k1.PassStands)
		}
		if k1.Report == nil || k1.Report.State != "not_run" || k1.Report.RunID != 401 {
			t.Errorf("%s: k1's report is %+v, want the not_run answer of run 401", path, k1.Report)
		}
		if k2 := declaredCheckAt(t, r.Handler, path, "k2"); k2.PassStands.Answer != "yes" || k2.Report != nil {
			t.Errorf("%s: k2 answers pass_stands %+v and report %+v, want yes from the agent's pass and no report", path, k2.PassStands, k2.Report)
		}
	}
}

// The results read of a check that a test declares takes its answer from the report at each
// head and names the run and tests that decided it. A later head that no report reached yet keeps
// the earlier head's declaration list and has no answer of its own, and its agent pass does not
// count; the earlier head keeps its own report's answer.
func TestTheResultsReadTakesTheReportsAnswer(t *testing.T) {
	t.Parallel()
	r := testserver.NewCarryRig(t, apitest.MarksVerification)
	revision := revisionOfK1(t, r)
	seedDeclaringReport(t, r.Database, apitest.FormerA, 301, revision, "pass")
	fail := apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", "fail", apitest.FormerA, map[string]any{"failed": 1}))
	if fail.NotCounted == "" {
		t.Errorf("the agent's fail of a declared check answers no not_counted")
	}
	wantPass := declaredReport{
		Commit: apitest.FormerA, PullRequest: 70, State: "pass", RunID: 301, RunAttempt: 1, RunKind: "pull_request",
		Workflow: declaringWorkflow, Publisher: declaringPublisher, TestedCommit: testReportMerge,
		RunURL: "https://github.com/" + apitest.MarksOwnRepo + "/actions/runs/301/attempts/1",
		Tests:  []declaredTest{{TestID: declaringTest, Outcome: "pass", Revision: revision, Freshness: "fresh"}},
	}
	requirePassFromReport := func(t *testing.T, path string) {
		t.Helper()
		k1 := declaredCheckAt(t, r.Handler, path, "k1")
		if k1.PassStands.Answer != "yes" || !slices.Equal(k1.PassStands.Roles, []string{"ci"}) {
			t.Errorf("%s: k1 answers pass_stands %+v, want yes from the report", path, k1.PassStands)
		}
		if k1.Report == nil {
			t.Fatalf("%s: k1 has no report, want %+v", path, wantPass)
		}
		got := *k1.Report
		if got.Commit != wantPass.Commit || got.PullRequest != wantPass.PullRequest || got.State != wantPass.State || got.RunID != wantPass.RunID ||
			got.RunAttempt != wantPass.RunAttempt || got.RunKind != wantPass.RunKind || got.Workflow != wantPass.Workflow ||
			got.Publisher != wantPass.Publisher || got.TestedCommit != wantPass.TestedCommit || got.RunURL != wantPass.RunURL ||
			!slices.Equal(got.Tests, wantPass.Tests) || len(got.MissingTests) != 0 {
			t.Errorf("%s: k1's report is %+v, want %+v", path, got, wantPass)
		}
	}
	v1, v2 := carryPath, "/api/v2/issues/"+apitest.CarryIssue+"/checks"
	for _, path := range []string{v1, v2, v1 + "?at=" + apitest.FormerA, v2 + "?at=" + apitest.FormerA} {
		requirePassFromReport(t, path)
	}

	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	pass := apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", "pass", apitest.FormerB, nil))
	if !strings.Contains(pass.NotCounted, declaringTest) {
		t.Errorf("the agent's pass at the new head answers not_counted %q, want a reason that names %s, which the earlier head's list declares", pass.NotCounted, declaringTest)
	}
	for _, path := range []string{v1, v2} {
		k1 := declaredCheckAt(t, r.Handler, path, "k1")
		if k1.PassStands.Answer != "no" {
			t.Errorf("%s: after the push, k1 answers pass_stands %+v, want no: no report reached the new head", path, k1.PassStands)
		}
		if k1.Report == nil || k1.Report.Commit != apitest.FormerB || k1.Report.State != "none" || !slices.Equal(k1.Report.MissingTests, []string{declaringTest}) {
			t.Errorf("%s: after the push, k1's report is %+v, want none at the new head, missing %s", path, k1.Report, declaringTest)
		}
		if kept := resultOf(t, k1, fail.ID); !strings.Contains(kept.NotCounted, declaringTest) {
			t.Errorf("%s: after the push, the agent's fail at the earlier head answers not_counted %q, want a reason that names %s, as a read at that head gives", path, kept.NotCounted, declaringTest)
		}
	}
	for _, path := range []string{v1 + "?at=" + apitest.FormerA, v2 + "?at=" + apitest.FormerA} {
		requirePassFromReport(t, path)
	}
}

func requirePublishedState(t *testing.T, database *store.Store, step, head, check, state, reason string, roles ...string) {
	t.Helper()
	row, ok := apitest.PublishedRow(t, database, apitest.CarryIssue, apitest.MarksOwnRepo, head, check)
	if !ok || row.State != state || row.Reason != reason || (roles != nil && !slices.Equal(row.Roles, roles)) {
		t.Fatalf("after %s, %s at %.7s is published %+v (held %v), want %s %s %v", step, check, head, row, ok, state, reason, roles)
	}
}

// The check states of a check that a test declares take the report's answer at each head and
// former head, and an agent's result of it does not count. A new head that no report reached yet
// keeps the earlier head's declaration list and states no result, and a later head's report never
// decides an earlier head.
func TestTheCheckStateTakesTheReportsAnswer(t *testing.T) {
	t.Parallel()
	r := newSettlingMarksRig(t, 1)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	revision := revisionOfK1(t, r)
	seedDeclaringReport(t, r.Database, apitest.FormerA, 501, revision, "fail")
	testserver.EachHeadResult(t, r.Handler, apitest.CarryIssue, "k1", "tester", "pass", apitest.FormerA)
	testserver.EachHeadResult(t, r.Handler, apitest.CarryIssue, "k2", "tester", "pass", apitest.FormerA)
	r.Settle(t)
	requirePublishedState(t, r.Database, "a failing report at A", apitest.FormerA, "k1", "no", "fail")
	requirePublishedState(t, r.Database, "a failing report at A", apitest.FormerA, "k2", "yes", "")

	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	testserver.EachHeadResult(t, r.Handler, apitest.CarryIssue, "k1", "tester", "pass", apitest.FormerB)
	r.Settle(t)
	requirePublishedState(t, r.Database, "a push to B with no report", apitest.FormerB, "k1", "no", "no_result")
	requirePublishedState(t, r.Database, "a push to B with no report", apitest.FormerA, "k1", "no", "fail")

	seedDeclaringReport(t, r.Database, apitest.FormerB, 502, revision, "pass")
	r.Settle(t)
	requirePublishedState(t, r.Database, "a passing report at B", apitest.FormerB, "k1", "yes", "", "ci")
	requirePublishedState(t, r.Database, "a passing report at B", apitest.FormerA, "k1", "no", "fail")
}

// seedDeclarationList stores a test report of pull request 70 of acme/widgets at head, from run run,
// whose list at tree declares check k1 of ACME-1 by each of tests, all in pkg/BUILD.bazel at one
// blob, each passing at revision, and marks ACME-1's check states owed.
func seedDeclarationList(t *testing.T, database *store.Store, head, tree string, run int64, revision int, tests ...string) {
	t.Helper()
	declarations := make([]map[string]string, 0, len(tests))
	bindings := make([]cireport.Binding, 0, len(tests))
	for _, test := range tests {
		declarations = append(declarations, map[string]string{"test_id": test, "file": "pkg/BUILD.bazel"})
		bindings = append(bindings, cireport.Binding{Issue: apitest.CarryIssue, Block: "k1", Revision: revision, TestID: test, Outcome: "pass", Branch: "legion/work"})
	}
	payload, err := json.Marshal(map[string]any{"inventory": map[string]any{
		"tree": tree, "files": []map[string]string{{"path": "pkg/BUILD.bazel", "blob": strings.Repeat("f", 40)}}, "declarations": declarations,
	}})
	if err != nil {
		t.Fatalf("encode the report payload: %v", err)
	}
	report := cireport.Report{
		Project: apitest.MarksProject, Repository: apitest.MarksOwnRepo, RepositoryID: 7001, RepositoryOwnerID: 7002,
		Commit: head, TestedCommit: testReportMerge, Workflow: declaringWorkflow, Publisher: declaringPublisher,
		Event: "pull_request", Ref: "refs/pull/70/merge", CheckRunID: run, RunID: run, RunAttempt: 1, RunKind: "pull_request",
		Branch: "legion/work", PullRequest: 70, PayloadSHA256: fmt.Sprintf("%064x", run), Payload: payload,
	}
	if _, _, err := cireport.Insert(t.Context(), database.Pool, report, bindings); err != nil {
		t.Fatalf("store the report of run %d at %.7s: %v", run, head, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `select check_states_owe($1)`, apitest.CarryIssue); err != nil {
		t.Fatalf("mark %s owed: %v", apitest.CarryIssue, err)
	}
}

// At head A two tests declare k1. Head B's list leaves the second out, although B's tree kept its
// declaring file at the same blob, and the first passes at B. The list that holds at B keeps both
// tests (spec R11b), so B's report, which holds one of them, gives k1 no pass: not in the check
// state that the settler publishes, and not in the results read. (Review 6582373853, finding 1.)
func TestAHeadWhoseListLeavesOutATestOfAnUnchangedFileGetsNoPass(t *testing.T) {
	t.Parallel()
	r := newSettlingMarksRig(t, 1)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	revision := revisionOfK1(t, r)
	seedDeclarationList(t, r.Database, apitest.FormerA, strings.Repeat("e", 40), 801, revision, "//pkg:one_test", "//pkg:two_test")
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	seedDeclarationList(t, r.Database, apitest.FormerB, strings.Repeat("d", 40), 802, revision, "//pkg:one_test")
	r.Settle(t)
	row, held := apitest.PublishedRow(t, r.Database, apitest.CarryIssue, apitest.MarksOwnRepo, apitest.FormerB, "k1")
	if !held || row.State == "yes" {
		t.Errorf("k1 at B is published %+v (held %v), want no pass: B's list leaves //pkg:two_test out of a file that did not change", row, held)
	}
	for _, path := range []string{carryPath, "/api/v2/issues/" + apitest.CarryIssue + "/checks"} {
		k1 := declaredCheckAt(t, r.Handler, path, "k1")
		if k1.PassStands.Answer == "yes" {
			t.Errorf("%s: k1 answers pass_stands %+v at B, want no pass", path, k1.PassStands)
		}
		if k1.Report == nil || k1.Report.Commit != apitest.FormerB || !slices.Contains(k1.Report.MissingTests, "//pkg:two_test") {
			t.Errorf("%s: k1's report is %+v, want B's answer missing //pkg:two_test", path, k1.Report)
		}
	}
}

// requireDeclaredState fails unless k1 at head is published as state with reason and the CI case
// ciCase, and names run as its failed run where run is not zero, with the run's log and, in the
// place of a job's name, the declaring test that failed.
func requireDeclaredState(t *testing.T, database *store.Store, step, head, state, reason, ciCase string, run int64) {
	t.Helper()
	var got struct {
		state, reason, ciCase string
		failed                []int64
		logURL, jobName       *string
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select s.state, s.reason, s.ci_case, coalesce(array(select jsonb_array_elements_text(e.payload->'failed_ci_run_ids')::bigint), '{}'),
		       s.ci_log_url, s.ci_job_name
		from check_states s
		left join events e on e.issue_key = s.issue_key and e.seq = s.event_seq and e.type = 'check.state_changed'
		where s.issue_key = $1 and s.repo = $2 and s.head_sha = $3 and s.check_block_id = 'k1'`,
		apitest.CarryIssue, apitest.MarksOwnRepo, head).Scan(&got.state, &got.reason, &got.ciCase, &got.failed, &got.logURL, &got.jobName); err != nil {
		t.Fatalf("after %s, read the state of k1 at %.7s: %v", step, head, err)
	}
	var failed []int64
	var logURL, jobName string
	if run != 0 {
		failed = []int64{run}
		logURL, jobName = fmt.Sprintf("https://github.com/%s/actions/runs/%d/attempts/1", apitest.MarksOwnRepo, run), declaringTest
	}
	if got.state != state || got.reason != reason || got.ciCase != ciCase || !slices.Equal(got.failed, failed) ||
		deref(got.logURL) != logURL || deref(got.jobName) != jobName {
		t.Fatalf("after %s, k1 at %.7s is published %s/%s/%s failed runs %v log %q job %q, want %s/%s/%s failed runs %v log %q job %q",
			step, head, got.state, got.reason, got.ciCase, got.failed, deref(got.logURL), deref(got.jobName),
			state, reason, ciCase, failed, logURL, jobName)
	}
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// lastEventID answers the id of the newest event, so a step can read the events after it.
func lastEventID(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return id
}

// The state of a check that a test declares names the report's answer as its CI case, so the task
// workflow and the Legion daemon take a failed declaring test as a failed CI job (cicase.Ended):
// test_fail with the failing run, test_not_run at a head that no report reached, test_pass once a
// report passes. A second failing run at the same head is one more check.state_changed, since the
// run that decides changed (spec R21), and a settle with nothing new appends none. (Review
// 6582373853, finding 2.)
func TestADeclaredChecksStateNamesTheReportsAnswerAndItsRun(t *testing.T) {
	t.Parallel()
	r := newSettlingMarksRig(t, 1)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	revision := revisionOfK1(t, r)
	seedDeclaringReport(t, r.Database, apitest.FormerA, 601, revision, "fail")
	r.Settle(t)
	requireDeclaredState(t, r.Database, "a failing report at A", apitest.FormerA, "no", "fail", "test_fail", 601)

	before := lastEventID(t, r.Database)
	seedDeclaringReport(t, r.Database, apitest.FormerA, 602, revision, "fail")
	r.Settle(t)
	requireDeclaredState(t, r.Database, "a second failing run at A", apitest.FormerA, "no", "fail", "test_fail", 602)
	events := apitest.EventsOfCheck(apitest.CheckStateEventsAfter(t, r.Database, before), "k1", apitest.FormerA)
	if len(events) != 1 || events[0].Payload.CICase != "test_fail" || !slices.Equal(events[0].Payload.FailedCIRunIDs, []int64{602}) {
		t.Fatalf("after a second failing run at A, the events of k1 at A are %v (failed runs %v), want one test_fail naming run 602",
			apitest.EventLines(events), failedRunsOf(events))
	}
	before = lastEventID(t, r.Database)
	if _, err := r.Database.Pool.Exec(t.Context(), `select check_states_owe($1)`, apitest.CarryIssue); err != nil {
		t.Fatalf("mark %s owed: %v", apitest.CarryIssue, err)
	}
	r.Settle(t)
	if events := apitest.EventsOfCheck(apitest.CheckStateEventsAfter(t, r.Database, before), "k1", apitest.FormerA); len(events) != 0 {
		t.Fatalf("a settle with no new report appended %v for k1 at A, want none", apitest.EventLines(events))
	}

	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	r.Settle(t)
	requireDeclaredState(t, r.Database, "a push to B with no report", apitest.FormerB, "no", "no_result", "test_not_run", 0)
	seedDeclaringReport(t, r.Database, apitest.FormerB, 603, revision, "pass")
	r.Settle(t)
	requireDeclaredState(t, r.Database, "a passing report at B", apitest.FormerB, "yes", "", "test_pass", 0)
}

func failedRunsOf(events []apitest.CheckStatesEvent) [][]int64 {
	runs := make([][]int64, 0, len(events))
	for _, event := range events {
		runs = append(runs, event.Payload.FailedCIRunIDs)
	}
	return runs
}

// k1 applies to the part branch alone. Pull requests 70, on legion/work, and 71, on the part
// branch, hold one head A, and only 70's CI reports there, passing k1's declaring test. That report
// tested 70's merge, and k1 does not apply to 70, so it decides nothing of k1 at A: not in the
// check state, not in the results read and not in a read at A. k1 keeps what its results say, no
// result or an agent's pass that counts, until 71's own report passes it.
func TestAReportOfAPullRequestTheCheckDoesNotApplyToDecidesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		agentPass     bool
		state, reason string
	}{
		{name: "with no result", state: "no", reason: "no_result"},
		{name: "with an agent's pass", agentPass: true, state: "yes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newSettlingMarksRigOf(t, 1, ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\""+settlerPartBranch+"\"}\n"+
				"The part passes.\n:::\n\n:::check{#k2 surface=\"cli\" run=\"go test ./...\"}\nThe rest passes.\n:::\n")
			r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
			issue, at, now := apitest.CarryIssue, apitest.FormerSecond(0), time.Now()
			part := delivery.PullRequestHead{
				Repo: apitest.MarksOwnRepo, Number: 71, HeadSHA: apitest.FormerA, HeadRef: settlerPartBranch, BaseRef: "main", State: "open",
				IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, Title: "The part", EventAt: &at, CheckedAt: &now, FromEvent: true,
			}
			if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, nil, part); err != nil {
				t.Fatalf("write %s#71 on %s at A: %v", apitest.MarksOwnRepo, settlerPartBranch, err)
			}
			revision := revisionOfK1(t, r)
			if row.agentPass {
				testserver.EachHeadResult(t, r.Handler, apitest.CarryIssue, "k1", "tester", "pass", apitest.FormerA)
			}
			seedDeclaringReport(t, r.Database, apitest.FormerA, 701, revision, "pass")
			r.Settle(t)
			requireDeclaredState(t, r.Database, "a pass that only pull request 70 reports", apitest.FormerA, row.state, row.reason, "", 0)
			v1, v2 := carryPath, "/api/v2/issues/"+apitest.CarryIssue+"/checks"
			reads := []string{v1, v2, v1 + "?at=" + apitest.FormerA, v2 + "?at=" + apitest.FormerA}
			for _, path := range reads {
				k1 := declaredCheckAt(t, r.Handler, path, "k1")
				if k1.PassStands.Answer != row.state || k1.Report != nil {
					t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want %s and no report: k1 does not apply to pull request 70", path, k1.PassStands, k1.Report, row.state)
				}
				for _, result := range k1.Results {
					if result.NotCounted != "" {
						t.Errorf("%s: k1's result %s answers not_counted %q, want none: no test declares k1 at pull request 71", path, result.ID, result.NotCounted)
					}
				}
			}

			seedDeclaringReportOf(t, r.Database, 71, settlerPartBranch, apitest.FormerA, 702, revision, "pass")
			r.Settle(t)
			requireDeclaredState(t, r.Database, "a pass that pull request 71 reports", apitest.FormerA, "yes", "", "test_pass", 0)
			for _, path := range reads {
				k1 := declaredCheckAt(t, r.Handler, path, "k1")
				if k1.PassStands.Answer != "yes" || k1.Report == nil || k1.Report.PullRequest != 71 || k1.Report.RunID != 702 {
					t.Errorf("%s: after 71's report, k1 answers pass_stands %+v and report %+v, want yes from run 702 of pull request 71", path, k1.PassStands, k1.Report)
				}
				for _, result := range k1.Results {
					if !strings.Contains(result.NotCounted, declaringTest) {
						t.Errorf("%s: after 71's report, k1's result %s answers not_counted %q, want a reason that names %s", path, result.ID, result.NotCounted, declaringTest)
					}
				}
			}
		})
	}
}

// partOnlyVerification is a Verification document whose k1 applies to the part branch alone, and
// whose k2 applies to every branch.
const partOnlyVerification = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\"" + settlerPartBranch + "\"}\n" +
	"The part passes.\n:::\n\n:::check{#k2 surface=\"cli\" run=\"go test ./...\"}\nThe rest passes.\n:::\n"

// k1 applies to the part branch alone, and pull request 70 is on legion/work. 70's reports at A and
// at B bind a test to k1, but they tested 70's merges, and k1 does not apply to 70: so they decide
// nothing of k1 in the carry and in a recorded result, as in the check state and the reads. The
// carry of an agent's pass of k1 from A to B is not refused as declared by a test, and an agent's
// pass recorded at A counts. (Review of #20661 at 5f68913c, point 2: one scope rule for every
// reader.)
func TestACarryAndARecordedResultAskOnlyThePullRequestsADeclaredCheckAppliesTo(t *testing.T) {
	t.Parallel()
	r := testserver.NewCarryRig(t, partOnlyVerification)
	revision := revisionOfK1(t, r)
	r.CarrySourceResult(t, apitest.FormerA, "pass")
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	seedDeclaringReport(t, r.Database, apitest.FormerA, 903, revision, "pass")
	seedDeclaringReport(t, r.Database, apitest.FormerB, 904, revision, "pass")
	for _, path := range []string{carryWritePath, "/api/v2/issues/" + apitest.CarryIssue + "/result-carries"} {
		dry := apitest.BearerRequest(t, r.Handler, http.MethodPost, path+"/dry-run", carryBody(apitest.FormerA, apitest.FormerB))
		if dry.Code != http.StatusOK {
			t.Errorf("%s: carry dry run = HTTP %d %s, want 200: k1 does not apply to pull request 70, so its reports declare nothing of k1", path, dry.Code, dry.Body)
		}
		r.RequireNoCarryWrite(t)
	}
	recorded := apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", "pass", apitest.FormerA, nil))
	if recorded.NotCounted != "" {
		t.Errorf("the recorded pass of k1 at A answers not_counted %q, want none: k1 does not apply to pull request 70", recorded.NotCounted)
	}
}

// Pull requests 70 and 71 hold one head A, and k1 applies to both. 70's report did not run k1's
// declaring test, and 71's failed it. A fail at either pull request answers for A, over a test that
// did not run at the other: the check state is test_fail with 71's run, and each read shows 71's
// fail. (Review of #20661 at 5f68913c, point 3.)
func TestAFailAtOnePullRequestOutranksATestNotRunAtAnother(t *testing.T) {
	t.Parallel()
	r := newSettlingMarksRig(t, 1)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	issue, at, now := apitest.CarryIssue, apitest.FormerSecond(0), time.Now()
	other := delivery.PullRequestHead{
		Repo: apitest.MarksOwnRepo, Number: 71, HeadSHA: apitest.FormerA, HeadRef: "legion/other", BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, Title: "The other", EventAt: &at, CheckedAt: &now, FromEvent: true,
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, nil, other); err != nil {
		t.Fatalf("write %s#71 at A: %v", apitest.MarksOwnRepo, err)
	}
	revision := revisionOfK1(t, r)
	seedDeclaringReport(t, r.Database, apitest.FormerA, 721, revision, "not_run")
	seedDeclaringReportOf(t, r.Database, 71, "legion/other", apitest.FormerA, 722, revision, "fail")
	r.Settle(t)
	requireDeclaredState(t, r.Database, "a test not run at 70 and a fail at 71", apitest.FormerA, "no", "fail", "test_fail", 722)
	v1, v2 := carryPath, "/api/v2/issues/"+apitest.CarryIssue+"/checks"
	for _, path := range []string{v1, v2, v1 + "?at=" + apitest.FormerA, v2 + "?at=" + apitest.FormerA} {
		k1 := declaredCheckAt(t, r.Handler, path, "k1")
		if k1.PassStands.Answer != "no" || k1.Report == nil || k1.Report.State != "fail" || k1.Report.PullRequest != 71 || k1.Report.RunID != 722 {
			t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want no, and the fail of run 722 of pull request 71", path, k1.PassStands, k1.Report)
		}
	}
}
