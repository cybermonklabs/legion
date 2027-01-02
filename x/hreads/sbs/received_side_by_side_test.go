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
	testserver.AddTourSteps("what arrived of a keyed body", func() []testserver.TourStep {
		var steps []testserver.TourStep
		for _, question := range []struct {
			name, key, query, as string
			header               http.Header
			status               int
		}{
			{"the writer", "", "", "alice", nil, http.StatusOK},
			{"the writer with a fresh answer asked", "", "", "alice", http.Header{"Cache-Control": {"no-cache"}}, http.StatusOK},
			{"gzip", "", "", "alice", http.Header{"Accept-Encoding": {"gzip"}}, http.StatusOK},
			{"a tag", "", "", "alice", http.Header{"If-None-Match": {`"none"`}}, http.StatusOK},
			{"another format", "", "", "alice", http.Header{"Accept": {"text/html"}}, http.StatusOK},
			{"an undeclared key", "", "limit=1", "alice", nil, http.StatusBadRequest},
			{"a past time", "", "as_of=2026-12-01T00:00:00Z", "alice", nil, http.StatusBadRequest},
			{"another person", "", "", "bob", nil, http.StatusNotFound},
			{"nobody", "", "", "", nil, http.StatusUnauthorized},
			{"a key with no body", "no-such-key", "", "alice", nil, http.StatusNotFound},
			{"a key with a space", "not a key", "", "alice", nil, http.StatusBadRequest},
			{"a key with a slash", "a/b", "", "alice", nil, http.StatusBadRequest},
			{"a key with a letter of two bytes", "ké", "", "alice", nil, http.StatusBadRequest},
			{"a malformed key and an undeclared key", "not a key", "limit=1", "alice", nil, http.StatusBadRequest},
		} {
			steps = append(steps, testserver.TourStep{
				Method: http.MethodGet, Pattern: "/request-keys/{key}/received", Name: "side by side: " + question.name, Status: question.status,
				Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
					key := question.key
					if key == "" {
						key = apitest.ReceivingRequestKey(t, tour.Set, "sbs-")
					}
					query, _ := url.ParseQuery(question.query)
					return testserver.TourRequest{Path: map[string]string{"key": key}, Query: query, As: testserver.TourPerson(question.as), Header: question.header}
				},
			})
		}
		return steps
	})
}
