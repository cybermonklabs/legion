//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAcceptRemovesNoElementThatTheSuggestionsQuoteSkips(t *testing.T) {
	t.Parallel()
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "PUT /api/v2/comments/{id}/state")
	const notes = "\n\nThe note[^n].\n\n[^n]: A note.\n"
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			handler, _, _ := testserver.PreconditionTestHandler(t)
			decide := func(commentID, state string) *httptest.ResponseRecorder {
				t.Helper()
				if version == "/api/v1" {
					action := map[string]string{"accepted": "accept", "rejected": "reject"}[state]
					return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+commentID+"/"+action, map[string]any{}, "alice")
				}
				response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/comments/"+commentID+"/state", map[string]any{"state": state}, "alice")
				contract.Hold(t, route, response)
				return response
			}
			documents := 0
			suggest := func(line, replaceWith string) (artifactID, commentID string) {
				t.Helper()
				documents++
				issue := apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("SKIP%d", documents), "A suggestion over a line", line+notes)
				created := apitest.WantStatus(t, "create the suggestion", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": "alpha beta"},
					"suggestion": map[string]string{"replace_with": replaceWith}, "actor": apitest.SessionActor(),
				}), http.StatusCreated)
				return issue.PrimaryArtifactID, apitest.DecodeBody[model.Comment](t, created).ID
			}
			accepted := func(name, line, replaceWith, want string) {
				t.Helper()
				artifactID, commentID := suggest(line, replaceWith)
				response := decide(commentID, "accepted")
				if got := testserver.DocumentMarkdown(t, handler, artifactID); response.Code != http.StatusOK || got != want+notes {
					t.Errorf("%s: status=%d body=%s, document %q, want %q", name, response.Code, response.Body.String(), got, want+notes)
				}
			}
			for _, element := range []string{"![Chart](https://a.example/chart.png)", "[^n]", "<br>"} {
				line := "We ship alpha " + element + " beta today."
				for name, replaceWith := range map[string]string{"replaces": "gamma", "deletes": ""} {
					artifactID, commentID := suggest(line, replaceWith)
					response := decide(commentID, "accepted")
					refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
					if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_OP" {
						t.Errorf("an accept that %s the text around %s: status=%d body=%s, want 400 INVALID_OP", name, element, response.Code, response.Body.String())
						continue
					}
					for _, want := range []string{strconv.Quote(element), "reject the suggestion, or reply asking for one that keeps it"} {
						if !strings.Contains(refusal.Error, want) {
							t.Errorf("an accept that %s the text around %s says %q, want %q in it", name, element, refusal.Error, want)
						}
					}
					comment := apitest.DecodeBody[struct{ Comment model.Comment }](t, apitest.WantStatus(t, "read the suggestion",
						apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+commentID, nil, "alice"), http.StatusOK)).Comment
					if comment.Resolved || comment.Suggestion == nil || comment.Suggestion.Accepted != nil {
						t.Errorf("after the refusal the suggestion that %s the text around %s is no longer open: %+v", name, element, comment)
					}
					if rejected := decide(commentID, "rejected"); rejected.Code != http.StatusOK {
						t.Errorf("a reject after the refusal: status=%d body=%s", rejected.Code, rejected.Body.String())
					}
					if got := testserver.DocumentMarkdown(t, handler, artifactID); got != line+notes {
						t.Errorf("after the refusal the document reads %q, want %q", got, line+notes)
					}
				}
				accepted("an accept whose replacement keeps "+element, line, "gamma "+element+" delta", "We ship gamma "+element+" delta today.")
			}
			accepted("an accept over text alone", "We ship alpha beta today.", "gamma", "We ship gamma today.")
		})
	}
}
