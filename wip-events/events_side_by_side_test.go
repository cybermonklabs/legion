//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() {
	testserver.AddTourSteps("the whole log", func() []testserver.TourStep {
		var steps []testserver.TourStep
		for _, question := range []struct {
			name, query, as string
			status          int
		}{
			{"the whole log of a person who sees no private project", "", "bob", http.StatusOK},
			{"oldest first", "sort=id&limit=3", "alice", http.StatusOK},
			{"newest first", "sort=-id&limit=3", "alice", http.StatusOK},
			{"before alone", "before=6&limit=3", "alice", http.StatusOK},
			{"before, oldest first", "before=6&limit=3&sort=id", "alice", http.StatusOK},
			{"a window", "after=1&before=6", "alice", http.StatusOK},
			{"one event", "after=2&limit=1", "alice", http.StatusOK},
			{"the newest event alone", "sort=-id&limit=1", "alice", http.StatusOK},
			{"the largest page after an id", "after=2&limit=1000", "alice", http.StatusOK},
			{"an after above the newest", "after=1099511627776&limit=1000", "alice", http.StatusBadRequest},
			{"passing over some", "limit=2&offset=2", "alice", http.StatusOK},
			{"the largest page", "limit=1000", "alice", http.StatusOK},
			{"a page of none", "limit=0", "alice", http.StatusBadRequest},
			{"a page past the largest", "limit=1001", "alice", http.StatusBadRequest},
			{"an empty limit", "limit=", "alice", http.StatusBadRequest},
			{"a limit sent twice", "limit=1&limit=2", "alice", http.StatusBadRequest},
			{"a negative offset", "offset=-1", "alice", http.StatusBadRequest},
			{"an after that is no number", "after=x", "alice", http.StatusBadRequest},
			{"a negative after", "after=-1", "alice", http.StatusBadRequest},
			{"an empty after", "after=", "alice", http.StatusBadRequest},
			{"an empty before", "before=", "alice", http.StatusBadRequest},
			{"another order", "sort=seq", "alice", http.StatusBadRequest},
			{"an empty order", "sort=", "alice", http.StatusBadRequest},
			{"an undeclared key", "page_token=x", "alice", http.StatusBadRequest},
			{"a time that is none", "as_of=yesterday", "alice", http.StatusBadRequest},
		} {
			steps = append(steps, testserver.TourStep{
				Method: http.MethodGet, Pattern: "/events", Name: "side by side: " + question.name, Status: question.status,
				Setup: func(t *testing.T, _ *testserver.RouteTour) testserver.TourRequest {
					query, _ := url.ParseQuery(question.query)
					return testserver.TourRequest{Query: query, As: testserver.TourPerson(question.as)}
				},
			})
		}
		return steps
	})
}
