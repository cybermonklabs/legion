//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const suggestedWordsStem = "zarquon"

func storedSuggestionKind(t *testing.T, database *store.Store, id string) (string, bool) {
	t.Helper()
	var kind *string
	if err := database.Pool.QueryRow(context.Background(), `
		select suggestion->>'kind' from comments where id = $1
	`, id).Scan(&kind); err != nil {
		t.Fatalf("read the stored suggestion kind of %s: %v", id, err)
	}
	if kind == nil {
		return "", false
	}
	return *kind, true
}

func retypeSuggestedWords(t *testing.T, documentService *docs.Service, artifactID, markID, from, to string) {
	t.Helper()
	peer := apitest.ConnectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		retyped := false
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			for _, mark := range node.Marks {
				if id, held := mark.Attrs.ID().Get(); mark.Type == string(docs.MarkSuggestion) && held && id == markID && strings.Contains(node.Text, from) {
					node.Text = strings.Replace(node.Text, from, to, 1)
					retyped = true
					return false
				}
			}
			return true
		})
		if !retyped {
			return fmt.Errorf("no text under the suggestion mark %q holds %q", markID, from)
		}
		return nil
	})
	peer.Barrier(t)
}

func retypeSuggestedWordsAndRefresh(t *testing.T, documentService *docs.Service, handler http.Handler, artifactID string) string {
	t.Helper()
	retypeSuggestedWords(t, documentService, artifactID, "m-insert", "suggested", "revised")
	if response := apitest.EditDocument(t, handler, artifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "fox", "with": "dog"}},
	}); response.Code != http.StatusOK {
		t.Fatalf("the server edit that refreshes the anchors: status=%d body=%s", response.Code, response.Body.String())
	}
	return suggestedWordsStem + "revised "
}

