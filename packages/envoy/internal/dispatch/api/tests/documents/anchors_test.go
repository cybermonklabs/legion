//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestQuoteAnchorWritesServerMark(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Quote anchor", "The quick brown fox")

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Why brown?",
		"anchor":   map[string]any{"artifact": "spec", "quote": "brown"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create quote anchor: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[struct {
		ID     string `json:"id"`
		Anchor struct {
			ArtifactID string `json:"artifact_id"`
			MarkID     string `json:"mark_id"`
			Version    int    `json:"version"`
			Quote      string `json:"quote"`
			Orphaned   bool   `json:"orphaned"`
		} `json:"anchor"`
	}](t, created)
	if ask.Anchor.ArtifactID != issue.PrimaryArtifactID || ask.Anchor.MarkID != ask.ID || ask.Anchor.Version != 1 || ask.Anchor.Quote != "brown" || ask.Anchor.Orphaned {
		t.Fatalf("quote anchor = %#v, want mark-backed brown at version 1", ask.Anchor)
	}
	if anchored, err := documentService.VerifyMark(context.Background(), issue.PrimaryArtifactID, docs.MarkAsk, ask.ID); err != nil || anchored.Quote != "brown" {
		t.Fatalf("server-written ask mark = %q, %v", anchored.Quote, err)
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice")
	if text.Code != http.StatusOK || strings.Contains(text.Body.String(), "<span") {
		t.Fatalf("marked document text: status=%d body=%s", text.Code, text.Body.String())
	}
}

func TestBlockRangeAnchorChecksTheIntendedBlockAndOffsets(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Block range", "A ledger moves.\n\n📒 ledger stays.")
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) != 2 || blocks[1].ID == "" {
		t.Fatalf("expected two named blocks, got %+v", blocks)
	}
	second := blocks[1].ID
	path := "/api/v1/issues/" + issue.Key + "/comments"
	post := func(id string, from, to int) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"body": "Why this ledger?",
			"anchor": map[string]any{
				"artifact":    "spec",
				"block_range": map[string]any{"block_id": id, "from": from, "to": to, "quote": "ledger"},
			},
		}, "alice")
	}
	for _, refusal := range []*httptest.ResponseRecorder{post(second, 2, 8), post("removed-block", 3, 9)} {
		if code, _ := testserver.RefusalOf(t, refusal); refusal.Code != http.StatusConflict || code != "ANCHOR_ORPHANED" {
			t.Errorf("stale block range: status=%d body=%s", refusal.Code, refusal.Body.String())
		}
	}
	created := post(second, 3, 9)
	if created.Code != http.StatusCreated {
		t.Fatalf("exact block range: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, created)
	if comment.Anchor == nil || comment.Anchor.BlockID == nil || *comment.Anchor.BlockID != second || comment.Anchor.Quote != "ledger" {
		t.Fatalf("anchor %+v did not name the second block's ledger", comment.Anchor)
	}
	comments := apitest.DecodeBody[[]model.Comment](t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
	if len(comments) != 1 || comments[0].ID != comment.ID {
		t.Fatalf("saved comments = %+v, want only the identified quote", comments)
	}
}

func TestMarkAnchorVerifiesBrowserMark(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Browser mark", "The quick brown fox")
	apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind: docs.MarkComment,
		ID:   "m-1",
		By:   model.Actor{Kind: "user", ID: "alice"},
	}, "quick")

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":   "why",
		"anchor": map[string]any{"artifact": "spec", "mark_id": "m-1"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("record browser mark: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[struct {
		ID     string `json:"id"`
		Anchor struct {
			MarkID string `json:"mark_id"`
			Quote  string `json:"quote"`
		} `json:"anchor"`
	}](t, created)
	if comment.Anchor.MarkID != "m-1" || comment.Anchor.Quote != "quick" {
		t.Fatalf("browser-mark anchor = %#v, want m-1 / quick", comment.Anchor)
	}
	if projection := awaitMarkProjection(t, database, issue.PrimaryArtifactID, "m-1"); projection["text"] != "why" {
		t.Fatalf("browser-mark projection = %#v, want m-1 record", projection)
	}
	if _, found := apitest.FindMarkProjection(t, database, issue.PrimaryArtifactID, comment.ID); found {
		t.Fatalf("browser-mark projection unexpectedly uses row id %q", comment.ID)
	}
}

