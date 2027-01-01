//go:build !race && testhooks

package documents_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it runs on request alone, in one process with the timed edits.
func TestFiftyRewritesThroughTheRoute(t *testing.T) {
	if os.Getenv(editTimeRunsEnv) == "" {
		t.Skipf("%s is not set; packages/envoy/scripts/edit-time.sh sets it", editTimeRunsEnv)
	}
	for _, kind := range []struct {
		name    string
		rewrite func(*docstest.RewrittenText) []model.EditOp
	}{
		{"words", (*docstest.RewrittenText).RewriteWords},
		{"paragraphs", (*docstest.RewrittenText).RewriteParagraphs},
	} {
		t.Run(kind.name, func(t *testing.T) {
			server := newEditServer(t, storetest.Open(t), nil)
			text := docstest.NewRewrittenText(docstest.RewrittenParagraphs, docstest.RewrittenWords)
			document := server.upload(t, "rewritten.md", text.Markdown())
			for number := 1; number <= docstest.TextRewrites; number++ {
				if err := server.send(t, t.Context(), document, kind.rewrite(text), nil); err != nil {
					t.Fatalf("rewrite %d: %v", number, err)
				}
				if folded, err := docs.NewPgVersioned(server.database).Compact(t.Context(), document.id, 1); err != nil || folded == 0 {
					t.Fatalf("the compaction after rewrite %d folded %d rows (%v), want some", number, folded, err)
				}
			}
			stored := server.storedBytes(t, document)
			fmt.Printf("REWRITES by=%s rewrites=%d markdown=%d stored=%d limit=%d\n",
				kind.name, docstest.TextRewrites, len(text.Markdown()), stored, docstest.RewrittenHistoryMaxBytes)
			want, err := pmdoc.Parse(text.Markdown())
			if err != nil {
				t.Fatalf("parse the last rewrite: %v", err)
			}
			if markdownOf(t, treeOf(t, decodedState(t, server.stored(t, document)))) != markdownOf(t, want) {
				t.Error("the stored document reads otherwise than the last rewrite")
			}
			if stored > docstest.RewrittenHistoryMaxBytes {
				t.Errorf("%d rewrites left %d bytes, want at most %d", docstest.TextRewrites, stored, docstest.RewrittenHistoryMaxBytes)
			}
		})
	}
}
