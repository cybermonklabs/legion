//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func correctionCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, endpoint := range []struct {
		route   string
		method  string
		pattern string
		owner   string
		replay  func(*testing.T, *store.Store, *httptest.ResponseRecorder, *httptest.ResponseRecorder)
	}{
		{"PATCH /api/v1/comments/{id}", http.MethodPatch, "/comments/{id}", "comment_id", createProofCommentReplay},
		{"PATCH /api/v2/comments/{id}", http.MethodPatch, "/comments/{id}", "comment_id", createProofCommentReplay},
		{"PUT /api/v2/comments/{id}/body", http.MethodPut, "/comments/{id}/body", "comment_id", nil},
		{"PATCH /api/v1/messages/{id}", http.MethodPatch, "/messages/{id}", "message_id", nil},
		{"PATCH /api/v2/messages/{id}", http.MethodPatch, "/messages/{id}", "message_id", nil},
		{"DELETE /api/v2/comments/{id}", http.MethodDelete, "/comments/{id}", "comment_id", nil},
		{"DELETE /api/v2/messages/{id}", http.MethodDelete, "/messages/{id}", "message_id", nil},
	} {
		for _, step := range testserver.ThreadsTourSteps() {
			if step.Method != endpoint.method || step.Pattern != endpoint.pattern {
				continue
			}
			fixtures = append(fixtures, createProofFixture{
				Route:       endpoint.route,
				Variant:     "new-body-correction-history",
				Setup:       step.SetupMethod,
				Status:      step.Status,
				Stores:      map[string]int{"post_body_history": 1},
				ReplayMoves: step.ReplayMoves,
				Replay:      endpoint.replay,
			})
			if endpoint.owner != "comment_id" || endpoint.method == http.MethodDelete {
				continue
			}
			fixtures = append(fixtures, createProofFixture{
				Route:   endpoint.route,
				Variant: "edit-adds-delivery-target",
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					tour, request := step.SetupMethod(t, tour)
					request.Body = map[string]any{"body": "[planner](dispatch://agent/" + apitest.TourRecipient + ") please look."}
					return tour, request
				},
				Status:      http.StatusOK,
				Stores:      map[string]int{"post_body_history": 1, "comment_mentions": 1, "comment_deliveries": 1, "delivery_intents": 1},
				ReplayMoves: []string{"deliveries"},
				Replay:      endpoint.replay,
			})
		}
	}

	fixtures = append(fixtures, createProofFixture{
		Route:   "DELETE /api/v2/comments/{id}",
		Variant: "pending-browser-insert-suggestion-new-document-version",
		Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
			service, ok := testserver.DocumentServiceOf(api.ServerDepsForTest(tour.Served).Docs)
			if !ok {
				t.Fatalf("browser suggestion setup needs a document service, got %T", api.ServerDepsForTest(tour.Served).Docs)
			}
			issue := tour.Issue(t)
			apitest.WriteBrowserMark(t, tour.Database, service, issue.Document, docs.MarkSpec{
				Kind: docs.MarkSuggestion, ID: "m-insert",
				Attrs: apitest.BrowserSuggestionAttrs("m-insert", "user:alice", "insert"),
			}, "A passage ")
			comment := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{
				"body":       "Remove this pending insertion.",
				"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
				"suggestion": map[string]string{"replace_with": ""},
			}, "alice")
			testserver.AwaitSettled(t, tour.Database, issue.Document)
			return tour, testserver.TourRequest{Path: map[string]string{"id": comment.ID}, As: testserver.TourPerson("alice")}
		},
		Status:      http.StatusOK,
		Stores:      map[string]int{"post_body_history": 1, "doc_updates": 2, "artifact_versions": 1},
		ReplayMoves: []string{"anchor.orphaned"},
		Replay:      createProofOrphanedReplay,
	})

	for _, route := range []string{"PATCH /api/v1/asks/{id}", "PATCH /api/v2/asks/{id}"} {
		fixtures = append(fixtures, createProofFixture{
			Route:   route,
			Variant: "block-backed-reword-new-document-version",
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				id := tour.QuestionBlock(t, tour.Issue(t))
				return tour, testserver.TourRequest{
					Path: map[string]string{"id": id},
					Body: map[string]any{"question": "Which way does the block go now?"},
					As:   testserver.TourPerson("alice"),
				}
			},
			Status: http.StatusOK,
			Stores: map[string]int{"doc_updates": 1, "artifact_versions": 1},
		})
	}
	return fixtures
}
