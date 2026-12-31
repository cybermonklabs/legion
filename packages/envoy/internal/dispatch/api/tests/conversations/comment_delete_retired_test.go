//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestTheAuthorDeletesACommentHoldingAPendingSuggestionOnARetiredDocument(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		insert bool
		legacy bool
		quote  string
	}{
		{name: "a pending insert suggestion", insert: true, quote: ""},
		{name: "a pending insert suggestion of a row with no stored kind", insert: true, legacy: true, quote: ""},
		{name: "a pending replace suggestion", quote: "quick"},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(test.name+" through /api/"+version, func(t *testing.T) {
				documentService, handler, database := testserver.BrowserDocumentService(t)
				issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Delete "+test.name+" on a retired document", "A spec.\n")
				notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "The quick brown fox\n")
				input := map[string]any{
					"body": "Say this instead.", "anchor": map[string]any{"artifact": notes.ID, "quote": "quick"},
					"suggestion": map[string]string{"replace_with": "slow"},
				}
				if test.insert {
					apitest.WriteBrowserMark(t, database, documentService, notes.ID, docs.MarkSpec{
						Kind:  docs.MarkSuggestion,
						ID:    "m-insert",
						Attrs: &pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: pmdoc.Some("m-insert"), By: pmdoc.Some("user:alice"), Kind: pmdoc.Some("insert")}},
					}, "quick ")
					input["anchor"] = map[string]any{"artifact": notes.ID, "mark_id": "m-insert"}
					input["suggestion"] = map[string]string{"replace_with": "quick "}
				}
				comment := apitest.CreateThreadComment(t, handler, issue.Key, input, "alice")
				if test.legacy {
					takeStoredKindOff(t, database, comment.ID)
				}
				if comment.Anchor == nil || comment.Suggestion == nil || comment.Anchor.ArtifactID != notes.ID {
					t.Fatalf("the comment was created as %#v, want a suggestion anchored in notes.md", comment)
				}
				apitest.RetireTestDocument(t, database, notes.ID)
				written := apitest.ReadDocumentWrites(t, database, notes.ID)
				markdown, err := documentService.Text(context.Background(), notes.ID)
				if err != nil {
					t.Fatalf("read the retired notes.md before the delete: %v", err)
				}

				path := "/api/" + version + "/comments/" + comment.ID
				response := apitest.DispatchRequest(t, handler, http.MethodDelete, path, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("DELETE %s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
				}
				deleted := apitest.DecodeBody[model.Comment](t, response)
				if deleted.Body != "" || deleted.DeletedAt == nil || deleted.Suggestion != nil {
					t.Fatalf("the delete answered %#v, want an empty body with the mark and no suggestion", deleted)
				}
				stored := testserver.ReadThreadComment(t, handler, comment.ID)
				if stored.Body != "" || stored.DeletedAt == nil || stored.Suggestion != nil {
					t.Fatalf("the comment reads back as %#v, want an empty body with the mark and no suggestion", stored)
				}
				if stored.Anchor == nil || stored.Anchor.ArtifactID != notes.ID || stored.Anchor.MarkID != comment.Anchor.MarkID ||
					stored.Anchor.Quote != test.quote || stored.Anchor.Orphaned {
					t.Errorf("the deleted comment's anchor = %#v, want the mark %q in notes.md, the quote %q and no orphaning",
						stored.Anchor, comment.Anchor.MarkID, test.quote)
				}

				apitest.Unwritten(t, database, notes.ID, "the delete of "+test.name, written)
				if after, err := documentService.Text(context.Background(), notes.ID); err != nil || after != markdown {
					t.Errorf("the retired notes.md after the delete = %q (%v), want the %q it held", after, err, markdown)
				}
			})
		}
	}
}
