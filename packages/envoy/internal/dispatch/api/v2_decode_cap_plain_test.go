//go:build !race

package api

import (
	"context"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var decodeCapRefusals = map[string][]tourRefusal{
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

// A write of an /api/v2 row into a live document whose history the write would carry past the
// items ygo decodes in one update answers the refusal its row declares (documentPastSizeBoundRefusal).
// Each step of decodeCapRefusals is the first route tour step of its row with a Change that fills
// the document the row writes to the decode cap, and its one answer is held to what the route
// tour's refusals are held to: the code and its listing in the operation's x-refusal-codes and
// responses (holdRefusalAnswer), and no refusal written with a code the row does not declare
// (sendHeld). It runs apart from the route tour, alone and without the race detector, and closes
// each step's room when the step ends.
//
//nolint:paralleltest // each step's document holds about a million CRDT items, in its room and in the write's fork.
func TestAV2WritePastTheDecodeCapAnswersTheRefusalItsRowDeclares(t *testing.T) {
	tour := newRouteTour(t)
	contract := newTourContract(t)
	first := map[string]tourStep{}
	for _, step := range tourSteps() {
		if _, seen := first[step.route()]; !seen {
			first[step.route()] = step
		}
	}
	tour.walkRefusals(t, "decodeCapRefusals", decodeCapRefusals, first, tour.stepRoute, func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest, refusal tourRefusal) {
		contract.holdRefusalAnswer(t, route, sendHeld(t, tour, route, request), refusal.Code)
	})
}

const (
	tourDecodeCapMargin = 256
	tourDecodeCapAsk    = "# Notes\n\n:::ask{#tour-cap}\nWhich way does the tour go?\n:::\n"
)

var tourDecodeCapFiller struct {
	once   sync.Once
	update []byte
}

func decodeCapFiller() []byte {
	tourDecodeCapFiller.once.Do(func() {
		writer := crdt.New(crdt.WithClientID(docstest.CapHistoryClient))
		writer.Transact(func(transaction *crdt.Transaction) {
			fillDecodeCapMap(transaction, "decode-cap-filler", docs.MaxUpdateItems()-tourDecodeCapMargin)
		})
		tourDecodeCapFiller.update = crdt.EncodeStateAsUpdateV1(writer, nil)
	})
	return tourDecodeCapFiller.update
}

func fillDecodeCapMap(transaction *crdt.Transaction, name string, items int) {
	filler := transaction.GetMap(name)
	for entry := range items {
		filler.Set(transaction, strconv.Itoa(entry), true)
	}
}

func (tour *routeTour) atTheDecodeCap(t *testing.T, artifactID string) {
	t.Helper()
	documents := routedDocuments(t, tour.served)
	if err := documents.Evict(t.Context(), artifactID); err != nil {
		t.Fatalf("close the room of %s before its history grows: %v", artifactID, err)
	}
	testcleanup.Add(t, func() {
		if err := documents.Evict(context.Background(), artifactID); err != nil {
			t.Errorf("close the room of %s, its history at the decode cap: %v", artifactID, err)
		}
	})
	topUp := tourDecodeCapMargin - loadStoredDocument(t, tour.database, artifactID).StructCount()
	if topUp < 0 {
		t.Fatalf("document %s holds %d items more than the %d the decode-cap filler leaves it", artifactID, -topUp, tourDecodeCapMargin)
	}
	if topUp > 0 {
		if err := docs.AppendStoredChangeForTest(t.Context(), tour.database, artifactID, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
			fillDecodeCapMap(transaction, "decode-cap-top-up", topUp)
			return nil
		}); err != nil {
			t.Fatalf("top document %s up to the decode-cap filler's margin: %v", artifactID, err)
		}
	}
	if _, err := docs.NewPgVersioned(tour.database).AppendUpdate(t.Context(), artifactID, decodeCapFiller()); err != nil {
		t.Fatalf("fill document %s to the decode cap: %v", artifactID, err)
	}
}

func (tour *routeTour) askBlockAtTheDecodeCap(t *testing.T, issueKey string) string {
	t.Helper()
	document := tour.issueDocument(t, issueKey, "decode-cap.md", tourDecodeCapAsk)
	settleIssue(t, routedDocuments(t, tour.served), issueKey)
	ask := blockAskID(t, tour.handler, issueKey, "tour-cap")
	tour.atTheDecodeCap(t, document.ID)
	return ask
}

func refusalAnswerPastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = tour.askBlockAtTheDecodeCap(t, tour.issue(t).Key)
	return request
}

func refusalDeletePastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	issue := tour.issue(t)
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A comment whose margin record its delete writes.", "anchor": map[string]any{"artifact": issue.Document, "quote": "passage"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the anchored comment: %d %s", created.Code, created.Body.String())
	}
	awaitSettled(t, tour.database, issue.Document)
	tour.atTheDecodeCap(t, issue.Document)
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = decodeBody[model.Comment](t, created).ID
	return request
}

func refusalClosePastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	tour.askBlockAtTheDecodeCap(t, request.Path["key"])
	request.Body = map[string]any{"status": "done"}
	return request
}

func refusalCloseWithChildrenPastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	request = refusalClosePastTheDecodeCap(t, tour, request)
	request.Body = map[string]any{"status": "done", "include_children": true}
	return request
}

func refusalStatusWritePastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	key := request.Path["key"]
	tour.askBlockAtTheDecodeCap(t, key)
	request.Body = map[string]any{
		"status": "done", "expected_sequence": readMarkedIssueState(t, tour.database, key).lastSeq, "write_id": uuid.NewString(),
	}
	return request
}

func refusalOutageEndPastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	_, joined, end := outageJoinThenEnd(t, tour, request)
	tour.askBlockAtTheDecodeCap(t, decodeBody[legionOutageRecord](t, joined).Issue)
	return end
}
