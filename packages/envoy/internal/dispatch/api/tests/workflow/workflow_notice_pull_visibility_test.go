//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hiddenJob = "Linux / concealed-build"
	hiddenLog = "https://example.invalid/runs/123/job/456"
)

func hideSettlementPull(t *testing.T, rig testserver.TaskWorkflowRig) {
	t.Helper()
	linkPull(t, rig, concealedIssue(t, rig), fmt.Sprintf("https://github.com/%s/pull/%d", apitest.SettlementRepo, apitest.SettlementPull))
}

func recordArchitect(t *testing.T, rig testserver.TaskWorkflowRig, session string) {
	t.Helper()
	apitest.WantStatus(t, "record the architect of "+rig.Issue.Key, rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
		map[string]any{"holders": []map[string]string{{"role": "architect", "session": session}}}), http.StatusOK)
}

func systemNotices(t *testing.T, rig testserver.TaskWorkflowRig) []string {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `select body from comments
		where issue_key = $1 and author->>'id' = 'dispatch-task-workflow' order by created_at, id`, rig.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return bodies
}

func requireNotice(t *testing.T, notices []string, words ...string) {
	t.Helper()
	var found []string
	for _, notice := range notices {
		if strings.Contains(notice, words[0]) {
			found = append(found, notice)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d notices hold %q, want one: %q", len(found), words[0], notices)
	}
	for _, word := range words[1:] {
		if !strings.Contains(found[0], word) {
			t.Errorf("the notice lacks %q: %q", word, found[0])
		}
	}
	for _, hidden := range []string{apitest.TaskWorkflowHead, apitest.SettlementRepo, hiddenJob, hiddenLog, "`startup`", "`functional-proof`"} {
		if strings.Contains(found[0], hidden) {
			t.Errorf("the notice tells every reader of the issue %q: %q", hidden, found[0])
		}
	}
}

// TestANoticeTellsNothingOfAPullRequestThatAReaderMayNotSee: a notice is a comment that every reader of the issue gets. The
// notices here are about work on a pull request that an issue of a hidden project links. Each one still comes, with its task and
// its report, and leaves out the commit, the address, the checks, the failed job and the address of its log.
func TestANoticeTellsNothingOfAPullRequestThatAReaderMayNotSee(t *testing.T) {
	t.Parallel()
	t.Run("an input was attested", func(t *testing.T) {
		t.Parallel()
		f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("pass"),
			map[string]any{"id": "direct", "role": "reviewer", "needs": []string{"join"}})
		source := f.Take(t, "join", f.Team)
		f.ReportJoin(t, source, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
		f.ConfirmAt(t, f.Take(t, "direct", f.Team), f.Worker(t, "session-hidden-direct"), apitest.TaskWorkflowHead)
		hideSettlementPull(t, f.TaskWorkflowRig)
		review, checker := f.Take(t, "pass", f.Team), f.Worker(t, "session-hidden-attester")
		receipt := f.ReportReview(t, review, f.ConfirmAt(t, review, checker, apitest.TaskWorkflowHead), checker, "pass")
		requireNotice(t, systemNotices(t, f.TaskWorkflowRig), "was attested. Report `"+receipt.ID+"`.", "Input task `join`")
	})
	t.Run("a fix changed nothing", func(t *testing.T) {
		t.Parallel()
		m := reviewedWorkAt(t, apitest.TaskWorkflowHead, "")
		const architect = "session-hidden-fix-architect"
		recordArchitect(t, m.TaskWorkflowRig, architect)
		m.publish("no", "fail", "failure")
		apitest.SeedExec(t, m.Database, "the failed job and its log", `update workflow_task_pending_ci_failures set job_name = $2, log_url = $3
			where issue_key = $1`, m.Issue.Key, hiddenJob, hiddenLog)
		work := apitest.TaskAttemptIn(t, m.Workflow(t), m.work)
		fix := m.TaskWorkflowRig.TakeReturned(t, "work", architect, *work.Report, nil, "startup")
		hideSettlementPull(t, m.TaskWorkflowRig)
		implementer := m.Worker(t, "session-hidden-fix")
		receipt := m.ReportFor(t, fix, m.ConfirmAt(t, fix, implementer, apitest.TaskWorkflowHead), implementer,
			report.Facts{Summary: "Inspected the failure without changing the work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
		requireNotice(t, systemNotices(t, m.TaskWorkflowRig), "The CI fix reported no change. A check still fails. Fix report `"+receipt.ID+"`.")
	})
	for name, test := range map[string]struct {
		publish bool
		want    string
	}{
		"a tester waits for a check":     {publish: true, want: ": some of the applicable checks have no decisive state. The task stays"},
		"a tester waits for a check set": {want: "no current check set names the applicable checks."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newTesterWait(t, test.publish)
			hideSettlementPull(t, w.f.TaskWorkflowRig)
			if sent := w.pass(t, w.received.Add(testerWaitTenMinutes)); sent != 1 {
				t.Fatalf("the pass sent %d notices, want one", sent)
			}
			requireNotice(t, w.notices(t), "Tester report `"+w.receipt.ID+"`", test.want)
		})
	}
	for name, links := range map[string]struct {
		private bool
		hidden  int
	}{
		"a tester waits for a branch of two pull requests":                                         {},
		"a tester waits for a branch of two pull requests, and a private project links neither":    {private: true},
		"a tester waits for a branch of two pull requests, and a private project links the first":  {private: true, hidden: apitest.SettlementPull},
		"a tester waits for a branch of two pull requests, and a private project links the second": {private: true, hidden: apitest.SettlementPull + 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := branchPullFixture(t, "work", "open")
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull+1, apitest.TaskWorkflowHead, "open", f.Issue.Key)
			apitest.SeedExec(t, f.Database, "put a second pull request on the branch of work", `update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`,
				apitest.SettlementRepo, apitest.SettlementPull+1, "legion/"+f.Issue.Key+".work")
			recordArchitect(t, f.TaskWorkflowRig, f.Worker(t, "session-hidden-choice-architect").Token)
			reportWithoutPull(t, f)
			receipt := testAtHead(t, f, 1)
			if links.private {
				issue := concealedIssue(t, f.TaskWorkflowRig)
				if links.hidden != 0 {
					linkPull(t, f.TaskWorkflowRig, issue, fmt.Sprintf("https://github.com/%s/pull/%d", apitest.SettlementRepo, links.hidden))
				}
			}
			var received time.Time
			if err := f.Database.Pool.QueryRow(t.Context(), `select received_at from workflow_run_reports where issue_key = $1 and id = $2`,
				f.Issue.Key, receipt).Scan(&received); err != nil {
				t.Fatal(err)
			}
			if _, err := api.NoticeTesterWaitsForTest(testwait.Context(t), *api.ServerDepsForTest(f.Served), received.Add(testerWaitTenMinutes), time.Minute); err != nil {
				t.Fatal(err)
			}
			named := fmt.Sprintf(": `%[1]s#%[2]d`, `%[1]s#%[3]d`", apitest.SettlementRepo, apitest.SettlementPull, apitest.SettlementPull+1)
			if links.hidden != 0 {
				named = ""
			}
			notices := strings.Join(systemNotices(t, f.TaskWorkflowRig), "\n")
			if want := "so Dispatch takes none of them for it" + named + "."; strings.Count(notices, want) != 1 {
				t.Errorf("the notice lacks %q: %q", want, notices)
			}
		})
	}
	for name, test := range map[string]struct {
		hide func(*testing.T, testserver.TaskWorkflowRig)
		gave string
		tell bool
		want func(issue string) string
	}{
		"a report on a hidden pull request was refused": {hide: hideSettlementPull, want: func(issue string) string { return " for " + issue + ", attempt " }},
		"a report was refused for a hidden pull request of other work": {hide: func(t *testing.T, rig testserver.TaskWorkflowRig) {
			linkPull(t, rig, concealedIssue(t, rig), "https://github.com/acme/other-work/pull/99")
		}, gave: "The branch is that of acme/other-work#99.", want: func(issue string) string { return " for " + issue + ", attempt " }},
		"a report was refused for a visible pull request of other work": {hide: func(t *testing.T, rig testserver.TaskWorkflowRig) { concealedIssue(t, rig) },
			gave: "The branch is that of acme/other-work#99.", tell: true, want: func(issue string) string { return " for " + issue + ", attempt " }},
		"a report on an issue of a hidden project was refused": {hide: func(t *testing.T, rig testserver.TaskWorkflowRig) {
			team := testserver.DefaultDependencyIssue(t, rig.RouteTour)
			recordArchitect(t, team, "session-hidden-refusal-team")
			apitest.SeedExec(t, rig.Database, "the team's own issue hears of it", `update workflow_run_report_notices set recipient_issue_key = $2
				where issue_key = $1`, rig.Issue.Key, team.Issue.Key)
			apitest.SeedExec(t, rig.Database, "close the task's project to everybody but carol",
				`update projects set visibility = 'private', owner = 'carol' where key = $1`, core.LegionProjectOfForTest(rig.Issue.Key))
		}, want: func(string) string { return " of attempt " }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewBoundReportObservationReplayFixture(t)
			recordArchitect(t, f.TaskWorkflowRig, f.Worker(t, "session-hidden-refusal-architect").Token)
			repositoryID, _ := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			refused := f.Serve(f.RequestWithRepositoryID(t, uuid.NewString(), repositoryID+1))
			reason := apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT").Error
			test.hide(t, f.TaskWorkflowRig)
			if test.gave != "" {
				reason = test.gave
				apitest.SeedExec(t, f.Database, "the refusal names other work", `update workflow_run_report_notices set reason = $2 where issue_key = $1`, f.Issue.Key, reason)
			}
			if err := api.ServerSettleOwedDeliveriesForTest(f.Served, t.Context()); err != nil {
				t.Fatal(err)
			}
			rows, err := f.Database.Pool.Query(t.Context(), `select body from comments where author->>'id' = 'dispatch-task-workflow'`)
			if err != nil {
				t.Fatal(err)
			}
			notices, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			requireNotice(t, notices, "Dispatch refused the saved report"+test.want(f.Issue.Key), "(RUN_REPORT_CONFLICT).")
			if told := strings.Contains(strings.Join(notices, "\n"), reason); told != test.tell {
				t.Errorf("the notice gives the reason: %t, want %t, since it can name the work: %q", told, test.tell, notices)
			}
		})
	}
}
