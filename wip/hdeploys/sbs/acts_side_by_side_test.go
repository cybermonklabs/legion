//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() {
	testserver.AddTourSteps("the acts of a priority", func() []testserver.TourStep {
		var steps []testserver.TourStep
		for _, read := range []struct {
			name, query, as string
			trees, deleted  bool
			id              string
			status          int
		}{
			{name: "every act", as: "alice", status: http.StatusOK},
			{name: "every act for another person", as: "bob", status: http.StatusOK},
			{name: "with the trees of the texts", as: "alice", trees: true, status: http.StatusOK},
			{name: "the acts of a deleted priority", as: "alice", deleted: true, status: http.StatusOK},
			{name: "oldest first", query: "sort=at", as: "alice", status: http.StatusOK},
			{name: "newest first", query: "sort=-at", as: "alice", status: http.StatusOK},
			{name: "a page, oldest first", query: "sort=at&limit=2&offset=1", as: "alice", status: http.StatusOK},
			{name: "a page past the end", query: "offset=99", as: "alice", status: http.StatusOK},
			{name: "the largest page", query: "limit=200", as: "alice", status: http.StatusOK},
			{name: "a page of none", query: "limit=0", as: "alice", status: http.StatusBadRequest},
			{name: "a page past the largest", query: "limit=201", as: "alice", status: http.StatusBadRequest},
			{name: "an empty limit", query: "limit=", as: "alice", status: http.StatusBadRequest},
			{name: "a limit sent twice", query: "limit=1&limit=2", as: "alice", status: http.StatusBadRequest},
			{name: "a limit that is no number", query: "limit=x", as: "alice", status: http.StatusBadRequest},
			{name: "a negative offset", query: "offset=-1", as: "alice", status: http.StatusBadRequest},
			{name: "another order", query: "sort=rank", as: "alice", status: http.StatusBadRequest},
			{name: "an empty order", query: "sort=", as: "alice", status: http.StatusBadRequest},
			{name: "two orders", query: "sort=at&sort=-at", as: "alice", status: http.StatusBadRequest},
			{name: "an undeclared key", query: "page_token=x", as: "alice", status: http.StatusBadRequest},
			{name: "a past time", query: "as_of=2026-12-01T00:00:00Z", as: "alice", status: http.StatusBadRequest},
			{name: "no priority of the id", id: "side-by-side-none", as: "alice", status: http.StatusNotFound},
			{name: "no priority of the id and a wrong limit", id: "side-by-side-none", query: "limit=x", as: "alice", status: http.StatusBadRequest},
		} {
			steps = append(steps, testserver.TourStep{
				Method: http.MethodGet, Pattern: "/priorities/{id}/acts", Name: "side by side: " + read.name, Status: read.status,
				Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
					id := read.id
					if id == "" {
						id = tour.Priority(t)
						changed := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/priorities/"+id,
							map[string]any{"description": "First **this**, then `that`.", "owner": "bob"}, "alice")
						if changed.Code != http.StatusOK {
							t.Fatalf("change the priority %s: %d %s", id, changed.Code, changed.Body)
						}
					}
					if read.deleted {
						if gone := apitest.DispatchRequest(t, tour.Handler, http.MethodDelete, "/api/v2/priorities/"+id, nil, "alice"); gone.Code != http.StatusNoContent {
							t.Fatalf("delete the priority %s: %d %s", id, gone.Code, gone.Body)
						}
					}
					query, _ := url.ParseQuery(read.query)
					request := testserver.TourRequest{Path: map[string]string{"id": id}, Query: query, As: testserver.TourPerson(read.as)}
					if read.trees {
						request.Header = http.Header{"Dispatch-Trees": {"1"}}
					}
					return request
				},
			})
		}
		return steps
	})
}
