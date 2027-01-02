//go:build testhooks

package routes_test

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(routeCacheControls, "routeCacheControls", map[string]string{
	"GET /api/v2/request-keys/{key}/received": "private, no-store",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/me/push-subscriptions": {postCall: noObject},
})

var _ = apitest.AddRows(stepsWithTheirOwnValidator, "stepsWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/events: the events of an issue after a seq": true,
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/events": {
		{Name: "issue with artifact", Change: refusalIssueEvents("artifact", uuid.NewString()), Code: apicode.InvalidInput},
		{Name: "offset with issue", Change: refusalIssueEvents("offset", "1"), Code: apicode.InvalidInput},
		{Name: "after with after_seq", Change: refusalIssueEvents("after", "1", "after_seq", "1"), Code: apicode.InvalidInput},
		{Name: "an after_seq that is no integer of 0 or more", Change: refusalIssueEvents("after_seq", "x1"), Code: apicode.PositionInvalid},
		{Name: "a limit above the page of an issue", Change: refusalIssueEvents("limit", "201"), Code: apicode.InvalidLimit},
		{Name: "ids naming more than 50 events", Change: refusalIssueEvents("ids", eventIDsPastCap()), Code: apicode.CapExceeded},
		{Name: "types naming more than 50 types", Change: refusalIssueEvents("types", strings.Repeat("issue.created,", 50)+"issue.created"), Code: apicode.CapExceeded},
		{Name: "types naming an unknown type", Change: refusalIssueEvents("types", "not.a.type"), Code: apicode.InvalidInput},
		{Name: "types holding an empty item", Change: refusalIssueEvents("types", "issue.created,"), Code: apicode.InvalidInput},
		{Name: "exclude_types naming an unknown type", Change: refusalIssueEvents("exclude_types", "not.a.type"), Code: apicode.InvalidInput},
		{Name: "ids of the whole log naming more than 50 events", Change: refusalQuery("ids", eventIDsPastCap()), Code: apicode.CapExceeded},
		{Name: "the types of the whole log", Change: refusalQuery("types", "issue.created"), Code: apicode.InvalidInput},
		{Name: "an issue that does not exist", Change: refusalQuery("issue", "NOPE-404"), Code: apicode.IssueNotFound},
		{Name: "a document that does not exist", Change: refusalQuery("artifact", uuid.NewString()), Code: apicode.ArtifactNotFound},
	},
})

func refusalIssueEvents(pairs ...string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		request.Query = url.Values{"issue": {tour.Issue(t).Key}}
		for pair := range slices.Chunk(pairs, 2) {
			request.Query.Set(pair[0], pair[1])
		}
		return request
	}
}
