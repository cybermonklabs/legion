package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATaskPlanLocksTwoRepositoriesInTheSameOrder(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		name := "widgets then gadgets"
		if reverse {
			name = "gadgets then widgets"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			widget := map[string]any{"id": "widget", "role": "reviewer", "repository": "acme/widgets", "pull_request": 73}
			gadget := map[string]any{"id": "gadget", "role": "reviewer", "repository": "acme/gadgets", "pull_request": 74}
			for _, pull := range []struct {
				repo   string
				number int
			}{{"acme/widgets", 73}, {"acme/gadgets", 74}} {
				rig.serveRepositoryRead(pull.repo)
				writeHead(t, rig.database, pull.repo, pull.number, taskWorkflowHead, "open", rig.issue.Key)
				seedExec(t, rig.database, "record the head's source repository", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
					select repo, number, head_sha, event_at, $3, true from pull_request_heads where repo=$1 and number=$2`,
					pull.repo, pull.number, rig.issue.Key)
			}
			project := legionProjectOf(rig.issue.Key)
			setDefaultRepository(t, rig.handler, project, "acme/widgets")
			rig.setPlan(t, widget)
			setDefaultRepository(t, rig.handler, project, "acme/gadgets")
			tasks := []map[string]any{widget, gadget}
			if reverse {
				tasks[0], tasks[1] = tasks[1], tasks[0]
			}
			handler, pid := oneConnectionHandler(t, rig.served.deps)
			request := rig.requestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
				"source": "default", "generation": 2, "tasks": tasks,
			})
			holder, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(t.Context())
			if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:acme/gadgets', 0))`); err != nil {
				t.Fatal(err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered)
			var widgetsFree bool
			if err := holder.QueryRow(t.Context(), `select pg_try_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:acme/widgets', 0))`).Scan(&widgetsFree); err != nil {
				t.Fatal(err)
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if early {
				t.Error("the plan answered while its first repository's correction lock was held")
			} else {
				response = testwait.Receive(t, "the two-repository plan after the correction committed", answered)
			}
			if !widgetsFree {
				t.Error("the plan locked acme/widgets before acme/gadgets")
			}
			wantStatus(t, "save the plan with its retained widgets binding and new gadgets binding", response, http.StatusOK)
			var bound int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_pull_requests where issue_key=$1`, rig.issue.Key).Scan(&bound); err != nil || bound != 2 {
				t.Errorf("stored %d bindings, error %v, want two", bound, err)
			}
		})
	}
}

func TestATaskPlanWithoutPullRequestsTakesNoRepositoryLock(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "verify", "role": "reviewer"})
	start := rig.statements.mark()
	response := rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 2,
		"tasks": []map[string]any{{"id": "verify", "role": "reviewer"}},
	})
	wantStatus(t, "save a plan with no pull requests", response, http.StatusOK)
	rig.statements.mu.Lock()
	defer rig.statements.mu.Unlock()
	statements := rig.statements.sent[start:]
	for _, statement := range statements {
		if strings.Contains(statement.sql, "dispatch.repository-default-branch:") || strings.Contains(statement.sql, "pull-request-link-read:") {
			t.Errorf("the plan without pull requests took a pull request lock: %s", statement.sql)
		}
	}
	t.Logf("no-pull task-plan statements: %d", len(statements))
}