func TestMarkAnchorSuggestionProjectsBrowserKind(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Browser suggestion", "The quick brown fox")
	apitest.WriteCraftedMark(t, database, documentService, issue.PrimaryArtifactID, apitest.BrowserSuggestion("m-insert", "user:alice", "insert"), "quick")

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":       "new text",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
		"suggestion": map[string]string{"replace_with": "new text"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("record browser insert suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	if projection := apitest.LoadMarkProjection(t, database, issue.PrimaryArtifactID, "m-insert"); projection["kind"] != "insert" {
		t.Fatalf("browser insert projection = %#v, want kind insert", projection)
	}
}

func TestQuoteAnchorCommentSpansParagraphs(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cross-block comment", "one\n\ntwo")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "why", "anchor": map[string]any{"artifact": "spec", "quote": "one two"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create cross-block comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, created)
	if comment.Anchor == nil || comment.Anchor.Quote != "one two" {
		t.Fatalf("cross-block comment anchor = %#v, want one two", comment.Anchor)
	}
}

func TestSuggestionAcceptSpansParagraphs(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cross-block suggestion", "one\n\ntwo")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "replace both", "anchor": map[string]any{"artifact": "spec", "quote": "one two"},
		"suggestion": map[string]string{"replace_with": "replacement"}, "actor": apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create cross-block suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, created)
	accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept cross-block suggestion: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	if markdown, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || markdown != "replacement\n" {
		t.Fatalf("accepted cross-block document = %q (%v), want replacement", markdown, err)
	}
	if _, err := documentService.VerifyMark(context.Background(), issue.PrimaryArtifactID, docs.MarkSuggestion, comment.Anchor.MarkID); !errors.Is(err, docs.ErrAnchorMissing) {
		t.Fatalf("cross-block suggestion mark = %v, want missing", err)
	}
}

func browserDocumentServiceOn(t *testing.T, settles *clocktest.Fake) (*docs.Service, http.Handler, *store.Store) {
	t.Helper()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond,
			Identity: apitest.HeaderIdentity(database), Clock: settles,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	return documentService, handler, database
}

func TestSuggestionActionsAreRefusedOnlyForAnAskAnAcceptBroke(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, seed, browser, quote, replaceWith, action, want string
		browserInsert                                         bool
	}{
		{name: "a typo fix beside the ask", seed: "Intro typo.\n", browser: "Intro typo.\n\n" + apitest.MalformedAsk,
			quote: "typo", replaceWith: "fixed", action: "accept", want: "Intro fixed."},
		{name: "a block accept beside the ask", seed: "Intro typo.\n", browser: "Intro typo.\n\n" + apitest.MalformedAsk,
			quote: "Intro typo.", replaceWith: "Intro fixed.\n\nMore.\n", action: "accept", want: "Intro fixed.\n\nMore."},
		{name: "a reject of a browser insert", seed: "The quick brown fox\n", browser: "The quick brown fox\n\n" + apitest.MalformedAsk,
			quote: "quick ", action: "reject", want: "The brown fox", browserInsert: true},
		{name: "a typo fix inside an ask already malformed", seed: "Intro.\n", browser: "Intro.\n\n" + apitest.MalformedAsk,
			quote: "one", replaceWith: "two", action: "accept", want: "Which two?"},
		{name: "a reject that empties the question it inserted", seed: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n",
			quote: "Which one?", action: "reject", want: "Intro.", browserInsert: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, database := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Beside a malformed ask", test.seed)
			if test.browser != "" {
				apitest.WriteBrowserDocument(t, documentService, issue.PrimaryArtifactID, test.browser)
			}
			anchor := map[string]any{"artifact": "spec", "quote": test.quote}
			if test.browserInsert {
				apitest.WriteCraftedMark(t, database, documentService, issue.PrimaryArtifactID, apitest.BrowserSuggestion("m-insert", "user:alice", "insert"), test.quote)
				anchor = map[string]any{"artifact": "spec", "mark_id": "m-insert"}
			}
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": anchor, "suggestion": map[string]string{"replace_with": test.replaceWith},
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)

			acted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/"+test.action, map[string]any{}, "alice")

			if acted.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", test.action, acted.Code, acted.Body.String())
			}
			if text, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || !strings.Contains(text, test.want) {
				t.Fatalf("document after the %s = %q (%v), want it to hold %q", test.action, text, err, test.want)
			}
		})
	}
}

func TestSuggestionAcceptKeepsTheCalloutItLandsIn(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, replaceWith, body string }{
		{name: "a rule", replaceWith: "***\n", body: "---\n"},
		{name: "a list", replaceWith: "- a\n", body: "- a\n"},
		{name: "a heading", replaceWith: "# h\n", body: "# h\n"},
		{name: "a blockquote", replaceWith: "> q\n", body: "> q\n"},
		{name: "a code block", replaceWith: "```\ncode\n```\n", body: "```\ncode\n```\n"},
		{name: "two paragraphs", replaceWith: "a\n\nb\n", body: "a\n\nb\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var documentService *docs.Service
			handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
				documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
				testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
				return documentService
			})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A callout's only paragraph",
				"Intro.\n\n:::callout{#c1 kind=\"warning\" title=\"T\"}\nOnly.\n:::\n")
			created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": "Only."},
				"suggestion": map[string]string{"replace_with": test.replaceWith}, "actor": apitest.SessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)

			accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusOK {
				t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			want := "Intro.\n\n:::callout{#c1 kind=\"warning\" title=\"T\"}\n" + test.body + ":::\n"
			if text, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || text != want {
				t.Fatalf("document after the accept = %q (%v), want %q", text, err, want)
			}
		})
	}
}

