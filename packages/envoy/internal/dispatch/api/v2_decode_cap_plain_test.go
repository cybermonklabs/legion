//go:build !race

package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var decodeCapRefusals = map[string][]tourRefusal{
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

// A write of an /api/v2 row into a live document whose history the write would carry past the
// items ygo decodes in one update answers the refusal its row declares (documentPastSizeBoundRefusal).
// Each step of decodeCapRefusals is the first route tour step of its row with a Change that fills
// the document the row writes to the decode cap, and its one answer is held to what the route
// tour's refusals are held to: the code and its listing in the operation's x-refusal-codes and
// responses (holdRefusalAnswer), and no refusal written with a code the row does not declare
// (sendHeld). It runs apart from the route tour, alone and without the race detector, and closes
// each step's room when the step ends. An edit's step holds its document's room open in a
// browser's socket: with no room open, an edit past the decode cap rebuilds the document's history
// and is answered 200.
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
			fillDecodeCap(transaction, "decode-cap-filler", docs.MaxUpdateItems()-tourDecodeCapMargin)
		})
		tourDecodeCapFiller.update = crdt.EncodeStateAsUpdateV1(writer, nil)
	})
	return tourDecodeCapFiller.update
}

func fillDecodeCap(transaction *crdt.Transaction, name string, items int) {
	filler := transaction.GetArray(name)
	for range items {
		filler.Insert(transaction, 0, []any{true})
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
			fillDecodeCap(transaction, "decode-cap-top-up", topUp)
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

func (tour *routeTour) holdRoomOpen(t *testing.T, artifactID string) {
	t.Helper()
	documents := routedDocuments(t, tour.served)
	sockets := &servedSockets{finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.serve(func(w http.ResponseWriter, r *http.Request) {
		documents.ServeHTTP(w, r.WithContext(docs.WithSocketCaller(r.Context(), docs.PersonCaller("alice"))))
	}))
	testcleanup.Add(t, server.Close)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	socket, response, err := dialLive(t, gws.DefaultDialer, url, http.Header{socketHeader: {artifactID}})
	if err != nil {
		t.Fatalf("open the room of %s: response=%v error=%v", artifactID, response, err)
	}
	testcleanup.Add(t, func() {
		if err := socket.Close(); err != nil {
			t.Errorf("close the socket to the room of %s: %v", artifactID, err)
		}
		testwait.Receive(t, "the document server to let go of the closed socket", sockets.done(artifactID))
	})
}

func refusalEditPastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	tour.atTheDecodeCap(t, request.Path["id"])
	tour.holdRoomOpen(t, request.Path["id"])
	return request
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
