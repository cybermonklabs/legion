//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const closedTablesPull = 73

func closedTablesRig(t *testing.T) testserver.TaskWorkflowRig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	storetest.OpenTaskTables(t, rig.Database)
	rig.ServeRepositoryRead(apitest.ProtectedDeliveryRepo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOf(rig.Issue.Key), apitest.ProtectedDeliveryRepo)
	now := time.Now().UTC()
	head := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.ProtectedDeliveryRepo, Number: closedTablesPull, HeadSHA: apitest.DeliveryHeadSHA(closedTablesPull), HeadRef: "legion/work-73",
		BaseRef: "main", State: "open", IssueKey: &rig.Issue.Key, AttributionSource: "title", AttributionComplete: true, EventAt: &now, CheckedAt: &now,
	})
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, rig.Served.Deps.Events, head); err != nil {
		t.Fatalf("store the pull request: %v", err)
	}
	apitest.SeedExec(t, rig.Database, "what the merge window recorded of the repository", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values (lower($1), 'main', $2, '{}', now())
		on conflict (repo) do update set base_sha = excluded.base_sha`, apitest.ProtectedDeliveryRepo, strings.Repeat("b", 40))
	apitest.SeedExec(t, rig.Database, "what the merge window recorded of the pull request", `
		insert into pull_request_window_facts (repo, number, head_sha, event_at, github_readiness, verified_cross_repository,
			verified_pull_repository_id, verified_pull_request_id, verified_repository_head_sha, verified_repository_event_at)
		select lower(h.repo), h.number, h.head_sha, h.event_at, '{"base": "recorded"}', false, h.pull_repository_id, h.pull_request_id, h.head_sha, h.event_at
		from pull_request_heads h where h.number = $1
		on conflict (repo, number) do update set github_readiness = excluded.github_readiness, verified_cross_repository = false,
			verified_pull_repository_id = excluded.verified_pull_repository_id, verified_pull_request_id = excluded.verified_pull_request_id,
			verified_repository_head_sha = excluded.verified_repository_head_sha, verified_repository_event_at = excluded.verified_repository_event_at`,
		closedTablesPull)
	return rig
}

func launchClosedTablesTask(t *testing.T, rig testserver.TaskWorkflowRig, handler http.Handler, pull int, head string) report.Confirmation {
	t.Helper()
	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-"+strings.ReplaceAll(uuid.NewString(), "-", "")[:16])
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, rig.RequestFor(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.Daemon, report.Binding{
		TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, attempt),
		Repository: apitest.ProtectedDeliveryRepo, PullRequest: pull, Revision: head,
	}))
	return apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "launch the task", answer, http.StatusOK))
}

// TestAnIssuesRoutesReadTheClosedTablesThroughTheirFunctions sends the reads of an issue's workflow and close as the
// role of a request, which has no right on the tables of the merge window and the merge bot. Each answers what it answers as
// the tables' owner. Control: each is refused once one of the functions that it asks has the rights of its caller.
func TestAnIssuesRoutesReadTheClosedTablesThroughTheirFunctions(t *testing.T) {
	t.Parallel()
	rig := closedTablesRig(t)
	storetest.OpenToRequests(t, rig.Database, "check_state_pull_scope_owed")
	rig.ServeTaskPullIdentity(apitest.ProtectedDeliveryRepo, closedTablesPull)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
	launchClosedTablesTask(t, rig, rig.Handler, closedTablesPull, apitest.DeliveryHeadSHA(closedTablesPull))
	const proof, state, branch, inRepo = "pull_request_repository_proof(pull_request_heads)", "pull_request_window_state(text, integer, text, text)",
		"merge_window_default_branch(text)", "pull_request_head_in_repo(text, integer)"
	for path, functions := range map[string][]string{
		"/workflow": {proof, state, branch, inRepo}, "/close": {proof, state, branch},
	} {
		requests := testserver.RoutesOnRequests(t, rig.Database, rig.Served, "GET /api/v2/issues/{key}"+path)
		read := func(handler http.Handler) *httptest.ResponseRecorder {
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, rig.RequestFor(t, http.MethodGet, path, testserver.TourPerson("alice"), nil))
			return answer
		}
		want, got := read(rig.Handler), read(requests)
		if want.Code != http.StatusOK || !strings.Contains(want.Body.String(), fmt.Sprint(closedTablesPull)) {
			t.Errorf("GET %s as the tables' owner: %d %s, want the pull request", path, want.Code, want.Body)
		}
		if difference := apitest.AnswerDifference(got, want, nil, nil); difference != "" {
			t.Errorf("GET %s as the role of a request, with the owner's answer as the writer's: %s", path, difference)
		}
		for _, function := range functions {
			apitest.SeedExec(t, rig.Database, "give a function the rights of its caller", "alter function public."+function+" security invoker")
			if refused := read(requests); refused.Code == http.StatusOK {
				t.Errorf("GET %s answers 200 while %s has the rights of its caller", path, function)
			}
			apitest.SeedExec(t, rig.Database, "give it the owner's rights back", "alter function public."+function+" security definer")
		}
	}
}

// TestALaunchAsTheRoleOfARequestTakesTheMergeWindowsBase launches a task as the role of a request. Its review base is the
// newest commit of the default branch that the merge window recorded, in a table which that role may not read.
func TestALaunchAsTheRoleOfARequestTakesTheMergeWindowsBase(t *testing.T) {
	t.Parallel()
	rig := closedTablesRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
	requests := testserver.RoutesOnRequests(t, rig.Database, rig.Served, "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}")
	confirmation := launchClosedTablesTask(t, rig, requests, 0, apitest.TaskWorkflowHead)
	if want := strings.Repeat("b", 40); confirmation.ReviewBase != want {
		t.Errorf("the launch has the review base %q, want %q", confirmation.ReviewBase, want)
	}
}

// TestTheRoleOfARequestProvesNoPullRequestThatItDoesNotRead reads a task's pull request as the role of a request. The function
// that says whether its branch is in its own repository reads tables closed to that role, and answers only for a row that the
// role has read. So once a policy hides the row, the read finds nothing. Control: without the policy it finds both.
func TestTheRoleOfARequestProvesNoPullRequestThatItDoesNotRead(t *testing.T) {
	t.Parallel()
	rig := closedTablesRig(t)
	readAsRequest := func() (head workflowstore.TaskPullHead) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) error {
			if err := store.SetViewer(t.Context(), tx, store.Viewer{Person: "alice", Open: true}); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
				return err
			}
			var err error
			head, err = workflowstore.ReadTaskPullHead(t.Context(), tx, apitest.ProtectedDeliveryRepo, closedTablesPull)
			return err
		}); err != nil {
			t.Fatalf("read the pull request as the role of a request: %v", err)
		}
		return head
	}
	if seen := readAsRequest(); seen.Head != apitest.DeliveryHeadSHA(closedTablesPull) || seen.InRepository == nil || !*seen.InRepository {
		t.Errorf("the role of a request reads %+v, want the pull request with its branch in its own repository", seen)
	}
	apitest.SeedExec(t, rig.Database, "row rules on the pull requests", `alter table pull_request_heads enable row level security`)
	apitest.SeedExec(t, rig.Database, "a rule that hides the pull request", fmt.Sprintf(`create policy planted on pull_request_heads to dispatch_app using (number <> %d)`, closedTablesPull))
	if hidden := readAsRequest(); hidden.Head != "" || hidden.InRepository != nil {
		t.Errorf("the role of a request reads %+v of a pull request that it does not see, want nothing", hidden)
	}
}
