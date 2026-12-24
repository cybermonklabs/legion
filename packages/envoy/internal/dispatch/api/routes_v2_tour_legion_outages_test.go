package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("legion-outages", legionOutagesTourSteps) }

// legionOutagesTourSteps are the route tour's step of the dedicated outage route: a project's own
// proven daemon opens the project's one outage issue with a join. The daemon credential is a broker
// token proving session legion-daemon:<key>, naming the project, holding legion-status.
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
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion-intake-owner", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				req := outageByItsDaemon(t, tour, tour.project(t), nil)
				req.Query = url.Values{"sequence": {"41"}, "event_id": {"no-stored-receipt"}}
				return req
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.ProjectScope}},
		},
	}
}

// outageByItsDaemon is a request to key's outage route as key's own proven daemon.
func outageByItsDaemon(t *testing.T, tour *routeTour, key string, body map[string]any) tourRequest {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-tour-outage-daemon-token-" + key
	answer := liveDaemonTokenOf(caller.jkt, key)
	tour.brokerTokens.Says(token, answer)
	return tourRequest{
		Path: map[string]string{"key": key},
		Body: body,
		As:   tourCaller{Token: token, Broker: caller},
	}
}
