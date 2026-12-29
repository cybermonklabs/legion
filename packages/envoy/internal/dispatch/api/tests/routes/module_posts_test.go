//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v2/broadcasts/{id}": "a broadcast",
})

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/artifacts/{id}/comments": true,
	"GET /api/v2/comments/{id}/body":      true,
	"GET /api/v2/issues/{key}/comments":   true,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/issues/{key}/comments":        {postCall: postCalls["POST /api/v1/issues/{key}/comments"]},
	"POST /api/v2/artifacts/{id}/comments":      {postCall: postCalls["POST /api/v1/artifacts/{id}/comments"]},
	"POST /api/v2/issues/{key}/messages":        {postCall: postCalls["POST /api/v1/issues/{key}/messages"]},
	"POST /api/v2/agents/{session_id}/messages": {postCall: postCalls["POST /api/v1/agents/{session_id}/messages"]},
	"POST /api/v2/broadcasts":                   {postCall: postCalls["POST /api/v1/broadcasts"]},
	"POST /api/v2/comments/{id}/replies":        {postCall: postCalls["POST /api/v1/comments/{id}/reply"]},
	"POST /api/v2/messages/{id}/replies":        {postCall: postCalls["POST /api/v1/messages/{id}/reply"]},
	"POST /api/v2/issues/{key}/notice-comments": {
		postCall: postCall{succeeds: true, body: map[string]any{
			"body":  "A notice whose node names its project.\n\n<!-- legion-outbox:7 -->",
			"actor": map[string]string{"kind": "session", "id": "legion-daemon:LOCK"},
		}},
		daemon: true,
	},
	"PUT /api/v2/comments/{id}/state": {
		postCall: postCall{succeeds: true, askBlock: acceptedAskBlock, body: map[string]any{"state": "accepted"}},
		id:       func(f everyKindFixture) string { return f.suggestion },
	},
})

var _ = apitest.AddRows(callerWriteRows, "callerWriteRows", map[string]callerWrite{
	"POST /api/v2/issues/{key}/notice-comments": func(t *testing.T, tour *testserver.RouteTour) callerSend {
		made := tour.Issue(t)
		return callerSend{target: "/api/v2/issues/" + made.Key + "/notice-comments", body: map[string]any{
			"body": "A toured notice.\n\n<!-- legion-outbox:7 -->", "actor": model.Actor{Kind: "session", ID: core.LegionDaemonSessionOfForTest(made.Key)},
		}}
	},
})
