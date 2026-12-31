//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingStoredPlanRowsAndEventKeepTheShownTargetsProject(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	issue := rig.Issue(t, apitest.PrivateTestProject, "The shown private target", nil)
	created := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "Rename the shown target"}, "", ""), "bob"))
	apitest.RequireTaken(t, "create the owner-only run", created, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	ctx := store.WithSystemWork(t.Context())
	claim, err := goingrun.Claim(ctx, rig.Database.Pool, "going-plan-privacy", 1)
	if err != nil || claim == nil || claim.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim, err, id)
	}
	server := testserver.DirectServer(rig.Deps)
	caller := model.BrowserActor("bob")
	proposal := agentwire.PlanProposal{Summary: "Rename the shown target", Changes: []agentwire.PlanChange{apitest.E4Rename(t, issue, "The proposed title")}}
	err = goingrun.WithLeasedPlan(ctx, rig.Database.Pool, id, claim.LeaseToken, func(tx pgx.Tx) (int, error) {
		backend, err := server.GoingPlanBackend(ctx, tx, caller)
		if err != nil {
			return 0, err
		}
		plan, _, err := goingplan.KeepPlan(ctx, tx, id, "bob", 1, proposal, func() (goingplan.Plan, error) {
			return goingplan.Build(ctx, claim.Run, proposal, backend)
		})
		if err != nil {
			return 0, err
		}
		if err := core.KeepGoingPlanProtectionForTest(ctx, tx, id, plan.Number, *core.PlanBackendProtectionForTest(backend)); err != nil {
			return 0, err
		}
		return plan.Number, nil
	}, func(pgx.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	path := apitest.CommandBarRuns + "/" + id + "/plan"
	apitest.RequireTaken(t, "read the visible saved plan", rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), "bob")), http.StatusOK)
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "hide the saved plan's target", rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), "bob")), http.StatusNotFound)
	requests := storetest.Request(t, rig.Database)
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{apitest.BrokerTestProject}, Open: true})
	for _, table := range []string{"going_plans", "going_plan_rows", "going_run_events"} {
		var count int
		if err := requests.Pool.QueryRow(viewer, `select count(*) from `+table+` where run_id=$1::uuid`, id).Scan(&count); err != nil || count != 0 {
			t.Errorf("raw %s = %d, %v; want no copied private target", table, count, err)
		}
	}
}
