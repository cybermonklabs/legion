package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/testreport"
)

const testReportCommit = "aabbccddaabbccddaabbccddaabbccddaabbccdd"
const testReportOtherCommit = "0011223300112233001122330011223300112233"

func testReportStorageRig(t *testing.T, issues int) (*testReportRig, *marksRig) {
	t.Helper()
	r := newTestReportRig(t)
	marks := &marksRig{handler: r.handler, database: r.db}
	for n := 1; n <= issues; n++ {
		marks.fileIssue(t, "ACME", n)
	}
	return r, marks
}

func testReportVerification(t *testing.T, r *testReportRig, issue, document string) {
	t.Helper()
	uploadDocument(t, r.handler, "/api/v1/issues/"+issue, "verification.md", document)
	awaitSettledDocuments(t, r.db)
}

func reportTest(test, issue, block string) testReportTest {
	return testReportTest{TestID: "//p:" + test, Outcome: "pass", Checks: []testReportCheck{{Issue: issue, Block: block, Revision: 1}}}
}

func storageFixture(kind string) testReportRunFixture {
	branch := "feature/report"
	if kind == "main" {
		branch = "main"
	}
	return testReportRunFixture{Commit: testReportCommit, RunID: 100, RunAttempt: 1, RunKind: kind, Branch: branch}
}

func requireTestReport(t *testing.T, r *testReportRig, run testReportRunFixture, tests ...testReportTest) testReportReceipt {
	t.Helper()
	response := r.post(t, run, tests)
	if response.Code != http.StatusCreated {
		t.Fatalf("store report: status %d: %s", response.Code, response.Body.String())
	}
	answer := decodeBody[testReportReceipt](t, response)
	if answer.ReportID == 0 {
		t.Fatalf("store report returned no ID: %+v", answer)
	}
	return answer
}

func TestATestReportStoresItsAttemptAndMarksInOneTransaction(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 1)
	testReportVerification(t, r, "ACME-1", marksVerification)
	marks.head(t, "acme/widgets", 70, testReportCommit, "open", "ACME-1")
	marks.exec(t, `create function test_refuse_report_mark() returns trigger language plpgsql as $$
		begin raise exception 'test refused report mark'; end $$`)
	marks.exec(t, `create trigger test_refuse_report_mark before insert on check_states_owed
		for each row execute function test_refuse_report_mark()`)
	run := storageFixture("pull_request")
	row := reportTest("one", "ACME-1", "k1")
	response := r.post(t, run, []testReportTest{row})
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("failed mark: status %d: %s", response.Code, response.Body.String())
	}
	var reports, bindings int
	if err := r.db.Pool.QueryRow(t.Context(), `select (select count(*) from test_reports),
		(select count(*) from test_report_bindings)`).Scan(&reports, &bindings); err != nil || reports != 0 || bindings != 0 {
		t.Fatalf("after refused mark: reports=%d bindings=%d error=%v", reports, bindings, err)
	}
	requireReportEvents(t, r, nil)
	marks.exec(t, `drop trigger test_refuse_report_mark on check_states_owed`)
	accepted := requireTestReport(t, r, run, row)
	requireReportEvents(t, r, []string{fmt.Sprintf("ACME-1:%d:%s:100:1:pull_request", accepted.ReportID, testReportCommit)})
}