func TestSuggestionAcceptKeepsTheAskItLandsIn(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Two paragraphs in a question", "decision", apitest.TransportAsk, "Which transport?")
	read := testserver.ReadBlockAsk(t, handler, askID)
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"REST"}, "text": "REST first.", "expected_edited_at": read.EditedAt,
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": "transport"},
		"suggestion": map[string]string{"replace_with": "one\n\ntwo\n"}, "actor": apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, created)

	accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

	if accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-accept")
	asks := apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=all", nil, "alice"))
	if len(asks) != 2 {
		t.Fatalf("asks after the accept = %+v, want the answered ask and settleDocument's marker", asks)
	}
	ask := testserver.ReadBlockAsk(t, handler, askID)
	if ask.BlockID == nil || *ask.BlockID != "decision" || ask.State != "answered" || len(ask.Options) != 2 ||
		ask.Question != "Which transport?" {
		t.Fatalf("the answered ask after the accept: block=%v state=%q options=%d question=%q",
			ask.BlockID, ask.State, len(ask.Options), ask.Question)
	}
	if text := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); !strings.Contains(text, "\nWhich transport?\n") {
		t.Fatalf("the document after the accept holds no decided question written back:\n%s", text)
	}
}

func TestSuggestionAcceptRewritesOnlyTheTypedBlockUnderItsOwnID(t *testing.T) {
	t.Parallel()
	minted := regexp.MustCompile(`#[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	for _, test := range []struct{ name, spec, quote, replaceWith, want string }{
		{name: "a callout under no id", spec: "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nA note.\n:::\n",
			quote: "A note.", replaceWith: ":::callout{kind=\"note\"}\nReworded.\n:::\n",
			want: "Intro.\n\n::::callout{#c1 kind=\"note\" title=\"\"}\n:::callout{#<minted> kind=\"note\" title=\"\"}\nReworded.\n:::\n::::\n"},
		{name: "a callout under no id, in a list item inside a callout",
			spec:  "::::callout{#outer kind=\"note\" title=\"\"}\n- Lead.\n\n  :::callout{#c1 kind=\"note\" title=\"\"}\n  A note.\n  :::\n::::\n",
			quote: "A note.", replaceWith: ":::callout{kind=\"note\"}\nReworded.\n:::\n",
			want: ":::::callout{#outer kind=\"note\" title=\"\"}\n- Lead.\n\n  ::::callout{#c1 kind=\"note\" title=\"\"}\n  :::callout{#<minted> kind=\"note\" title=\"\"}\n  Reworded.\n  :::\n  ::::\n:::::\n"},
		{name: "a callout under no id, in a blockquote inside a callout",
			spec:  ":::callout{#outer kind=\"note\" title=\"\"}\n> :::callout{#c1 kind=\"note\" title=\"\"}\n> A note.\n> :::\n:::\n",
			quote: "A note.", replaceWith: ":::callout{kind=\"note\"}\nReworded.\n:::\n",
			want: ":::callout{#outer kind=\"note\" title=\"\"}\n> ::::callout{#c1 kind=\"note\" title=\"\"}\n> :::callout{#<minted> kind=\"note\" title=\"\"}\n> Reworded.\n> :::\n> ::::\n:::\n"},
		{name: "the inner of two callouts under its own id",
			spec:  ":::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n:::callout{#inner kind=\"note\" title=\"\"}\nWhich one?\n:::\n",
			quote: "Which one?", replaceWith: ":::callout{#inner kind=\"warning\" title=\"\"}\nReworded.\n:::\n",
			want: "::::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n:::callout{#inner kind=\"warning\" title=\"\"}\nReworded.\n:::\n::::\n"},
		{name: "the inner of two callouts under its own id, and a paragraph after it",
			spec:  ":::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n:::callout{#inner kind=\"note\" title=\"\"}\nWhich one?\n:::\n",
			quote: "Which one?", replaceWith: ":::callout{#inner kind=\"warning\" title=\"\"}\nReworded.\n:::\n\nTail.\n",
			want: "::::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n:::callout{#inner kind=\"warning\" title=\"\"}\nReworded.\n:::\n\nTail.\n::::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var documentService *docs.Service
			handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
				documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
				testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
				return documentService
			})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A typed block rewritten", test.spec)
			created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": test.quote},
				"suggestion": map[string]string{"replace_with": test.replaceWith}, "actor": apitest.SessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)

			accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusOK {
				t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			text, err := documentService.Text(context.Background(), issue.PrimaryArtifactID)
			if got := minted.ReplaceAllString(text, "#<minted>"); err != nil || got != test.want {
				t.Fatalf("document after the accept = %q (%v), want %q", got, err, test.want)
			}
		})
	}
}

func TestSuggestionAcceptRewritesATypedBlockInPlaceBesideOtherBlocks(t *testing.T) {
	t.Parallel()
	const (
		ask     = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"
		callout = ":::callout{#c1 kind=\"note\" title=\"\"}\nWhich one?\n:::\n"
		newAsk  = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nReworded?\n:::\n"
		newNote = ":::callout{#c1 kind=\"warning\" title=\"\"}\nReworded?\n:::\n"
	)
	answeredA1 := regexp.MustCompile(`#a1 state="answered" answered_by="alice" answered_at="[^"]*" selected=\[\] answer="Go\."`)
	inList := func(block string) string {
		return "- Lead.\n\n  " + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n  ") + "\n"
	}
	inQuote := func(block string) string {
		return "> " + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n> ") + "\n"
	}
	for _, test := range []struct {
		name, spec, replaceWith, want string
		answered                      bool
	}{
		{name: "an ask and a paragraph after it", spec: "Intro.\n\n" + ask, replaceWith: newAsk + "\nTail.\n", want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\nTail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask in a list item and a paragraph after it", spec: inList(ask), replaceWith: newAsk + "\nTail.\n", want: "- Lead.\n\n  :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n  Reworded?\n  :::\n\n  Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask in a quote and a paragraph after it", spec: inQuote(ask), replaceWith: newAsk + "\nTail.\n", want: "> :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n> Reworded?\n> :::\n>\n> Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an answered ask and a paragraph after it", spec: "Intro.\n\n" + ask, replaceWith: newAsk + "\nTail.\n", answered: true, want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n:::\n\nTail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an answered ask in a list item and a paragraph after it", spec: inList(ask), replaceWith: newAsk + "\nTail.\n", answered: true, want: "- Lead.\n\n  :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n  Which one?\n  :::\n\n  Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an answered ask in a quote and a paragraph after it", spec: inQuote(ask), replaceWith: newAsk + "\nTail.\n", answered: true, want: "> :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n> Which one?\n> :::\n>\n> Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "a callout and a paragraph after it", spec: "Intro.\n\n" + callout, replaceWith: newNote + "\nTail.\n", want: "Intro.\n\n:::callout{#c1 kind=\"warning\" title=\"\"}\nReworded?\n:::\n\nTail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "a callout in a list item and a paragraph after it", spec: inList(callout), replaceWith: newNote + "\nTail.\n", want: "- Lead.\n\n  :::callout{#c1 kind=\"warning\" title=\"\"}\n  Reworded?\n  :::\n\n  Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "a callout in a quote and a paragraph after it", spec: inQuote(callout), replaceWith: newNote + "\nTail.\n", want: "> :::callout{#c1 kind=\"warning\" title=\"\"}\n> Reworded?\n> :::\n>\n> Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask and a paragraph before it", spec: "Intro.\n\n" + ask, replaceWith: "Lead.\n\n" + newAsk, want: "Intro.\n\nLead.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask and a list after it", spec: "Intro.\n\n" + ask, replaceWith: newAsk + "\n- x\n- y\n", want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\n- x\n- y\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask and a heading after it", spec: "Intro.\n\n" + ask, replaceWith: newAsk + "\n# Heading\n", want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\n# Heading\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask and another ask after it", spec: "Intro.\n\n" + ask,
			replaceWith: newAsk + "\n:::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nOther?\n:::\n", want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\n:::ask{#a2 urgency=\"med\" multiple=\"false\"}\nOther?\n:::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "a callout rewritten inside a blockquote", spec: "Intro.\n\n" + callout,
			replaceWith: "> " + strings.ReplaceAll(strings.TrimSuffix(newNote, "\n"), "\n", "\n> ") + "\n", want: "Intro.\n\n> :::callout{#c1 kind=\"warning\" title=\"\"}\n> Reworded?\n> :::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask rewritten inside a list item", spec: "Intro.\n\n" + ask,
			replaceWith: "- item\n\n  " + strings.ReplaceAll(strings.TrimSuffix(newAsk, "\n"), "\n", "\n  ") + "\n", want: "Intro.\n\n- item\n\n  :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n  Reworded?\n  :::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask rewritten inside a callout under another id", spec: "Intro.\n\n" + ask,
			replaceWith: ":::callout{#c9 kind=\"note\" title=\"\"}\n" + newAsk, want: "Intro.\n\n::::callout{#c9 kind=\"note\" title=\"\"}\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n::::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler, _ := testserver.BlockAskHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rewritten in place", test.spec)
			if strings.Contains(test.spec, ":::ask") {
				apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "a1", "Which one?")
			}
			var askID string
			if strings.Contains(test.spec, ":::ask") {
				askID = apitest.BlockAskID(t, handler, issue.Key, "a1")
			}
			if test.answered {
				read := testserver.ReadBlockAsk(t, handler, askID)
				if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
					"selected": []string{}, "text": "Go.", "expected_edited_at": read.EditedAt,
				}, "alice"); answered.Code != http.StatusOK {
					t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
				}
			}
			created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": "Which one?"},
				"suggestion": map[string]string{"replace_with": test.replaceWith}, "actor": apitest.SessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)

			accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusOK {
				t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-accept")
			text := apitest.DecodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, apitest.TextRead(t, handler, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", true))
			if text.Markdown != test.want {
				t.Fatalf("document after the accept = %q, want %q", text.Markdown, test.want)
			}
			if shown := apitest.AgentText(t, handler, issue.PrimaryArtifactID); test.answered && !answeredA1.MatchString(shown) {
				t.Fatalf("the answered ask after the accept reads in the text's asks:\n%s\nwant it answered by alice with Go.", shown)
			}
			wantQuestion := "Reworded?"
			if test.answered {
				wantQuestion = "Which one?"
			}
			if askID != "" {
				if held := apitest.BlockAskID(t, handler, issue.Key, "a1"); held != askID {
					t.Fatalf("block a1 holds ask %s after the accept, want %s", held, askID)
				}
				if ask := testserver.ReadBlockAsk(t, handler, askID); ask.Question != wantQuestion {
					t.Fatalf("the ask's question after the accept = %q, want %q", ask.Question, wantQuestion)
				}
			}
			if test.answered {
				if ask := testserver.ReadBlockAsk(t, handler, askID); ask.State != "answered" || ask.Answer == nil ||
					ask.Answer.Text == nil || *ask.Answer.Text != "Go." {
					t.Fatalf("the answered ask after the accept: state=%q answer=%+v question=%q", ask.State, ask.Answer, ask.Question)
				}
			}
		})
	}
}

