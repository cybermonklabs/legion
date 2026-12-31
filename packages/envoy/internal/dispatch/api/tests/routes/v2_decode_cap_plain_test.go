//go:build !race && testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var decodeCapRefusals = map[string][]testserver.TourRefusal{
	"POST /api/v2/artifacts/{id}/edits": {
		{Name: "an edit of a document at the decode cap whose room a browser holds open", Change: refusalEditPastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"DELETE /api/v2/comments/{id}": {
		{Name: "a comment anchored in a document at the decode cap", Change: refusalDeletePastTheDecodeCap, Code: apicode.CapExceededTooLarge},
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
