//go:build testhooks

package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestWhoHoldsAPlanIsReadAsTheTablesOwner lets another issue's team hold the planning task of an issue, and closes the two tables of tasks to
// requests. It asks each read of who holds the plan, and the gate before a plan's write, as the team's architect and as another session. It asks
// on the request pool, under the rules that a route has without declaring any, each time on the pool itself and in a transaction of its own. Each
// answer is the one that the server's own pool gives, and the transaction goes on in the role of requests.
func TestWhoHoldsAPlanIsReadAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), "acme/source")
	team, run := testserver.ActiveTaskTeam(t, rig.RouteTour)
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the issue's plan task",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if workflow.PlanCustody == nil || !workflow.PlanCustody.Ready {
		t.Fatalf("the plan is not available for another issue's team: %+v", workflow.PlanCustody)
	}
	apitest.WantStatus(t, "another issue's team takes the plan task", rig.Call(t, http.MethodPost, "/tasks/@plan/take", team.Daemon,
		apitest.OutsideTaskTakeBody(team.Issue.Key, run, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK)
	held, err := core.ReadTaskPlanHolder(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil || !held.Current || held.TeamIssue != team.Issue.Key || held.TeamRun != run {
		t.Fatalf("the server's own pool reads the holder %+v, %v; want run %s of %s", held, err, run, team.Issue.Key)
	}

	requests := storetest.Request(t, rig.Database).Pool
	route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/no-rule-of-its-own"}})
	ctx := requestkit.RouteOwnerRulesForTest(*route)(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}))
	for _, table := range []string{"workflow_task_slots", "workflow_task_attempts"} {
		apitest.SeedExec(t, rig.Database, "close "+table+" to requests", `revoke all on public.`+table+` from `+store.RequestRole+`, `+store.OpenRole)
		if _, err := requests.Exec(ctx, `select from `+table); !store.ReadSQLState(err).Is("42501") {
			t.Fatalf("a request's own statement on the closed %s answers %v, want SQLSTATE 42501", table, err)
		}
	}

	holder := func(issue string) func(context.Context, core.Queryer) (any, error) {
		return func(ctx context.Context, q core.Queryer) (any, error) { return core.ReadTaskPlanHolder(ctx, q, issue) }
	}
	attempt := func(run string) func(context.Context, core.Queryer) (any, error) {
		return func(ctx context.Context, q core.Queryer) (any, error) {
			return core.ReadActiveTaskTeamRun(ctx, q, held.TeamIssue, held.TeamProject, run)
		}
	}
	gate := func(session string) func(context.Context, core.Queryer) (any, error) {
		writer := core.IssueWriter{Caller: model.Actor{Kind: "session", ID: session, Proven: true},
			Credential: &model.Credential{Session: session}, CallerProject: core.TiedTo(held.TeamProject)}
		return func(ctx context.Context, q core.Queryer) (any, error) {
			return "", core.RequireTaskPlanSelection(ctx, q, writer, rig.Issue.Key, "", "", "")
		}
	}
	for _, question := range []struct {
		what, want    string
		inTransaction bool
		ask           func(context.Context, core.Queryer) (any, error)
	}{
		{what: "the holder", want: fmt.Sprintf("%+v, <nil>", held), ask: holder(rig.Issue.Key)},
		{what: "the holder of no issue", want: fmt.Sprintf("%+v, <nil>", core.TaskPlanHolder{}), ask: holder("NONE-1")},
		{what: "the attempt of the team's run", want: held.TeamPlanAttempt + ", <nil>", ask: attempt(held.TeamRun)},
		{what: "the attempt of an unknown run", want: ", <nil>", ask: attempt(uuid.NewString())},
		{what: "the gate for the team's architect", want: ", <nil>", ask: gate("session-architect")},
		{what: "the gate for another session", want: ", only the plan holder's current architect can write the plan", ask: gate("session-other")},
		{what: "the lock", want: "true, <nil>", inTransaction: true, ask: func(ctx context.Context, q core.Queryer) (any, error) {
			return documentkit.LockPlanHolder(ctx, q.(pgx.Tx), rig.Issue.Key)
		}},
	} {
		check := func(ctx context.Context, where string, q core.Queryer) bool {
			t.Helper()
			answer, err := question.ask(ctx, q)
			got := fmt.Sprintf("%+v, %v", answer, err)
			if got != question.want {
				t.Errorf("%s, %s: %s; want %s", question.what, where, got, question.want)
			}
			return got == question.want
		}
		for _, asked := range []struct {
			name string
			ctx  context.Context
			pool *store.Pool
		}{{"the server's own pool", t.Context(), rig.Database.Pool}, {"the request pool", ctx, requests}} {
			if !question.inTransaction {
				check(asked.ctx, asked.name, asked.pool)
			}
			tx, err := asked.pool.Begin(asked.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if check(asked.ctx, asked.name+" in a transaction", tx) && asked.pool == requests {
				var role string
				if err := tx.QueryRow(asked.ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
					t.Errorf("%s: afterwards the transaction runs as %q, %v; want %s", question.what, role, err, store.RequestRole)
				}
			}
			if err := tx.Rollback(asked.ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatal(err)
			}
		}
	}
}
