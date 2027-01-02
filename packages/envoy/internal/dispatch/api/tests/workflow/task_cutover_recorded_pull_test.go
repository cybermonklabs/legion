//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type importedPullWork struct {
	testserver.TaskSettlementFixture
	attempt, importID, planID string
	body                      map[string]any
}

func finishedWorkNamingAPull(t *testing.T, rig testserver.TaskWorkflowRig, session, binding, handoff string) importedPullWork {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "record the protected base", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, signedPullBase)
	rig.ServeRepositoryRead(apitest.SettlementRepo)
	w := importedPullWork{TaskSettlementFixture: testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString(),
		Settler: apidelivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(rig.Served), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})},
		attempt: uuid.NewString(), importID: uuid.NewString(), planID: uuid.NewString()}
	w.body = map[string]any{
		"import_id": w.importID, "team_run": w.Team,
		"plan": map[string]any{"id": w.planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "work", "role": "implementer", "merges": true},
		}},
		"attempts": []map[string]any{{
			"id": w.attempt, "task": "work", "team_run": w.Team, "current": true, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": session, "retired": true, "binding_id": binding, "agent_key": "old-implementer",
				"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + rig.Issue.Key,
					"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead}}},
			"report": map[string]any{"id": uuid.NewString(), "issue": rig.Issue.Key, "run": w.attempt, "launch": 1,
				"session": session, "status": "applied", "verdict": "pass", "commit": apitest.TaskWorkflowHead, "handoff_id": handoff,
				"pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}},
		}},
	}
	return w
}

func (w importedPullWork) importOnce(t *testing.T) {
	t.Helper()
	apitest.CheckImportReceipt(t, w.Call(t, http.MethodPut, "/workflow/import", w.Daemon, w.body), w.importID, w.planID, 1)
}

func (w importedPullWork) settle(t *testing.T) {
	t.Helper()
	settleRounds(t, w.Settler, w.Issue.Key)
}

// reads returns the numbers of the pull requests that the background refresh reads next.
func (w importedPullWork) reads(t *testing.T) []int {
	t.Helper()
	now := time.Now()
	heads, err := delivery.StalePullRequestHeads(t.Context(), w.Database.Pool, 20, now, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	numbers := make([]int, 0, len(heads))
	for _, head := range heads {
		numbers = append(numbers, head.Number)
	}
	slices.Sort(numbers)
	return numbers
}

func (w importedPullWork) closeBody(t *testing.T) map[string]any {
	t.Helper()
	var revision int64
	if err := w.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, w.Issue.Key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"request_id": uuid.NewString(), "expected_revision": revision}
}

