//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// An ask's question and its options' labels and descriptions share one bound, held wherever the
// ask is written: on create, on an edit that sends options alone and is measured against the
// question the row already holds, and in a document's ask block, where the refusal comes
// back as the one every unreadable ask block gets. They are bounded together because an
// ask.answered event carries them all at once.
func TestAnAsksWordingIsBoundedWhereverItIsWritten(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ASKB", "Ask wording bounds", "A spec")

	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": strings.Repeat("a", 1000),
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("a 1,000-unit question with options: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[struct {
		ID       string `json:"id"`
		Question string `json:"question"`
	}](t, created)

	room := contracts.DispatchEventBodyMax + 1 - text.Units16(ask.Question)
	edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, map[string]any{
		"options": []map[string]string{{"label": "Ship", "description": strings.Repeat("c", room-len("Ship"))}},
		"actor":   apitest.SessionActor(),
	})
	testserver.AssertCapExceeded(t, "an edit sending options alone", edited, "question and options",
		contracts.DispatchEventBodyMax+1, contracts.DispatchEventBodyMax, "")

	block := ":::ask{#big urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
		strings.Repeat("q", contracts.DispatchEventBodyMax) + "\n\n- Ship: Release it\n:::\n"
	refused := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": block}},
	})
	body := refused.Body.String()
	if refused.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_ASK_BLOCK"`) ||
		!strings.Contains(body, `ask block \"big\" is 14 characters over the 32000-character limit on its question and options (32014/32000)`) {
		t.Fatalf("an ask block past the bound: status=%d body=%.400s", refused.Code, body)
	}
	text := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice"))
	if strings.Contains(text.Markdown, "#big") {
		t.Fatalf("the document holds the refused ask block: %.200s", text.Markdown)
	}
}

// An answer's text, a resolution's reason and a review's reason each ride an event whole, so
// each takes contracts.DispatchEventBodyMax on its own and is refused naming its own field. A
// review's reason is held before the open approval request is looked for, so the refusal is the
// same whether one is open or not, and nothing is written either way.
func TestAnAnswerAResolutionAndAReviewAreBoundedByTheirField(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "EVT", "Event bounds", "A spec")
	over := strings.Repeat("a", contracts.DispatchEventBodyMax+1)
	openAsk := func(question string) string {
		created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
			"question": question, "actor": apitest.SessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("open %q: status=%d body=%s", question, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, created).ID
	}

	answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+openAsk("Answer?")+"/state", map[string]any{
		"state": "answered", "text": over, "expected_edited_at": nil,
	}, "alice")
	testserver.AssertCapExceeded(t, "an answer's text", answered, "text",
		contracts.DispatchEventBodyMax+1, contracts.DispatchEventBodyMax, "")

	resolved := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+openAsk("Resolve?")+"/state", map[string]any{
		"state": "resolved", "reason": over, "actor": apitest.SessionActor(),
	})
	testserver.AssertCapExceeded(t, "a resolution's reason", resolved, "reason",
		contracts.DispatchEventBodyMax+1, contracts.DispatchEventBodyMax, "")

	review := func(step string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]any{
			"state": "changes_requested", "reason": over,
		}, "alice")
		testserver.AssertCapExceeded(t, step, response, "reason",
			contracts.DispatchEventBodyMax+1, contracts.DispatchEventBodyMax, "")
	}
	review("a review's reason with no approval request open")
	if requested := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor()}); requested.Code != http.StatusCreated {
		t.Fatalf("open an approval request: status=%d body=%s", requested.Code, requested.Body.String())
	}
	review("a review's reason with an approval request open")
	if reviews := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews", nil, "alice"); strings.TrimSpace(reviews.Body.String()) != "[]" {
		t.Fatalf("reviews after the refusals = %s, want none written", reviews.Body.String())
	}
}
