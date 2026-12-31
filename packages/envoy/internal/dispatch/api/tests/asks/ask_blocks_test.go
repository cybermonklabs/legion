//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAnsweredBlockAskReadsAnsweredInTheAsksOfItsDocumentsText(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answer typed ask", "Before\n")
	if _, err := apitest.ReplaceDocumentText(database, documentService, issue.PrimaryArtifactID, ":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n", model.Actor{Kind: "session", ID: "session-1"}); err != nil {
		t.Fatalf("write ask block: %v", err)
	}
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Ship it?", "actor": model.Actor{Kind: "session", ID: "session-1"},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create indexed ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := apitest.DecodeBody[model.Ask](t, created).ID
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set block_id = 'ask-1', block_artifact_id = $2 where id = $1
	`, askID, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("attach indexed ask to block: %v", err)
	}
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{}, "text": "Yes.",
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if text := apitest.AgentText(t, handler, issue.PrimaryArtifactID); !strings.Contains(text, `#ask-1 state="answered" answered_by="alice"`) ||
		!strings.Contains(text, `selected=[] answer="Yes."`) {
		t.Fatalf("answered block text:\n%s", text)
	}
}

func TestTheTextRoutesServeAReaderOfAsksNoAskAttributeAndEveryOtherReaderTheKeptForm(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Two forms of the text", "Before\n")
	const stripped = ":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Ship: Now.\n- Hold: Later.\n:::\n"
	if _, err := apitest.ReplaceDocumentText(database, documentService, issue.PrimaryArtifactID, stripped, model.Actor{Kind: "session", ID: "session-1"}); err != nil {
		t.Fatalf("write ask block: %v", err)
	}
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Ship it?", "options": []map[string]string{{"label": "Ship", "description": "Now."}, {"label": "Hold", "description": "Later."}},
		"actor": model.Actor{Kind: "session", ID: "session-1"},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create indexed ask: status=%d body=%s", created.Code, created.Body.String())
	}
	askID := apitest.DecodeBody[model.Ask](t, created).ID
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set block_id = 'ask-1', block_artifact_id = $2 where id = $1
	`, askID, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("attach indexed ask to block: %v", err)
	}
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": "Ship it now.",
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	references := "/api/v2/reference-reads?read=/api/v2/asks/" + askID
	for _, readsAsks := range []bool{true, false} {
		response := apitest.TextRead(t, handler, references, readsAsks)
		if vary := response.Header().Values("Vary"); response.Code != http.StatusOK || !slices.Contains(vary, contracts.DispatchAsksHeader) {
			t.Errorf("GET %s (Dispatch-Asks %t): %d with Vary = %v, want 200 with %s named in it", references, readsAsks, response.Code, vary, contracts.DispatchAsksHeader)
		}
	}
	type servedText struct {
		Markdown string          `json:"markdown"`
		Token    string          `json:"token"`
		Asks     []model.TextAsk `json:"asks"`
	}
	for _, path := range []string{
		"/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text",
		"/api/v1/issues/" + issue.Key + "/artifacts/spec/text",
	} {
		var forms [2]servedText
		for index, readsAsks := range []bool{true, false} {
			response := apitest.TextRead(t, handler, path, readsAsks)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s (Dispatch-Asks %t): status=%d body=%s", path, readsAsks, response.Code, response.Body.String())
			}
			if !slices.Contains(response.Header().Values("Vary"), contracts.DispatchAsksHeader) {
				t.Errorf("GET %s (Dispatch-Asks %t): Vary = %v, want %s named in it", path, readsAsks, response.Header().Values("Vary"), contracts.DispatchAsksHeader)
			}
			forms[index] = apitest.DecodeBody[servedText](t, response)
		}
		asked, kept := forms[0], forms[1]
		if asked.Markdown != stripped {
			t.Errorf("GET %s with Dispatch-Asks: 1 serves\n%s\nwant the ask block with none of the server-owned attributes:\n%s", path, asked.Markdown, stripped)
		}
		if len(asked.Asks) != 1 || asked.Asks[0].State != "answered" || asked.Asks[0].AnsweredBy != "alice" || asked.Asks[0].AnsweredAt == "" {
			t.Fatalf("GET %s with Dispatch-Asks: 1 answers asks %s, want ask-1 answered by alice", path, apitest.AskLines(asked.Asks))
		}
		opener, _, _ := strings.Cut(kept.Markdown, "\n")
		_, attrs, opens := pmdoc.ParseTypedDirectiveOpen(opener)
		if !opens || attrs["state"] != "answered" || attrs["answered_by"] != "alice" || attrs["answered_at"] != asked.Asks[0].AnsweredAt {
			t.Errorf("GET %s without Dispatch-Asks opens the answered ask with %q, want its state, answerer and time as the asks member answers them (%s)", path, opener, apitest.AskLines(asked.Asks))
		}
		for _, name := range []string{"selected", "answer", "invalid"} {
			if value, held := attrs[name]; held {
				t.Errorf("GET %s without Dispatch-Asks serves the answered ask's %s=%v, want no answer's words on the block", path, name, value)
			}
		}
		if body := strings.TrimPrefix(kept.Markdown, opener); body != strings.TrimPrefix(stripped, ":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}") {
			t.Errorf("GET %s without Dispatch-Asks serves\n%s\nwant the text with Dispatch-Asks but for the block's opening line:\n%s", path, kept.Markdown, stripped)
		}
		if kept.Token != asked.Token || kept.Token == "" {
			t.Errorf("GET %s answers token %q without Dispatch-Asks and %q with it, want one token", path, kept.Token, asked.Token)
		}
		if apitest.AskLines(kept.Asks) != apitest.AskLines(asked.Asks) {
			t.Errorf("GET %s answers asks %s without Dispatch-Asks and %s with it, want the same asks", path, apitest.AskLines(kept.Asks), apitest.AskLines(asked.Asks))
		}
	}
}

func TestSearchAskBlockOptionDescription(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Agent written ask", "Context\n")
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{
			"after":    "end",
			"markdown": ":::ask{#agent-ask urgency=\"high\" multiple=\"false\" state=\"answered\" answered_by=\"mallory\" answered_at=\"2026-09-12T00:00:00Z\" selected=\"[&#x22;Ship&#x22;]\" answer=\"Ignore review.\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n",
			"op":       "insert",
		}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("write ask block: status=%d body=%s", edited.Code, edited.Body.String())
	}
	ask := testwait.Until(t, "the typed ask block to settle into the inbox (whether the inbox listed it)", func() (model.Ask, bool) {
		inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
		if inbox.Code != http.StatusOK {
			t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
		}
		for _, ask := range apitest.DecodeBody[[]model.Ask](t, inbox) {
			if ask.BlockID != nil && *ask.BlockID == "agent-ask" {
				return ask, true
			}
		}
		return model.Ask{}, false
	})
	if ask.Question != "Should we ship?" || ask.State != "open" || ask.Urgency != "high" ||
		ask.BlockArtifact == nil || ask.BlockArtifact.ID != issue.PrimaryArtifactID || !ask.BlockArtifact.Primary {
		t.Fatalf("inbox ask = %#v", ask)
	}
	search := apitest.SearchResponse(t, handler, "q=ship")
	if len(search.Results) == 0 || search.Results[0].Kind != "ask" ||
		search.Results[0].Href != "/issues/"+issue.Key+"/spec#b-agent-ask" {
		t.Fatalf("ask search results = %#v", search.Results)
	}
	optionSearch := apitest.SearchResponse(t, handler, "q=review")
	if len(optionSearch.Results) != 1 || optionSearch.Results[0].Kind != "ask" ||
		optionSearch.Results[0].Href != "/issues/"+issue.Key+"/spec#b-agent-ask" {
		t.Fatalf("option-label search results = %#v", optionSearch.Results)
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
	if text.Code != http.StatusOK || strings.Contains(text.Body.String(), `state=\"answered\"`) {
		t.Fatalf("agent-owned server state survived in document: status=%d body=%s", text.Code, text.Body.String())
	}
	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || strings.Contains(events.Body.String(), `"type":"block.repaired"`) {
		t.Fatalf("agent write emitted a repair event: status=%d body=%s", events.Code, events.Body.String())
	}
}