func takeStoredKindOff(t *testing.T, database *store.Store, id string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update comments set suggestion = suggestion - 'kind' where id = $1
	`, id); err != nil {
		t.Fatalf("take the stored kind off the row: %v", err)
	}
	if kind, stored := storedSuggestionKind(t, database, id); stored {
		t.Fatalf("the row still stores the kind %q", kind)
	}
}

type suggestionToDelete struct {
	handler  http.Handler
	database *store.Store
	issueKey string
	comment  model.Comment
	quote    string
}

func orphanedInsertSuggestion(t *testing.T, retyped, legacy bool) suggestionToDelete {
	t.Helper()
	const typed = suggestedWordsStem + "suggested "
	documentService, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Delete an orphaned insert", "The "+typed+"brown fox")
	apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    "m-insert",
		Attrs: apitest.BrowserSuggestionAttrs("m-insert", "user:alice", "insert"),
	}, typed)
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Add this word.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
		"suggestion": map[string]string{"replace_with": typed},
	}, "alice")
	quote := typed
	if retyped {
		quote = retypeSuggestedWordsAndRefresh(t, documentService, handler, issue.PrimaryArtifactID)
	}
	if read := testserver.ReadThreadComment(t, handler, comment.ID); read.Anchor == nil || read.Anchor.Quote != quote || read.Anchor.Orphaned ||
		read.Suggestion == nil || (read.Suggestion.ReplaceWith == read.Anchor.Quote) == retyped {
		t.Fatalf("the comment before the orphaning = anchor %#v, suggestion %#v; want the anchor quoting %q on the standing mark",
			read.Anchor, read.Suggestion, quote)
	}
	if legacy {
		takeStoredKindOff(t, database, comment.ID)
	}
	apitest.WriteBrowserDocument(t, documentService, issue.PrimaryArtifactID, "The brown dog\n")
	return suggestionToDelete{handler: handler, database: database, issueKey: issue.Key, comment: comment, quote: quote}
}

func (f suggestionToDelete) deleteAndFindTheWords(t *testing.T) (model.Comment, []string) {
	t.Helper()
	var giving []string
	gives := func(what, text string) {
		if strings.Contains(text, suggestedWordsStem) {
			giving = append(giving, what+": "+text)
		}
	}
	beforeDelete := apitest.LastEventID(t, f.database)
	answer := apitest.DispatchRequest(t, f.handler, http.MethodDelete, "/api/v2/comments/"+f.comment.ID, nil, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("delete the suggestion: status=%d body=%s", answer.Code, answer.Body.String())
	}
	gives("the delete's answer", answer.Body.String())
	read := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/comments/"+f.comment.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the comment: status=%d body=%s", read.Code, read.Body.String())
	}
	gives("the read after the delete", read.Body.String())
	deletes := 0
	for _, event := range apitest.StoredCommentEvents(t, f.database, f.comment.ID, beforeDelete) {
		gives("the stored "+event.EventType+" the delete wrote", event.Raw)
		if event.EventType == "comment.deleted" {
			deletes++
		}
	}
	if deletes != 1 {
		t.Fatalf("the delete stored %d comment.deleted events, want one", deletes)
	}
	for _, event := range decodedIssueEvents(t, f.handler, f.issueKey) {
		if event.Payload["id"] != f.comment.ID {
			continue
		}
		encoded, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatalf("encode the event log's %s: %v", event.Type, err)
		}
		gives("the event log's "+event.Type, string(encoded))
	}
	return apitest.DecodeBody[model.Comment](t, read), giving
}

func TestDeletingAnOrphanedInsertSuggestionABrowserRetypedLeavesNoneOfItsWords(t *testing.T) {
	t.Parallel()
	fixture := orphanedInsertSuggestion(t, true, false)

	read, giving := fixture.deleteAndFindTheWords(t)

	if read.Anchor == nil || read.Anchor.Quote != "" || read.Anchor.MarkID != "m-insert" || !read.Anchor.Orphaned {
		t.Errorf("the read after the delete gives the anchor %#v, want mark m-insert, orphaned, with an empty quote", read.Anchor)
	}
	for _, what := range giving {
		t.Errorf("%s gives the deleted insert suggestion's words", what)
	}
}

func TestDeletingAnInsertSuggestionTornApartLeavesNoneOfItsWordsInItsRow(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		gone bool
	}{
		{name: "the parts stand in the text"},
		{name: "the parts are deleted from the text", gone: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const first, second = suggestedWordsStem + "first ", suggestedWordsStem + "second "
			documentService, handler, database := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Delete a torn insert", "The "+first+second+"brown fox")
			apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
				Kind:  docs.MarkSuggestion,
				ID:    "m-insert",
				Attrs: apitest.BrowserSuggestionAttrs("m-insert", "user:alice", "insert"),
			}, first+second)
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body":       "Add these words.",
				"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
				"suggestion": map[string]string{"replace_with": first + second},
			}, "alice")
			peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
			testcleanup.Add(t, peer.Close)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				for index, block := range tree.Children {
					for at, run := range block.Children {
						if run.Text != first+second {
							continue
						}
						head, tail := *run, *run
						head.Text, tail.Text = first, second
						below := &pmdoc.Node{Type: "paragraph", Children: append([]*pmdoc.Node{&tail}, block.Children[at+1:]...)}
						block.Children = append(slices.Clone(block.Children[:at]), &head)
						between := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Between."}}}
						tree.Children = slices.Insert(tree.Children, index+1, between, below)
						return nil
					}
				}
				return fmt.Errorf("no text of its own holds %q", first+second)
			})
			peer.Barrier(t)
			editAndReadTheRow := func(find, with string) string {
				t.Helper()
				if response := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
					"ops": []map[string]any{{"op": "replace", "find": find, "with": with}},
				}); response.Code != http.StatusOK {
					t.Fatalf("the server edit that refreshes the anchors: status=%d body=%s", response.Code, response.Body.String())
				}
				var row string
				if err := database.Pool.QueryRow(t.Context(), `select comments::text from comments where id = $1`, comment.ID).Scan(&row); err != nil {
					t.Fatalf("read the row: %v", err)
				}
				return row
			}
			if row := editAndReadTheRow("fox", "dog"); !strings.Contains(row, "torn_parts") {
				t.Fatalf("the row of the torn suggestion records no words: %s", row)
			}
			if test.gone {
				peer.Edit(t, func(tree *pmdoc.Node) error {
					pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
						node.Children = slices.DeleteFunc(node.Children, func(run *pmdoc.Node) bool { return strings.Contains(run.Text, suggestedWordsStem) })
						return true
					})
					return nil
				})
				peer.Barrier(t)
				if row := editAndReadTheRow("dog", "hen"); !strings.Contains(row, "torn_parts") || !strings.Contains(row, `""orphaned"": true`) {
					t.Fatalf("the row of the suggestion without text is no orphan with its record: %s", row)
				}
			}

			apitest.DeleteThreadComment(t, handler, comment.ID, "alice")

			if row := editAndReadTheRow("The", "A"); strings.Contains(row, suggestedWordsStem) {
				t.Errorf("the row of the deleted insert suggestion holds its words: %s", row)
			}
		})
	}
}

func TestDeletingAnOrphanedReplaceSuggestionKeepsItsQuote(t *testing.T) {
	t.Parallel()
	documentService, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Delete an orphaned replace", "The quick brown fox")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Keep this word.",
		"anchor":     map[string]any{"artifact": "spec", "quote": "quick"},
		"suggestion": map[string]string{"replace_with": "quick"},
	}, "alice")
	apitest.WriteBrowserDocument(t, documentService, issue.PrimaryArtifactID, "The quick brown dog\n")
	if _, err := documentService.VerifyMark(context.Background(), issue.PrimaryArtifactID, docs.MarkSuggestion, comment.Anchor.MarkID); !errors.Is(err, docs.ErrAnchorMissing) {
		t.Fatalf("the suggestion's mark after the browser edit = %v, want it gone", err)
	}

	beforeDelete := apitest.LastEventID(t, database)
	answer := apitest.DeleteThreadComment(t, handler, comment.ID, "alice")

	if answer.Anchor == nil || answer.Anchor.Quote != "quick" {
		t.Errorf("the delete's answer gives the anchor %#v, want the quote %q", answer.Anchor, "quick")
	}
	if read := testserver.ReadThreadComment(t, handler, comment.ID); read.Anchor == nil || read.Anchor.Quote != "quick" || !read.Anchor.Orphaned {
		t.Errorf("the read after the delete gives the anchor %#v, want the quote %q, orphaned", read.Anchor, "quick")
	}
	for _, event := range apitest.StoredCommentEvents(t, database, comment.ID, beforeDelete) {
		if event.EventType != "comment.deleted" {
			continue
		}
		if quote, ok := payloadAnchorQuote(event.Payload); !ok || quote != "quick" {
			t.Errorf("the stored comment.deleted anchor quote = %q (carried %t), want %q", quote, ok, "quick")
		}
	}
}

func TestDeletingAnOrphanedSuggestionOfARowWithNoStoredKindComparesItsQuote(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		retyped bool
	}{
		{name: "a quote that is the replace_with"},
		{name: "a quote a browser retyped", retyped: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := orphanedInsertSuggestion(t, test.retyped, true)

			read, giving := fixture.deleteAndFindTheWords(t)

			want := ""
			if test.retyped {
				want = fixture.quote
			}
			if read.Anchor == nil || read.Anchor.Quote != want {
				t.Fatalf("the read after the delete gives the anchor %#v, want the quote %q", read.Anchor, want)
			}
			if !test.retyped {
				for _, what := range giving {
					t.Errorf("%s gives the deleted insert suggestion's words", what)
				}
			}
		})
	}
}

func TestASuggestionStoresTheKindOfItsMarkAndNoAnswerCarriesIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, kind string
		mark       bool
	}{
		{name: "an insert mark", kind: "insert", mark: true},
		{name: "a delete mark", kind: "delete", mark: true},
		{name: "a quote", kind: "replace"},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, database := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Store "+test.name, "The quick brown fox")
			anchor := map[string]any{"artifact": "spec", "quote": "quick"}
			if test.mark {
				apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
					Kind:  docs.MarkSuggestion,
					ID:    "m-browser",
					Attrs: apitest.BrowserSuggestionAttrs("m-browser", "user:alice", test.kind),
				}, "quick")
				anchor = map[string]any{"artifact": "spec", "mark_id": "m-browser"}
			}
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Say this instead.", "anchor": anchor, "suggestion": map[string]string{"replace_with": "slow"},
			}, "alice")

			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+comment.ID, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read comment: status=%d body=%s", response.Code, response.Body.String())
			}
			suggestion := apitest.DecodeBody[struct {
				Suggestion map[string]any `json:"suggestion"`
			}](t, response).Suggestion
			if suggestion == nil || suggestion["replace_with"] != "slow" {
				t.Fatalf("the read gives the suggestion %#v, want replace_with slow: %s", suggestion, response.Body.String())
			}
			if kind, carried := suggestion["kind"]; carried {
				t.Errorf("the read's suggestion carries the kind %v: %#v", kind, suggestion)
			}
			list := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/comments", nil, "alice")
			if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), comment.ID) {
				t.Fatalf("list comments: status=%d body=%s", list.Code, list.Body.String())
			}
			if stored := `"kind":"` + test.kind + `"`; strings.Contains(list.Body.String(), stored) {
				t.Errorf("the comment list carries %s: %s", stored, list.Body.String())
			}
			created := 0
			for _, event := range apitest.StoredCommentEvents(t, database, comment.ID, 0) {
				if event.EventType != "comment.created" {
					continue
				}
				created++
				suggestion, _ := event.Payload["suggestion"].(map[string]any)
				if suggestion == nil {
					t.Fatalf("the stored comment.created carries no suggestion: %s", event.Raw)
				}
				if kind, carried := suggestion["kind"]; carried {
					t.Errorf("the stored comment.created suggestion carries the kind %v: %s", kind, event.Raw)
				}
			}
			if created != 1 {
				t.Fatalf("the create stored %d comment.created events, want one", created)
			}
		})
	}
}

func rejectedSuggestion(t *testing.T, kind string, retyped, legacy bool) suggestionToDelete {
	t.Helper()
	const typed = suggestedWordsStem + "suggested "
	documentService, handler, database := testserver.BrowserDocumentService(t)
	spec, quote := "The quick brown fox", "quick"
	input := map[string]any{
		"body":       "Say this instead.",
		"anchor":     map[string]any{"artifact": "spec", "quote": "quick"},
		"suggestion": map[string]string{"replace_with": "quick"},
	}
	if kind == "insert" {
		spec, quote = "The "+typed+"brown fox", typed
		input["anchor"] = map[string]any{"artifact": "spec", "mark_id": "m-insert"}
		input["suggestion"] = map[string]string{"replace_with": typed}
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Delete a rejected "+kind, spec)
	if kind == "insert" {
		apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
			Kind:  docs.MarkSuggestion,
			ID:    "m-insert",
			Attrs: apitest.BrowserSuggestionAttrs("m-insert", "user:alice", "insert"),
		}, typed)
	}
	comment := apitest.CreateThreadComment(t, handler, issue.Key, input, "alice")
	if retyped {
		quote = retypeSuggestedWordsAndRefresh(t, documentService, handler, issue.PrimaryArtifactID)
	}

	rejected := apitest.PutCommentState(t, handler, comment.ID, "rejected", "alice")
	if rejected.Code != http.StatusOK || !strings.Contains(rejected.Body.String(), `"accepted":false`) {
		t.Fatalf("reject the suggestion: status=%d body=%s", rejected.Code, rejected.Body.String())
	}
	if stored, held := storedSuggestionKind(t, database, comment.ID); !held || stored != kind {
		t.Fatalf("the row stores the kind %q after the reject (stored %t), want %q", stored, held, kind)
	}
	if markdown, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil ||
		strings.Contains(markdown, suggestedWordsStem) || !strings.Contains(markdown, "brown") {
		t.Fatalf("the document after the reject = %q (%v), want it holding none of %q", markdown, err, suggestedWordsStem)
	}
	if read := testserver.ReadThreadComment(t, handler, comment.ID); read.Anchor == nil || read.Anchor.Quote != quote ||
		read.Suggestion == nil || read.Suggestion.Accepted == nil || *read.Suggestion.Accepted ||
		(read.Suggestion.ReplaceWith == read.Anchor.Quote) == retyped {
		t.Fatalf("the comment after the reject = anchor %#v, suggestion %#v; want the rejected suggestion quoting %q",
			read.Anchor, read.Suggestion, quote)
	}
	if legacy {
		takeStoredKindOff(t, database, comment.ID)
	}
	return suggestionToDelete{handler: handler, database: database, issueKey: issue.Key, comment: comment, quote: quote}
}

func TestDeletingARejectedInsertSuggestionLeavesNoneOfItsWords(t *testing.T) {
	t.Parallel()
	fixture := rejectedSuggestion(t, "insert", true, false)

	read, giving := fixture.deleteAndFindTheWords(t)

	if read.Anchor == nil || read.Anchor.Quote != "" || read.Anchor.MarkID != "m-insert" {
		t.Errorf("the read after the delete gives the anchor %#v, want mark m-insert with an empty quote", read.Anchor)
	}
	for _, what := range giving {
		t.Errorf("%s gives the deleted insert suggestion's words", what)
	}
}

func TestDeletingARejectedReplaceSuggestionKeepsItsQuote(t *testing.T) {
	t.Parallel()
	fixture := rejectedSuggestion(t, "replace", false, false)
	beforeDelete := apitest.LastEventID(t, fixture.database)

	answer := apitest.DeleteThreadComment(t, fixture.handler, fixture.comment.ID, "alice")

	if answer.Anchor == nil || answer.Anchor.Quote != "quick" {
		t.Errorf("the delete's answer gives the anchor %#v, want the quote %q", answer.Anchor, "quick")
	}
	if read := testserver.ReadThreadComment(t, fixture.handler, fixture.comment.ID); read.Anchor == nil || read.Anchor.Quote != "quick" {
		t.Errorf("the read after the delete gives the anchor %#v, want the quote %q", read.Anchor, "quick")
	}
	deletes := 0
	for _, event := range apitest.StoredCommentEvents(t, fixture.database, fixture.comment.ID, beforeDelete) {
		if event.EventType != "comment.deleted" {
			continue
		}
		deletes++
		if quote, ok := payloadAnchorQuote(event.Payload); !ok || quote != "quick" {
			t.Errorf("the stored comment.deleted anchor quote = %q (carried %t), want %q", quote, ok, "quick")
		}
	}
	if deletes != 1 {
		t.Errorf("the delete stored %d comment.deleted events, want one", deletes)
	}
}

func TestDeletingARejectedSuggestionOfARowWithNoStoredKindComparesItsQuote(t *testing.T) {
	t.Parallel()
	fixture := rejectedSuggestion(t, "insert", false, true)

	read, giving := fixture.deleteAndFindTheWords(t)

	if read.Anchor == nil || read.Anchor.Quote != "" {
		t.Fatalf("the read after the delete gives the anchor %#v, want an empty quote", read.Anchor)
	}
	for _, what := range giving {
		t.Errorf("%s gives the deleted insert suggestion's words", what)
	}
}

func TestADecidedSuggestionKeepsTheKindOfItsMarkAndNoAnswerCarriesIt(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"accept", "reject"} {
		t.Run(action, func(t *testing.T) {
			documentService, handler, database := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Decide a suggestion by "+action, "The quick brown fox")
			apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
				Kind:  docs.MarkSuggestion,
				ID:    "m-browser",
				Attrs: apitest.BrowserSuggestionAttrs("m-browser", "user:alice", "insert"),
			}, "quick")
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Say this instead.", "anchor": map[string]any{"artifact": "spec", "mark_id": "m-browser"},
				"suggestion": map[string]string{"replace_with": "quick"},
			}, "alice")

			decided := apitest.PutCommentState(t, handler, comment.ID, action+"ed", "alice")
			if decided.Code != http.StatusOK {
				t.Fatalf("%s the suggestion: status=%d body=%s", action, decided.Code, decided.Body.String())
			}

			answered := apitest.DecodeBody[struct {
				Suggestion map[string]any `json:"suggestion"`
			}](t, decided).Suggestion
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+comment.ID, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read comment: status=%d body=%s", response.Code, response.Body.String())
			}
			read := apitest.DecodeBody[struct {
				Suggestion map[string]any `json:"suggestion"`
			}](t, response).Suggestion
			for what, suggestion := range map[string]map[string]any{"the " + action + "'s answer": answered, "the read": read} {
				if suggestion == nil || suggestion["accepted"] != (action == "accept") {
					t.Errorf("%s gives the suggestion %#v, want it decided by the %s", what, suggestion, action)
				}
				if kind, carried := suggestion["kind"]; carried {
					t.Errorf("%s's suggestion carries the kind %v: %#v", what, kind, suggestion)
				}
			}
			list := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/comments", nil, "alice")
			if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), comment.ID) {
				t.Fatalf("list comments: status=%d body=%s", list.Code, list.Body.String())
			}
			if strings.Contains(list.Body.String(), `"kind":"insert"`) {
				t.Errorf("the comment list carries the stored kind: %s", list.Body.String())
			}
			decisions := 0
			for _, event := range apitest.StoredCommentEvents(t, database, comment.ID, 0) {
				if event.EventType != "suggestion.accepted" && event.EventType != "suggestion.rejected" {
					continue
				}
				decisions++
				suggestion, _ := event.Payload["suggestion"].(map[string]any)
				if suggestion == nil {
					t.Fatalf("the stored %s carries no suggestion: %s", event.EventType, event.Raw)
				}
				if kind, carried := suggestion["kind"]; carried {
					t.Errorf("the stored %s suggestion carries the kind %v: %s", event.EventType, kind, event.Raw)
				}
			}
			if decisions != 1 {
				t.Fatalf("the %s stored %d decision events, want one", action, decisions)
			}
		})
	}
}

func TestSuggestionDecisionSurvivesThreadStateChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		decision           string
		reopen             bool
		noRetainedDecision bool
	}{
		{name: "reject then resolve", decision: "reject"},
		{name: "reject then reopen then resolve", decision: "reject", reopen: true},
		{name: "accept then reopen then resolve", decision: "accept", reopen: true},
		{name: "rejected suggestion with no retained decision event", decision: "reject", noRetainedDecision: true},
		{name: "ordinary resolve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, handler, database := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", tc.name, "The quick brown fox")
			apitest.SeedPeople(t, database, "bob", "carol")
			apitest.SeedExec(t, database, "make the suggestion's project private", `
				update projects set owner = 'alice', visibility = 'private' where key = 'TEST'
			`)
			apitest.SeedExec(t, database, "grant Bob access to the suggestion's project", `
				insert into project_access (project_key, principal_kind, principal, added_by)
				values ('TEST', 'person', 'bob', '{"kind":"user","id":"alice"}')
			`)

			input := map[string]any{"body": "Use the other wording.", "anchor": map[string]any{"artifact": "spec", "quote": "quick"}}
			if tc.decision != "" {
				input["suggestion"] = map[string]string{"replace_with": "slow"}
			}
			comment := apitest.CreateThreadComment(t, handler, issue.Key, input, "alice")
			change := func(action, login string) model.Comment {
				t.Helper()
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/"+action, nil, login)
				if response.Code != http.StatusOK {
					t.Fatalf("%s as %s: status=%d body=%s", action, login, response.Code, response.Body.String())
				}
				return apitest.DecodeBody[model.Comment](t, response)
			}
			var decidedAt string
			readPath := "/api/v2/comments/" + comment.ID
			check := func(stage, login, resolver string) {
				t.Helper()
				response := apitest.DispatchRequest(t, handler, http.MethodGet, readPath, nil, login)
				if response.Code != http.StatusOK {
					t.Fatalf("%s read as %s: status=%d body=%s", stage, login, response.Code, response.Body.String())
				}
				row := apitest.DecodeBody[struct {
					model.Comment
					Decision *struct {
						Actor model.Actor `json:"actor"`
						At    string      `json:"at"`
					} `json:"suggestion_decision"`
				}](t, response)
				if row.ID != comment.ID || row.Author.ID != "alice" || row.Resolved != (resolver != "") {
					t.Fatalf("%s read as %s: got comment %s from %s, resolved=%t", stage, login, row.ID, row.Author.ID, row.Resolved)
				}
				if resolver == "" {
					if row.ResolvedBy != nil || row.ResolvedAt != nil {
						t.Errorf("%s reopened thread still has resolution metadata: %s", stage, response.Body.String())
					}
				} else if row.ResolvedBy == nil || row.ResolvedBy.ID != resolver || row.ResolvedAt == nil {
					t.Errorf("%s resolution does not identify %s: %s", stage, resolver, response.Body.String())
				}
				if tc.decision != "" && (tc.noRetainedDecision || decidedAt != "") &&
					(row.Suggestion == nil || row.Suggestion.Accepted == nil || *row.Suggestion.Accepted != (tc.decision == "accept")) {
					t.Errorf("%s lost the suggestion outcome: %s", stage, response.Body.String())
				}
				if decidedAt == "" {
					if row.Decision != nil {
						t.Errorf("%s gives attribution without a retained decision: %s", stage, response.Body.String())
					}
				} else if row.Decision == nil || row.Decision.Actor.Kind != "user" || row.Decision.Actor.ID != "bob" || row.Decision.At != decidedAt {
					t.Errorf("%s did not preserve Bob's decision at %s: %s", stage, decidedAt, response.Body.String())
				}
			}
			if tc.noRetainedDecision {
				apitest.SeedExec(t, database, "give the old suggestion its recorded outcome", `
					update comments set suggestion = suggestion || '{"accepted":false}'
					where id = $1
				`, comment.ID)
				check("the old rejected suggestion", "bob", "")
			} else if tc.decision != "" {
				written := change(tc.decision, "bob")
				if written.ResolvedAt == nil {
					t.Fatal("decision did not record a timestamp")
				}
				decidedAt = *written.ResolvedAt
				check("after the decision", "alice", "bob")
			}
			if tc.reopen {
				change("reopen", "alice")
				check("after reopening", "bob", "")
			}
			change("resolve", "alice")
			check("after resolving", "alice", "alice")
			check("after resolving", "bob", "alice")

			denied := apitest.DispatchRequest(t, handler, http.MethodGet, readPath, nil, "carol")
			if denied.Code != http.StatusNotFound || strings.Contains(denied.Body.String(), "suggestion_decision") ||
				strings.Contains(denied.Body.String(), `"bob"`) || strings.Contains(denied.Body.String(), "other wording") {
				t.Errorf("Carol's private suggestion read was not hidden: status=%d body=%s", denied.Code, denied.Body.String())
			}
		})
	}
}