func TestAGroupReportKeepsAValidBindingOutsideItsMembers(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 2)
	marks.head(t, "acme/widgets", 70, testReportOtherCommit, "open", "ACME-1")
	testReportVerification(t, r, "ACME-2", checkStatesBlock("k1",
		ciCheckOrdinary+` branches="acme/widgets:feature/other"`, "The other branch passes its test."))
	run := storageFixture("group")
	run.Branch = "automation/merge-bot/report-test/1"
	r.seedStaging(t, run, 70)
	receipt := requireTestReport(t, r, run, reportTest("one", "ACME-2", "k1"))
	if len(receipt.Refused) != 0 {
		t.Fatalf("the staging inventory refused a valid check outside its members: %+v", receipt.Refused)
	}
	var branch string
	if err := r.db.Pool.QueryRow(t.Context(), `select branch from test_report_bindings where report_id = $1 and issue_key = 'ACME-2'`,
		receipt.ReportID).Scan(&branch); err != nil || branch != run.Branch {
		t.Fatalf("binding records branch %q, want tested ref %q: %v", branch, run.Branch, err)
	}
	basis := testreport.Staging("acme/widgets", run.Commit, run.RunID, run.RunAttempt).
		WithBranchScope(func(branch string) bool { return branch == "feature/other" })
	answer, err := testreport.Decide(t.Context(), r.db.Pool, "ACME-2", "k1", 1, basis)
	if err != nil || answer.State != "none" {
		t.Fatalf("a report outside the check's branch scope decided it: %+v: %v", answer, err)
	}
}

func TestAGroupReportMarksEachMembersIssue(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 3)
	for number := 70; number <= 72; number++ {
		issue := fmt.Sprintf("ACME-%d", number-69)
		testReportVerification(t, r, issue, marksVerification)
		marks.head(t, "acme/widgets", number, testReportOtherCommit, "open", issue)
	}
	run := storageFixture("group")
	run.Branch = "automation/merge-bot/report-test/1"
	r.seedStaging(t, run, 70, 71)
	marks.exec(t, `create table test_report_observed_marks (issue text)`)
	marks.exec(t, `create function test_record_report_mark() returns trigger language plpgsql as $$
		begin insert into test_report_observed_marks values (new.issue_key); return new; end $$`)
	marks.exec(t, `create trigger test_record_report_mark after insert on check_states_owed
		for each row execute function test_record_report_mark()`)
	receipt := requireTestReport(t, r, run, reportTest("one", "ACME-1", "k1"))
	if len(receipt.Refused) != 0 {
		t.Fatalf("group report refused its member's binding: %+v", receipt.Refused)
	}
	requireReportPass(t, r, "ACME-1", testreport.Staging("acme/widgets", run.Commit, run.RunID, run.RunAttempt))
	var marked []string
	if err := r.db.Pool.QueryRow(t.Context(), `select array_agg(distinct issue order by issue)
		from test_report_observed_marks`).Scan(&marked); err != nil || !slices.Equal(marked, []string{"ACME-1", "ACME-2"}) {
		t.Fatalf("group report marked %v, want ACME-1 and ACME-2: %v", marked, err)
	}
}

func TestAForkReportMarksItsParentPullRequestAndPublishesEvidence(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 2)
	const parent = "acme-upstream/widgets"
	testReportVerification(t, r, "ACME-1", marksVerification)
	marks.head(t, parent, 70, testReportCommit, "open", "ACME-1")
	marks.head(t, "acme/widgets", 70, testReportOtherCommit, "open", "ACME-2")
	marks.exec(t, `update pull_request_heads set read_via = 'acme/widgets' where repo = $1 and number = 70`, parent)
	marks.exec(t, `delete from check_states_owed where issue_key in ('ACME-1', 'ACME-2')`)

	receipt := requireTestReport(t, r, storageFixture("pull_request"), reportTest("one", "ACME-1", "k1"))
	var owed []string
	if err := r.db.Pool.QueryRow(t.Context(), `select array_agg(distinct issue_key order by issue_key)
		from check_states_owed where issue_key in ('ACME-1', 'ACME-2')`).Scan(&owed); err != nil || !slices.Equal(owed, []string{"ACME-1"}) {
		t.Fatalf("fork report marked %v, want only the parent pull request's issue ACME-1: %v", owed, err)
	}
	requireReportEvents(t, r, []string{fmt.Sprintf("ACME-1:%d:%s:100:1:pull_request", receipt.ReportID, testReportCommit)})
}