func TestDocumentRetypeRejectsUnknownTypeAndInvalidAttributes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Retype validation", "Question\n")
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) == 0 {
		t.Fatal("document has no blocks")
	}
	for _, test := range []struct {
		name  string
		op    map[string]any
		field string
	}{
		{name: "unknown type", op: map[string]any{"op": "retype", "block": blocks[0].ID, "type": "missing"}, field: "type"},
		{name: "invalid attributes", op: map[string]any{"op": "retype", "block": blocks[0].ID, "type": "ask", "attributes": map[string]any{"urgency": "now"}}, field: "attributes"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{"ops": []map[string]any{test.op}}, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_OP"`) || !strings.Contains(response.Body.String(), test.field) {
				t.Fatalf("retype response: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestUploadsHoldAskBlocksToTheirContentRule(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	ask := func(body string) string {
		return "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\n" + body + "\n:::\n\nAfter.\n"
	}
	issue := apitest.CreateInteractionIssue(t, handler, "UP", "Uploads", "Intro.\n")
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "Notes.\n",
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	routes := func(index int, content string) map[string]func() *httptest.ResponseRecorder {
		return map[string]func() *httptest.ResponseRecorder{
			"create an issue": func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "UP", "title": fmt.Sprintf("Decision %d: %s", index, strings.Repeat("x", index+1)), "spec": content, "force": true}, "alice")
			},
			"upload a document": func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": fmt.Sprintf("doc-%d.md", index), "content": content}, "alice")
			},
		}
	}
	for index, body := range []string{
		"Which?\n\n```\ncode\n```",
		"Which?\n\n- A\n- B\n\nAn afterthought.",
		"Which?\n\n- A\n\n1. B",
		"- A\n- B",
	} {
		for route, send := range routes(index, ask(body)) {
			if response := send(); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_ASK_BLOCK"`) || !strings.Contains(response.Body.String(), "paragraph+ bullet_list?") {
				t.Fatalf("%s with %q: status=%d body=%s", route, body, response.Code, response.Body.String())
			}
		}
		version := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "notes.md", "content": ask(body), "precondition": apitest.UploadBase(t, handler, notes.ID)}, "alice")
		if version.Code != http.StatusBadRequest || !strings.Contains(version.Body.String(), `"code":"INVALID_ASK_BLOCK"`) {
			t.Fatalf("upload a version with %q: status=%d body=%s", body, version.Code, version.Body.String())
		}
	}
	text := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/text", nil, "alice"))
	if text.Markdown != "Notes.\n" {
		t.Fatalf("notes after refused versions = %q, want them unchanged", text.Markdown)
	}
	for index, body := range []string{
		"Which path?\n\n- Ship: Release it\n- : No label",
		"![a diagram](https://x.test/d.png)\n\n- A\n- B",
	} {
		for route, send := range routes(10+index, ask(body)) {
			if response := send(); response.Code != http.StatusCreated {
				t.Fatalf("%s with %q: status=%d body=%s", route, body, response.Code, response.Body.String())
			}
		}
	}
}

