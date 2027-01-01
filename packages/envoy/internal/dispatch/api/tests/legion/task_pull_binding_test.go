//go:build testhooks

package legion_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTaskPlanBindsOnlyAReadHeadInItsSourceRepository(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name       string
		read       bool
		sourceHead bool
		want       int
	}{
		{name: "read source branch", read: true, sourceHead: true, want: http.StatusOK},
		{name: "read fork branch", read: true, want: http.StatusBadRequest},
		{name: "unread branch", want: http.StatusBadRequest},
	} {
		t.Run(example.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			const repo = "acme/widgets"
			const number = 73
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
			selected := func() model.PlanRecord {
				t.Helper()
				response := rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil)
				return apitest.DecodeBody[struct{ Plan model.PlanRecord }](t, apitest.WantStatus(t, "read the selected plan", response, http.StatusOK)).Plan
			}
			if example.read {
				apitest.SeedExec(t, rig.Database, "read the repository of the branch", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
						verified_pull_repository_id, verified_pull_request_id)
					select repo, number, head_sha, event_at, $3, $4, pull_repository_id, pull_request_id from pull_request_heads
					where repo = $1 and number = $2`, repo, number, rig.Issue.Key, example.sourceHead)
			}
			rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			original := selected().ID
			id := uuid.NewString()
			response := rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, map[string]any{
				"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": repo, "pull_request": number}},
			})
			apitest.WantStatus(t, "select the plan for an existing pull request", response, example.want)
			got := selected()
			if example.want != http.StatusOK {
				if got.ID != original {
					t.Fatalf("refused binding changed the selected plan from %s to %s", original, got.ID)
				}
				return
			}
			if got.ID != id || len(got.Tasks) != 1 || got.Tasks[0].PullRequest != number || got.Tasks[0].Role != "reviewer" {
				t.Fatalf("selected plan = %+v, want one reviewer of existing pull request %s#%d", got, repo, number)
			}
			response = rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 3,
				"tasks": []map[string]any{{"id": "second-task", "role": "reviewer", "repository": repo, "pull_request": number}},
			})
			apitest.WantStatus(t, "select a second task for the same pull request", response, http.StatusBadRequest)
			if selected().ID != id {
				t.Fatalf("the conflicting second binding moved the selected plan away from %s", id)
			}
		})
	}
}

type planFinalizationGate struct{ *storetest.StatementGate }

func (g *planFinalizationGate) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		g.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL, Args: query.Arguments})
	}
	return ctx
}

func (*planFinalizationGate) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*planFinalizationGate) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func TestTaskPlanPreparesJoinedFinalizationOwnersAndRejectsAGrownSet(t *testing.T) {
	t.Parallel()
	for _, race := range []bool{false, true} {
		t.Run(map[bool]string{false: "joined owners are prepared", true: "a new dependent requires another save"}[race], func(t *testing.T) {
			t.Parallel()
			gate := &planFinalizationGate{storetest.NewStatementGate()}
			tour := testserver.NewRouteTourTracing(t, gate)
			dependent, joined, key := tour.Issue(t), tour.Issue(t), tour.Issue(t)
			var dependentFirst bool
			if err := tour.Database.Pool.QueryRow(t.Context(), `select hashtext($1) < hashtext($2)`,
				store.IssueOwner(dependent.Key).LockKey(), store.IssueOwner(key.Key).LockKey()).Scan(&dependentFirst); err != nil {
				t.Fatal(err)
			}
			if !dependentFirst {
				dependent, key = key, dependent
			}
			rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: key,
				Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(key.Key), nil).As}
			const repo = "acme/widgets"
			const number = 73
			const lowerHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			const merge = "cccccccccccccccccccccccccccccccccccccccc"
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(key.Key), repo)
			apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "merged", "")
			apitest.WriteHead(t, rig.Database, repo, 72, lowerHead, "merged", joined.Key)
			apitest.SeedExec(t, rig.Database, "store the joined merges", `
				update pull_request_heads set merge_commit_sha = case number when 73 then $2 else $3 end,
					attribution_complete = number = 72, verified_head_repository = repo,
					verified_repository_head_sha = head_sha, verified_repository_event_at = event_at,
					verified_repository_pull_repository_id = pull_repository_id, verified_repository_pull_request_id = pull_request_id
				where repo = $1 and number in (72,73)`, repo, merge, apitest.TaskWorkflowHead)
			if !race {
				apitest.SeedExec(t, rig.Database, "block the dependent on the joined issue", `
					insert into issue_links (issue_key, target_key, kind) values ($1,$2,'blocked_by')`, dependent.Key, joined.Key)
			}
			rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			before := testserver.ReadOriginalPullWorkflow(t, rig)
			seen := false
			var writerPID uint32
			var holder pgx.Tx
			paused, release := make(chan struct{}), make(chan struct{})
			closeRelease := sync.OnceFunc(func() { close(release) })
			defer closeRelease()
			if !race {
				var err error
				holder, err = rig.Database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(context.Background())
				if err := store.LockOwner(t.Context(), holder, store.IssueOwner(dependent.Key)); err != nil {
					t.Fatal(err)
				}
			}
			gate.Arm(func(query pgx.TraceQueryStartData) bool {
				if !strings.Contains(query.SQL, "public.owner_lock(") || len(query.Args) < 2 {
					return false
				}
				keys, ok := query.Args[1].([]string)
				return ok && slices.Contains(keys, store.IssueOwner(key.Key).LockKey())
			}, func(ctx context.Context, conn *pgx.Conn) {
				seen = true
				if race {
					apitest.SeedExec(t, rig.Database, "add a dependent after preparation", `
						insert into issue_links (issue_key, target_key, kind) values ($1,$2,'blocked_by')`, dependent.Key, joined.Key)
					return
				}
				writerPID = conn.PgConn().PID()
				close(paused)
				<-release
			})
			id := uuid.NewString()
			body := map[string]any{"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": repo, "pull_request": number}}}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, body) }()
			if !race {
				testwait.UntilBeforeAnswer(t, "the plan's first owner acquisition", "the plan save", answered, func() (bool, bool) {
					select {
					case <-paused:
						return true, true
					default:
						return false, false
					}
				})
				closeRelease()
				if err, ended := storetest.WaitForQueuedBehind(t, holder, writerPID, answered); ended {
					t.Fatalf("the plan answered %v before waiting for the dependent owner", err)
				}
				if _, err := holder.Exec(t.Context(), `set local deadlock_timeout = '100ms'`); err != nil {
					t.Fatal(err)
				}
				if err := store.LockOwner(t.Context(), holder, store.IssueOwner(key.Key)); err != nil {
					t.Fatalf("the other owner-ordered writer: %v", err)
				}
				if err := holder.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			response := testwait.Receive(t, "the plan save", answered)
			if !seen {
				t.Fatalf("the plan never reached its prepared owner acquisition: status %d, %s", response.Code, response.Body.String())
			}
			if race {
				if response.Code != http.StatusConflict {
					t.Fatalf("the owner-set race answered %d: %s, want stale conflict", response.Code, response.Body.String())
				}
				after := testserver.ReadOriginalPullWorkflow(t, rig)
				if after.Plan.ID != before.Plan.ID || len(after.PullRequests) != 0 {
					t.Fatalf("the stale save changed the plan or binding: %+v", after)
				}
				response = rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, body)
			}
			apitest.WantStatus(t, "bind the merged pull request with its prepared joined owners", response, http.StatusOK)
			var notices int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key=$1 and type=$2`,
				dependent.Key, model.IssueEligibilityChangedEventType).Scan(&notices); err != nil || notices == 0 {
				t.Fatalf("joined dependent notices: %d, %v, want at least one", notices, err)
			}
		})
	}
}

