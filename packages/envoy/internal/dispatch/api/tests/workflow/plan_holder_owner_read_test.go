//go:build testhooks

package workflow_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestWhoHoldsAPlanIsReadAsTheTablesOwner asks who holds the planning task of an issue, and by which attempt a run of its team does. It asks on
// the request pool, alone and in a transaction, under the rules that a route has without declaring any. It asks while the issue and the two
// tables' rows are hidden from requests, and again while no request may read the tables. Each answer is the one that the server's own pool gives,
// and the transaction goes on in the role of requests.
func TestWhoHoldsAPlanIsReadAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.ActivateTaskTeam(t, rig)
	held, err := core.ReadTaskPlanHolder(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil || !held.Current || held.Attempt == "" {
		t.Fatalf("the server's own pool reads the holder %+v, %v; want a current one", held, err)
	}
	requests := storetest.Request(t, rig.Database).Pool
	route := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/no-rule-of-its-own"}})
	ctx := requestkit.RouteOwnerRulesForTest(*route)(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}))
	tables := []string{"workflow_task_slots", "workflow_task_attempts"}
	ask := func(when string) {
		t.Helper()
		tx, err := requests.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for name, q := range map[string]store.Queryer{"alone": requests, "in a transaction": tx} {
			for issue, want := range map[string]core.TaskPlanHolder{rig.Issue.Key: held, "NONE-1": {}} {
				if got, err := core.ReadTaskPlanHolder(ctx, q, issue); err != nil || got != want {
					t.Errorf("%s, %s: the holder of %s is %+v, %v; want %+v", when, name, issue, got, err, want)
				}
			}
			for run, want := range map[string]string{held.TeamRun: held.Attempt, uuid.NewString(): ""} {
				if got, err := core.ReadActiveTaskTeamRun(ctx, q, rig.Issue.Key, held.TeamProject, run); err != nil || got != want {
					t.Errorf("%s, %s: the run %s holds the plan by the attempt %q, %v; want %q", when, name, run, got, err, want)
				}
			}
		}
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
			t.Errorf("%s: after the reads the transaction runs as %q, %v; want %s", when, role, err, store.RequestRole)
		}
		if elsewhere, err := documentkit.LockPlanHolder(ctx, tx, rig.Issue.Key); err != nil || elsewhere {
			t.Errorf("%s: the lock of the holder's issue answers that another one holds the plan: %t, %v; want false", when, elsewhere, err)
		}
	}
	for _, table := range tables {
		storetest.HideFromRequests(t, rig.Database, table, "true")
	}
	storetest.HideFromRequests(t, rig.Database, "issues", `key = '`+rig.Issue.Key+`'`)
	var seen int
	if err := requests.QueryRow(ctx, `select (select count(*) from workflow_task_slots) + (select count(*) from workflow_task_attempts)
		+ (select count(*) from issues where key = $1)`, rig.Issue.Key).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("a request's own statement reads %d rows of the hidden ones, %v", seen, err)
	}
	ask("with the rows hidden from requests")
	for _, table := range tables {
		apitest.SeedExec(t, rig.Database, "close "+table+" to requests", `revoke all on public.`+table+` from `+store.RequestRole+`, `+store.OpenRole)
	}
	for _, table := range tables {
		if _, err := requests.Exec(ctx, `select from `+table); !store.ReadSQLState(err).Is("42501") {
			t.Fatalf("a request's own statement on the closed %s answers %v, want SQLSTATE 42501", table, err)
		}
	}
	ask("with the tables closed to requests")
}