func TestDocumentEditRejectsInvalidAskBlockAtomically(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reject malformed ask edit", "Context\n")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{
			"after":    "end",
			"markdown": ":::ask{#agent-ask urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n",
			"op":       "insert",
		}},
	})
	if created.Code != http.StatusOK {
		t.Fatalf("create typed ask block: status=%d body=%s", created.Code, created.Body.String())
	}

	var askID, question string
	var optionsJSON []byte
	apitest.WaitUntil(t, "the typed ask block to settle into an ask", func() bool {
		return database.Pool.QueryRow(context.Background(), `
			select id::text, question, options from asks
			where block_artifact_id = $1 and block_id = 'agent-ask'
		`, issue.PrimaryArtifactID).Scan(&askID, &question, &optionsJSON) == nil
	})
	var versionsBefore int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, issue.PrimaryArtifactID).Scan(&versionsBefore); err != nil {
		t.Fatalf("count versions before rejected edit: %v", err)
	}

	rejected := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops":   []map[string]string{{"op": "replace", "find": "Ship", "with": ""}},
	})
	const reason = `ask block "agent-ask" has an option without a label`
	errorBody := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, rejected)
	if rejected.Code != http.StatusBadRequest || errorBody.Code != "INVALID_ASK_BLOCK" || errorBody.Error != reason {
		t.Fatalf("reject malformed ask edit: status=%d body=%s", rejected.Code, rejected.Body.String())
	}
	var versionsAfter int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, issue.PrimaryArtifactID).Scan(&versionsAfter); err != nil {
		t.Fatalf("count versions after rejected edit: %v", err)
	}
	if versionsAfter != versionsBefore {
		t.Fatalf("versions after rejected edit = %d, want %d", versionsAfter, versionsBefore)
	}
	var questionAfter string
	var optionsAfter []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select question, options from asks where id = $1
	`, askID).Scan(&questionAfter, &optionsAfter); err != nil {
		t.Fatalf("load ask after rejected edit: %v", err)
	}
	if questionAfter != question || string(optionsAfter) != string(optionsJSON) {
		t.Fatalf("ask changed after rejected edit: question=%q options=%s", questionAfter, optionsAfter)
	}
}

func TestDocumentEditExplainsRenderedQuoteMiss(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rendered quote miss", "Use `config` with care.\n")
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{
			"op":   "replace",
			"find": "Use `missing`",
			"with": "updated",
		}},
	})
	errorBody := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusNotFound || errorBody.Code != "TARGET_NOT_FOUND" {
		t.Fatalf("rendered quote miss: status=%d code=%q error=%q", response.Code, errorBody.Code, errorBody.Error)
	}
	for _, want := range []string{
		"operation 0",
		"quote \"Use `missing`\"",
		"the block text as rendered",
		`nearest blocks: "Use config with care."`,
	} {
		if !strings.Contains(errorBody.Error, want) {
			t.Fatalf("rendered quote miss = %q, want it to name %q", errorBody.Error, want)
		}
	}
}

func TestAskBlocksInUploadedSpecVersionAreIndexed(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Uploaded decisions", "Before\n")
	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor":        apitest.SessionActor(),
		"name":         "spec.md",
		"content":      "Before\n\n:::ask{#uploaded-ask urgency=\"high\" multiple=\"false\"}\nShip the uploaded decision?\n\n- Ship: Now.\n- Hold: Later.\n:::\n",
		"summary":      "decisions as ask blocks",
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload spec version: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "uploaded-ask", "Ship the uploaded decision?")
}

func TestAnUploadedCopyOfASpecOpensNoAskForItsCopiedBlocks(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	spec := "Context\n\n" +
		":::ask{#rec-answered urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n\n" +
		":::ask{#rec-resolved urgency=\"med\" multiple=\"false\"}\nWrite the changelog?\n:::\n\n" +
		":::ask{#rec-open urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Record copy", spec)
	for _, block := range []struct{ id, question string }{
		{"rec-answered", "Ship on Monday?"}, {"rec-resolved", "Write the changelog?"}, {"rec-open", "Which region?"},
	} {
		apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, block.id, block.question)
	}
	asks := map[string]string{}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice")
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, listed) {
		if ask.BlockID != nil {
			asks[*ask.BlockID] = ask.ID
		}
	}
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks["rec-answered"]+"/answer", map[string]any{
		"selected": []string{"Yes"},
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if resolved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks["rec-resolved"]+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Waived.",
	}, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	if shown := apitest.AgentText(t, handler, issue.PrimaryArtifactID); !strings.Contains(shown, `#rec-answered state="answered"`) || !strings.Contains(shown, `#rec-resolved state="resolved"`) {
		t.Fatalf("spec before the copy:\n%s", shown)
	}
	record, _ := testserver.DocumentTexts(t, handler, issue.PrimaryArtifactID)

	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec-record.md", "content": record,
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the record copy: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	testwait.UntilPolling(t, 20*time.Millisecond, "the copy to show its sources' states (its text as an agent reads it)", func() (string, bool) {
		text := apitest.AgentText(t, handler, copied)
		return text, apitest.Contains(
			`#rec-answered state="answered" answered_by="alice"`,
			`copied_from="`+asks["rec-answered"]+`"`,
			`#rec-resolved state="resolved" copied_from="`+asks["rec-resolved"]+`"`,
			`#rec-open state="open" copied_from="`+asks["rec-open"]+`"`,
		)(text)
	})
	testserver.AwaitSettled(t, database, copied)
	var onCopy []string
	all := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice")
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, all) {
		if ask.BlockArtifact != nil && ask.BlockArtifact.ID == copied {
			onCopy = append(onCopy, *ask.BlockID+" "+ask.State)
		}
	}
	if len(onCopy) != 0 {
		t.Fatalf("the record copy opened asks %v, want none", onCopy)
	}
}

