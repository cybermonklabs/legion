//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("rewrite-define", rewriteDefineTourSteps) }

func rewriteDefineTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/rewrites", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.ask(t, tour.issue(t))}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/asks/{id}/instructed-rewrites", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"id": tour.ask(t, tour.issue(t))},
					Body: map[string]any{"instructions": "Make it shorter."}, As: alice,
				}
			},
			Missing:           []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
			RefusesUndeclared: true,
		},
		{
			Method: http.MethodGet, Pattern: "/asks/{id}/rewrites/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.ask(t, tour.issue(t))}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/definitions", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"ask_id": tour.ask(t, tour.issue(t)), "words": []string{"tour"}}, As: alice}
			},
			ReplayMoves: []string{"state", "definitions", "failure", "calls"},
		},
		{
			Method: http.MethodGet, Pattern: "/definitions/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.definition(t)}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.DefinitionNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/definitions/{id}/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.definition(t)}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.DefinitionNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/me/definitions", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.definition(t)
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/words", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.definition(t)
				return tourRequest{Query: url.Values{"reader": {"alice"}}, As: alice}
			},
		},
	}
}

func (tour *routeTour) definition(t *testing.T) string {
	t.Helper()
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/definitions", map[string]any{
		"ask_id": tour.ask(t, tour.issue(t)), "words": []string{"tour"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("define the tour's words: %d %s", created.Code, created.Body.String())
	}
	return decodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}
