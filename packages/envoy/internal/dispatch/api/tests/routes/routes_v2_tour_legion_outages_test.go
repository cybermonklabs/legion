//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func outageJoinThenEnd(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) (core.ApiRouteForTest, *httptest.ResponseRecorder, testserver.TourRequest) {
	t.Helper()
	route := tour.RequireMounted(t, http.MethodPost, "/projects/{key}/legion-outages")
	joined := tour.Send(t, route, request, "outage-join-"+request.Path["key"])
	if joined.Code != http.StatusOK {
		t.Fatalf("the join before the end: %d %s", joined.Code, joined.Body.String())
	}
	end := request
	end.Body = map[string]any{"action": "end", "item": 1, "effect": 2}
	return route, joined, end
}

func refusalOutageEndedAgain(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	route, _, end := outageJoinThenEnd(t, tour, request)
	if ended := tour.Send(t, route, end, "outage-end-"+request.Path["key"]); ended.Code != http.StatusOK {
		t.Fatalf("the first end: %d %s", ended.Code, ended.Body.String())
	}
	end.Body = map[string]any{"action": "end", "item": 1, "effect": 3}
	return end
}