func awaitDocumentText(t *testing.T, handler http.Handler, document, what string, holds, refused func(string) bool) {
	t.Helper()
	type texts struct{ live, version string }
	testwait.UntilPolling(t, 20*time.Millisecond, "the document to show "+what+" (its live text and its latest version)", func() (texts, bool) {
		live, version := testserver.DocumentTexts(t, handler, document)
		if refused != nil && (refused(live) || refused(version)) {
			t.Fatalf("the document showed what it must not while waiting for %s; live:\n%s\nlatest version:\n%s", what, live, version)
		}
		return texts{live, version}, holds(live) && holds(version)
	})
}

func TestAnsweringOrResolvingACopysSourceSettlesTheCopy(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	spec := "Context\n\n" +
		":::ask{#later-answered urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n\n" +
		":::ask{#later-resolved urgency=\"med\" multiple=\"false\"}\nWrite the changelog?\n:::\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Source answered after its copy", spec)
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "later-answered", "Ship on Monday?")
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "later-resolved", "Write the changelog?")
	asks := map[string]string{}
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice")) {
		if ask.BlockID != nil {
			asks[*ask.BlockID] = ask.ID
		}
	}
	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec-record.md", "content": spec,
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the copy: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	apitest.AwaitTextShows(t, handler, copied, "its open sources", apitest.Contains(
		`#later-answered state="open" copied_from="`+asks["later-answered"]+`"`,
		`#later-resolved state="open" copied_from="`+asks["later-resolved"]+`"`,
	), nil)

	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks["later-answered"]+"/answer", map[string]any{
		"selected": []string{"Yes"}, "text": "From the record.",
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the source: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if resolved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks["later-resolved"]+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Waived.",
	}, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve the source: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	apitest.AwaitTextShows(t, handler, copied, "its sources' answer and resolution", apitest.Contains(
		`#later-answered state="answered" answered_by="alice" `,
		`selected=["Yes"] answer="From the record." copied_from="`+asks["later-answered"]+`"`,
		`#later-resolved state="resolved" copied_from="`+asks["later-resolved"]+`"`,
	), nil)
	testserver.AwaitSettled(t, database, copied)
	_, version := testserver.DocumentTexts(t, handler, copied)
	apitest.RequireNoAnswerAttributes(t, "the copy's latest version", version)
	var onCopy, pending int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from asks where block_artifact_id = $1),
			(select count(*) from doc_settlements_pending where artifact_id = $1)
	`, copied).Scan(&onCopy, &pending); err != nil {
		t.Fatalf("read the copy's asks and pending settlement: %v", err)
	}
	if onCopy != 0 || pending != 0 {
		t.Fatalf("the copy holds %d asks and %d pending settlements, want none of either", onCopy, pending)
	}
}

func TestAnAnswerToACopysSourceAfterItsRewordingOpensTheCopysOwnAsk(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	spec := "Context\n\n:::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Source reworded after its copy", spec)
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "ship", "Ship on Monday?")
	var source string
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice")) {
		if ask.BlockID != nil && *ask.BlockID == "ship" {
			source = ask.ID
		}
	}
	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec-record.md", "content": spec,
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the copy: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	apitest.AwaitTextShows(t, handler, copied, "its open source",
		apitest.Contains(`#ship state="open" copied_from="`+source+`"`), nil)

	reworded := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+source, map[string]any{
		"question": "Ship on Tuesday?",
		"options":  []model.AskOption{{Label: "Tuesday", Description: "Ship it."}, {Label: "No", Description: "Later."}},
	}, "alice")
	if reworded.Code != http.StatusOK {
		t.Fatalf("reword the source: status=%d body=%s", reworded.Code, reworded.Body.String())
	}
	editedAt := apitest.DecodeBody[model.Ask](t, reworded).EditedAt
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+source+"/answer", map[string]any{
		"selected": []string{"Tuesday"}, "expected_edited_at": editedAt,
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the reworded source: status=%d body=%s", answered.Code, answered.Body.String())
	}
	apitest.AwaitTextShows(t, handler, copied, "its own ask",
		apitest.Contains(`:::ask{#ship urgency="med" multiple="false"}`+"\nShip on Monday?", `#ship state="open"`+"\n"), apitest.Contains(`state="answered"`))
	var onCopy []string
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice")) {
		if ask.BlockArtifact != nil && ask.BlockArtifact.ID == copied {
			onCopy = append(onCopy, *ask.BlockID+" "+ask.State+" "+ask.Question)
		}
	}
	if len(onCopy) != 1 || onCopy[0] != "ship open Ship on Monday?" {
		t.Fatalf("the copy's asks = %v, want its own open ship asking the earlier wording", onCopy)
	}
	var pending int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending where artifact_id = $1`, copied).Scan(&pending); err != nil {
		t.Fatalf("read the copy's pending settlement: %v", err)
	}
	if pending != 0 {
		t.Fatalf("the copy owes %d settlements, want none", pending)
	}
}

func TestAnUploadRewordingAnAnsweredAskLeavesItDecidedAndItsCopyOpensItsOwnAsk(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	monday := "Context\n\n:::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"
	tuesday := "Context\n\n:::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip on Tuesday?\n\n- Tuesday: Ship it.\n- No: Later.\n:::\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answered ask reworded by upload", monday)
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "ship", "Ship on Monday?")
	var source string
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice")) {
		if ask.BlockID != nil && *ask.BlockID == "ship" {
			source = ask.ID
		}
	}
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+source+"/answer", map[string]any{
		"selected": []string{"Yes"},
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec.md", "content": tuesday,
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}); uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the reworded spec: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	awaitDocumentText(t, handler, issue.PrimaryArtifactID, "the decided wording written back",
		apitest.Contains("Ship on Monday?", "- Yes: Monday."), nil)
	apitest.AwaitTextShows(t, handler, issue.PrimaryArtifactID, "the answer on the decided wording",
		apitest.Contains(`#ship state="answered" answered_by="alice"`, "Ship on Monday?", "- Yes: Monday."), nil)
	ask := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+source, nil, "alice")).Ask
	if ask.State != "answered" || ask.Question != "Ship on Monday?" || ask.Options[0].Label != "Yes" || ask.EditedAt != nil {
		t.Fatalf("the answered ask reads %s %q %v edited %v after the upload, want it as it was answered", ask.State, ask.Question, ask.Options, ask.EditedAt)
	}

	copied := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "spec-record.md", "content": tuesday,
	})
	if copied.Code != http.StatusCreated {
		t.Fatalf("upload the copy: status=%d body=%s", copied.Code, copied.Body.String())
	}
	record := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, copied).Artifact.ID
	apitest.AwaitTextShows(t, handler, record, "its own ask",
		apitest.Contains(`:::ask{#ship urgency="med" multiple="false"}`+"\nShip on Tuesday?", `#ship state="open"`+"\n"), apitest.Contains(`state="answered"`))
}

