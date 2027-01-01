//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apigoing "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// A credential that holds no scope, and a session's own token, are held to what the request names.
	"POST /api/v2/going-runs",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/going-runs": {postCall: postCall{succeeds: true, body: map[string]any{
		"words": "Which create stores its node?", "context": map[string]any{"project": "LOCK"},
	}}},
	"POST /api/v2/going-requests": {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"POST /api/v2/going-runs": {
		{Name: "a personal token naming a session a broker token proved for another person", Change: refusalSessionOfAnotherPerson, Code: apicode.ActorSessionMismatch},
	},
	"PUT /api/v2/going-runs/{id}/plan-review": {
		{Name: "a personal token cannot approve a plan", Change: refusalCommandPersonalToken, Code: apicode.OAuthScopeRequired, ExplicitResponse: true},
	},
	"PUT /api/v2/going-runs/{id}/reversal": {
		{Name: "a personal token cannot undo a run", Change: refusalCommandPersonalToken, Code: apicode.OAuthScopeRequired, ExplicitResponse: true},
		{Name: "a keyed reversal carrying a JSON body", Change: refusalReversalWithBody, Code: apicode.GoingPlanReviewInput},
	},
	"POST /api/v2/going-requests": {
		{Name: "a token that names another project, asking of a private project it does not name", Change: refusalGoingInAPrivateProject, Code: apicode.ProjectNotFound},
	},
})

var _ = callerRequestRows.Add("callerRequestRows", map[string]callerRequest{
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
			stored, err := goingrun.Read(ctx, tx, run, person)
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
				stop := callerSend{method: http.MethodPut, target: send.target + "/state", body: map[string]string{"state": "stopped"},
					header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}.Request(t, "", "")
				stop.Header.Set(identity.IAPAssertionHeader, signed.iapAssertion)
				stopped := httptest.NewRecorder()
				signed.handler.ServeHTTP(stopped, stop)
				if stopped.Code != http.StatusOK {
					t.Fatalf("finish the reversal's run: %d %s", stopped.Code, stopped.Body)
				}
				send.target += "/reversal"
			} else {
				send.target += "/plan-review"
				send.body = apigoing.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version,
					Rows: []goingplan.Tick{{Row: 0, Tick: new(true)}}}
			}
			return send
		})
	}
}

func refusalReversalWithBody(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = map[string]any{}
	request.Key = "tour-reversal-with-body"
	return request
}

func refusalGoingInAPrivateProject(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	private := tour.Project(t)
	testserver.MadePrivateUntilHeld(t, tour, private)
	body := maps.Clone(request.Body.(map[string]any))
	body["project"] = private
	request.Body = body
	caller := testserver.NewBrokerCaller(t)
	token := "a-tour-token-naming-another-project-" + uuid.NewString()
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects = []string{tour.Project(t)}
	tour.BrokerSays(token, answer)
	request.As = testserver.TourCaller{Token: token, Broker: caller}
	return request
}
