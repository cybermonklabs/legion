//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() {
	testserver.AddTourSteps("the index and the document", func() []testserver.TourStep {
		var steps []testserver.TourStep
		for _, question := range []struct {
			pattern, name, query, as string
			header                   http.Header
			status                   int
		}{
			{"", "nobody", "", "", nil, http.StatusOK},
			{"", "a person", "", "alice", nil, http.StatusOK},
			{"", "a page", "limit=2&offset=1", "alice", nil, http.StatusOK},
			{"", "a page of one", "limit=1", "", nil, http.StatusOK},
			{"", "a large page", "limit=100000", "", nil, http.StatusOK},
			{"", "past the end", "offset=100000", "", nil, http.StatusOK},
			{"", "the offset 0", "offset=0", "", nil, http.StatusOK},
			{"", "gzip", "", "", http.Header{"Accept-Encoding": {"gzip"}}, http.StatusOK},
			{"", "another format", "", "", http.Header{"Accept": {"text/html"}}, http.StatusOK},
			{"", "the limit 0", "limit=0", "", nil, http.StatusBadRequest},
			{"", "a limit below 0", "limit=-1", "", nil, http.StatusBadRequest},
			{"", "a limit that is a word", "limit=ten", "", nil, http.StatusBadRequest},
			{"", "a limit without a value", "limit=", "", nil, http.StatusBadRequest},
			{"", "a limit twice", "limit=1&limit=2", "", nil, http.StatusBadRequest},
			{"", "a limit with a sign", "limit=%2B2", "", nil, http.StatusOK},
			{"", "a limit past 64 bits", "limit=99999999999999999999", "", nil, http.StatusBadRequest},
			{"", "an offset below 0", "offset=-1", "", nil, http.StatusBadRequest},
			{"", "an offset that is a word", "offset=ten", "", nil, http.StatusBadRequest},
			{"", "an undeclared key", "page=2", "alice", nil, http.StatusBadRequest},
			{"", "a past time", "as_of=2026-12-01T00:00:00Z", "alice", nil, http.StatusBadRequest},
			{"/openapi", "nobody", "", "", nil, http.StatusOK},
			{"/openapi", "a person", "", "alice", nil, http.StatusOK},
			{"/openapi", "gzip", "", "", http.Header{"Accept-Encoding": {"gzip"}}, http.StatusOK},
			{"/openapi", "gzip refused", "", "", http.Header{"Accept-Encoding": {"gzip;q=0"}}, http.StatusOK},
			{"/openapi", "any tag", "", "", http.Header{"If-None-Match": {"*"}}, http.StatusNotModified},
			{"/openapi", "any tag with gzip", "", "", http.Header{"If-None-Match": {"*"}, "Accept-Encoding": {"gzip"}}, http.StatusNotModified},
			{"/openapi", "any tag with gzip from a person", "", "alice", http.Header{"If-None-Match": {"*"}, "Accept-Encoding": {"gzip"}}, http.StatusOK},
			{"/openapi", "a tag that no answer has", "", "", http.Header{"If-None-Match": {`"none"`}}, http.StatusOK},
			{"/openapi", "another format", "", "", http.Header{"Accept": {"text/html"}}, http.StatusOK},
			{"/openapi", "an undeclared key", "limit=1", "", nil, http.StatusBadRequest},
			{"/openapi", "a past time", "as_of=2026-12-01T00:00:00Z", "alice", nil, http.StatusBadRequest},
		} {
			steps = append(steps, testserver.TourStep{
				Method: http.MethodGet, Pattern: question.pattern, Name: "side by side: " + question.name, Status: question.status,
				Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
					query, _ := url.ParseQuery(question.query)
					return testserver.TourRequest{Query: query, As: testserver.TourPerson(question.as), Header: question.header}
				},
			})
		}
		return steps
	})
}
