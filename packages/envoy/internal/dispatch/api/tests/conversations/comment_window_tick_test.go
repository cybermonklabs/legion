//go:build testhooks

package conversations_test

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func TestACommentLeavesItsWindowsToTheBlockIndexTick(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "CWIN", "Window the comment", "A spec")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "The first paragraph.\n\nThe second paragraph.",
	}, "alice")

	ownerKey := refs.ItemComment.WindowOwnerKey(comment.ID)
	blocks := apitest.CommentBlockIDs(t, database, comment.ID)
	if len(blocks) != 2 {
		t.Fatalf("the write of comment %s indexed the blocks %v, want its two paragraphs", comment.ID, blocks)
	}

	_, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}

	apitest.ProcessAllPending(t, database, &apitest.FakeEmbedder{})
	states, err := refs.BlockEmbeddingStates(ctx, database.Pool, refs.ItemComment.WindowKind(), ownerKey)
	if err != nil {
		t.Fatalf("read where meaning search stands on the blocks of comment %s: %v", comment.ID, err)
	}
	for _, block := range blocks {
		if states[block] != model.BlockEmbedded {
			t.Fatalf("block %s of comment %s is %q, want %q once the tick has windowed it and the queue has run",
				block, comment.ID, states[block], model.BlockEmbedded)
		}
	}
}
