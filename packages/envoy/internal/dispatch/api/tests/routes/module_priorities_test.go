//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"POST /api/v2/priorities": {
		{Name: "a blank title", Change: refusalBody("title", "  "), Code: apicode.PriorityInput},
	},
	"GET /api/v2/priorities/{id}/acts": {
		{Name: "a page_token that does not decode", Change: refusalQuery("page_token", "not-a-valid-page-token"), Code: apicode.PageTokenInvalid},
		{Name: "a page_token of the other direction", Change: refusalActsPage("sort", "-at"), Code: apicode.PageTokenFilters},
		{Name: "an offset beside a page_token", Change: refusalActsPage("offset", "0"), Code: apicode.PageTokenOffset},
	},
	"PATCH /api/v2/priorities/{id}": {
		{Name: "an expected title the priority no longer stores", Change: refusalBody("expected", map[string]any{"title": "A title the tour never wrote"}), Code: apicode.PriorityChanged},
		{Name: "an expected description beside no description written", Change: refusalBody("expected", map[string]any{"description": "A description the tour never wrote"}), Code: apicode.PriorityInput},
	},
})

func refusalActsPage(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		first := request
		first.Query = apitest.WithQueryValue(first.Query, "limit", "1")
		answer := tour.Send(t, tour.RequireMounted(t, http.MethodGet, "/priorities/{id}/acts"), first, "")
		next := apitest.DecodeBody[struct {
			Next string `json:"next"`
		}](t, apitest.WantStatus(t, "the first page of one act", answer, http.StatusOK)).Next
		page, err := url.Parse(next)
		if err != nil || !page.Query().Has("page_token") {
			t.Fatalf("the next of the first page is %q, %v, want the address of a page", next, err)
		}
		request.Query = page.Query()
		request.Query.Set(name, value)
		return request
	}
}

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/priorities": {postCall: noObject},
})
