//go:build testhooks

package callerfixture

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = callerRequestRows.Add("callerRequestRows", map[string]CallerRequest{
	"PUT /api/v2/going-runs/{id}/plan-review":     callerGoingPlanWrite("/api/v2/going-runs/", false),
	"PUT /api/v2/going-runs/{id}/reversal":        callerGoingPlanWrite("/api/v2/going-runs/", true),
	"PUT /api/v2/assistant-runs/{id}/plan-review": callerGoingPlanWrite("/api/v2/assistant-runs/", false),
	"PUT /api/v2/assistant-runs/{id}/reversal":    callerGoingPlanWrite("/api/v2/assistant-runs/", true),
})

func callerGoingPlanWrite(address string, reversal bool) CallerRequest {
	return func(_ *testing.T, w *CallerWorld, mount CallerMount) func(*testing.T) CallerBuilt {
		return w.WritesBuild(mount, func(t *testing.T) CallerSend {
			signed, _ := w.ForCaller(t, mount, CapturedCaller{Id: "iap"})
			create := CallerSend{Method: http.MethodPost, Target: "/api/v2/going-runs",
				Body:   map[string]string{"words": "Review the caller's rename"},
				Header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}
			created := httptest.NewRecorder()
			request := create.Request(t, "", "")
			request.Header.Set(identity.IAPAssertionHeader, signed.iapAssertion)
			signed.Handler.ServeHTTP(created, request)
			if created.Code != http.StatusCreated {
				t.Fatalf("create the signed-in caller's run: %d %s", created.Code, created.Body)
			}
			run := apitest.DecodeBody[struct{ ID string }](t, created).ID
			issue := w.Tour.Issue(t)
			person := model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest, Proven: true}
			ctx := t.Context()
			tx, err := w.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			stored, err := goingrun.Read(ctx, tx, run, person)
			if err != nil {
				t.Fatal(err)
			}
			backend, err := api.ServerGoingPlanBackendForTest(w.Served, ctx, tx, person)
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
			send := CallerSend{Method: http.MethodPut, Target: address + run}
			if reversal {
				stop := CallerSend{Method: http.MethodPut, Target: "/api/v2/going-runs/" + run + "/state", Body: map[string]string{"state": "stopped"},
					Header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}.Request(t, "", "")
				stop.Header.Set(identity.IAPAssertionHeader, signed.iapAssertion)
				stopped := httptest.NewRecorder()
				signed.Handler.ServeHTTP(stopped, stop)
				if stopped.Code != http.StatusOK {
					t.Fatalf("finish the reversal's run: %d %s", stopped.Code, stopped.Body)
				}
				send.Target += "/reversal"
			} else {
				send.Target += "/plan-review"
				send.Body = apigoing.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version,
					Rows: []goingplan.Tick{{Row: 0, Tick: new(true)}}}
			}
			return send
		})
	}
}
