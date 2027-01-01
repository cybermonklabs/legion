//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/cireport"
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
		Event: "pull_request", Ref: "refs/pull/70/merge", CheckRunID: run, RunID: run, RunAttempt: 1, RunKind: "pull_request",
		Branch: "legion/work", PullRequest: 70, PayloadSHA256: fmt.Sprintf("%064x", run), Payload: payload,
	}
	binding := cireport.Binding{Issue: apitest.CarryIssue, Block: "k1", Revision: revision, TestID: declaringTest, Outcome: outcome, Branch: "legion/work"}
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
					requireCarryRefusal(t, res, http.StatusConflict, "CHECK_DECLARED_BY_TEST", "k1", declaringTest)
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
