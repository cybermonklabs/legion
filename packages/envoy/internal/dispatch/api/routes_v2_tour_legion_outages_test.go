//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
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