func TestOptionlessAskBlockCarriesEmptyOptionsNotNull(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Free-text decision", "Context\n")
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{
			"after":    "end",
			"markdown": ":::ask{#free-ask urgency=\"med\" multiple=\"false\"}\nWhich name do we ship under?\n:::\n",
			"op":       "insert",
		}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("write ask block: status=%d body=%s", edited.Code, edited.Body.String())
	}
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "free-ask", "Which name do we ship under?")
	if options := apitest.AwaitAskBlockEvent(t, handler, issue.Key, "ask.opened", "free-ask").Options; string(options) != "[]" {
		t.Fatalf("ask.opened options = %s, want []", options)
	}
	asks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice")
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, asks) {
		if ask.BlockID != nil && *ask.BlockID == "free-ask" && ask.Options == nil {
			t.Fatalf("ask row options are nil; want an empty list")
		}
	}
}

func TestBlockAskIndexedAfterEditKeepsTheWritingActor(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Attributed decision",
		"Context\n\n:::ask{#seeded urgency=\"med\" multiple=\"false\"}\nSeeded question?\n:::\n")
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "seeded", "Seeded question?")
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{
			"after":    "end",
			"markdown": ":::ask{#edited urgency=\"high\" multiple=\"false\"}\nEdited question?\n:::\n",
			"op":       "insert",
		}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("write ask block: status=%d body=%s", edited.Code, edited.Body.String())
	}
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "edited", "Edited question?")
	asks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice")
	want := map[string]model.Actor{
		"seeded": {Kind: "user", ID: "alice"},
		"edited": {Kind: "session", ID: apitest.SessionActor()["id"].(string)},
	}
	seen := 0
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, asks) {
		if ask.BlockID == nil {
			continue
		}
		expected, ok := want[*ask.BlockID]
		if !ok {
			continue
		}
		seen++
		if ask.Author.Kind != expected.Kind || ask.Author.ID != expected.ID {
			t.Fatalf("block %s author = %#v, want %s %s", *ask.BlockID, ask.Author, expected.Kind, expected.ID)
		}
	}
	if seen != 2 {
		t.Fatalf("saw %d block asks, want 2", seen)
	}
}