func TestAnEvidenceChangeAtAnOpenHeadAppendsTheIssuesEvent(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 1)
	testReportVerification(t, r, "ACME-1", marksVerification)
	marks.head(t, "acme/widgets", 70, testReportCommit, "open", "ACME-1")
	run := storageFixture("pull_request")
	a := reportTest("one", "ACME-1", "k1")
	b := reportTest("two", "ACME-1", "k1")
	first := requireTestReport(t, r, run, a)
	want := []string{fmt.Sprintf("ACME-1:%d:%s:100:1:pull_request", first.ReportID, testReportCommit)}
	requireReportEvents(t, r, want)
	run.RunAttempt = 2
	changed := requireTestReport(t, r, run, a, b)
	want = append(want, fmt.Sprintf("ACME-1:%d:%s:100:2:pull_request", changed.ReportID, testReportCommit))
	requireReportEvents(t, r, want)
	run.RunID, run.RunAttempt = 101, 1
	newRun := requireTestReport(t, r, run, a, b)
	want = append(want, fmt.Sprintf("ACME-1:%d:%s:101:1:pull_request", newRun.ReportID, testReportCommit))
	requireReportEvents(t, r, want)
	if replay := requireTestReport(t, r, run, a, b); replay.ReportID != newRun.ReportID {
		t.Fatalf("replay returned report %d, want %d", replay.ReportID, newRun.ReportID)
	}
	requireReportEvents(t, r, want)
}

func TestAnOpenHeadReportEventComparesOnlyScopedDecidingEvidence(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 1)
	const issue = "ACME-1"
	testReportVerification(t, r, issue, checkStatesBlock("k1", ciCheckOrdinary+` branches="feature/report"`, "The scoped branch passes its test."))
	marks.head(t, "acme/widgets", 70, testReportCommit, "open", issue)
	marks.head(t, "acme/widgets", 71, testReportCommit, "open", issue)
	marks.exec(t, `update pull_request_heads set head_ref = case number when 70 then 'feature/report' else 'feature/other' end`)

	pull := storageFixture("pull_request")
	stale := reportTest("one", issue, "k1")
	stale.Checks[0].Revision = 2
	recorded := requireTestReport(t, r, pull, stale)
	if len(recorded.Stale) != 1 || len(recorded.Refused) != 0 {
		t.Fatalf("expected an accepted stale declaration: %+v", recorded)
	}
	want := []string{fmt.Sprintf("%s:%d:%s:100:1:pull_request", issue, recorded.ReportID, testReportCommit)}
	requireReportEvents(t, r, want)

	group := storageFixture("group")
	group.RunID, group.Branch = 101, "automation/merge-bot/report-test/1"
	r.seedStaging(t, group, 70, 71)
	// This accepted inventory predates the branch restriction. Its other-branch failure remains
	// in history, but is not in the active declaration list.
	if _, inserted, err := testreport.Insert(t.Context(), r.db.Pool, testreport.Report{
		Project: "ACME", Repository: "acme/widgets", RepositoryID: 44, RepositoryOwnerID: 11,
		Commit: group.Commit, RunID: group.RunID, RunAttempt: group.RunAttempt, RunKind: group.RunKind,
		Branch: group.Branch, PayloadSHA256: "older-scoped-fixture",
	}, []testreport.Binding{
		{Issue: issue, Block: "k1", Revision: 2, TestID: "//p:one", Outcome: "pass", Branch: "feature/report"},
		{Issue: issue, Block: "k1", Revision: 1, TestID: "//p:outside", Outcome: "fail", Branch: "feature/other"},
	}); err != nil || !inserted {
		t.Fatalf("seed the old inventory: inserted %v, error %v", inserted, err)
	}
	group.RunAttempt = 2
	requireTestReport(t, r, group, stale)
	requireReportEvents(t, r, want)
	check := checkOf(t, readResults(t, r.handler, issue), "k1")
	if check.PassStands.Answer != "no" || check.Report == nil || check.Report.RunID != pull.RunID ||
		len(check.Report.Tests) != 1 || check.Report.Tests[0].Freshness != "stale" {
		t.Fatalf("the stale pull request result stopped deciding the head: %+v, report %+v", check.PassStands, check.Report)
	}

	group.RunAttempt = 3
	changed := requireTestReport(t, r, group, stale, reportTest("extra", issue, "k1"))
	want = append(want, fmt.Sprintf("%s:%d:%s:101:3:group", issue, changed.ReportID, testReportCommit))
	requireReportEvents(t, r, want)
}