func (w importedPullWork) closesOnce(t *testing.T) {
	t.Helper()
	w.settle(t)
	apitest.CheckImportReceipt(t, w.Call(t, http.MethodPut, "/workflow/import", w.Daemon, w.body), w.importID, w.planID, 0)
	if got := apitest.TaskAttemptIn(t, w.Workflow(t), w.attempt); !got.Delivered {
		t.Fatalf("the merged pull request does not deliver the imported work: %+v", got)
	}
	body := w.closeBody(t)
	apitest.WantStatus(t, "close the delivered issue", w.Call(t, http.MethodPost, "/close", w.Daemon, body), http.StatusOK)
	apitest.WantStatus(t, "repeat the close", w.Call(t, http.MethodPost, "/close", w.Daemon, body), http.StatusOK)
	if n := apitest.CountRows(t, w.Database,
		`select count(*) from events where issue_key = $1 and type = 'issue.closed'`, w.Issue.Key); n != 1 {
		t.Fatalf("the close left %d issue.closed events, want one", n)
	}
	apitest.EnablePlannedBlockerDelivery(t, w.Database)
	waiter := testserver.NewRule7Issue(t, w.TaskWorkflowRig, "Wait for the imported delivery")
	apitest.SeedExec(t, w.Database, "make another issue wait for the imported work",
		`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, waiter, w.Issue.Key)
	var waiting []string
	if err := w.Database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1"), waiter).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if len(waiting) != 0 {
		t.Fatalf("the closed issue still holds its dependent on %v", waiting)
	}
}

func (w importedPullWork) staysOpen(t *testing.T) {
	t.Helper()
	w.settle(t)
	if got := apitest.TaskAttemptIn(t, w.Workflow(t), w.attempt); got.Delivered {
		t.Fatalf("a pull request that the report does not name delivers the imported work: %+v", got)
	}
	apitest.RequireRefused(t, w.Call(t, http.MethodPost, "/close", w.Daemon, w.closeBody(t)), http.StatusConflict, "CLOSE_DELIVERY_MISSING")
}

func TestImportedFinishedWorkClosesByThePullOfItsRecordedRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                           string
		openBefore, mergedBefore, adopted, renamed     bool
		lateRepositoryID, otherRepository, otherNumber bool
		withoutIDs, notDefaultBase, twoPulls           bool
		reportIDs, reportOtherID                       bool
		branch, head                                   string
		closes                                         bool
	}{
		{name: "merged before the import", mergedBefore: true, closes: true},
		{name: "open at the import and merged after it", openBefore: true, closes: true},
		{name: "first seen after the import", closes: true},
		{name: "the old receipt stood at Dispatch without IDs", openBefore: true, adopted: true, closes: true},
		{name: "the repository took another name after the import", openBefore: true, renamed: true, closes: true},
		{name: "the pull request has another branch than the launch", openBefore: true, branch: "feat/other-branch", closes: true},
		{name: "the merged head does not hold the reported commit", openBefore: true, head: strings.Repeat("a", 40)},
		{name: "the merge went to another branch than the default one", openBefore: true, notDefaultBase: true},
		{name: "another pull request of the issue merged", openBefore: true, otherNumber: true},
		{name: "another repository has the name", otherRepository: true},
		{name: "the repository's ID was recorded after the import", openBefore: true, lateRepositoryID: true},
		{name: "the webhooks carry no IDs", withoutIDs: true},
		{name: "the repository has two pull requests with the number", openBefore: true, twoPulls: true},
		{name: "the report holds the IDs of the pull request", openBefore: true, reportIDs: true, closes: true},
		{name: "the report holds the ID of another pull request", openBefore: true, reportOtherID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			observe := startSignedPullIntake(t, rig)
			session, binding, handoff, standing := "finished-worker", uuid.NewString(), "", ""
			run := uuid.NewString()
			if tc.adopted {
				worker := rig.Worker(t, session)
				session = worker.Token
				rig.WriteStep(t, rig.Issue, run, apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key))))
				apitest.WantStatus(t, "bind the launch of the old workflow",
					rig.Call(t, http.MethodPut, "/runs/"+run+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
						report.Binding{Session: session, Start: 1, BindingID: binding}), http.StatusOK)
				saved := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the report of the old workflow",
					rig.Submit(t, run, binding, worker, report.Facts{Summary: "Completed the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
				handoff, standing = saved.HandoffID, saved.ID
			}
			w := finishedWorkNamingAPull(t, rig, session, binding, handoff)
			imported := w.body["attempts"].([]map[string]any)[0]
			if tc.adopted {
				w.attempt = run
				imported["id"] = run
				imported["report"].(map[string]any)["run"] = run
			}
			if tc.lateRepositoryID {
				apitest.SeedExec(t, rig.Database, "record the repository's ID after the import",
					`update project_repository_ids set recorded_at = now() + interval '1 hour' where repo = $1`, apitest.SettlementRepo)
			}
			if tc.notDefaultBase {
				apitest.SeedExec(t, rig.Database, "protect another default branch",
					`update merge_window_repositories set default_branch = 'release' where repo = $1`, apitest.SettlementRepo)
			}

			repo, number, at := apitest.SettlementRepo, apitest.SettlementPull, time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
			if tc.otherNumber {
				number++
			}
			repositoryID, pullID := apitest.TestPullIDs(repo, number)
			if tc.otherRepository {
				repositoryID, pullID = repositoryID+1, pullID+1
			}
			if tc.withoutIDs {
				repositoryID, pullID = 0, 0
			}
			if named := imported["report"].(map[string]any)["pull_request"].(map[string]any); tc.reportIDs {
				named["repository_id"], named["pull_id"] = repositoryID, pullID
			} else if tc.reportOtherID {
				named["pull_id"] = pullID + 1
			}
			see := func(action string) {
				t.Helper()
				at = at.Add(time.Minute)
				observe(repo, number, repositoryID, pullID, at, action, "Dispatch: "+rig.Issue.Key, func(head map[string]any) {
					head["ref"] = "legion/" + rig.Issue.Key
					if tc.branch != "" {
						head["ref"] = tc.branch
					}
					if tc.head != "" {
						head["sha"] = tc.head
					}
				})
			}
			if tc.openBefore {
				see("opened")
			}
			if tc.mergedBefore {
				see("closed")
			}
			w.importOnce(t)
			if !tc.mergedBefore {
				if got := apitest.TaskAttemptIn(t, w.Workflow(t), w.attempt); got.Delivered {
					t.Fatal("the imported work is delivered before its pull request merged")
				}
				if tc.renamed {
					repo = "acme/renamed-settlement"
					apitest.SeedExec(t, rig.Database, "record the protected base under the new name", `
						insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
						values ($1, 'main', $2, '{}', now())`, repo, signedPullBase)
				}
				see("closed")
			}
			if tc.twoPulls {
				apitest.SeedExec(t, rig.Database, "store a second pull request with the number in the repository", `
					insert into pull_request_heads (repo, number, head_sha, state, pull_repository_id, pull_request_id)
					values ('acme/former-name', $1, $2, 'closed', $3, $4)`, number, strings.Repeat("d", 40), repositoryID, pullID+1)
			}
			if !tc.closes {
				w.staysOpen(t)
				return
			}
			w.closesOnce(t)
			if got := apitest.TaskAttemptIn(t, w.Workflow(t), w.attempt); tc.adopted && (got.Report == nil || got.Report.ID != standing) {
				t.Fatalf("the import replaced the standing receipt %s: %+v", standing, got.Report)
			}
		})
	}
}

func TestAnImportLetsDispatchReadAMergedPullWhoseRowLacksGitHubsFacts(t *testing.T) {
	t.Parallel()
	const withoutProof = `verified_head_repository = null, verified_repository_head_sha = null, verified_repository_event_at = null,
		verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null`
	for _, tc := range []struct{ name, repo, lacks string }{
		{name: "no IDs", repo: apitest.SettlementRepo, lacks: "pull_repository_id = null, pull_request_id = null, " + withoutProof},
		{name: "no proof of its repository, which has a new name", repo: "acme/renamed-settlement", lacks: withoutProof},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			observe := startSignedPullIntake(t, rig)
			w := finishedWorkNamingAPull(t, rig, "finished-worker", uuid.NewString(), "")
			const number = apitest.SettlementPull
			repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
			if tc.repo != apitest.SettlementRepo {
				apitest.SeedExec(t, rig.Database, "record the protected base under the new name", `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, tc.repo, signedPullBase)
			}
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
			branch := "legion/" + rig.Issue.Key
			for pull, sha := range map[int]string{number: apitest.TaskWorkflowHead, number + 1: strings.Repeat("c", 40)} {
				_, id := apitest.TestPullIDs(apitest.SettlementRepo, pull)
				observe(tc.repo, pull, repositoryID, id, at, "closed", "Dispatch: "+rig.Issue.Key, func(head map[string]any) { head["ref"], head["sha"] = branch, sha })
			}
			apitest.SeedExec(t, rig.Database, "keep the merges as an older release stored them",
				`update pull_request_heads set checked_at = now(), `+tc.lacks+` where repo = $1`, tc.repo)
			if got := w.reads(t); len(got) != 0 {
				t.Fatalf("Dispatch reads the pull requests %v before the import", got)
			}
			apitest.SeedExec(t, rig.Database, "refuse each write that leaves a pull request unread", `
				create function refuse_unread() returns trigger language plpgsql as $$
				begin
					if new.checked_at is null then
						raise exception 'the pull request cannot be left unread';
					end if;
					return new;
				end $$;
				create trigger refuse_unread before update on pull_request_heads for each row execute function refuse_unread()`)
			w.importOnce(t)
			w.staysOpen(t)
			if got := w.reads(t); !slices.Equal(got, []int{number}) {
				t.Fatalf("after the import Dispatch reads the pull requests %v, want only %d, which the report names", got, number)
			}

			rig.ServeRepositoryRead(tc.repo)
			repository := map[string]any{"id": repositoryID, "full_name": tc.repo, "default_branch": "main"}
			rig.Github.Answer(http.MethodGet, "/repos/"+tc.repo, func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, http.StatusOK, repository) })
			pull := apitest.AfterMergePull(rig.Issue.Key, number, apitest.TaskWorkflowHead, branch, "main", apitest.TaskWorkflowHead, at.Format(time.RFC3339))
			pull["updated_at"], pull["body"] = at.Format(time.RFC3339), "Dispatch: "+rig.Issue.Key
			pull["base"].(map[string]any)["sha"] = signedPullBase
			pull["base"].(map[string]any)["repo"], pull["head"].(map[string]any)["repo"] = repository, repository
			path := fmt.Sprintf("/repos/%s/pulls/%d", tc.repo, number)
			rig.Github.Answer(http.MethodGet, path, func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, http.StatusOK, pull) })
			rig.Github.Answer(http.MethodGet, path+"/commits", func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, http.StatusOK, []any{}) })
			deps := api.ServerDepsForTest(rig.Served)
			later := time.Now().Add(2 * time.Minute)
			if err := deps.Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool, deps.GitHub, deps.Events, nil, tc.repo, number, later); err != nil {
				t.Fatalf("read the merged pull request from GitHub: %v", err)
			}
			checkSignedPullHead(t, rig, tc.repo, number, repositoryID, pullID, "merged", rig.Issue.Key, true, false)
			w.closesOnce(t)
			if got := w.reads(t); len(got) != 0 {
				t.Fatalf("Dispatch reads the pull requests %v again after the repeated import", got)
			}
		})
	}
}

