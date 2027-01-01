//go:build testhooks

package legion_test

import (
	"context"
	"maps"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestLegacyPreparedTesterRequiresItsBoundOpeningPull(t *testing.T) {
	for _, tc := range []struct {
		name          string
		bind, replace bool
	}{
		{name: "unbound_current"},
		{name: "bound_current", bind: true},
		{name: "bound_replacement_with_own_proof", bind: true, replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const repo, number, branch, author = "acme/widgets", 73, "opening-check", "original-author"
			const task, generation, head = "check", 1, apitest.TaskWorkflowHead
			logged, logger := apitest.ServerLog()
			tour := testserver.NewRouteTourServing(t, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
				deps.Logger = logger
				return api.RegisterForTest(mux, lifetime, deps)
			})
			issue := tour.Issue(t)
			project := core.LegionProjectOfForTest(issue.Key)
			rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, project, nil).As}
			providerCalls := func(mark int) int {
				t.Helper()
				line := apitest.OneAccessLogLine(t, logged, mark)
				values := apitest.MembersNamed(line, "github_calls")
				if len(values) != 1 {
					t.Fatalf("access log does not have one provider call count: %s", line)
				}
				calls, err := strconv.Atoi(values[0])
				if err != nil {
					t.Fatalf("cannot read provider call count: %v, line %s", err, line)
				}
				return calls
			}
			rig.ServeRepositoryRead(repo)
			mark := len(apitest.AccessLines(t, logged))
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			if calls := providerCalls(mark); calls <= 0 {
				t.Fatalf("provider-count control: recording the default repository made %d GitHub calls, want at least one", calls)
			}

			ctx, pool := t.Context(), rig.Database.Pool
			apitest.SeedExec(t, rig.Database, "restore the pre-ID opening reference on the historical creation event", `
				update events set payload = jsonb_set(payload, '{opening_github_reference}',
					jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request'))
				where issue_key = $1 and type = 'issue.created'`, issue.Key, repo, number)
			originalRepoID, originalPullID := apitest.TestPullIDs(repo, number)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
			observe := func(step string, pullID int64, checkedAt time.Time) {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
					Repo: repo, Number: number, HeadSHA: head, HeadRef: branch, BaseRef: "main", State: "open",
					PullRepositoryID: originalRepoID, PullRequestID: pullID, PullRequestAuthor: author,
					EventAt: &at, CheckedAt: &checkedAt, VerifiedHeadRepository: repo,
					IssueKey: &issue.Key, AttributionSource: "branch", AttributionComplete: true,
					URL: "https://github.com/acme/widgets/pull/73",
				}); err != nil {
					t.Fatalf("%s: store delivery observation: %v", step, err)
				}
				got, err := workflowstore.ReadTaskPullHead(ctx, pool, repo, number)
				if err != nil || got.Ambiguous || !got.AttributionComplete || got.Issue != issue.Key ||
					got.Repository != repo || got.RepositoryID != originalRepoID || got.PullRequestID != pullID ||
					got.State != "open" || got.Branch != branch || got.Head != head ||
					got.EventAt == nil || !got.EventAt.Equal(at) || got.FactsAt == nil || !got.FactsAt.Equal(checkedAt) ||
					got.InRepository == nil || !*got.InRepository {
					t.Fatalf("%s: want current open pull %d/%d at %s with its own repository proof and complete attribution, got %+v (error %v)",
						step, originalRepoID, pullID, head, got, err)
				}
			}
			observe("install original pull A before import", originalPullID, at)

			importID, planID, attemptID, team := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			placement := report.Placement{Workspace: "issue", PlaceKey: issue.Key, Repository: repo, PullRequest: number, Revision: head}
			tasks := []map[string]any{{"id": task, "role": "tester", "merges": false, "repository": repo, "pull_request": number}}
			importBody := map[string]any{
				"import_id": importID,
				"plan":      map[string]any{"id": planID, "source": "default", "generation": generation, "tasks": tasks},
				"attempts":  []map[string]any{{"id": attemptID, "task": task, "team_run": team, "current": true, "prepared_placement": placement}},
			}
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, importBody), importID, planID, 1)
			readPrepared := func(step string) (report.TaskAttempt, report.TaskSlot) {
				t.Helper()
				workflow := apitest.DecodeBody[report.TaskWorkflow](t, apitest.WantStatus(t, step,
					rig.Call(t, http.MethodGet, "/workflow", rig.Daemon, nil), http.StatusOK))
				opening := workflow.OpeningGitHubReference
				if opening == nil || *opening != (report.OpeningGitHubReference{Repository: repo, Number: number, Kind: "pull_request"}) {
					t.Fatalf("%s: expected a legacy opening without immutable IDs, got %+v", step, opening)
				}
				if len(workflow.Attempts) != 1 || len(workflow.Tasks) != 1 {
					t.Fatalf("%s: expected one imported attempt and one tester slot, got %+v and %+v", step, workflow.Attempts, workflow.Tasks)
				}
				attempt, slot := workflow.Attempts[0], workflow.Tasks[0]
				if attempt.ID != attemptID || attempt.TeamRun != team || attempt.PlanID != planID || attempt.Task != task ||
					!attempt.Current || attempt.StartedAt == nil || len(attempt.Launches) != 0 || attempt.Report != nil ||
					attempt.PreparedPlacement == nil || *attempt.PreparedPlacement != placement {
					t.Fatalf("%s: expected the original queued attempt %s and zero-ID preparation %+v, got %+v (placement %+v)",
						step, attemptID, placement, attempt, attempt.PreparedPlacement)
				}
				if slot.ID != task || slot.Role != "tester" || slot.Key == "" || slot.Key != attempt.TaskKey ||
					slot.Attempt != attemptID || slot.TeamRun != team || slot.ReadinessRevision <= 0 {
					t.Fatalf("%s: expected the selected tester slot to hold imported attempt %s for %s, got %+v", step, attemptID, team, slot)
				}
				return attempt, slot
			}
			before, slot := readPrepared("read prepared tester immediately after import")
			requireUnbound := func(step string) {
				t.Helper()
				var bindings int
				if err := pool.QueryRow(ctx, `select count(*) from workflow_task_pull_requests where repo = $1 and number = $2`,
					repo, number).Scan(&bindings); err != nil || bindings != 0 {
					t.Fatalf("%s: bindings = %d, want zero: %v", step, bindings, err)
				}
			}
			requireUnbound("after import")

			requireBinding := func(step string) {
				t.Helper()
				var boundIssue, boundTask, boundBranch, boundAuthor string
				var repoID, pullID int64
				if err := pool.QueryRow(ctx, `select issue_key, task_key, original_branch, original_author, original_repository_id, original_pull_request_id
					from workflow_task_pull_requests where repo = $1 and number = $2`, repo, number).
					Scan(&boundIssue, &boundTask, &boundBranch, &boundAuthor, &repoID, &pullID); err != nil ||
					boundIssue != issue.Key || boundTask != slot.Key || boundBranch != branch || boundAuthor != author ||
					repoID != originalRepoID || pullID != originalPullID {
					t.Fatalf("%s: want the imported tester slot %s/%s bound to A %d/%d on %s by %s, got %s/%s bound to %d/%d on %s by %s (error %v)",
						step, issue.Key, slot.Key, originalRepoID, originalPullID, branch, author, boundIssue, boundTask, repoID, pullID, boundBranch, boundAuthor, err)
				}
			}
			if tc.bind {
				putPlan := func(step string, body map[string]any) {
					t.Helper()
					put := rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, body)
					plan := apitest.DecodeBody[report.PlanRecord](t, apitest.WantStatus(t, step, put, http.StatusOK))
					if plan.ID != planID || plan.Generation != generation || plan.Source != "default" {
						t.Fatalf("%s: Plan PUT answered a different default plan: %+v", step, plan)
					}
				}
				body := map[string]any{"source": "default", "generation": generation, "tasks": tasks}
				putPlan("repeat the imported plan with the current daemon fields", body)
				requireUnbound("after an unchanged Plan PUT")
				legacy := maps.Clone(body)
				legacy["production_check_role"] = "tester"
				putPlan("accept the obsolete field from an older daemon", legacy)
				requireUnbound("after an unchanged Plan PUT with the obsolete field")
				apitest.SeedExec(t, rig.Database, "retain a historical binding to the original pull", `
					insert into workflow_task_pull_requests
						(repo, number, issue_key, task_key, original_author, original_branch, original_repository_id, original_pull_request_id)
					values ($1, $2, $3, $4, $5, $6, $7, $8)`,
					repo, number, issue.Key, slot.Key, author, branch, originalRepoID, originalPullID)
				requireBinding("read the retained original binding")
				apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, importBody), importID, planID, 0)
				after, selected := readPrepared("read the original preparation after exact import replay")
				if !after.StartedAt.Equal(*before.StartedAt) || selected.Key != slot.Key {
					t.Fatalf("exact import replay changed the queued preparation's start or slot: start %v -> %v, slot %q -> %q", before.StartedAt, after.StartedAt, slot.Key, selected.Key)
				}
			}
			if tc.replace {
				observe("replace A with open same-head B using B's own observation", originalPullID+1, at.Add(time.Second))
				requireBinding("verify that the new current pull B did not move the immutable binding")
			}
			_, selected := readPrepared("verify the same queued preparation immediately before daemon launch")
			worker := rig.Worker(t, "session-legacy-prepared-tester")
			binding := report.Binding{
				TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(), ReadinessRevision: selected.ReadinessRevision,
				Repository: repo, PullRequest: number, Revision: head,
			}
			launchPath := "/runs/" + attemptID + "/launches/1"
			launchCount := func() int {
				t.Helper()
				var count int
				if err := pool.QueryRow(ctx, `select count(*) from workflow_run_launches where issue_key = $1`, issue.Key).Scan(&count); err != nil {
					t.Fatalf("count stored launches: %v", err)
				}
				return count
			}
			if count := launchCount(); count != 0 {
				t.Fatalf("expected a first launch with no prior rows, found %d", count)
			}
			mark = len(apitest.AccessLines(t, logged))
			response := rig.Call(t, http.MethodPut, launchPath, rig.Daemon, binding)
			calls, count := providerCalls(mark), launchCount()
			t.Logf("first daemon launch returned %d, stored %d launches, made %d provider calls: %s", response.Code, count, calls, response.Body)
			if tc.replace {
				apitest.RequireRefusedNaming(t, "refuse B's fresh proof for A's prepared tester", response, http.StatusConflict, "RUN_REPORT_CONFLICT")
				if count != 0 || calls != 0 {
					t.Fatalf("refusing B affected the launch or read the provider: launches=%d provider calls=%d", count, calls)
				}
				return
			}
			confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "launch the retained tester while A is current", response, http.StatusOK))
			p := confirmed.Placement
			var repositoryID, pullID int64
			if tc.bind {
				repositoryID, pullID = originalRepoID, originalPullID
			}
			if p == nil || p.Workspace != placement.Workspace || p.PlaceKey != issue.Key || p.Repository != repo || p.PullRequest != number ||
				p.Revision != head || p.RepositoryID != repositoryID || p.PullID != pullID ||
				count != 1 || calls != 0 {
				t.Fatalf("A-current launch placement=%+v, want IDs %d/%d, launches=%d provider calls=%d", p, repositoryID, pullID, count, calls)
			}
			mark = len(apitest.AccessLines(t, logged))
			replay := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "reconfirm the same binding and worker session", rig.Call(t, http.MethodPut, launchPath, rig.Daemon, binding), http.StatusOK))
			if calls, count := providerCalls(mark), launchCount(); replay.Placement == nil || *replay.Placement != *p || count != 1 || calls != 0 {
				t.Fatalf("same-session replay: first placement=%+v replay placement=%+v launches=%d provider calls=%d", p, replay.Placement, count, calls)
			}
			if tc.bind {
				apitest.SeedExec(t, rig.Database, "restore a retained zero-ID launch and unread repository proof", `
					update workflow_run_launches set placement = placement - 'repository_id' - 'pull_id'
					where issue_key = $1 and run_id = $2 and launch = 1`, issue.Key, attemptID)
				apitest.SeedExec(t, rig.Database, "remove the current repository observation while retaining A's identity", `
					update pull_request_heads set verified_head_repository = null, verified_repository_head_sha = null,
						verified_repository_event_at = null, verified_repository_pull_repository_id = null,
						verified_repository_pull_request_id = null
					where repo = $1 and number = $2`, repo, number)
				current, err := workflowstore.ReadTaskPullHead(ctx, pool, repo, number)
				if err != nil || current.InRepository != nil || current.RepositoryID != originalRepoID || current.PullRequestID != originalPullID {
					t.Fatalf("the same bound pull should have unread repository proof: %+v, %v", current, err)
				}
				mark = len(apitest.AccessLines(t, logged))
				apitest.RequireRefusedNaming(t, "refuse the same binding until its repository proof returns",
					rig.Call(t, http.MethodPut, launchPath, rig.Daemon, binding), http.StatusConflict, "RUN_REPORT_CONFLICT")
				if calls, count := providerCalls(mark), launchCount(); count != 1 || calls != 0 {
					t.Fatalf("the refused replay changed the retained launch or read the provider: launches=%d provider calls=%d", count, calls)
				}
				wrongBinding := binding
				wrongBinding.BindingID = uuid.NewString()
				mark = len(apitest.AccessLines(t, logged))
				apitest.RequireRefusedNaming(t, "refuse a different binding to the unread prepared pull",
					rig.Call(t, http.MethodPut, launchPath, rig.Daemon, wrongBinding), http.StatusConflict, "RUN_REPORT_CONFLICT")
				if calls, count := providerCalls(mark), launchCount(); count != 1 || calls != 0 {
					t.Fatalf("different binding changed the retained launch or read the provider: launches=%d provider calls=%d", count, calls)
				}
				pull := apitest.AfterMergePull(issue.Key, number, head, branch, "main", "", "")
				pull["state"], pull["merged"], pull["updated_at"] = "open", false, at.Format(time.RFC3339Nano)
				delete(pull, "merged_at")
				delete(pull, "merge_commit_sha")
				rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/pulls/"+strconv.Itoa(number), func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, pull)
				})
				runLegacyPullReconcile(t, rig)
				current, err = workflowstore.ReadTaskPullHead(ctx, pool, repo, number)
				if err != nil || current.InRepository == nil || !*current.InRepository ||
					current.RepositoryID != originalRepoID || current.PullRequestID != originalPullID {
					t.Fatalf("the recovery sweep did not prove the bound pull: %+v, %v", current, err)
				}
				mark = len(apitest.AccessLines(t, logged))
				replayed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the retained zero-ID preparation after recovery",
					rig.Call(t, http.MethodPut, launchPath, rig.Daemon, binding), http.StatusOK))
				if calls, count := providerCalls(mark), launchCount(); replayed.Placement == nil ||
					*replayed.Placement != placement || count != 1 || calls != 0 {
					t.Fatalf("recovered replay placement=%+v want=%+v launches=%d provider calls=%d", replayed.Placement, placement, count, calls)
				}
			}
		})
	}
}