func TestAnOpenHeadRerunCannotAdvanceAnAfterMergeCheck(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 1)
	const issue = "ACME-1"
	testReportVerification(t, r, issue, checkStatesBlock("k1", ciCheckOrdinary+` when="after_merge"`, "The merged code passes."))
	marks.head(t, "acme/widgets", 70, testReportCommit, "open", issue)
	run := storageFixture("pull_request")
	test := reportTest("one", issue, "k1")
	first := requireTestReport(t, r, run, test)
	want := []string{fmt.Sprintf("%s:%d:%s:100:1:pull_request", issue, first.ReportID, testReportCommit)}
	requireReportEvents(t, r, want)

	run.RunAttempt++
	requireTestReport(t, r, run, test)
	requireReportEvents(t, r, want)
	check := checkOf(t, readResults(t, r.handler, issue), "k1")
	if check.Report == nil || check.Report.RunID != 0 || check.PassStands.Answer == "yes" {
		t.Fatalf("the open head settled an after_merge check: %+v, report %+v", check.PassStands, check.Report)
	}
}

func TestAReportMarksTheScopedBranchWhenTwoPullRequestsShareAHead(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 1)
	testReportVerification(t, r, "ACME-1", checkStatesBlock("k1", ciCheckOrdinary+` branches="feature/report"`, "The scoped branch passes its test."))
	marks.head(t, "acme/widgets", 70, testReportCommit, "open", "ACME-1")
	marks.head(t, "acme/widgets", 71, testReportCommit, "open", "ACME-1")
	marks.exec(t, `update pull_request_heads set head_ref = case number when 70 then 'feature/other' else 'feature/report' end`)
	accepted := requireTestReport(t, r, storageFixture("pull_request"), reportTest("one", "ACME-1", "k1"))
	requireReportEvents(t, r, []string{fmt.Sprintf("ACME-1:%d:%s:100:1:pull_request", accepted.ReportID, testReportCommit)})
}

func TestAConflictShowsBothStoredPayloads(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 1)
	testReportVerification(t, r, "ACME-1", marksVerification)
	marks.head(t, "acme/widgets", 70, testReportCommit, "open", "ACME-1")
	run := storageFixture("pull_request")
	withTest := requireTestReport(t, r, run, reportTest("one", "ACME-1", "k1"))
	withoutTest := requireTestReport(t, r, run)
	check := checkOf(t, readResults(t, r.handler, "ACME-1"), "k1")
	if check.Report == nil || check.PassStands.Answer != "unknown" || len(check.Report.History) != 2 {
		t.Fatalf("conflicting attempts did not explain the unknown result: %+v, history %+v", check.PassStands, check.Report)
	}
	got := make(map[int64]int)
	for _, record := range check.Report.History {
		if !record.AttemptConflict || record.RunID != run.RunID || record.RunAttempt != run.RunAttempt {
			t.Fatalf("wrong conflicting payload identity: %+v", record)
		}
		got[record.ReportID] = len(record.Tests)
	}
	if n, ok := got[withoutTest.ReportID]; !ok || n != 0 || got[withTest.ReportID] != 1 {
		t.Fatalf("history %v, want report %d with one test and report %d with no bindings", got, withTest.ReportID, withoutTest.ReportID)
	}
}

