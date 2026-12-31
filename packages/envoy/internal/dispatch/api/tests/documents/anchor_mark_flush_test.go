//go:build testhooks

package documents_test

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestAMarkAnchoredCommentAsksItsFlushBeforeTheDocumentsLock(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		closed bool
	}{
		{name: "on an open issue"},
		{name: "on a closed issue", closed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs := &storetest.LockedLog{}
			logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			documentService, handler, database, _ := testserver.BrowserDocumentServerLoggingTo(t, logger)
			apitest.RunDocumentRoomSync(t, database, documentService)
			second := storetest.SecondProcess(t, database)
			other := docs.New(docs.Deps{Store: second, Identity: apitest.HeaderIdentity(second), Settle: time.Hour, Logger: logger})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), other) })
			apitest.RunDocumentRoomSync(t, second, other)

			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Anchored to a browser's mark", "The quick brown fox")
			apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
				Kind: docs.MarkComment,
				ID:   "m-1",
				By:   model.Actor{Kind: "user", ID: "alice"},
			}, "quick")
			if test.closed {
				apitest.CloseIssue(t, handler, issue.Key)
			}

			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body":   "why",
				"anchor": map[string]any{"artifact": "spec", "mark_id": "m-1"},
			}, "alice")

			if created.Code != http.StatusCreated {
				t.Fatalf("a comment anchored by mark_id: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)
			if comment.Anchor == nil {
				t.Fatalf("the comment = %#v, want it anchored to the browser's mark", comment)
			}
			if comment.Anchor.MarkID != "m-1" || comment.Anchor.Quote != "quick" || comment.Anchor.Orphaned {
				t.Fatalf("the anchor = %#v, want the browser's mark on \"quick\", not orphaned", comment.Anchor)
			}
			if comment.Anchor.Version == 0 {
				t.Fatalf("the anchor = %#v, want it pinned to a version", comment.Anchor)
			}
			markCtx := docs.WithCommentMarks(context.Background())
			if anchored, err := documentService.VerifyMark(markCtx, issue.PrimaryArtifactID, docs.MarkComment, "m-1"); err != nil || anchored.Quote != "quick" {
				t.Fatalf("the mark the anchor pinned a version to = %q, %v", anchored.Quote, err)
			}
			if markdown := apitest.VersionText(t, database, issue.PrimaryArtifactID, comment.Anchor.Version); !strings.Contains(markdown, "quick") {
				t.Fatalf("the pinned version reads %q, want the text the mark is in", markdown)
			}
		})
	}
}
