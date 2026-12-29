//go:build testhooks

package routes_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/asks/{id}/rewrites":            noObject,
	"POST /api/v1/asks/{id}/instructed-rewrites": noObject,
	"POST /api/v1/issues/{key}/_test/ask-repair": noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/issues/{key}/asks":                {postCall: postCalls["POST /api/v1/issues/{key}/asks"]},
	"POST /api/v2/artifacts/{id}/asks":              {postCall: postCalls["POST /api/v1/artifacts/{id}/asks"]},
	"POST /api/v2/artifacts/{id}/approval-requests": {postCall: postCalls["POST /api/v1/artifacts/{id}/approval-requests"]},
})

var _ = apitest.AddRows(callerWriteRows, "callerWriteRows",
	callerHook("POST /api/v1/issues/{key}/_test/ask-repair", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{key}", tour.Issue(t).Key), body: map[string]any{"ask_id": callerAsk(t, tour)}}
	}),
)
