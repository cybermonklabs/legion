//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func knowsHead(t *testing.T, rig testserver.TaskWorkflowRig, repo string, number int, state string) map[string]any {
	t.Helper()
	if state == "merged" {
		apitest.WriteKnownMergeOnBase(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "", "main", apitest.MergeCommit)
	} else {
		apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, state, "")
	}
	apitest.SeedExec(t, rig.Database, "record the head's source repository", `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
			verified_pull_repository_id, verified_pull_request_id)
		select repo, number, head_sha, event_at, $3, true, pull_repository_id, pull_request_id
		from pull_request_heads where repo=$1 and number=$2`,
		repo, number, rig.Issue.Key)
	return map[string]any{"id": strings.TrimPrefix(repo, "acme/") + "-" + state, "role": "reviewer", "repository": repo, "pull_request": number}
}

func correctsBranchOf(repo string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:' || $1::text, 0))`, repo)
		return err
	}
}

func savesBeside(t *testing.T, rig testserver.TaskWorkflowRig, hold func(context.Context, pgx.Tx) error, tasks ...map[string]any) (holder pgx.Tx, answered <-chan *httptest.ResponseRecorder, response *httptest.ResponseRecorder, ended bool) {
	t.Helper()
	handler, pid := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(rig.Served)))
	request := rig.RequestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": tasks,
	})
	holder, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := hold(t.Context(), holder); err != nil {
		t.Fatal(err)
	}
	saved := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		saved <- recorder
	}()
	response, ended = storetest.WaitForQueuedBehind(t, holder, pid, saved)
	return holder, saved, response, ended
}

func TestATaskPlanWaitsForADefaultBranchCorrectionOnlyWhereItBinds(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, test := range []struct {
		name         string
		bound, known bool
	}{
		{name: "a pull request that is bound already", bound: true},
		{name: "a known merged pull request", known: true},
		{name: "one of each in one repository", bound: true, known: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			var tasks []map[string]any
			if test.bound {
				tasks = append(tasks, knowsHead(t, rig, repo, 72, "open"))
				rig.SetPlan(t, tasks...)
			} else {
				rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			}
			if test.known {
				tasks = append(tasks, knowsHead(t, rig, repo, 73, "merged"))
			}
			correction, answered, response, ended := savesBeside(t, rig, correctsBranchOf(repo), tasks...)
			if ended != !test.known {
				t.Errorf("the save ended beside the correction: %t, want %t", ended, !test.known)
			}
			if _, err := correction.Exec(t.Context(), `update repository_default_branches set default_branch = 'other', read_at = now() where repo = $1`, repo); err != nil {
				t.Fatal(err)
			}
			if err := correction.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !ended {
				response = testwait.Receive(t, "the plan after the correction committed", answered)
			}
			apitest.WantStatus(t, "save the plan", response, http.StatusOK)
			if !test.known {
				return
			}
			var protected string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(payload->>'protected', ','), 'no event') from events
				where issue_key = $1 and type = 'pull_request.finalized' and payload @> '{"number": 73}'`, rig.Issue.Key).Scan(&protected); err != nil || protected != "false" {
				t.Errorf("the merge into main is recorded as protected %s, error %v, want false once: the default branch is other now", protected, err)
			}
		})
	}
}

func TestATaskPlanWhoseBindingIsGoneIsStale(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	task := knowsHead(t, rig, repo, 72, "open")
	rig.SetPlan(t, task)
	before := testserver.ReadOriginalPullWorkflow(t, rig)
	unbinds, answered, _, ended := savesBeside(t, rig, func(ctx context.Context, tx pgx.Tx) error {
		return delivery.LockPullRequestHead(ctx, tx, repo, 72)
	}, task)
	if ended {
		t.Fatal("the save did not wait for the pull request's own lock")
	}
	if _, err := unbinds.Exec(t.Context(), `delete from workflow_task_pull_requests where repo = $1 and number = 72`, repo); err != nil {
		t.Fatal(err)
	}
	if err := unbinds.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "save a plan whose binding is gone", testwait.Receive(t, "the plan whose binding is gone", answered), http.StatusConflict)
	var bindings int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_pull_requests where repo = $1`, repo).Scan(&bindings); err != nil || bindings != 0 {
		t.Errorf("the refused save left %d bindings, error %v, want none", bindings, err)
	}
	if after := testserver.ReadOriginalPullWorkflow(t, rig); after.Plan.ID != before.Plan.ID {
		t.Errorf("the refused save replaced plan %s with %s", before.Plan.ID, after.Plan.ID)
	}
}

func TestATaskPlanLocksTwoRepositoriesInTheSameOrder(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	var tasks []map[string]any
	for _, repo := range []string{"acme/widgets", "acme/gadgets"} {
		rig.ServeRepositoryRead(repo)
		testserver.SetDefaultRepository(t, rig.Handler, project, repo)
		tasks = append(tasks, knowsHead(t, rig, repo, 73, "open"))
	}
	var first, second string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select (array_agg(repo order by key))[1], (array_agg(repo order by key))[2] from (
			select repo, hashtextextended('dispatch.repository-default-branch:' || repo, 0) as key from unnest(array['acme/widgets', 'acme/gadgets']) repo
		) locks`).Scan(&first, &second); err != nil {
		t.Fatal(err)
	}
	holder, answered, _, ended := savesBeside(t, rig, correctsBranchOf(first), tasks...)
	var secondFree bool
	if err := holder.QueryRow(t.Context(), `select pg_try_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:' || $1::text, 0))`, second).Scan(&secondFree); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ended {
		t.Error("the plan answered while the lock of its first repository was held")
	} else {
		testwait.Receive(t, "the two-repository plan after the correction committed", answered)
	}
	if !secondFree {
		t.Errorf("the plan locked %s before %s, whose lock has the lower key", second, first)
	}
}

func TestATaskPlanWithoutPullRequestsTakesNoRepositoryLock(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	plain := map[string]any{"id": "verify", "role": "reviewer"}
	rig.SetPlan(t, plain)
	for _, save := range []struct {
		name  string
		tasks []map[string]any
		locks bool
	}{
		{name: "no pull request", tasks: []map[string]any{plain}},
		{name: "a known pull request", tasks: []map[string]any{plain, knowsHead(t, rig, repo, 73, "open")}, locks: true},
	} {
		start := rig.Statements.Mark()
		apitest.WantStatus(t, "save a plan with "+save.name, rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": save.tasks,
		}), http.StatusOK)
		rig.Statements.Mu.Lock()
		var locks bool
		for _, statement := range rig.Statements.Sent[start:] {
			locks = locks || strings.Contains(statement.Sql, "dispatch.repository-default-branch:")
		}
		rig.Statements.Mu.Unlock()
		if locks != save.locks {
			t.Errorf("the plan with %s takes a repository's lock: %t, want %t", save.name, locks, save.locks)
		}
	}
}
