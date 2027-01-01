//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const rejectedWords = "zarquonrejected"

type suggestionToReject struct {
	documentService *docs.Service
	handler         http.Handler
	database        *store.Store
	artifactID      string
	comment         model.Comment
	spanned         string
	token           string
}

func newSuggestionToReject(t *testing.T) suggestionToReject {
	t.Helper()
	documentService, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reject held to its block",
		"The "+rejectedWords+" brown fox\n\nThe second paragraph.")
	apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    "m-insert",
		Attrs: apitest.BrowserSuggestionAttrs("m-insert", "user:alice", "insert"),
	}, rejectedWords+" ")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Add this word.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
		"suggestion": map[string]string{"replace_with": rejectedWords + " "},
	}, "alice")
	if comment.Anchor == nil || comment.Anchor.BlockID == nil {
		t.Fatalf("the suggestion's anchor = %#v, want it naming the paragraph it stands in", comment.Anchor)
	}
	fixture := suggestionToReject{
		documentService: documentService, handler: handler, database: database,
		artifactID: issue.PrimaryArtifactID, comment: comment, spanned: *comment.Anchor.BlockID,
	}
	blocks := listedBlocks(t, handler, issue.PrimaryArtifactID)
	other := ""
	for _, block := range blocks {
		switch {
		case block.ID == fixture.spanned:
			fixture.token = block.Token
		case block.Type == "paragraph":
			other = block.ID
		}
	}
	if fixture.token == "" || other == "" {
		t.Fatalf("the spec's blocks = %#v, want the suggestion's paragraph %s with its token, and another paragraph", blocks, fixture.spanned)
	}
	return fixture
}

func (f suggestionToReject) heldToRead() model.EditPrecondition {
	return model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: f.spanned, Token: f.token}}}
}

func (f suggestionToReject) edit(t *testing.T, find, with string) {
	t.Helper()
	if response := apitest.EditDocument(t, f.handler, f.artifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": find, "with": with}},
	}); response.Code != http.StatusOK {
		t.Fatalf("the edit of %q: status=%d body=%s", find, response.Code, response.Body.String())
	}
}

func (f suggestionToReject) text(t *testing.T) string {
	t.Helper()
	markdown, err := f.documentService.Text(context.Background(), f.artifactID)
	if err != nil {
		t.Fatalf("read the spec: %v", err)
	}
	return markdown
}

func rejectHeld(t *testing.T, handler http.Handler, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+id+"/rejections", body, "alice")
}

func heldRejectionBody(precondition model.EditPrecondition) map[string]any {
	return map[string]any{"precondition": precondition}
}

func listedBlocks(t *testing.T, handler http.Handler, artifactID string) []model.ArtifactBlock {
	t.Helper()
	return apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice"))
}