func TestTaskPullFinalizationPreparationDoesNothingForOpenHeads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	recorder := &storetest.StatementRecorder{}
	pool := storetest.Traced(t, database.Pool, recorder, nil)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	before := len(recorder.Statements())
	owners, err := delivery.TaskPullFinalizationOwners(t.Context(), tx, "OPEN-1", nil)
	if err != nil || len(owners) != 0 || len(recorder.Statements()) != before {
		t.Fatalf("open-only preparation sends %d statements and owners %v, error %v, want no statement",
			len(recorder.Statements())-before, owners, err)
	}
	if delivery.FinalizationOwnersChanged(errors.New("another failure")) {
		t.Fatal("an unrelated failure was treated as an owner-set race")
	}
}

func TestAnOpenOnlyTaskPlanSendsNoFinalizationPreparation(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo = "acme/widgets"
	const number = 73
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
	apitest.SeedExec(t, rig.Database, "read the source repository of the open head", `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
			verified_pull_repository_id, verified_pull_request_id)
		select repo, number, head_sha, event_at, $3, true, pull_repository_id, pull_request_id
		from pull_request_heads where repo = $1 and number = $2`,
		repo, number, rig.Issue.Key)
	rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
	start := rig.Statements.Mark()
	response := rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 2,
		"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": repo, "pull_request": number}},
	})
	apitest.WantStatus(t, "bind an open pull request", response, http.StatusOK)
	rig.Statements.Mu.Lock()
	defer rig.Statements.Mu.Unlock()
	statements := rig.Statements.Sent[start:]
	for _, statement := range statements {
		if strings.Contains(statement.Sql, "given.issue_key") || strings.Contains(statement.Sql, "h(repo, number, issue_key") {
			t.Errorf("open-only plan predicted finalization: %s", statement.Sql)
		}
	}
	t.Logf("open-only task-plan statements: %d", len(statements))
}