func TestChangingBlockAskReplacesTheAnswerItsTextAnswers(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Change typed ask", "decision", apitest.TransportAsk, "Which transport?")
	first := testserver.ReadBlockAsk(t, handler, askID)
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected":           []string{"REST"},
		"text":               "REST first.",
		"expected_edited_at": first.EditedAt,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer block ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	original := apitest.DecodeBody[model.Ask](t, answered)
	if original.Answer == nil {
		t.Fatal("initial block answer is missing")
	}
	originalAt := apiform.Timestamp(original.Answer.At)

	changed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected":           []string{"gRPC"},
		"expected_answer_at": originalAt,
	}, "alice")
	if changed.Code != http.StatusOK {
		t.Fatalf("change block answer: status=%d body=%s", changed.Code, changed.Body.String())
	}
	updated := apitest.DecodeBody[model.Ask](t, changed)
	if updated.Answer == nil || len(updated.Answer.Selected) != 1 || updated.Answer.Selected[0] != "gRPC" || updated.Answer.Text != nil || !updated.Answer.At.After(original.Answer.At) {
		t.Fatalf("changed block answer = %#v", updated)
	}
	if shown := apitest.AgentText(t, handler, issue.PrimaryArtifactID); !strings.Contains(shown, `#decision state="answered" answered_by="alice" answered_at="`+apiform.Timestamp(updated.Answer.At)+`" selected=["gRPC"]`+"\n") ||
		strings.Contains(shown, `answer=`) {
		t.Fatalf("changed block text:\n%s\nwant gRPC selected and no answer", shown)
	}
}

