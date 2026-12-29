package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (rig taskWorkflowRig) knowsHead(t *testing.T, repo string, number int, state string) map[string]any {
	t.Helper()
	if state == "merged" {
		writeKnownMergeOnBase(t, rig.database, repo, number, taskWorkflowHead, "", "main", mergeCommit)
	} else {
		writeHead(t, rig.database, repo, number, taskWorkflowHead, state, "")
	}
	seedExec(t, rig.database, "record the head's source repository", `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $3, true from pull_request_heads where repo=$1 and number=$2`,
		repo, number, rig.issue.Key)
	return map[string]any{"id": strings.TrimPrefix(repo, "acme/") + "-" + state, "role": "reviewer", "repository": repo, "pull_request": number}
}

func correctsBranchOf(repo string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:' || $1::text, 0))`, repo)
		return err
	}
}

func (rig taskWorkflowRig) savesBeside(t *testing.T, hold func(context.Context, pgx.Tx) error, tasks ...map[string]any) (holder pgx.Tx, answered <-chan *httptest.ResponseRecorder, response *httptest.ResponseRecorder, ended bool) {
	t.Helper()
	handler, pid := oneConnectionHandler(t, rig.served.deps)
	request := rig.requestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": tasks,
	})
	holder, err := rig.database.Pool.Begin(t.Context())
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
			rig := newTaskWorkflowRig(t)
			rig.serveRepositoryRead(repo)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			var tasks []map[string]any
			if test.bound {
				tasks = append(tasks, rig.knowsHead(t, repo, 72, "open"))
				rig.setPlan(t, tasks...)
			} else {
				rig.setPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			}
			if test.known {
				tasks = append(tasks, rig.knowsHead(t, repo, 73, "merged"))
			}
			correction, answered, response, ended := rig.savesBeside(t, correctsBranchOf(repo), tasks...)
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
			wantStatus(t, "save the plan", response, http.StatusOK)
			if !test.known {
				return
			}
			var protected string
			if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(payload->>'protected', ','), 'no event') from events
				where issue_key = $1 and type = 'pull_request.finalized' and payload @> '{"number": 73}'`, rig.issue.Key).Scan(&protected); err != nil || protected != "false" {
				t.Errorf("the merge into main is recorded as protected %s, error %v, want false once: the default branch is other now", protected, err)
			}
		})
	}
}

func TestATaskPlanWhoseBindingIsGoneIsStale(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	rig := newTaskWorkflowRig(t)
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	task := rig.knowsHead(t, repo, 72, "open")
	rig.setPlan(t, task)
	before := readOriginalPullWorkflow(t, rig)
	unbinds, answered, _, ended := rig.savesBeside(t, func(ctx context.Context, tx pgx.Tx) error {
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
	wantStatus(t, "save a plan whose binding is gone", testwait.Receive(t, "the plan whose binding is gone", answered), http.StatusConflict)
	var bindings int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_pull_requests where repo = $1`, repo).Scan(&bindings); err != nil || bindings != 0 {
		t.Errorf("the refused save left %d bindings, error %v, want none", bindings, err)
	}
	if after := readOriginalPullWorkflow(t, rig); after.Plan.ID != before.Plan.ID {
		t.Errorf("the refused save replaced plan %s with %s", before.Plan.ID, after.Plan.ID)
	}
}

func TestATaskPlanLocksTwoRepositoriesInTheSameOrder(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
	project := legionProjectOf(rig.issue.Key)
	var tasks []map[string]any
	for _, repo := range []string{"acme/widgets", "acme/gadgets"} {
		rig.serveRepositoryRead(repo)
		setDefaultRepository(t, rig.handler, project, repo)
		tasks = append(tasks, rig.knowsHead(t, repo, 73, "open"))
	}
	holder, answered, _, ended := rig.savesBeside(t, correctsBranchOf("acme/gadgets"), tasks...)
	var widgetsFree bool
	if err := holder.QueryRow(t.Context(), `select pg_try_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:acme/widgets', 0))`).Scan(&widgetsFree); err != nil {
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
	if !widgetsFree {
		t.Error("the plan locked acme/widgets before acme/gadgets")
	}
}

func TestATaskPlanWithoutPullRequestsTakesNoRepositoryLock(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	rig := newTaskWorkflowRig(t)
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	plain := map[string]any{"id": "verify", "role": "reviewer"}
	rig.setPlan(t, plain)
	for _, save := range []struct {
		name  string
		tasks []map[string]any
		locks bool
	}{
		{name: "no pull request", tasks: []map[string]any{plain}},
		{name: "a known pull request", tasks: []map[string]any{plain, rig.knowsHead(t, repo, 73, "open")}, locks: true},
	} {
		start := rig.statements.mark()
		wantStatus(t, "save a plan with "+save.name, rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": save.tasks,
		}), http.StatusOK)
		rig.statements.mu.Lock()
		var locks bool
		for _, statement := range rig.statements.sent[start:] {
			locks = locks || strings.Contains(statement.sql, "dispatch.repository-default-branch:")
		}
		rig.statements.mu.Unlock()
		if locks != save.locks {
			t.Errorf("the plan with %s takes a repository's lock: %t, want %t", save.name, locks, save.locks)
		}
	}
}
