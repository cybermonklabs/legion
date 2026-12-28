//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("legion-outages", legionOutagesTourSteps) }

func legionOutagesTourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/legion-outages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project := tour.project(t)
				return outageByItsDaemon(t, tour, project, map[string]any{
					"action": "join", "item": 1, "effect": 1, "kind": "step",
					"subject": project + "-9/a/1/tester/1", "episode": 1, "last_error": "no start error is recorded",
				})
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.ProjectScope}},
		},
	}
}

func outageByItsDaemon(t *testing.T, tour *routeTour, key string, body map[string]any) tourRequest {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-tour-outage-daemon-token-" + key
	answer := liveDaemonTokenOf(caller.jkt, key)
	tour.brokerSays(token, answer)
	return tourRequest{
		Path: map[string]string{"key": key},
		Body: body,
		As:   tourCaller{Token: token, Broker: caller},
	}
}

func outageJoinThenEnd(t *testing.T, tour *routeTour, request tourRequest) (apiRoute, *httptest.ResponseRecorder, tourRequest) {
	t.Helper()
	route := tour.requireMounted(t, http.MethodPost, "/projects/{key}/legion-outages")
	joined := tour.send(t, route, request, "outage-join-"+request.Path["key"])
	if joined.Code != http.StatusOK {
		t.Fatalf("the join before the end: %d %s", joined.Code, joined.Body.String())
	}
	end := request
	end.Body = map[string]any{"action": "end", "item": 1, "effect": 2}
	return route, joined, end
}

func refusalOutageEndedAgain(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	route, _, end := outageJoinThenEnd(t, tour, request)
	if ended := tour.send(t, route, end, "outage-end-"+request.Path["key"]); ended.Code != http.StatusOK {
		t.Fatalf("the first end: %d %s", ended.Code, ended.Body.String())
	}
	end.Body = map[string]any{"action": "end", "item": 1, "effect": 3}
	return end
}
