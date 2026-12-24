package api

import (
	"net/http"
	"testing"
)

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
