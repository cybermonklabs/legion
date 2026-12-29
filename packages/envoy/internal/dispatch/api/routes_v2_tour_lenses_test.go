//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("lenses", lensesTourSteps) }

func lensesTourSteps() []tourStep {
	alice := tourPerson("alice")
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}}
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/lenses", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				return tourRequest{
					Path: map[string]string{"key": issue.Key},
					Body: map[string]any{"on": "dispatch://" + issue.Key + "/spec", "kind": "botec"},
					As:   alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/lenses", Name: "on a node", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				spec := "dispatch://" + issue.Key + "/spec"
				if created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses",
					map[string]any{"on": spec, "kind": "botec"}, "alice"); created.Code != http.StatusCreated {
					t.Fatalf("seed a lens for the tour: %d %s", created.Code, created.Body.String())
				}
				return tourRequest{Query: url.Values{"on": {spec}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/lenses", Name: "whole chain of a lens", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				spec := "dispatch://" + issue.Key + "/spec"
				first := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses",
					map[string]any{"on": spec, "kind": "trade-off"}, "alice")
				if first.Code != http.StatusCreated {
					t.Fatalf("seed the first lens of the chain: %d %s", first.Code, first.Body.String())
				}
				firstLens := decodeBody[lensInvoked](t, first)
				second := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses",
					map[string]any{"on": spec, "kind": "botec", "triggered_by": firstLens.Address}, "alice")
				if second.Code != http.StatusCreated {
					t.Fatalf("seed the second lens of the chain: %d %s", second.Code, second.Body.String())
				}
				secondLens := decodeBody[lensInvoked](t, second)
				return tourRequest{Query: url.Values{"chain": {secondLens.Address}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/lens-kinds", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{} },
		},
	}
}