func TestAHeldRejectIsRefusedOnAChangeInsideTheBlockItsSuggestionStandsIn(t *testing.T) {
	t.Parallel()
	t.Run("inside: a change in the spanned block refuses it and writes nothing", func(t *testing.T) {
		t.Parallel()
		f := newSuggestionToReject(t)
		f.edit(t, "fox", "dog")
		before := apitest.LatestVersion(t, f.database, f.artifactID).Number

		response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(f.heldToRead()))

		if response.Code != http.StatusConflict {
			t.Fatalf("the held reject after a change in its paragraph: status=%d body=%s, want 409 PRECONDITION_FAILED", response.Code, response.Body.String())
		}
		refusal := apitest.DecodeBody[core.EditPreconditionError](t, response)
		if refusal.Code != "PRECONDITION_FAILED" || len(refusal.Mismatches) != 1 || refusal.Mismatches[0].BlockID != f.spanned {
			t.Fatalf("the refusal = %#v, want PRECONDITION_FAILED naming the suggestion's paragraph %s", refusal, f.spanned)
		}
		if len(refusal.Current.Blocks) != 1 || refusal.Current.Blocks[0].ID != f.spanned || refusal.Current.Blocks[0].Token == f.token {
			t.Fatalf("the refusal's current blocks = %#v, want paragraph %s at the token it carries now", refusal.Current.Blocks, f.spanned)
		}
		if read := testserver.ReadThreadComment(t, f.handler, f.comment.ID); read.Resolved || read.Suggestion == nil || read.Suggestion.Accepted != nil {
			t.Fatalf("the suggestion after the refused reject = resolved %t, suggestion %#v; want it pending", read.Resolved, read.Suggestion)
		}
		if text := f.text(t); !strings.Contains(text, rejectedWords) {
			t.Fatalf("the spec after the refused reject = %q, want the suggestion's words kept", text)
		}
		if after := apitest.LatestVersion(t, f.database, f.artifactID).Number; after != before {
			t.Fatalf("the latest version after the refused reject = %d, want %d: a refused reject writes nothing", after, before)
		}
	})
	t.Run("other: a change in another block lets it apply and it writes its version", func(t *testing.T) {
		t.Parallel()
		f := newSuggestionToReject(t)
		f.edit(t, "second", "other")
		before := apitest.LatestVersion(t, f.database, f.artifactID).Number

		response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(f.heldToRead()))

		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"accepted":false`) {
			t.Fatalf("the held reject after a change in the other paragraph: status=%d body=%s, want 200 with the suggestion rejected", response.Code, response.Body.String())
		}
		if text := f.text(t); strings.Contains(text, rejectedWords) {
			t.Fatalf("the spec after the reject = %q, want the suggestion's words taken out", text)
		}
		if after := apitest.LatestVersion(t, f.database, f.artifactID).Number; after != before+1 {
			t.Fatalf("the latest version after the reject = %d, want the version the reject wrote in its own request, %d", after, before+1)
		}
	})
}

func TestAHeldRejectAndAnAcceptAnswerTheTokensTheirWriteChanged(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		decide func(t *testing.T, f suggestionToReject) *httptest.ResponseRecorder
	}{
		{
			name: "POST /api/v2/comments/{id}/rejections",
			decide: func(t *testing.T, f suggestionToReject) *httptest.ResponseRecorder {
				return rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(f.heldToRead()))
			},
		},
		{
			name: "POST /api/v1/comments/{id}/accept",
			decide: func(t *testing.T, f suggestionToReject) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+f.comment.ID+"/accept", map[string]any{}, "alice")
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newSuggestionToReject(t)

			response := test.decide(t, f)

			if response.Code != http.StatusOK {
				t.Fatalf("the decision: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[struct {
				Tokens *model.WriteTokens `json:"tokens"`
			}](t, response)
			after := ""
			for _, block := range listedBlocks(t, f.handler, f.artifactID) {
				if block.ID == f.spanned {
					after = block.Token
				}
			}
			want := model.BlockTokenChange{ID: f.spanned, Before: f.token, After: after}
			if answer.Tokens == nil || !slices.Contains(answer.Tokens.Blocks, want) ||
				answer.Tokens.Document.Before == "" || answer.Tokens.Document.Before == answer.Tokens.Document.After {
				t.Fatalf("the answer's tokens = %#v, want the paragraph's tokens before and after, %#v, and the document's", answer.Tokens, want)
			}
		})
	}
}

func TestTheRejectRoutesWithoutAPreconditionIgnoreOneSent(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name   string
		method string
		path   func(id string) string
		body   map[string]any
	}{
		{"POST /api/v1/comments/{id}/reject", http.MethodPost, func(id string) string { return "/api/v1/comments/" + id + "/reject" }, map[string]any{}},
		{"PUT /api/v2/comments/{id}/state", http.MethodPut, func(id string) string { return "/api/v2/comments/" + id + "/state" }, map[string]any{"state": "rejected"}},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			f := newSuggestionToReject(t)
			f.edit(t, "fox", "dog")
			before := apitest.LatestVersion(t, f.database, f.artifactID).Number
			route.body["precondition"] = f.heldToRead()

			response := apitest.DispatchRequest(t, f.handler, route.method, route.path(f.comment.ID), route.body, "alice")

			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"accepted":false`) {
				t.Fatalf("the reject carrying a stale precondition: status=%d body=%s, want 200 with the suggestion rejected, the member ignored", response.Code, response.Body.String())
			}
			if text := f.text(t); strings.Contains(text, rejectedWords) {
				t.Fatalf("the spec after the reject = %q, want the suggestion's words taken out", text)
			}
			if after := apitest.LatestVersion(t, f.database, f.artifactID).Number; after != before {
				t.Fatalf("the latest version after the reject = %d, want no version written in the reject's request (%d)", after, before)
			}
		})
	}
}