func TestSuggestionAcceptRefusals(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	codeQuestion := "Which?\n\n```\ncode\n```\n"
	for index, test := range []struct {
		name, spec, browser, quote, replaceWith, code, reason string
		sameThroughEdits                                      bool
	}{
		{name: "a question given a code block", spec: apitest.AskSpec, quote: "Which one?", replaceWith: codeQuestion,
			code: "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"code_block\"`, sameThroughEdits: true},
		{name: "a question given a code block beside a malformed ask", quote: "Which one?", replaceWith: codeQuestion, spec: apitest.AskSpec,
			browser: apitest.AskSpec + "\n" + strings.NewReplacer("#a1", "#a2", "Which one?", "Ship it?").Replace(apitest.MalformedAsk),
			code:    "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"code_block\"`, sameThroughEdits: true},
		{name: "a paragraph after a free-text ask's new options", spec: apitest.AskSpec, quote: "Which one?",
			replaceWith: "Which database?\n\n- Postgres\n- SQLite\n\nPick one by Friday.\n",
			code:        "INVALID_ASK_BLOCK", reason: `holds a paragraph after its options`},
		{name: "a second bullet list in an ask with options", quote: "Which one?", replaceWith: "Which?\n\n- X\n",
			spec: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n\n- A\n- B\n:::\n",
			code: "INVALID_ASK_BLOCK", reason: `holds a second bullet list`},
		{name: "an ask's only question replaced by a heading", spec: apitest.AskSpec, quote: "Which one?", replaceWith: "# h\n",
			code: "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"heading\"`},
		{name: "an ask's whole question deleted", spec: apitest.AskSpec, quote: "Which one?", replaceWith: "",
			code: "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has an empty question`},
		{name: "an ask under a held id", spec: "Intro typo.\n\n" + apitest.AskSpec, quote: "Intro typo.",
			replaceWith: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nOther?\n:::\n",
			code:        "INVALID_MARKDOWN", reason: `block id \"a1\" would name two blocks`},
		{name: "an ask under an id held malformed", spec: "Intro typo.\n", browser: "Intro typo.\n\n" + apitest.MalformedAsk, quote: "Intro typo.",
			replaceWith: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nOther?\n:::\n",
			code:        "INVALID_MARKDOWN", reason: `block id \"a1\" would name two blocks`},
		{name: "an ask rewritten under another id", spec: apitest.AskSpec, quote: "Which one?",
			replaceWith: ":::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one, first?\n:::\n",
			code:        "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"ask\"`},
		{name: "an ask rewritten under no id", spec: apitest.AskSpec, quote: "Which one?",
			replaceWith: ":::ask{urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one, first?\n:::\n",
			code:        "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"ask\"`},
		{name: "text from one ask's question into the next's", spec: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" +
			":::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n",
			quote: "one? Ship", replaceWith: "x", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask's question into the next's, deleted", spec: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" +
			":::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n",
			quote: "one? Ship", replaceWith: "", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one callout into the next", spec: ":::callout{#c1}\nWhich one?\n:::\n\n:::callout{#c2}\nShip it?\n:::\n",
			quote: "one? Ship", replaceWith: "x", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask into the next inside a blockquote", quote: "one? Ship", replaceWith: "x",
			spec: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" + "> :::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\n> Ship it?\n> :::\n", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask into the next inside a list item", quote: "one? Lead. Ship", replaceWith: "x",
			spec: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" + "- Lead.\n\n  :::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\n  Ship it?\n  :::\n", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one callout into the next inside a blockquote", quote: "one? Ship", replaceWith: "x",
			spec: ":::callout{#c1}\nWhich one?\n:::\n\n> :::callout{#c2}\n> Ship it?\n> :::\n", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask into an ask that is a callout's only content", quote: "one? Ship", replaceWith: "x",
			spec: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" + ":::callout{#c2}\n:::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n:::\n", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask into a callout nested in a list item", quote: "one? Lead. Ship", replaceWith: "x",
			spec: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n- Lead.\n\n  :::callout{#c2}\n  Ship it?\n  :::\n",
			code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "words with a picture between them", spec: "Intro.\n\nA blue ![x](https://example.com/a.png) sky.\n", quote: "blue  sky", replaceWith: "green",
			code: "INVALID_OP", reason: `such as other words or a picture`},
		{name: "words with a picture between them, deleted", spec: "Intro.\n\nA blue ![x](https://example.com/a.png) sky.\n", quote: "blue  sky", replaceWith: "",
			code: "INVALID_OP", reason: `such as other words or a picture`},
		{name: "a code block over a table cell's whole text", spec: "| head |\n| :--- |\n| a target c |\n", quote: "a target c",
			replaceWith: "```\ncode\n```\n", code: "INVALID_OP", reason: `field \"replace_with\"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, "TEST"+string(rune('A'+index)), "A refused accept", test.spec)
			if test.browser != "" {
				apitest.WriteBrowserDocument(t, documentService, issue.PrimaryArtifactID, test.browser)
				if err := documentService.SettleDocument(context.Background(), issue.PrimaryArtifactID); err != nil {
					t.Fatalf("settle what the browser wrote: %v", err)
				}
			}
			before, err := documentService.Text(context.Background(), issue.PrimaryArtifactID)
			if err != nil {
				t.Fatal(err)
			}
			created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": test.quote},
				"suggestion": map[string]string{"replace_with": test.replaceWith}, "actor": apitest.SessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)

			accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusBadRequest || !strings.Contains(accepted.Body.String(), `"code":"`+test.code+`"`) ||
				!strings.Contains(accepted.Body.String(), test.reason) {
				t.Fatalf("accept: status=%d body=%s, want 400 %s naming %s", accepted.Code, accepted.Body.String(), test.code, test.reason)
			}
			if after, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || after != before {
				t.Fatalf("document after the refused accept = %q (%v), want it unchanged: %q", after, err, before)
			}
			if _, err := documentService.VerifyMark(context.Background(), issue.PrimaryArtifactID, docs.MarkSuggestion, comment.Anchor.MarkID); err != nil {
				t.Fatalf("suggestion mark after the refused accept: %v, want it still in place", err)
			}
			stored := apitest.DecodeBody[struct {
				Comment model.Comment `json:"comment"`
			}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")).Comment
			if stored.Resolved || stored.Suggestion == nil || stored.Suggestion.Accepted != nil {
				t.Fatalf("suggestion after the refused accept = %#v, want it open and unactioned", stored)
			}
			if !test.sameThroughEdits {
				return
			}
			edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": test.quote, "with": test.replaceWith}},
			}, "alice")
			if edited.Code != http.StatusBadRequest || !strings.Contains(edited.Body.String(), `"code":"`+test.code+`"`) ||
				!strings.Contains(edited.Body.String(), test.reason) {
				t.Fatalf("the same text through the edit route: status=%d body=%s, want 400 %s naming %s",
					edited.Code, edited.Body.String(), test.code, test.reason)
			}
			if after, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || after != before {
				t.Fatalf("document after the refused edit = %q (%v), want it unchanged", after, err)
			}
		})
	}
}

func TestMarkAnchorMissingAfterWaitIs409(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Missing browser mark", "The quick brown fox")

	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body":   "why",
			"anchor": map[string]any{"artifact": "spec", "mark_id": "late"},
		}, "alice", "a-mark-not-saved-yet")
	}
	created := send()
	if created.Code != http.StatusConflict || !strings.Contains(created.Body.String(), `"code":"ANCHOR_MISSING"`) {
		t.Fatalf("record missing browser mark: status=%d body=%s", created.Code, created.Body.String())
	}
	var comments int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, issue.Key).Scan(&comments); err != nil {
		t.Fatalf("count comments: %v", err)
	}
	if comments != 0 {
		t.Fatalf("missing browser mark recorded %d comments", comments)
	}

	apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind: docs.MarkComment,
		ID:   "late",
		By:   model.Actor{Kind: "user", ID: "alice"},
	}, "quick")
	repeated := send()
	if repeated.Code != http.StatusCreated || apitest.Replayed(repeated) {
		t.Fatalf("the same request under the same key once the mark is saved: status=%d replayed=%v body=%s", repeated.Code, apitest.Replayed(repeated), repeated.Body.String())
	}
}

func TestAnchorInputRequiresQuoteXorMarkID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		ofDocument bool
		anchor     map[string]any
		code       string
	}{
		{name: "artifact only", anchor: map[string]any{"artifact": "spec"}, code: "INVALID_ANCHOR"},
		{name: "quote and mark id", anchor: map[string]any{"artifact": "spec", "quote": "brown", "mark_id": "m-1"}, code: "INVALID_ANCHOR"},
		{name: "empty quote", anchor: map[string]any{"artifact": "spec", "quote": ""}, code: "INVALID_ANCHOR"},
		{name: "legacy range", anchor: map[string]any{"artifact": "spec", "from": 0, "to": 3}, code: "INVALID_ANCHOR"},
		{name: "block range", anchor: map[string]any{"artifact": "spec",
			"block_range": map[string]any{"block_id": "a-block", "from": 0, "to": 9, "quote": "The quick"}}, code: "INVALID_ANCHOR"},
		{name: "source snapshot", ofDocument: true, anchor: map[string]any{"source_snapshot": "AQ=="}, code: "INVALID_ANCHOR"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler := testserver.NewTestHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Invalid anchor", "The quick brown fox")
			path := "/api/v1/issues/" + issue.Key + "/asks"
			if test.ofDocument {
				document := testserver.CreateProjectDocument(t, handler, "TEST", "anchored.md", "The quick brown fox")
				path = "/api/v1/artifacts/" + document.ID + "/asks"
				test.anchor["artifact"] = document.ID
			}
			created := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
				"question": "Why?",
				"anchor":   test.anchor,
			}, "alice")
			if created.Code != http.StatusBadRequest || !strings.Contains(created.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("invalid anchor: status=%d body=%s", created.Code, created.Body.String())
			}
			asks := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if asks.Code != http.StatusOK || strings.TrimSpace(asks.Body.String()) != "[]" {
				t.Fatalf("asks after a refused anchor: status=%d body=%s, want none", asks.Code, asks.Body.String())
			}
		})
	}
}

func TestAnchorQuoteNotFoundIs404(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Missing quote", "The quick brown fox")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Why purple?",
		"anchor":   map[string]any{"artifact": "spec", "quote": "purple"},
	}, "alice")
	if created.Code != http.StatusNotFound || !strings.Contains(created.Body.String(), `"code":"TARGET_NOT_FOUND"`) {
		t.Fatalf("create missing quote anchor: status=%d body=%s", created.Code, created.Body.String())
	}
}

const markPlacesSpec = "---\ntitle: Rollout plan\n---\n\nIntro.\n\n```\nrun the tests\n```\n"

func postOnQuote(t *testing.T, handler http.Handler, path, quote string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	anchored := maps.Clone(body)
	anchored["anchor"] = map[string]any{"artifact": "spec", "quote": quote}
	return apitest.DispatchRequest(t, handler, http.MethodPost, path, anchored, "alice")
}

func TestAQuoteWhereItsMarkCannotStandIs400AndStoresNothing(t *testing.T) {
	t.Parallel()
	question := map[string]any{"question": "Which tests?"}
	comment := map[string]any{"body": "Which tests?"}
	suggestion := map[string]any{"body": "Name it.", "suggestion": map[string]string{"replace_with": "Release plan"}}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			logged := &apitest.LogBuffer{}
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
				Settle: apitest.PastTheRun, Logger: slog.New(slog.NewTextHandler(logged, nil)),
			})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mark places", markPlacesSpec)
			stored := func() int64 {
				t.Helper()
				return apitest.CountRows(t, database, `select (select count(*) from asks) + (select count(*) from comments)
					+ (select count(*) from events) + (select count(*) from doc_updates) + (select count(*) from artifact_versions)`)
			}
			for _, test := range []struct {
				name, route, quote, refusal string
				body                        map[string]any
			}{
				{"a question in a code block", "/asks", "run the tests", "A question cannot stand on text in a code block. Quote a paragraph or a heading beside it.", question},
				{"a question in the front matter", "/asks", "Rollout plan", "A question cannot stand on text in the front matter. Quote a paragraph or a heading beside it.", question},
				{"a comment in the front matter", "/comments", "Rollout plan", "A comment cannot stand on text in the front matter. Quote a paragraph or a heading beside it.", comment},
				{"a suggestion in the front matter", "/comments", "Rollout plan", "A suggestion cannot stand on text in the front matter. Quote a paragraph or a heading beside it.", suggestion},
			} {
				t.Run(test.name, func(t *testing.T) {
					path := version + "/issues/" + issue.Key + test.route
					before := stored()
					refused := postOnQuote(t, handler, path, test.quote, test.body)
					answer := apitest.DecodeBody[struct {
						Code  string `json:"code"`
						Error string `json:"error"`
					}](t, refused)
					if refused.Code != http.StatusBadRequest || answer.Code != "INVALID_ANCHOR" || answer.Error != test.refusal {
						t.Errorf("status=%d body=%s, want 400 INVALID_ANCHOR saying %q", refused.Code, refused.Body.String(), test.refusal)
					}
					if faults := apitest.ErrorLines(logged); len(faults) != 0 {
						t.Errorf("the refusal wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
					}
					if after := stored(); after != before {
						t.Errorf("the refusal left %d rows, want the %d before it", after, before)
					}
					if beside := postOnQuote(t, handler, path, "Intro.", test.body); beside.Code != http.StatusCreated {
						t.Errorf("the same write on the paragraph beside it: status=%d body=%s, want 201", beside.Code, beside.Body.String())
					}
				})
			}
		})
	}
}

func TestAQuoteInACodeBlockTakesACommentAndASuggestion(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mark in code", markPlacesSpec)
	for name, body := range map[string]map[string]any{
		"comment":    {"body": "Which tests?"},
		"suggestion": {"body": "All of them.", "suggestion": map[string]string{"replace_with": "run all the tests"}},
	} {
		created := postOnQuote(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "run the tests", body)
		if created.Code != http.StatusCreated {
			t.Fatalf("%s in a code block: status=%d body=%s, want 201", name, created.Code, created.Body.String())
		}
		if anchor := apitest.DecodeBody[model.Comment](t, created).Anchor; anchor == nil || anchor.Quote != "run the tests" {
			t.Fatalf("%s in a code block is anchored at %#v, want its quote", name, anchor)
		}
	}
}

func TestAQuoteThatHoldsTheStoredBackslashesTakesItsMark(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Stored backslashes", "Set foo\\_bar to 1.\n")
	for _, test := range []struct {
		name, route string
		body        map[string]any
	}{
		{"comment", "/comments", map[string]any{"body": "Why 1?"}},
		{"suggestion", "/comments", map[string]any{"body": "Say what it is.", "suggestion": map[string]string{"replace_with": "the flag"}}},
		{"question", "/asks", map[string]any{"question": "Which flag?"}},
	} {
		created := postOnQuote(t, handler, "/api/v1/issues/"+issue.Key+test.route, `foo\_bar`, test.body)
		if created.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s, want 201", test.name, created.Code, created.Body.String())
		}
		anchor := apitest.DecodeBody[struct {
			Anchor *model.Anchor `json:"anchor"`
		}](t, created).Anchor
		if anchor == nil || anchor.Quote != "foo_bar" {
			t.Fatalf("%s is anchored at %#v, want the words as the document shows them", test.name, anchor)
		}
	}
}

type unknownMarkDocs struct{ docs.API }

func (d unknownMarkDocs) MarkQuote(ctx context.Context, artifactID string, mark docs.MarkSpec, quote string, occurrence *int) (docs.Anchored, error) {
	mark.Kind = "proofUnknown"
	return d.API.MarkQuote(ctx, artifactID, mark, quote, occurrence)
}

func TestAMarkOutsideTheSchemaIsAServerFault(t *testing.T) {
	t.Parallel()
	logged := &apitest.LogBuffer{}
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return unknownMarkDocs{documentService}
	}, func(input *api.DepsInput) { input.Logger = slog.New(slog.NewTextHandler(logged, nil)) })
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unknown mark", markPlacesSpec)
	failed := postOnQuote(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Intro.", map[string]any{"question": "Why?"})
	if failed.Code != http.StatusInternalServerError || apitest.ResponseCode(t, failed) != "DOC_SCHEMA" {
		t.Errorf("a mark the schema does not hold: status=%d body=%s, want 500 DOC_SCHEMA", failed.Code, failed.Body.String())
	}
	if faults := apitest.ErrorLines(logged); len(faults) != 1 {
		t.Errorf("the fault wrote level=ERROR lines %q, want one", faults)
	}
}

func TestAnUploadMovingAnOpenAsksQuoteIntoACodeBlockIs400(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask into code", "Intro.\n\nrun the tests\n")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which tests?",
		"anchor":   map[string]any{"artifact": "spec", "quote": "run the tests"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the anchored ask: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID, nil, "alice")
	if artifact.Code != http.StatusOK {
		t.Fatalf("read the spec: status=%d body=%s", artifact.Code, artifact.Body.String())
	}
	name := apitest.DecodeBody[struct {
		Name string `json:"name"`
	}](t, artifact).Name
	before := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice").Body.String()

	upload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": name, "content": "Intro.\n\n```\nrun the tests\n```\n", "summary": "Fence the command",
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if upload.Code != http.StatusBadRequest || !strings.Contains(upload.Body.String(), `"code":"INVALID_MARKDOWN"`) ||
		!strings.Contains(upload.Body.String(), `the open ask anchored on \"run the tests\"`) {
		t.Fatalf("upload moving the ask's quote into a code block: status=%d body=%s, want 400 INVALID_MARKDOWN naming the ask", upload.Code, upload.Body.String())
	}
	if after := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice").Body.String(); after != before {
		t.Fatalf("the spec after the refused upload = %s, want %s", after, before)
	}
}

func TestReplyMayNotCarryAnAnchor(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Anchored reply", "The quick brown fox")
	root := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "root"}, "alice")
	if root.Code != http.StatusCreated {
		t.Fatalf("create root comment: status=%d body=%s", root.Code, root.Body.String())
	}
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, root)
	ask := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Why?"}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, ask).ID

	for _, body := range []map[string]any{
		{"body": "reply", "reply_to": comment.ID, "anchor": map[string]any{"artifact": "spec", "quote": "quick"}},
		{"body": "answer", "ask_id": askID, "anchor": map[string]any{"artifact": "spec", "quote": "quick"}},
	} {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", body, "alice")
		if created.Code != http.StatusBadRequest || !strings.Contains(created.Body.String(), `"code":"INVALID_COMMENT"`) {
			t.Fatalf("anchored reply: status=%d body=%s", created.Code, created.Body.String())
		}
	}
}
