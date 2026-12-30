//go:build !race && testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var decodeCapRefusals = map[string][]testserver.TourRefusal{
	"POST /api/v2/artifacts/{id}/edits": {
		{Name: "an edit of a document at the decode cap whose room a browser holds open", Change: refusalEditPastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"PUT /api/v2/asks/{id}/state": {
		{Name: "an answer of a block ask whose document is at the decode cap", Change: refusalAnswerPastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"DELETE /api/v2/comments/{id}": {
		{Name: "a comment anchored in a document at the decode cap", Change: refusalDeletePastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"PATCH /api/v2/issues/{key}": {
		{Name: "a close that withdraws a block ask whose document is at the decode cap", Change: refusalClosePastTheDecodeCap, Code: apicode.CapExceededTooLarge},
		{Name: "a close with its children that withdraws a block ask whose document is at the decode cap", Change: refusalCloseWithChildrenPastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"POST /api/v2/issues/{key}/status-writes": {
		{Name: "a close that withdraws a block ask whose document is at the decode cap", Change: refusalStatusWritePastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"POST /api/v2/projects/{key}/legion-outages": {
		{Name: "an end whose close withdraws a block ask whose document is at the decode cap", Change: refusalOutageEndPastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
}

const decodeCapGroups = 2

//nolint:paralleltest // its rows run in decodeCapGroups groups beside each other, and each row's document holds about a million CRDT items, in its room and in the write's fork.
func TestAV2WritePastTheDecodeCapAnswersTheRefusalItsRowDeclares(t *testing.T) {
	contract := testserver.NewTourContract(t)
	first := map[string]testserver.TourStep{}
	for _, step := range testserver.TourSteps() {
		if _, seen := first[step.Route()]; !seen {
			first[step.Route()] = step
		}
	}
	for group := range decodeCapGroups {
		t.Run(fmt.Sprintf("group %d of %d", group+1, decodeCapGroups), func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			tour.WalkRefusals(t, "decodeCapRefusals", refusalGroup(decodeCapRefusals, group, decodeCapGroups), first, tour.StepRoute, func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest, refusal testserver.TourRefusal) {
				contract.HoldRefusalAnswer(t, route, sendHeld(t, tour, route, request), refusal.Code)
			})
		})
	}
}

func refusalEditPastTheDecodeCap(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	tour.AtTheDecodeCap(t, request.Path["id"])
	tour.HoldRoomOpen(t, request.Path["id"])
	return request
}

func refusalAnswerPastTheDecodeCap(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = tour.AskBlockAtTheDecodeCap(t, tour.Issue(t).Key)
	return request
}

func refusalOutageEndPastTheDecodeCap(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	_, joined, end := outageJoinThenEnd(t, tour, request)
	tour.AskBlockAtTheDecodeCap(t, apitest.DecodeBody[core.LegionOutageRecord](t, joined).Issue)
	return end
}

func refusalDeletePastTheDecodeCap(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	issue := tour.Issue(t)
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A comment whose margin record its delete writes.", "anchor": map[string]any{"artifact": issue.Document, "quote": "passage"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the anchored comment: %d %s", created.Code, created.Body.String())
	}
	testserver.AwaitSettled(t, tour.Database, issue.Document)
	tour.AtTheDecodeCap(t, issue.Document)
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = apitest.DecodeBody[model.Comment](t, created).ID
	return request
}

func refusalClosePastTheDecodeCap(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	tour.AskBlockAtTheDecodeCap(t, request.Path["key"])
	request.Body = map[string]any{"status": "done"}
	return request
}

func refusalCloseWithChildrenPastTheDecodeCap(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	request = refusalClosePastTheDecodeCap(t, tour, request)
	request.Body = map[string]any{"status": "done", "include_children": true}
	return request
}

func refusalStatusWritePastTheDecodeCap(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	key := request.Path["key"]
	tour.AskBlockAtTheDecodeCap(t, key)
	request.Body = map[string]any{
		"status": "done", "expected_sequence": apitest.ReadMarkedIssueState(t, tour.Database, key).LastSeq, "write_id": uuid.NewString(),
	}
	return request
}
