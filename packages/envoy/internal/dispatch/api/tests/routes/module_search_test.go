//go:build testhooks

package routes_test

import (
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
)

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/search-records/{id}/opened-hits": noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/search-records/{id}/opened-hits": {postCall: noObject},
	"POST /api/v2/projects/{key}/related-searches": {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/search-results": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
		{Name: "a number_project that is no project key", Change: refusalQuery("number_project", "lower"), Code: apicode.InvalidNumberProject},
		{Name: "a status that is no issue status", Change: refusalQuery("status", "nope"), Code: apicode.InvalidStatus},
		{Name: "an author that is no actor id", Change: refusalQuery("author", "has space"), Code: apicode.InvalidAuthor},
	},
	"GET /api/v2/search-records": {
		{Name: "an after that is no time and id", Change: refusalQuery("after", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "no window", Change: refusalWithoutWindow, Code: apicode.SearchRecordsWindowOver24Hours},
		{Name: "a window of 24 hours and one second", Change: refusalWindowOverADay, Code: apicode.SearchRecordsWindowOver24Hours},
	},
	"POST /api/v2/search-records/{id}/opened-hits": {
		{Name: "an id that is no uuid", Change: refusalPath("id", "not-a-uuid"), Code: apicode.SearchRecordNotFound},
		{Name: "another person's search", Change: refusalAsBob, Code: apicode.SearchRecordNotYours},
		{Name: "a hit the search did not answer at that rank", Change: refusalBody("id", "a-hit-the-search-never-answered"), Code: apicode.OpenedHitNotAtRank},
	},
	"GET /api/v2/related-check-stats": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
		{Name: "a from that is not before its to", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"search": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v1/search-records": routeProbeSearchedWindow(),
			"GET /api/v2/search-results": url.Values{"q": {"project"}}.Encode(),
			"GET /api/v2/search-records": routeProbeSearchedWindow(),
		}
	},
})

func refusalWindowOverADay(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request = refusalWithoutWindow(t, tour, request)
	to := time.Now().UTC()
	request.Query.Set("from", to.Add(-search.SearchRecordsWindowMaxForTest-time.Second).Format(time.RFC3339))
	request.Query.Set("to", to.Format(time.RFC3339))
	return request
}

func refusalWithoutWindow(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	query := url.Values{}
	for name, values := range request.Query {
		if name != "from" && name != "to" {
			query[name] = slices.Clone(values)
		}
	}
	request.Query = query
	return request
}
