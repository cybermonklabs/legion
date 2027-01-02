//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() {
	testserver.AddTourSteps("the schema", func() []testserver.TourStep {
		var steps []testserver.TourStep
		for _, question := range []struct {
			name, query, as string
			header          http.Header
			status          int
		}{
			{"a person", "", "alice", nil, http.StatusOK},
			{"another person", "", "bob", nil, http.StatusOK},
			{"with trees", "", "alice", http.Header{"Dispatch-Trees": {"1"}}, http.StatusOK},
			{"with trees at 0", "", "alice", http.Header{"Dispatch-Trees": {"0"}}, http.StatusOK},
			{"another format", "", "alice", http.Header{"Accept": {"text/html"}}, http.StatusOK},
			{"gzip", "", "alice", http.Header{"Accept-Encoding": {"gzip"}}, http.StatusOK},
			{"a tag that no answer has", "", "alice", http.Header{"If-None-Match": {`"none"`}}, http.StatusOK},
			{"an undeclared key", "limit=1", "alice", nil, http.StatusBadRequest},
			{"an undeclared key without a value", "page_token=", "alice", nil, http.StatusBadRequest},
			{"a past time", "as_of=2026-12-01T00:00:00Z", "alice", nil, http.StatusBadRequest},
			{"nobody", "", "", nil, http.StatusUnauthorized},
			{"nobody with an undeclared key", "limit=1", "", nil, http.StatusUnauthorized},
		} {
			steps = append(steps, testserver.TourStep{
				Method: http.MethodGet, Pattern: "/schema", Name: "side by side: " + question.name, Status: question.status,
				Setup: func(t *testing.T, _ *testserver.RouteTour) testserver.TourRequest {
					query, _ := url.ParseQuery(question.query)
					return testserver.TourRequest{Query: query, As: testserver.TourPerson(question.as), Header: question.header}
				},
			})
		}
		return steps
	})
}
