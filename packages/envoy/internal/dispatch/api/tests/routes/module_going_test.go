//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v2/going-requests/{id}/stream": "a going request's answer run",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/going-runs": {postCall: postCall{succeeds: true, body: map[string]any{
		"words": "Which create stores its node?", "context": map[string]any{"project": "LOCK"},
	}}},
})

var _ = apitest.AddRows(callerRequestRows, "callerRequestRows", map[string]callerRequest{
	"PUT /api/v2/going-runs/{id}/plan-review": callerGoingPlanWrite(false),
	"PUT /api/v2/going-runs/{id}/reversal":    callerGoingPlanWrite(true),
})

func callerGoingPlanWrite(reversal bool) callerRequest {
	return func(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
		return w.writesBuild(mount, func(t *testing.T) callerSend {
			signed, _ := w.forCaller(t, mount, capturedCaller{id: "iap"})
			create := callerSend{method: http.MethodPost, target: "/api/v2/going-runs",
				body:   map[string]string{"words": "Review the caller's rename"},
				header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}
			created := httptest.NewRecorder()
			request := create.Request(t, "", "")
			request.Header.Set(identity.IAPAssertionHeader, signed.iapAssertion)
			signed.handler.ServeHTTP(created, request)
			if created.Code != http.StatusCreated {
				t.Fatalf("create the signed-in caller's run: %d %s", created.Code, created.Body)
			}
			run := apitest.DecodeBody[struct{ ID string }](t, created).ID
			issue := w.tour.Issue(t)
			person := model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest, Proven: true}
			ctx := t.Context()
			tx, err := w.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			stored, err := goingrun.Read(ctx, tx, run, "alice")
			if err != nil {
				t.Fatal(err)
			}
			backend, err := api.ServerGoingPlanBackendForTest(w.served, ctx, tx, person)
			if err != nil {
				t.Fatal(err)
			}
			proposal := agentwire.PlanProposal{Summary: "Review the caller's rename", Changes: []agentwire.PlanChange{
				apitest.E4Rename(t, issue.Key, "Reviewed caller title"),
			}}
			plan, _, err := goingplan.KeepPlan(ctx, tx, run, "alice", 1, proposal, func() (goingplan.Plan, error) {
				return goingplan.Build(ctx, stored, proposal, backend)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := goingrun.ResumePlan(ctx, tx, run, "waiting"); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			send := callerSend{method: http.MethodPut, target: "/api/v2/going-runs/" + run}
			if reversal {
				stopped := w.tour.Send(t, w.tour.RequireMounted(t, http.MethodPut, "/going-runs/{id}/state"),
					testserver.TourRequest{Path: map[string]string{"id": run}, Body: map[string]string{"state": "stopped"}, As: testserver.TourBearer(w.tour.PersonToken)}, "")
				if stopped.Code != http.StatusOK {
					t.Fatalf("finish the reversal's run: %d %s", stopped.Code, stopped.Body)
				}
				send.target += "/reversal"
			} else {
				send.target += "/plan-review"
				send.body = api.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version,
					Rows: []goingplan.Tick{{Row: 0, Tick: new(true)}}}
			}
			return send
		})
	}
}