func TestAnIdenticalRetransmissionPreservesItsBindingReceipt(t *testing.T) {
	t.Parallel()
	r, _ := testReportStorageRig(t, 1)
	run := storageFixture("pull_request")
	test := reportTest("one", "ACME-1", "k1")
	original := requireTestReport(t, r, run, test)
	if len(original.Refused) != 1 {
		t.Fatalf("a check with no Verification document was not refused: %+v", original)
	}
	testReportVerification(t, r, "ACME-1", marksVerification)
	replay := requireTestReport(t, r, run, test)
	if replay.ReportID != original.ReportID || !slices.Equal(replay.Refused, original.Refused) {
		t.Fatalf("replay answered %+v, want the original receipt %+v", replay, original)
	}
	run.RunAttempt++
	fresh := requireTestReport(t, r, run, test)
	if len(fresh.Refused) != 0 || fresh.ReportID == original.ReportID {
		t.Fatalf("the new attempt did not accept the new binding: %+v", fresh)
	}
}

func TestAMainReportAtAMergeCommitAppendsTheIssuesEvent(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 3)
	testReportVerification(t, r, "ACME-2", marksVerification)
	marks.head(t, "acme/widgets", 72, testReportOtherCommit, "merged", "ACME-2")
	marks.head(t, "acme/widgets", 73, testReportOtherCommit, "merged", "ACME-3")
	marks.exec(t, `update pull_request_heads set merge_commit_sha = $1 where number = 72`, testReportCommit)
	marks.exec(t, `update pull_request_heads set merge_commit_sha = $1 where number = 73`, testReportOtherCommit)
	main := storageFixture("main")
	accepted := requireTestReport(t, r, main, reportTest("one", "ACME-2", "k1"))
	if len(accepted.Refused) != 0 {
		t.Fatalf("main report refused its matched merge binding: %+v", accepted.Refused)
	}
	requireReportPass(t, r, "ACME-2", testreport.MainAt("acme/widgets", main.Commit))
	want := []string{fmt.Sprintf("ACME-2:%d:%s:100:1:main", accepted.ReportID, testReportCommit)}
	requireReportEvents(t, r, want)
	pr := storageFixture("pull_request")
	pr.RunID++
	requireTestReport(t, r, pr)
	requireReportEvents(t, r, want)
}

func TestAMainForkReportFindsTheParentMergeByItsRowKey(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 2)
	const parent, fork, branch = "acme-upstream/widgets", "acme/widgets", "feature/parent"
	testReportVerification(t, r, "ACME-1", checkStatesBlock("k1",
		ciCheckOrdinary+` when="after_merge" branches="`+branch+`"`, "The merged tree passes."))
	marks.head(t, parent, 70, testReportOtherCommit, "merged", "ACME-1")
	marks.head(t, fork, 70, testReportHead, "merged", "ACME-2")
	marks.exec(t, `update pull_request_heads set read_via = $1, head_ref = $2, merge_commit_sha = $3, merged_at = now()
		where repo = $4 and number = 70`, fork, branch, testReportCommit, parent)
	marks.exec(t, `update pull_request_heads set head_ref = 'feature/unrelated', merge_commit_sha = $1, merged_at = now()
		where repo = $2 and number = 70`, testReportMerge, fork)
	marks.exec(t, `delete from check_states_owed where issue_key in ('ACME-1', 'ACME-2')`)

	receipt := requireTestReport(t, r, storageFixture("main"), reportTest("one", "ACME-1", "k1"))
	if len(receipt.Refused) != 0 {
		t.Errorf("fork main report refused the parent merge's branch-scoped binding: %+v", receipt.Refused)
	}
	var owed []string
	if err := r.db.Pool.QueryRow(t.Context(), `select array_agg(distinct issue_key order by issue_key)
		from check_states_owed where issue_key in ('ACME-1', 'ACME-2')`).Scan(&owed); err != nil || !slices.Equal(owed, []string{"ACME-1"}) {
		t.Errorf("fork main report marked %v, want only the parent merge's issue ACME-1: %v", owed, err)
	}
	requireReportEvents(t, r, []string{fmt.Sprintf("ACME-1:%d:%s:100:1:main", receipt.ReportID, testReportCommit)})
	check := checkOf(t, readResults(t, r.handler, "ACME-1"), "k1")
	if check.PassStands.Answer != "yes" || check.Report == nil || check.Report.RunID != 100 {
		t.Fatalf("parent merge's result = %+v / %+v, want fork run 100 passing", check.PassStands, check.Report)
	}
}

