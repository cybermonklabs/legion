//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestTheTextRoutesReadTheAnswerOfAnAskWhoseRowNamesNoNodeOffItsRow(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	facts.LetRowsDiffer(t, database.Pool)
	const content = "Context\n\n:::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An ask past the store's bound", "Context\n")
	upload := func(name string) model.Artifact {
		t.Helper()
		uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"actor": apitest.SessionActor(), "name": name, "content": content,
		})
		if uploaded.Code != http.StatusCreated {
			t.Fatalf("upload the document %.40s: status=%d body=%.400s", name, uploaded.Code, uploaded.Body.String())
		}
		return apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, uploaded).Artifact
	}
	sourceName := apitest.RandomBlockID(t, graphstore.MaxAddressBytes)
	apitest.StoreDocumentPastTheGraphsBound(t, database, issue.Key, sourceName)
	source := upload(sourceName)
	apitest.AwaitIndexedAskBlock(t, handler, source.ID, "ship", "Ship on Monday?")
	var askID string
	for _, ask := range issueAsks(t, handler, issue.Key) {
		if ask.BlockID != nil && *ask.BlockID == "ship" {
			askID = ask.ID
		}
	}
	var named bool
	if err := database.Pool.QueryRow(context.Background(), `select node_kind is not null from asks where id = $1::uuid`, askID).Scan(&named); err != nil {
		t.Fatalf("read whether the row of ask %q names its node: %v", askID, err)
	}
	if named {
		t.Fatalf("the row of ask %s names its node, so the answer is held on the node and this proves nothing", askID)
	}
	copied := upload("copy.md")
	apitest.AwaitTextShows(t, handler, copied.ID, "a copy of the open ask", apitest.Contains(`#ship state="open" copied_from="`+askID+`"`), nil)

	if answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Yes"}, "text": "Monday it is.",
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	testserver.AwaitSettled(t, database, source.ID, copied.ID)
	answeredAt := asks.AnsweredAtValue(apitest.StoredAskAnswer(t, database, askID).At)

	type servedText struct {
		Markdown string          `json:"markdown"`
		Asks     []model.TextAsk `json:"asks"`
	}
	for _, document := range []struct {
		name, id, copiedFrom, copiedFromDocument string
	}{
		{"the ask's document", source.ID, "", ""},
		{"the copy", copied.ID, askID, "dispatch://" + issue.Key + "/artifact/" + source.Slug},
	} {
		path := "/api/v1/artifacts/" + document.id + "/text"
		response := apitest.TextRead(t, handler, path)
		if response.Code != http.StatusOK {
			t.Fatalf("GET the text of %s: status=%d body=%s", document.name, response.Code, response.Body.String())
		}
		read := apitest.DecodeBody[servedText](t, response)
		var entry model.TextAsk
		if len(read.Asks) == 1 {
			entry = read.Asks[0]
		}
		if len(read.Asks) != 1 || entry.State != "answered" || entry.AnsweredBy != "alice" || entry.AnsweredAt != answeredAt ||
			entry.Selected == nil || !slices.Equal(*entry.Selected, []string{"Yes"}) || entry.Answer == nil || *entry.Answer != "Monday it is." ||
			entry.CopiedFrom != document.copiedFrom || entry.CopiedFromDocument != document.copiedFromDocument {
			t.Errorf("the text of %s answers asks %q, want ship answered by alice at %s, with her selection and words, as the ask's row holds them", document.name, apitest.AskLines(read.Asks), answeredAt)
		}
	}

	served := func(path string) servedText {
		t.Helper()
		response := apitest.TextRead(t, handler, path)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		if !strings.Contains(path, "slug=") {
			return apitest.DecodeBody[servedText](t, response)
		}
		listed := apitest.DecodeBody[struct {
			Items []servedText `json:"items"`
		}](t, response)
		if len(listed.Items) != 1 {
			t.Fatalf("GET %s lists %d documents, want the one its slug names: %s", path, len(listed.Items), response.Body.String())
		}
		return listed.Items[0]
	}
	for _, document := range []struct {
		name     string
		artifact model.Artifact
	}{{"the ask's document", source}, {"the copy", copied}} {
		want := served("/api/v1/artifacts/" + document.artifact.ID + "/text")
		for _, path := range []string{
			"/api/v2/artifacts/" + document.artifact.ID + "?include=text",
			"/api/v2/issues/" + issue.Key + "/artifacts?include=text&slug=" + document.artifact.Slug,
			"/api/v2/projects/" + document.artifact.Project + "/artifacts?include=text&slug=" + document.artifact.Slug,
		} {
			got := served(path)
			if got.Markdown != want.Markdown || apitest.AskLines(got.Asks) != apitest.AskLines(want.Asks) {
				t.Errorf("GET %s of %s answers asks %q and markdown:\n%s\nwant the asks %q and the markdown GET /api/v1/artifacts/{id}/text answers:\n%s",
					path, document.name, apitest.AskLines(got.Asks), got.Markdown, apitest.AskLines(want.Asks), want.Markdown)
			}
		}
	}
}
