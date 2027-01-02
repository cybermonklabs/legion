//go:build testhooks

package conversations_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	blocks := commentBlockIDs(t, database, comment.ID)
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

func commentBlockIDs(t *testing.T, database *store.Store, commentID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id from comment_blocks where comment_id = $1 and position is not null order by position
	`, commentID)
	if err != nil {
		t.Fatalf("read the blocks of comment %s: %v", commentID, err)
	}
	blocks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the blocks of comment %s: %v", commentID, err)
	}
	return blocks
}
