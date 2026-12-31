//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// TestAnAfterMergeCheckFailureOnTheOpenIssueTellsTheArchitectOnce records a failed result of an
// after_merge check at the commit of the issue's protected merge while the issue stays open.
// Dispatch keeps the result as a defect of the issue and sends the issue architect one message that
// names the check, the result and the commit. A later task settlement, a later pass of the check
// and the architect's plan of a task whose fixes_defect is the result send nothing more, and the
// defect holds the close while that task is undelivered.
// The control: a later finalization judges the merge unprotected before the failure, so the failure
// follows no protected merge, sends nothing and holds no defect open.
func TestAnAfterMergeCheckFailureOnTheOpenIssueTellsTheArchitectOnce(t *testing.T) {
	for _, corrected := range []bool{false, true} {
		name := "after the protected merge"
		if corrected {
			name = "control: after a correction judges the merge unprotected"
		}
		t.Run(name, func(t *testing.T) {
			work := map[string]any{"id": "work", "role": "implementer", "merges": false}
			f := testserver.NewTaskSettlementFixture(t, work)
			apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
			architect := f.Worker(t, "session-architect")
			apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
				map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
			const merge = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
			apitest.SeedExec(t, f.Database, "the pull's complete issue attribution",
				`update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			implementer := f.Worker(t, "session-implementer")
			attempt := f.Take(t, "work", f.Team)
			f.ReportFor(t, attempt, f.ConfirmAt(t, attempt, implementer, apitest.TaskWorkflowHead), implementer, report.Facts{
				Summary: "Work published", Commit: apitest.TaskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			})
			now := time.Now()
			finalize := func(t *testing.T, at time.Time) {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/" + f.Issue.Key,
					BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
					State: "merged", MergeCommitSHA: merge, MergedAt: &now, EventAt: &at, CheckedAt: &at,
					VerifiedHeadRepository: apitest.SettlementRepo,
				})); err != nil {
					t.Fatal(err)
				}
			}
			finalize(t, now)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			if !apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Delivered {
				t.Fatalf("UNKNOWN: setup wants the work delivered by its protected merge: %+v", f.Workflow(t).Attempts)
			}
			if corrected {
				apitest.SeedExec(t, f.Database, "a later read names another default branch",
					"update merge_window_repositories set default_branch = 'trunk', read_at = now() where repo = $1", apitest.SettlementRepo)
				finalize(t, time.Now())
				var history []string
				if err := f.Database.Pool.QueryRow(t.Context(), `select array_agg(payload->>'protected' order by seq) from events
					where issue_key = $1 and type = 'pull_request.finalized'`, f.Issue.Key).Scan(&history); err != nil || !slices.Equal(history, []string{"true", "false"}) {
					t.Fatalf("UNKNOWN: setup wants a protected finalization and then an unprotected one: %v (%v)", history, err)
				}
			}
			apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md",
				":::check{#late when=\"after_merge\"}\nThe merged build passes the end-to-end run.\n:::\n")

			record := func(t *testing.T, verdict string, fields map[string]any) string {
				t.Helper()
				body := apitest.ResultBody("late", verdict, merge, fields)
				delete(body, "role")
				recorded := apitest.WantStatus(t, "record a "+verdict+" of late at the merge", testserver.RecordResult(t, f.Handler, f.Issue.Key, body), http.StatusCreated)
				return apitest.DecodeBody[struct {
					Result struct {
						ID string `json:"id"`
					} `json:"result"`
				}](t, recorded).Result.ID
			}
			failed := record(t, "fail", map[string]any{"failed": 1})
			naming := func(t *testing.T) []taskNoticeDelivery {
				t.Helper()
				var messages []taskNoticeDelivery
				for _, notice := range taskNoticeDeliveries(t, f) {
					if strings.Contains(notice.Body, failed) {
						messages = append(messages, notice)
					}
				}
				return messages
			}
			openDefect := func(t *testing.T) bool {
				t.Helper()
				state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close state",
					f.Call(t, http.MethodGet, "/close", f.Daemon, nil), http.StatusOK))
				return slices.ContainsFunc(state.Blockers, func(blocker core.IssueCloseBlockerForTest) bool {
					return blocker.Rule == apicode.CloseDefectOpen.Name() && slices.Equal(blocker.Keys, []string{failed})
				})
			}
			if corrected {
				if messages := naming(t); len(messages) != 0 || openDefect(t) {
					t.Fatalf("a failure after the correction sent %+v and holds a defect open %t, want neither", messages, openDefect(t))
				}
				return
			}
			told := func(t *testing.T, what string) {
				t.Helper()
				messages := naming(t)
				if len(messages) != 1 || messages[0].Target != "session:"+architect.Token || messages[0].Type != "message.created" ||
					!strings.Contains(messages[0].Body, "`late`") || !strings.Contains(messages[0].Body, merge) {
					t.Fatalf("%s: messages naming the failed result %s are %+v, want one to the architect %s naming `late` and commit %s",
						what, failed, messages, architect.Token, merge)
				}
			}
			told(t, "after the failure")

			f.PublishAt(t, apitest.TaskWorkflowHead, nil)
			told(t, "after a later task settlement")
			record(t, "pass", nil)
			told(t, "after a later pass")
			f.SetPlan(t, work, map[string]any{"id": "fix", "role": "implementer", "fixes_defect": failed})
			told(t, "after the plan of its fix")
			if !openDefect(t) {
				t.Fatalf("the close state does not hold the defect %s open while its fix is undelivered", failed)
			}
		})
	}
}