const joinedRuns = "Intro paragraph.\n\nHelloQQ\n\nZZ world."

const splitRuns = "Intro paragraph.\n\nHelloQQ more\n\nZZ world."

type joinSuggestion struct {
	documentService *docs.Service
	handler         http.Handler
	database        *store.Store
	artifactID      string
	comment         model.Comment
	spanned         []model.EditBlockPrecondition
}

func newJoinSuggestion(t *testing.T, spec string) joinSuggestion {
	t.Helper()
	documentService, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reject across blocks", spec)
	for _, run := range []string{"QQ", "ZZ"} {
		apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
			Kind:  docs.MarkSuggestion,
			ID:    "m-join",
			Attrs: apitest.BrowserSuggestionAttrs("m-join", "user:alice", "insert"),
		}, run)
	}
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Split this paragraph.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-join"},
		"suggestion": map[string]string{"replace_with": "QQ ZZ"},
	}, "alice")
	if comment.Anchor == nil {
		t.Fatalf("the suggestion's anchor = %#v, want it tied to its mark", comment.Anchor)
	}
	var paragraphs []model.EditBlockPrecondition
	for _, block := range listedBlocks(t, handler, issue.PrimaryArtifactID) {
		if block.Type == "paragraph" {
			paragraphs = append(paragraphs, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
		}
	}
	if len(paragraphs) != 3 {
		t.Fatalf("the spec's paragraphs = %#v, want the intro and the two the suggestion spans", paragraphs)
	}
	return joinSuggestion{
		documentService: documentService, handler: handler, database: database,
		artifactID: issue.PrimaryArtifactID, comment: comment, spanned: paragraphs[1:],
	}
}

func (f joinSuggestion) refusedAndUnwritten(t *testing.T, want string, before int) {
	t.Helper()
	text, err := f.documentService.Text(context.Background(), f.artifactID)
	if err != nil || text != want {
		t.Fatalf("the spec after the refused reject = %q, %v; want %q, both paragraphs kept", text, err, want)
	}
	if read := testserver.ReadThreadComment(t, f.handler, f.comment.ID); read.Resolved || read.Suggestion == nil || read.Suggestion.Accepted != nil {
		t.Fatalf("the suggestion after the refused reject = resolved %t, suggestion %#v; want it pending", read.Resolved, read.Suggestion)
	}
	if after := apitest.LatestVersion(t, f.database, f.artifactID).Number; after != before {
		t.Fatalf("the latest version after the refused reject = %d, want %d: a refused reject writes nothing", after, before)
	}
}

func TestAHeldRejectThatJoinsBlocksIsHeldToEveryBlockItSpans(t *testing.T) {
	t.Parallel()
	f := newJoinSuggestion(t, joinedRuns)
	if f.comment.Anchor.BlockID != nil {
		t.Fatalf("the suggestion's anchor names block %q, want none: its runs sit in two paragraphs", *f.comment.Anchor.BlockID)
	}
	if response := apitest.EditDocument(t, f.handler, f.artifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "world", "with": "earth"}},
	}); response.Code != http.StatusOK {
		t.Fatalf("the edit of the second spanned paragraph: status=%d body=%s", response.Code, response.Body.String())
	}
	before := apitest.LatestVersion(t, f.database, f.artifactID).Number

	response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(model.EditPrecondition{Blocks: f.spanned}))

	if response.Code != http.StatusConflict {
		t.Fatalf("the held reject after a change in a paragraph it spans: status=%d body=%s, want 409 PRECONDITION_FAILED", response.Code, response.Body.String())
	}
	refusal := apitest.DecodeBody[core.EditPreconditionError](t, response)
	if refusal.Code != "PRECONDITION_FAILED" || len(refusal.Mismatches) != 1 || refusal.Mismatches[0].BlockID != f.spanned[1].ID {
		t.Fatalf("the refusal = %#v, want PRECONDITION_FAILED naming the changed paragraph %s", refusal, f.spanned[1].ID)
	}
	f.refusedAndUnwritten(t, "Intro paragraph.\n\nHelloQQ\n\nZZ earth.\n", before)
}

