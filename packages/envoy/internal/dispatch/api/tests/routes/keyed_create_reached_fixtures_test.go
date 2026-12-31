//go:build testhooks

package routes_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const createProofOutageEnds = "end-over-"

// These routes store a row only where an earlier request or a browser left work for them.
func reachedCreateProofFixtures() []createProofFixture {
	return slices.Concat(outageEndCreateProofFixtures(), heldTextVersionCreateProofFixtures())
}

// The end of an outage closes its issue, and the close settles the text that the issue's document still owes.
func outageEndCreateProofFixtures() []createProofFixture {
	const route = "POST /api/v2/projects/{key}/legion-outages"
	const canary = "A canary was opened."
	var fixtures []createProofFixture
	for _, end := range []struct {
		variant         string
		asks, bySession bool
		stores          map[string]int
	}{
		{"an-unsettled-question", true, false, map[string]int{"asks": 1, "artifact_versions": 2, "doc_updates": 1}},
		{"an-unsettled-question-of-a-session", true, true, map[string]int{"asks": 1, "ask_followers": 1, "artifact_versions": 1, "doc_updates": 1}},
		{"the-approved-text-typed-again", false, false, map[string]int{"artifact_versions": 1, "artifact_reviews": 1}},
	} {
		var issue apitest.TourIssue
		held := &createProofDocument{}
		end.stores["core_outage_effects"] = 1
		fixtures = append(fixtures, createProofFixture{
			Route: route, Variant: createProofOutageEnds + end.variant, Status: http.StatusOK, Stores: end.stores,
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				tour := createProofLiveTour(t)
				project := tour.Project(t)
				request := testserver.OutageByItsDaemon(t, tour, project, map[string]any{
					"action": "join", "item": 1, "effect": 1, "kind": "step", "subject": project + "-9/a/1/tester/1", "episode": 1, "last_error": "no room",
				})
				issue.Key = apitest.DecodeBody[core.LegionOutageRecordForTest](t,
					apitest.WantStatus(t, "open the outage", tour.Send(t, createProofRoute(t, tour, route), request, ""), http.StatusOK)).Issue
				issue.Document = createProofPrimaryDocument(t, tour, issue.Key)
				if !end.asks {
					*held = createProofDocument{id: issue.Document, key: issue.Key, owner: "issue:" + issue.Key}
					held.Approve(t, tour)
					apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v2/artifacts/"+held.id+"/edits",
						map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": canary}}}, http.StatusOK)
					testserver.AwaitSettled(t, tour.Database, held.id)
				}
				request.Body = map[string]any{"action": "end", "item": 1, "effect": 2}
				return tour, request
			},
			Typed: func(t *testing.T, tour *testserver.RouteTour) {
				if end.asks {
					createProofUnsettledQuestion(t, tour, issue.Document, end.bySession)
					return
				}
				createProofTypes(t, tour, issue.Document, func(tree *pmdoc.Node) error {
					tree.Children = slices.DeleteFunc(tree.Children, func(block *pmdoc.Node) bool {
						return len(block.Children) == 1 && block.Children[0].Text == canary
					})
					return nil
				})
			},
			Change: func(_ *testing.T, request testserver.TourRequest) testserver.TourRequest {
				request.Body = apitest.WithFields(request.Body.(map[string]any), map[string]any{"effect": 3})
				return request
			},
			ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) createProofEventBuilder {
				if end.asks {
					return createProofClosedOverQuestion(t, tour, issue, end.bySession, false)
				}
				number := apitest.LatestVersion(t, tour.Database, held.id).Number + 1
				return createProofEventList(createProofCarriedEvent(held, number, createProofTextRestored),
					createProofEventFields("artifact.version", held.owner, map[string]any{"artifact_id": held.id, "version.number": number, "version.named": false}),
					createProofEventFields("issue.closed", held.owner, map[string]any{"key": issue.Key, "status": "done"}))
			},
		})
	}
	return fixtures
}

func createProofPrimaryDocument(t *testing.T, tour *testserver.RouteTour, issue string) string {
	t.Helper()
	var document string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, issue).Scan(&document); err != nil {
		t.Fatalf("read the primary document of %s: %v", issue, err)
	}
	return document
}

// A browser's text that only the document's room holds is stored by the request that names its version.
func heldTextVersionCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, write := range createProofTextWrites() {
		if !write.kept {
			continue
		}
		held := &createProofDocument{}
		var room *createProofHeldRoom
		fixtures = append(fixtures, createProofFixture{
			Route: write.route, Variant: "names-text-that-only-the-room-holds", Status: write.status,
			Stores: map[string]int{"artifact_versions": 1, "doc_updates": 1},
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				var tour *testserver.RouteTour
				tour, room = createProofHeldRoomTour(t)
				*held = *createProofUploaded(t, tour, write.project)
				testserver.AwaitSettled(t, tour.Database, held.id)
				return tour, testserver.TourRequest{Path: held.Path(), Body: map[string]any{"summary": "The typed text, named."}, As: testserver.TourPerson("alice")}
			},
			Typed: func(t *testing.T, tour *testserver.RouteTour) {
				peer := createProofPeer(t, tour, held.id)
				room.holds.Store(true)
				peer.Edit(t, createProofReplacesText("The service ships behind a flag.", "The service ships behind a canary."))
				testwait.Receive(t, "the room to hand the typed text to its store", room.held)
			},
			ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) createProofEventBuilder {
				return createProofEventList(createProofVersionEvent(createProofCaptureDocument(t, tour, held.id, "", ""), true, "The typed text, named."))
			},
		})
	}
	return fixtures
}
