//go:build testhooks

package routes_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type listedHoldQuery struct {
	Hold      string  `query:"hold" enum:"claim,subscription"`
	Issue     *string `query:"issue"`
	SessionID *string `query:"session_id"`
}

func listedHoldRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/made-up-holds", Versions: core.OnlyV2ForAPI, Description: "End one of two holds.",
		Resource: "made-up-holds", Kind: core.KindSingletonForAPI, Query: listedHoldQuery{}, By: core.CaseChoice{Value: "hold"},
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Cases: core.Cases{
			"claim": {Entry: testserver.RegisteredRow(s, http.MethodDelete, "/issues/{key}/claim"), Path: map[string]string{"key": "issue"}},
			"subscription": {Entry: testserver.RegisteredRow(s, http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
				Path: map[string]string{"key": "issue", "session_id": "session_id"}},
		},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.ClaimAnswer{}}, RefusalForm: core.RefusalProblem,
	}
}