func TestAHeldRejectWhoseGuardLeavesOutABlockItSpansIsRefused(t *testing.T) {
	t.Parallel()
	f := newJoinSuggestion(t, joinedRuns)
	before := apitest.LatestVersion(t, f.database, f.artifactID).Number

	response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(model.EditPrecondition{Blocks: f.spanned[:1]}))

	if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" || !strings.Contains(text, f.spanned[1].ID) {
		t.Fatalf("the held reject naming one of the two paragraphs it spans: status=%d body=%s, want 400 INVALID_PRECONDITION naming %s", response.Code, response.Body.String(), f.spanned[1].ID)
	}
	f.refusedAndUnwritten(t, "Intro paragraph.\n\nHelloQQ\n\nZZ world.\n", before)
}

func TestAHeldRejectIsHeldToEverySpanOfItsSuggestion(t *testing.T) {
	t.Parallel()
	f := newJoinSuggestion(t, splitRuns)
	before := apitest.LatestVersion(t, f.database, f.artifactID).Number

	response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(model.EditPrecondition{Blocks: f.spanned[:1]}))

	if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" || !strings.Contains(text, f.spanned[1].ID) {
		t.Fatalf("the held reject naming the paragraph of its first span alone: status=%d body=%s, want 400 INVALID_PRECONDITION naming %s", response.Code, response.Body.String(), f.spanned[1].ID)
	}
	f.refusedAndUnwritten(t, splitRuns+"\n", before)
}

const gappedRuns = "Intro paragraph.\n\nHelloQQ\n\n***\n\nZZ world."

func TestAHeldRejectIsHeldToABlockItsSpanRunsAcrossThatHoldsNoText(t *testing.T) {
	t.Parallel()
	f := newJoinSuggestion(t, gappedRuns)
	before := apitest.LatestVersion(t, f.database, f.artifactID).Number

	response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(model.EditPrecondition{Blocks: f.spanned}))

	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
		t.Fatalf("the held reject naming only the paragraphs holding its text: status=%d body=%s, want 400 INVALID_PRECONDITION", response.Code, response.Body.String())
	}
	text, err := f.documentService.Text(context.Background(), f.artifactID)
	if err != nil || !strings.Contains(text, "HelloQQ") || !strings.Contains(text, "ZZ world.") {
		t.Fatalf("the spec after the refused reject = %q, %v; want the suggestion's runs kept", text, err)
	}
	if read := testserver.ReadThreadComment(t, f.handler, f.comment.ID); read.Resolved || read.Suggestion == nil || read.Suggestion.Accepted != nil {
		t.Fatalf("the suggestion after the refused reject = resolved %t, suggestion %#v; want it pending", read.Resolved, read.Suggestion)
	}
	if after := apitest.LatestVersion(t, f.database, f.artifactID).Number; after != before {
		t.Fatalf("the latest version after the refused reject = %d, want %d: a refused reject writes nothing", after, before)
	}
}

func TestAHeldRejectWithAMalformedPreconditionIsRefusedBeforeItWrites(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		body map[string]any
	}{
		{"no precondition", map[string]any{}},
		{"both document and blocks", heldRejectionBody(model.EditPrecondition{
			Document: "sha256:" + strings.Repeat("0", 64),
			Blocks:   []model.EditBlockPrecondition{{ID: "b-1", Token: "sha256:" + strings.Repeat("0", 64)}},
		})},
		{"a block with no token", heldRejectionBody(model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: "b-1"}}})},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, handler, _ := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An unanchored suggestion", "Some words.")
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Say it another way.", "suggestion": map[string]string{"replace_with": "Other words."},
			}, "alice")

			response := rejectHeld(t, handler, comment.ID, test.body)

			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
				t.Fatalf("the held reject with %s: status=%d body=%s, want 400 INVALID_PRECONDITION", test.name, response.Code, response.Body.String())
			}
			if read := testserver.ReadThreadComment(t, handler, comment.ID); read.Resolved || read.Suggestion == nil || read.Suggestion.Accepted != nil {
				t.Fatalf("the suggestion after the refused reject = resolved %t, suggestion %#v; want it pending", read.Resolved, read.Suggestion)
			}
		})
	}
}