func TestAnImportLeavesAnotherProjectsPullRequestAlone(t *testing.T) {
	t.Parallel()
	const project, repo, number = "OTHER", "acme/foreign-project", apitest.SettlementPull
	rig := testserver.NewTaskWorkflowRig(t)
	observe := startSignedPullIntake(t, rig)
	w := finishedWorkNamingAPull(t, rig, "finished-worker", uuid.NewString(), "")
	apitest.WantStatus(t, "create the other project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": project, "name": "Separate project"}, "alice"), http.StatusCreated)
	foreign := apitest.CreatedIssue(t, "create an issue of the other project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": project, "title": "Foreign work", "force": true}, "alice"))
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	observe(apitest.SettlementRepo, number, repositoryID, pullID, time.Now().UTC().Add(-time.Hour), "closed", "Dispatch: "+rig.Issue.Key)
	apitest.SeedExec(t, rig.Database, "keep a checked merge of the other project without IDs", `
		update pull_request_heads set repo = $1, issue_key = $2, attribution_complete = true, checked_at = now(),
			pull_repository_id = null, pull_request_id = null, verified_head_repository = null,
			verified_repository_head_sha = null, verified_repository_event_at = null,
			verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
		where repo = $3 and number = $4`, repo, foreign.Key, apitest.SettlementRepo, number)
	stored := func() (row string) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
			where repo = $1 and number = $2 and issue_key = $3`, repo, number, foreign.Key).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := stored()
	w.body["attempts"].([]map[string]any)[0]["report"].(map[string]any)["pull_request"].(map[string]any)["repository"] = repo
	w.body["attempts"].([]map[string]any)[0]["launches"].([]map[string]any)[0]["placement"].(map[string]any)["repository"] = repo
	w.importOnce(t)
	w.staysOpen(t)
	if after := stored(); after != before {
		t.Fatalf("the import changed the other project's pull request from %s to %s", before, after)
	}
	if got := w.reads(t); len(got) != 0 {
		t.Fatalf("the import makes Dispatch read the other project's pull requests %v", got)
	}
}

func TestImportedWorkStaysOpenWhenItsMergedPullIsCreditedToNoIssue(t *testing.T) {
	t.Parallel()
	const repo, number, branch = apitest.SettlementRepo, apitest.SettlementPull, "feat/unrelated"
	rig := testserver.NewTaskWorkflowRig(t)
	observe := startSignedPullIntake(t, rig)
	w := finishedWorkNamingAPull(t, rig, "finished-worker", uuid.NewString(), "")
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	observe(repo, number, repositoryID, pullID, at, "closed", "", func(head map[string]any) { head["ref"] = branch })
	pull := apitest.AfterMergePull(rig.Issue.Key, number, apitest.TaskWorkflowHead, branch, "main", apitest.TaskWorkflowHead, at.Format(time.RFC3339))
	pull["updated_at"], pull["body"], pull["title"] = at.Format(time.RFC3339), "", "Add widget support"
	pull["base"].(map[string]any)["sha"] = signedPullBase
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
	rig.Github.Answer(http.MethodGet, path, func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, http.StatusOK, pull) })
	rig.Github.Answer(http.MethodGet, path+"/commits", func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, http.StatusOK, []any{}) })
	deps := api.ServerDepsForTest(rig.Served)
	if err := deps.Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool, deps.GitHub, deps.Events, nil, repo, number, time.Now()); err != nil {
		t.Fatal(err)
	}
	checkSignedPullHead(t, rig, repo, number, repositoryID, pullID, "merged", "", true, false)
	w.importOnce(t)
	w.staysOpen(t)
}

func TestAnImportedMergerKeepsDispatchFromStartingASecondOne(t *testing.T) {
	t.Parallel()
	const second = "generated/merger/1/default/work"
	f := testserver.NewTaskSettlementFixture(t)
	work, merger, binding, review := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	reviewer := f.Worker(t, "session-imported-reviewer")
	tasks, attempts := convertedSettlement(f, work, merger, binding, f.Worker(t, "session-imported-implementer"), f.Worker(t, "session-imported-merger"))
	placement := attempts[0]["launches"].([]map[string]any)[0]["placement"].(map[string]any)
	delete(placement, "repository_id")
	delete(placement, "pull_id")
	check := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}
	importConvertedPlan(t, f.TaskWorkflowRig, f.Team, append(tasks, check), append(attempts, map[string]any{
		"id": review, "task": "review", "team_run": f.Team, "current": true, "decision": "pass",
		"inputs": []map[string]any{{"attempt": work, "attests": true}},
		"launches": []map[string]any{{"number": 1, "session": reviewer.Token, "retired": true, "binding_id": uuid.NewString(),
			"agent_key": "legion-converted-reviewer", "placement": placement}},
		"report": map[string]any{"id": uuid.NewString(), "issue": f.Issue.Key, "run": review, "launch": 1, "session": reviewer.Token,
			"status": report.Applied, "summary": "Reviewed the work", "verdict": "pass", "commit": apitest.TaskWorkflowHead},
	}))
	ready := func() bool {
		t.Helper()
		return slices.ContainsFunc(f.Workflow(t).Tasks, func(slot workflowstore.TaskSlot) bool { return slot.Key == second && slot.Ready })
	}
	if ready() {
		t.Fatal("Dispatch offers a second merger while the imported merger has the pull request")
	}
	f.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true}, check)
	if ready() {
		t.Fatal("Dispatch offers a second merger while the worker of the removed merger runs")
	}
	apitest.WantStatus(t, "the daemon ends the imported merger's launch", f.Call(t, http.MethodDelete,
		"/runs/"+merger+"/launches/1", f.Daemon, nil), http.StatusOK)
	if !ready() {
		t.Fatalf("Dispatch offers no merger after the imported one ended: %+v", f.Workflow(t).Tasks)
	}
}