func requireReportPass(t *testing.T, r *testReportRig, issue string, basis testreport.Basis) {
	t.Helper()
	answer, err := testreport.Decide(t.Context(), r.db.Pool, issue, "k1", 1, basis)
	if err != nil || answer.State != "pass" || len(answer.Tests) != 1 || answer.Tests[0].TestID != "//p:one" {
		t.Fatalf("report evidence for %s: %+v, want one passing test: %v", issue, answer, err)
	}
}

func requireReportEvents(t *testing.T, r *testReportRig, want []string) {
	t.Helper()
	rows, err := r.db.Pool.Query(t.Context(), `select issue_key || ':' || (payload ->> 'report_id') || ':' ||
		(payload ->> 'commit') || ':' || (payload ->> 'run_id') || ':' || (payload ->> 'run_attempt') || ':' ||
		(payload ->> 'run_kind') from events where type = 'test_report.recorded' and payload ->> 'repository' = 'acme/widgets' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("test_report.recorded events %v, want %v: %v", got, want, err)
	}
}

func TestABindingToAJobNamedCheckIsRefusedAndTheRestStands(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 1)
	job := checkStatesBlock("k8", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "The workflow succeeds.")
	testReportVerification(t, r, "ACME-1", marksVerification+"\n"+job)
	marks.head(t, "acme/widgets", 70, testReportCommit, "open", "ACME-1")
	answer := requireTestReport(t, r, storageFixture("pull_request"), reportTest("ordinary", "ACME-1", "k1"), reportTest("named", "ACME-1", "k8"))
	if !slices.Equal(answer.Refused, []testReportRefusal{{Issue: "ACME-1", Block: "k8", TestID: "//p:named"}}) {
		t.Fatalf("refused bindings: %+v, want only k8", answer.Refused)
	}
	var accepted []string
	if err := r.db.Pool.QueryRow(t.Context(), `select array_agg(block_id order by block_id)
		from test_report_bindings where report_id = $1`, answer.ReportID).Scan(&accepted); err != nil || !slices.Equal(accepted, []string{"k1"}) {
		t.Fatalf("stored bindings: %v, want only k1: %v", accepted, err)
	}
}

func TestAnOutOfScopeBindingIsRefusedAndItsValidSiblingIsKept(t *testing.T) {
	t.Parallel()
	r, marks := testReportStorageRig(t, 2)
	testReportVerification(t, r, "ACME-1", marksVerification)
	testReportVerification(t, r, "ACME-2", checkStatesBlock("k1", ciCheckOrdinary+` ci_repo="other/widgets"`, "That repository proves its own check."))
	marks.head(t, "acme/widgets", 70, testReportCommit, "open", "ACME-1")
	answer := requireTestReport(t, r, storageFixture("pull_request"), reportTest("shared", "ACME-1", "k1"), reportTest("unrelated", "ACME-2", "k1"), reportTest("missing", "ACME-2", "k2"))
	want := []testReportRefusal{{Issue: "ACME-2", Block: "k1", TestID: "//p:unrelated"}, {Issue: "ACME-2", Block: "k2", TestID: "//p:missing"}}
	if len(answer.Refused) != len(want) || !slices.Contains(answer.Refused, want[0]) || !slices.Contains(answer.Refused, want[1]) {
		t.Fatalf("refused bindings: %+v, want %+v", answer.Refused, want)
	}
	var accepted []string
	if err := r.db.Pool.QueryRow(t.Context(), `select array_agg(issue_key || '#' || block_id order by issue_key, block_id)
		from test_report_bindings where report_id = $1`, answer.ReportID).Scan(&accepted); err != nil || !slices.Equal(accepted, []string{"ACME-1#k1"}) {
		t.Fatalf("stored bindings: %v, want only ACME-1#k1: %v", accepted, err)
	}
}
