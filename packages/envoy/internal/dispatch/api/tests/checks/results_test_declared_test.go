//go:build testhooks

package checks_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	seedTestReport(t, database, seededReport{pull: pull, branch: branch, head: head, run: run,
		tests: []declaredTest{{TestID: declaringTest, Outcome: outcome, Revision: revision}}})
}

// seededReport is a test report that seedTestReport stores: of pull request pull (70 where zero)
// of acme/widgets on branch (legion/work where empty) at head, from run, whose list at tree ("e"×40
// where empty) declares check k1 of issue (ACME-1 where empty) by each of tests, all in
// pkg/BUILD.bazel at blob ("f"×40 where empty), each with its outcome at its revision. A list with
// no tests declares no test.
type seededReport struct {
	issue, branch, head, tree, blob string
	pull                            int
	run                             int64
	tests                           []declaredTest
}

// seedTestReport stores seeded and marks the check states of its issue owed, as the report intake
// does.
func seedTestReport(t *testing.T, database *store.Store, seeded seededReport) {
	t.Helper()
	issue, branch := cmp.Or(seeded.issue, apitest.CarryIssue), cmp.Or(seeded.branch, "legion/work")
	pull := cmp.Or(seeded.pull, 70)
	declarations := []map[string]string{}
	bindings := make([]cireport.Binding, 0, len(seeded.tests))
	for _, test := range seeded.tests {
		declarations = append(declarations, map[string]string{"test_id": test.TestID, "file": "pkg/BUILD.bazel"})
		bindings = append(bindings, cireport.Binding{Issue: issue, Block: "k1", Revision: test.Revision, TestID: test.TestID, Outcome: test.Outcome, Branch: branch})
	}
	payload, err := json.Marshal(map[string]any{"inventory": map[string]any{
		"tree":         cmp.Or(seeded.tree, strings.Repeat("e", 40)),
		"files":        []map[string]string{{"path": "pkg/BUILD.bazel", "blob": cmp.Or(seeded.blob, strings.Repeat("f", 40))}},
		"declarations": declarations,
	}})
	if err != nil {
		t.Fatalf("encode the report payload: %v", err)
	}
	report := cireport.Report{
		Project: apitest.MarksProject, Repository: apitest.MarksOwnRepo, RepositoryID: 7001, RepositoryOwnerID: 7002,
		Commit: seeded.head, TestedCommit: testReportMerge, Workflow: declaringWorkflow, Publisher: declaringPublisher,
		Event: "pull_request", Ref: fmt.Sprintf("refs/pull/%d/merge", pull), CheckRunID: seeded.run, RunID: seeded.run, RunAttempt: 1, RunKind: "pull_request",
		Branch: branch, PullRequest: int64(pull), PayloadSHA256: fmt.Sprintf("%064x", seeded.run), Payload: payload,
	}
	if _, _, err := cireport.Insert(t.Context(), database.Pool, report, bindings); err != nil {
		t.Fatalf("store the report of run %d at %.7s: %v", seeded.run, seeded.head, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `select check_states_owe($1)`, issue); err != nil {
		t.Fatalf("mark %s owed: %v", issue, err)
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
	return declaredCheckOf(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), check)
}

// declaredCheckOf answers check in response, the answer of path, a v1 results read or a v2 checks
// read. It fails unless the read answered 200 and holds the check.
func declaredCheckOf(t *testing.T, path string, response *httptest.ResponseRecorder, check string) declaredCheck {
	t.Helper()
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

// standingResults answers the results that a pass_stands answer stands on: its own, and those of
// each subject it names.
func standingResults(stands displaymodel.CheckPassStands) []string {
	results := slices.Clone(stands.Results)
	for _, subject := range stands.Subjects {
		results = append(results, subject.Results...)
	}
	return results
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

// reportNaming is what a results read says of the run that decided a check: where and what it
// decided, and the run, attempt, tested commit, calling workflow and publisher that the stored
// report took from the results token that sent it.
type reportNaming struct {
	Commit                                             string
	PullRequest                                        int
	State                                              string
	RunID                                              int64
	RunAttempt                                         int
	RunKind, TestedCommit, Workflow, Publisher, RunURL string
}

func namingOf(report declaredReport) reportNaming {
	return reportNaming{
		Commit: report.Commit, PullRequest: report.PullRequest, State: report.State, RunID: report.RunID, RunAttempt: report.RunAttempt,
		RunKind: report.RunKind, TestedCommit: report.TestedCommit, Workflow: report.Workflow, Publisher: report.Publisher, RunURL: report.RunURL,
	}
}

// The results read of a check that a test declares takes its answer from the report at each head
// and names the run that decided it: its attempt, the commit it tested, the calling workflow and
// the publisher, all as the results token that sent the report through
// POST /api/v2/projects/{key}/test-reports claimed them, and the tests it decided by. A later head
// that no report reached yet keeps the earlier head's declaration list and has no answer of its
// own, and its agent pass does not count; the earlier head keeps its own report's answer. A test
// that fails at the revision before the check's current one still fails the check: the read names
// it with outcome fail and freshness stale, and the check state names the failure as test_fail.
func TestTheResultsReadNamesTheDecidingRunAndTests(t *testing.T) {
	t.Parallel()
	t.Run("a GitHub Actions report sent through the route", func(t *testing.T) {
		t.Parallel()
		rig := newTestReportRig(t)
		issue, revision := rig.issueWithCheck(t)
		apitest.WriteHead(t, rig.Database, apitest.SpecResultsRepository, testReportPull, apitest.SpecResultsCommit, "open", issue)
		rig.pullRequestReport(t, apitest.TestReportTree, provesK1(issue, revision, "pass"))
		want := reportNaming{
			Commit: apitest.SpecResultsCommit, PullRequest: testReportPull, State: "pass", RunID: 7, RunAttempt: 1, RunKind: "pull_request",
			TestedCommit: testReportMerge, Workflow: apitest.TestReportProducer, Publisher: apitest.TestReportPublisher,
			RunURL: "https://github.com/" + apitest.SpecResultsRepository + "/actions/runs/7/attempts/1",
		}
		wantTests := []declaredTest{{TestID: declaringTest, Outcome: "pass", Revision: revision, Freshness: "fresh"}}
		for _, path := range readsOf(issue, apitest.SpecResultsCommit) {
			k1 := rig.readCheck(t, path, "k1")
			if k1.PassStands.Answer != "yes" || !slices.Equal(k1.PassStands.Roles, []string{"ci"}) {
				t.Errorf("%s: k1 answers pass_stands %+v, want yes from the report", path, k1.PassStands)
			}
			if k1.Report == nil {
				t.Errorf("%s: k1 has no report, want one that names %+v", path, want)
				continue
			}
			if got := namingOf(*k1.Report); got != want {
				t.Errorf("%s: k1's report names %+v, want %+v", path, got, want)
			}
			if !slices.Equal(k1.Report.Tests, wantTests) || len(k1.Report.MissingTests) != 0 {
				t.Errorf("%s: k1's report names the tests %+v and misses %v, want %+v and none missing", path, k1.Report.Tests, k1.Report.MissingTests, wantTests)
			}
		}
	})
	t.Run("a later head that no report reached", func(t *testing.T) {
		t.Parallel()
		r := testserver.NewCarryRig(t, apitest.MarksVerification)
		revision := revisionOfK1(t, r)
		seedDeclaringReport(t, r.Database, apitest.FormerA, 301, revision, "pass")
		fail := apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", "fail", apitest.FormerA, map[string]any{"failed": 1}))
		if fail.NotCounted == "" {
			t.Errorf("the agent's fail of a declared check answers no not_counted")
		}
		wantTests := []declaredTest{{TestID: declaringTest, Outcome: "pass", Revision: revision, Freshness: "fresh"}}
		requirePassFromReport := func(t *testing.T, path string) {
			t.Helper()
			k1 := declaredCheckAt(t, r.Handler, path, "k1")
			if k1.PassStands.Answer != "yes" || !slices.Equal(k1.PassStands.Roles, []string{"ci"}) {
				t.Errorf("%s: k1 answers pass_stands %+v, want yes from the report", path, k1.PassStands)
			}
			if k1.Report == nil || k1.Report.Commit != apitest.FormerA || k1.Report.PullRequest != 70 || k1.Report.State != "pass" ||
				!slices.Equal(k1.Report.Tests, wantTests) || len(k1.Report.MissingTests) != 0 {
				t.Errorf("%s: k1's report is %+v, want the pass at A of pull request 70 with tests %+v", path, k1.Report, wantTests)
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
	})
	t.Run("a failing test bound at the revision before the check's", func(t *testing.T) {
		t.Parallel()
		r := newSettlingMarksRig(t, 1)
		r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
		before := revisionOfK1(t, r)
		apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+apitest.CarryIssue, "verification.md",
			strings.Replace(apitest.MarksVerification, "records a result", "records one result", 1))
		current := revisionOfK1(t, r)
		if current <= before {
			t.Fatalf("check k1 is at revision %d after its words changed, want a revision above %d", current, before)
		}
		seedTestReport(t, r.Database, seededReport{head: apitest.FormerA, run: 311, tests: []declaredTest{
			{TestID: "//pkg:old_test", Outcome: "fail", Revision: before},
			{TestID: declaringTest, Outcome: "pass", Revision: current},
		}})
		r.Settle(t)
		if published, held := apitest.PublishedRow(t, r.Database, apitest.CarryIssue, apitest.MarksOwnRepo, apitest.FormerA, "k1"); !held ||
			published.State != "no" || published.Reason != "fail" || published.CiCase != "test_fail" {
			t.Errorf("k1 at A is published %+v (held %t), want no, fail, and the CI case test_fail", published, held)
		}
		wantTests := []declaredTest{
			{TestID: "//pkg:old_test", Outcome: "fail", Revision: before, Freshness: "stale"},
			{TestID: declaringTest, Outcome: "pass", Revision: current, Freshness: "fresh"},
		}
		v1, v2 := carryPath, "/api/v2/issues/"+apitest.CarryIssue+"/checks"
		for _, path := range []string{v1, v2, v1 + "?at=" + apitest.FormerA, v2 + "?at=" + apitest.FormerA} {
			k1 := declaredCheckAt(t, r.Handler, path, "k1")
			if k1.PassStands.Answer == "yes" || k1.Report == nil || k1.Report.State != "fail" || !slices.Equal(k1.Report.Tests, wantTests) {
				t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want no pass, and run 311's fail with tests %+v", path, k1.PassStands, k1.Report, wantTests)
			}
		}
	})
}

func requirePublishedState(t *testing.T, database *store.Store, step, head, check, state, reason string, roles ...string) {
	t.Helper()
	row, ok := apitest.PublishedRow(t, database, apitest.CarryIssue, apitest.MarksOwnRepo, head, check)
	if !ok || row.State != state || row.Reason != reason || (roles != nil && !slices.Equal(row.Roles, roles)) {
		t.Fatalf("after %s, %s at %.7s is published %+v (held %v), want %s %s %v", step, check, head, row, ok, state, reason, roles)
	}
}

// requireReadsAgree fails unless the v1 results read and the v2 checks read of ACME-1 at each of
// heads answer for k1 and k2 what the check state that the settler published at that head says:
// the same answer, reason and roles.
func requireReadsAgree(t *testing.T, r *testserver.MarksRig, step string, heads ...string) {
	t.Helper()
	for _, head := range heads {
		for _, check := range []string{"k1", "k2"} {
			published, held := apitest.PublishedRow(t, r.Database, apitest.CarryIssue, apitest.MarksOwnRepo, head, check)
			if !held {
				t.Errorf("after %s, %s at %.7s has no published state", step, check, head)
				continue
			}
			for _, path := range []string{carryPath + "?at=" + head, "/api/v2/issues/" + apitest.CarryIssue + "/checks?at=" + head} {
				read := declaredCheckAt(t, r.Handler, path, check).PassStands
				if read.Answer != published.State || read.Reason != published.Reason || !slices.Equal(read.Roles, published.Roles) {
					t.Errorf("after %s, %s: %s answers %s %q roles %v, and its published state at %.7s is %s %q roles %v",
						step, path, check, read.Answer, read.Reason, read.Roles, head, published.State, published.Reason, published.Roles)
				}
			}
		}
	}
}

// The check states of a check that a test declares take the report's answer at each head and
// former head, and an agent's result of it does not count. A new head that no report reached yet
// keeps the earlier head's declaration list and states no result, and a later head's report never
// decides an earlier head. After each settle, the results read at the former head and at the
// current head answer what the published state at that head says.
func TestAReportMovesTheStateAtTheFormerAndCurrentHead(t *testing.T) {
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
	requireReadsAgree(t, r, "a failing report at A", apitest.FormerA)

	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	testserver.EachHeadResult(t, r.Handler, apitest.CarryIssue, "k1", "tester", "pass", apitest.FormerB)
	r.Settle(t)
	requirePublishedState(t, r.Database, "a push to B with no report", apitest.FormerB, "k1", "no", "no_result")
	requirePublishedState(t, r.Database, "a push to B with no report", apitest.FormerA, "k1", "no", "fail")
	requireReadsAgree(t, r, "a push to B with no report", apitest.FormerA, apitest.FormerB)

	seedDeclaringReport(t, r.Database, apitest.FormerB, 502, revision, "pass")
	r.Settle(t)
	requirePublishedState(t, r.Database, "a passing report at B", apitest.FormerB, "k1", "yes", "", "ci")
	requirePublishedState(t, r.Database, "a passing report at B", apitest.FormerA, "k1", "no", "fail")
	requireReadsAgree(t, r, "a passing report at B", apitest.FormerA, apitest.FormerB)
}

// seedDeclarationList stores a test report of pull request 70 of acme/widgets at head, from run run,
// whose list at tree declares check k1 of ACME-1 by each of tests, all in pkg/BUILD.bazel at one
// blob, each passing at revision, and marks ACME-1's check states owed.
func seedDeclarationList(t *testing.T, database *store.Store, head, tree string, run int64, revision int, tests ...string) {
	t.Helper()
	declared := make([]declaredTest, 0, len(tests))
	for _, test := range tests {
		declared = append(declared, declaredTest{TestID: test, Outcome: "pass", Revision: revision})
	}
	seedTestReport(t, database, seededReport{head: head, tree: tree, run: run, tests: declared})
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

// Pull request 70 opened at A and pushed to B, and B settled on its own report, whose list at a
// changed tree declares nothing, and an agent's pass. A failing report of A that arrives after that
// changes only A: A is published as the report's failure, B's published state stays what it was,
// and the settle appends no check.state_changed at B.
func TestAnOldHeadsReportArrivingLateChangesOnlyThatHead(t *testing.T) {
	t.Parallel()
	r := newSettlingMarksRig(t, 1)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	revision := revisionOfK1(t, r)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	testserver.EachHeadResult(t, r.Handler, apitest.CarryIssue, "k1", "tester", "pass", apitest.FormerB)
	seedTestReport(t, r.Database, seededReport{head: apitest.FormerB, run: 802, tree: strings.Repeat("d", 40), blob: strings.Repeat("c", 40)})
	r.Settle(t)
	requirePublishedState(t, r.Database, "B's report and an agent's pass at B", apitest.FormerB, "k1", "yes", "")
	settledB, _ := apitest.PublishedRow(t, r.Database, apitest.CarryIssue, apitest.MarksOwnRepo, apitest.FormerB, "k1")

	before := lastEventID(t, r.Database)
	seedTestReport(t, r.Database, seededReport{head: apitest.FormerA, run: 801, tests: []declaredTest{{TestID: declaringTest, Outcome: "fail", Revision: revision}}})
	r.Settle(t)
	requireDeclaredState(t, r.Database, "A's failing report arriving late", apitest.FormerA, "no", "fail", "test_fail", 801)
	if afterB, held := apitest.PublishedRow(t, r.Database, apitest.CarryIssue, apitest.MarksOwnRepo, apitest.FormerB, "k1"); !held ||
		afterB.State != settledB.State || afterB.Reason != settledB.Reason || afterB.CiCase != settledB.CiCase || !slices.Equal(afterB.Roles, settledB.Roles) {
		t.Errorf("after A's late report, k1 at B is published %+v (held %t), want %+v, as B settled before it", afterB, held, settledB)
	}
	if events := apitest.EventsOfCheck(apitest.CheckStateEventsAfter(t, r.Database, before), "k1", apitest.FormerB); len(events) != 0 {
		t.Errorf("A's late report appended %v for k1 at B, want none", apitest.EventLines(events))
	}
	v1, v2 := carryPath, "/api/v2/issues/"+apitest.CarryIssue+"/checks"
	for _, path := range []string{v1 + "?at=" + apitest.FormerA, v2 + "?at=" + apitest.FormerA} {
		if k1 := declaredCheckAt(t, r.Handler, path, "k1"); k1.PassStands.Answer != "no" || k1.Report == nil || k1.Report.State != "fail" || k1.Report.RunID != 801 {
			t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want no from run 801's fail", path, k1.PassStands, k1.Report)
		}
	}
	for _, path := range []string{v1, v2, v1 + "?at=" + apitest.FormerB, v2 + "?at=" + apitest.FormerB} {
		if k1 := declaredCheckAt(t, r.Handler, path, "k1"); k1.PassStands.Answer != "yes" || k1.Report != nil {
			t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want the agent's pass at B and no report", path, k1.PassStands, k1.Report)
		}
	}
}

// A report at A declares k1, and pull request 70 moves to B, where an agent's pass of k1 is kept
// and not counted while A's list declares k1. B's own report whose list at the same tree omits the
// tag does not end that: the list that holds at B keeps the tag, so k1 has no pass and the agent's
// pass still does not count. B's report whose tree changed the declaring file and whose list omits
// the tag returns k1 to agent evidence: the pass stands on the agent's result, which counts, and k1
// has no report answer.
func TestARemovedDeclarationReturnsTheCheckToAgentEvidence(t *testing.T) {
	t.Parallel()
	v1, v2 := carryPath, "/api/v2/issues/"+apitest.CarryIssue+"/checks"
	reads := []string{v1, v2, v1 + "?at=" + apitest.FormerB, v2 + "?at=" + apitest.FormerB}
	declaredAtA := func(t *testing.T) (*testserver.MarksRig, string) {
		t.Helper()
		r := testserver.NewCarryRig(t, apitest.MarksVerification)
		revision := revisionOfK1(t, r)
		seedTestReport(t, r.Database, seededReport{head: apitest.FormerA, run: 1001, tests: []declaredTest{{TestID: declaringTest, Outcome: "pass", Revision: revision}}})
		r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
		pass := apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", "pass", apitest.FormerB, nil))
		if !strings.Contains(pass.NotCounted, declaringTest) {
			t.Errorf("the agent's pass at B answers not_counted %q, want a reason that names %s, which A's list declares", pass.NotCounted, declaringTest)
		}
		for _, path := range reads {
			if k1 := declaredCheckAt(t, r.Handler, path, "k1"); k1.PassStands.Answer == "yes" {
				t.Errorf("%s: before B's report, k1 answers pass_stands %+v, want no pass", path, k1.PassStands)
			}
		}
		return r, pass.ID
	}
	t.Run("a list at the same tree that omits the tag", func(t *testing.T) {
		t.Parallel()
		r, pass := declaredAtA(t)
		seedTestReport(t, r.Database, seededReport{head: apitest.FormerB, run: 1002})
		for _, path := range reads {
			k1 := declaredCheckAt(t, r.Handler, path, "k1")
			if k1.PassStands.Answer == "yes" || slices.Contains(standingResults(k1.PassStands), pass) {
				t.Errorf("%s: k1 answers pass_stands %+v, want no pass: B's list at A's tree omits a tag that A's list holds", path, k1.PassStands)
			}
			if kept := resultOf(t, k1, pass); !strings.Contains(kept.NotCounted, declaringTest) {
				t.Errorf("%s: the agent's pass at B answers not_counted %q, want a reason that names %s", path, kept.NotCounted, declaringTest)
			}
		}
	})
	t.Run("a list whose tree changed the declaring file and omits the tag", func(t *testing.T) {
		t.Parallel()
		r, pass := declaredAtA(t)
		seedTestReport(t, r.Database, seededReport{head: apitest.FormerB, run: 1003, tree: strings.Repeat("d", 40), blob: strings.Repeat("c", 40)})
		for _, path := range reads {
			k1 := declaredCheckAt(t, r.Handler, path, "k1")
			if k1.PassStands.Answer != "yes" || !slices.Contains(standingResults(k1.PassStands), pass) || k1.Report != nil {
				t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want yes from the agent's pass %s and no report", path, k1.PassStands, k1.Report, pass)
			}
			if kept := resultOf(t, k1, pass); kept.NotCounted != "" {
				t.Errorf("%s: the agent's pass at B answers not_counted %q, want none: B's list no longer declares k1", path, kept.NotCounted)
			}
		}
	})
}

// crossIssueVerification is ACME-2's Verification document: its k1, the block id of ACME-1's k1,
// applies to the branch legion/ACME-2-a alone, and its k2 to every branch.
const crossIssueVerification = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\"legion/ACME-2-a\"}\n" +
	"The second issue's part passes.\n:::\n\n:::check{#k2 surface=\"cli\" run=\"go test ./...\"}\nThe second issue's rest passes.\n:::\n"

// ACME-1 and ACME-2 each hold a check k1, and three pull requests hold one head A: 70 of ACME-1 on
// legion/work, and 71 on legion/ACME-2-a and 72 on legion/other, both of ACME-2. Each pull request's
// report binds ACME-2's k1: 70's and 72's fail it, 71's passes it. A binding decides only its own
// issue's check, inside that check's branch scope: ACME-1's k1 keeps an agent's pass, which counts,
// and has no report answer; ACME-2's k1, which applies to 71 alone, passes on 71's report.
func TestACrossIssueBindingOnlyDecidesItsOwnIssue(t *testing.T) {
	t.Parallel()
	const other = apitest.MarksProject + "-2"
	r := newSettlingMarksRig(t, 2)
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+other, "verification.md", crossIssueVerification)
	testserver.AwaitSettledDocuments(t, r.Database)
	revision := apitest.CheckOf(t, apitest.ReadResults(t, r.Handler, other), "k1").Version
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	issue, at, now := other, apitest.FormerSecond(0), time.Now()
	for _, head := range []struct {
		number int
		branch string
	}{{71, "legion/ACME-2-a"}, {72, "legion/other"}} {
		pull := delivery.PullRequestHead{
			Repo: apitest.MarksOwnRepo, Number: head.number, HeadSHA: apitest.FormerA, HeadRef: head.branch, BaseRef: "main", State: "open",
			IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, Title: "The second issue", EventAt: &at, CheckedAt: &now, FromEvent: true,
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, nil, pull); err != nil {
			t.Fatalf("write %s#%d on %s at A: %v", apitest.MarksOwnRepo, head.number, head.branch, err)
		}
	}
	agent := testserver.EachHeadResult(t, r.Handler, apitest.CarryIssue, "k1", "tester", "pass", apitest.FormerA)
	for _, seeded := range []seededReport{
		{issue: other, pull: 70, branch: "legion/work", head: apitest.FormerA, run: 1101, tests: []declaredTest{{TestID: declaringTest, Outcome: "fail", Revision: revision}}},
		{issue: other, pull: 71, branch: "legion/ACME-2-a", head: apitest.FormerA, run: 1102, tests: []declaredTest{{TestID: declaringTest, Outcome: "pass", Revision: revision}}},
		{issue: other, pull: 72, branch: "legion/other", head: apitest.FormerA, run: 1103, tests: []declaredTest{{TestID: declaringTest, Outcome: "fail", Revision: revision}}},
	} {
		seedTestReport(t, r.Database, seeded)
	}
	if _, err := r.Database.Pool.Exec(t.Context(), `select check_states_owe($1)`, apitest.CarryIssue); err != nil {
		t.Fatalf("mark %s owed: %v", apitest.CarryIssue, err)
	}
	r.Settle(t)

	if own, held := apitest.PublishedRow(t, r.Database, apitest.CarryIssue, apitest.MarksOwnRepo, apitest.FormerA, "k1"); !held || own.State != "yes" || own.CiCase != "" {
		t.Errorf("%s's k1 at A is published %+v (held %t), want yes from the agent's pass and no CI case", apitest.CarryIssue, own, held)
	}
	if theirs, held := apitest.PublishedRow(t, r.Database, other, apitest.MarksOwnRepo, apitest.FormerA, "k1"); !held || theirs.State != "yes" || theirs.CiCase != "test_pass" {
		t.Errorf("%s's k1 at A is published %+v (held %t), want yes, test_pass from pull request 71's report", other, theirs, held)
	}
	for _, path := range []string{carryPath, carryPath + "?at=" + apitest.FormerA, "/api/v2/issues/" + apitest.CarryIssue + "/checks?at=" + apitest.FormerA} {
		k1 := declaredCheckAt(t, r.Handler, path, "k1")
		if k1.PassStands.Answer != "yes" || !slices.Contains(standingResults(k1.PassStands), agent) || k1.Report != nil {
			t.Errorf("%s: %s's k1 answers pass_stands %+v and report %+v, want yes from the agent's pass and no report", path, apitest.CarryIssue, k1.PassStands, k1.Report)
		}
		if kept := resultOf(t, k1, agent); kept.NotCounted != "" {
			t.Errorf("%s: the agent's pass answers not_counted %q, want none: no test declares %s's k1", path, kept.NotCounted, apitest.CarryIssue)
		}
	}
	theirs := "/api/v1/issues/" + other + "/results"
	for _, path := range []string{theirs, theirs + "?at=" + apitest.FormerA, "/api/v2/issues/" + other + "/checks?at=" + apitest.FormerA} {
		k1 := declaredCheckAt(t, r.Handler, path, "k1")
		if k1.PassStands.Answer != "yes" || k1.Report == nil || k1.Report.State != "pass" || k1.Report.PullRequest != 71 || k1.Report.RunID != 1102 {
			t.Errorf("%s: %s's k1 answers pass_stands %+v and report %+v, want yes from run 1102 of pull request 71", path, other, k1.PassStands, k1.Report)
		}
	}
}

// An agent's result read at a named commit (?at=) is read without the pull request attribution that
// test reports use: with the pull request heads unreadable, the read at H1 still answers 200 with
// the agent's pass and no report, while a read at the current heads, which needs them, does not.
func TestANamedAgentResultReadDoesNotNeedPullRequestAttribution(t *testing.T) {
	t.Parallel()
	r := testserver.NewMarksRig(t, 1)
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+apitest.CarryIssue, "verification.md", apitest.MarksVerification)
	testserver.AwaitSettledDocuments(t, r.Database)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.EachHeadH1, 0))
	id := testserver.EachHeadResult(t, r.Handler, apitest.CarryIssue, "k1", "tester", "pass", apitest.EachHeadH1)
	if k1 := declaredCheckAt(t, r.Handler, carryPath, "k1"); k1.PassStands.Answer != "yes" || !slices.Contains(standingResults(k1.PassStands), id) {
		t.Fatalf("before the heads are made unreadable, the read at the current heads answers k1 %+v, want yes from %s", k1.PassStands, id)
	}
	// The rig's database is this test's own clone (storetest.Open), so the rename reaches no other test.
	if _, err := r.Database.Pool.Exec(t.Context(), `alter table pull_request_heads rename to pull_request_heads_unreadable`); err != nil {
		t.Fatalf("make the pull request heads unreadable: %v", err)
	}
	// Control: the read at the current heads needs the pull request heads, so with them unreadable it
	// does not answer k1's pass.
	if control := apitest.DispatchRequest(t, r.Handler, http.MethodGet, carryPath, nil, "alice"); control.Code == http.StatusOK {
		if k1 := declaredCheckOf(t, carryPath, control, "k1"); k1.PassStands.Answer == "yes" {
			t.Fatalf("the read at the current heads answers k1 %+v with the pull request heads unreadable: the rename hides nothing the read needs", k1.PassStands)
		}
	}
	for _, path := range []string{carryPath + "?at=" + apitest.EachHeadH1, "/api/v2/issues/" + apitest.CarryIssue + "/checks?at=" + apitest.EachHeadH1} {
		k1 := declaredCheckAt(t, r.Handler, path, "k1")
		if k1.PassStands.Answer != "yes" || !slices.Equal(k1.PassStands.Results, []string{id}) || k1.Report != nil {
			t.Errorf("%s: k1 answers pass_stands %+v and report %+v, want yes from %s and no report", path, k1.PassStands, k1.Report, id)
		}
	}
}
