//go:build testhooks

package routes_test

import (
	"maps"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// A credential that holds no scope, and a session's own token, are held to what the request names.
	"POST /api/v2/going-runs",
	"POST /api/v2/assistant-runs: a run",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/going-runs": {postCall: postCall{succeeds: true, body: map[string]any{
		"words": "Which create stores its node?", "context": map[string]any{"project": "LOCK"},
	}}},
	"POST /api/v2/going-requests": {postCall: noObject},
	"POST /api/v2/assistant-runs": {postCall: noObject},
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
	"POST /api/v2/assistant-runs": {
		{Name: "a token that names another project, asking of a private project it does not name", Change: refusalGoingInAPrivateProject, Code: apicode.ProjectNotFound},
		{Name: "a question that says how much a run may work", Change: refusalQuestionWithALevel, Code: apicode.GoingInput},
	},
	"PATCH /api/v2/assistant-runs/{id}": {
		{Name: "a question is stopped as a run", Change: refusalStopOfAQuestion, Code: apicode.GoingRunNotFound},
	},
	"PUT /api/v2/assistant-runs/{id}/plan-review": {
		{Name: "a personal token cannot approve a plan", Change: refusalCommandPersonalToken, Code: apicode.OAuthScopeRequired, ExplicitResponse: true},
	},
	"PUT /api/v2/assistant-runs/{id}/reversal": {
		{Name: "a personal token cannot undo a run", Change: refusalCommandPersonalToken, Code: apicode.OAuthScopeRequired, ExplicitResponse: true},
		{Name: "a keyed reversal carrying a JSON body", Change: refusalReversalWithBody, Code: apicode.GoingPlanReviewInput},
	},
	"POST /api/v2/going-requests": {
		{Name: "a token that names another project, asking of a private project it does not name", Change: refusalGoingInAPrivateProject, Code: apicode.ProjectNotFound},
	},
})

func refusalReversalWithBody(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = map[string]any{}
	request.Key = "tour-reversal-with-body"
	return request
}

func refusalQuestionWithALevel(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	body := maps.Clone(request.Body.(map[string]any))
	body["level"] = "deep"
	request.Body = body
	return request
}

func refusalStopOfAQuestion(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = map[string]string{"state": "stopped"}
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