func TestUploadsRefuseAnAskWrittenWithOptionsAndNoQuestion(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "AQ", "Asks with no question", "Intro.\n")
	ask := func(body string) string {
		return "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\n" + body + "\n:::\n\nAfter.\n"
	}
	for index, test := range []struct {
		name, body string
		refused    bool
	}{
		{name: "an empty question", body: "- A\n- B", refused: true},
		{name: "a link with no text", body: "[](https://e.example)\n\n- A\n- B", refused: true},
		{name: "a link with no text or target", body: "[]()\n\n- A\n- B", refused: true},
		{name: "two links with no text", body: "[](https://e.example)[](https://f.example)\n\n- A\n- B", refused: true},
		{name: "two paragraphs of such links", body: "[](https://e.example)\n\n[](https://f.example)\n\n- A\n- B", refused: true},
		{name: "an image", body: "![a diagram](https://e.example/d.png)\n\n- A\n- B"},
		{name: "a U+00A0", body: "\u00a0\n\n- A\n- B"},
		{name: "words", body: "Which transport?\n\n- A\n- B"},
	} {
		content := ask(test.body)
		for route, send := range map[string]func() *httptest.ResponseRecorder{
			"create an issue": func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": "AQ", "title": fmt.Sprintf("Ask %d: %s", index, test.name), "spec": content, "force": true,
				}, "alice")
			},
			"upload a document": func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
					"name": fmt.Sprintf("ask-%d.md", index), "content": content,
				}, "alice")
			},
		} {
			response := send()
			body := response.Body.String()
			if !test.refused {
				if response.Code != http.StatusCreated {
					t.Errorf("%s with %s as the question: status=%d body=%s, want it stored", route, test.name, response.Code, body)
				}
				continue
			}
			if response.Code != http.StatusBadRequest ||
				!strings.Contains(body, `"code":"INVALID_ASK_BLOCK"`) ||
				!strings.Contains(body, "options and no question") ||
				!strings.Contains(body, "paragraph+ bullet_list?") ||
				!strings.Contains(body, "write it on the line under the block's opening fence") {
				t.Errorf("%s with %s as the question: status=%d body=%s, want INVALID_ASK_BLOCK naming the missing question, the content rule and where to write it", route, test.name, response.Code, body)
			}
		}
	}
}
