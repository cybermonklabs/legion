package docs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestTheMovedPostsTickGivesAMessageOfThePreviousReleaseItsCommentsNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	const session = "ses_rolled_conversation"
	var message string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, target) values (null, '{"kind":"user","id":"alice"}', 'Directly.', 'session:' || $1)
		returning id::text
	`, session).Scan(&message); err != nil {
		t.Fatalf("send the direct message as the release before: %v", err)
	}
	if left := commentsNamingNoNode(t, database); left != 1 {
		t.Fatalf("%d comment(s) name no node before the tick, want the message's", left)
	}

	if wait := service.movedPostsTick(ctx); wait != BlockIndexReconcileInterval {
		t.Errorf("the tick asked for the next one after %s, want %s: it left nothing", wait, BlockIndexReconcileInterval)
	}

	if left := commentsNamingNoNode(t, database); left != 0 {
		t.Errorf("%d comment(s) name no node after the tick, want none", left)
	}
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, message)
	if want := []string{"person:alice", "session:" + session}; err != nil || !held || node.State != graphstore.StateLive || node.Project != "" ||
		!slices.Equal(slices.Sorted(slices.Values(node.Parties)), want) {
		t.Errorf("the node of comment %s is %+v (held %t, %v), want it live between %v", message, node, held, err, want)
	}
}

func TestTheMovedPostsTickComesAgainSoonWhileCommentsNameNoNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	const bound = movedPostsCommentBatches * 200
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select 'CORE-1', '{"kind":"user","id":"alice"}', 'Remark ' || n from generate_series(1, $1::int) n
	`, bound+1); err != nil {
		t.Fatalf("write one comment more than a tick gives its node: %v", err)
	}
	if wait, left := service.movedPostsTick(ctx), commentsNamingNoNode(t, database); wait != blockIndexStep || left != 1 {
		t.Fatalf("the first tick asked for the next one after %s and left %d comment(s) naming no node, want %s and one", wait, left, blockIndexStep)
	}
	if wait, left := service.movedPostsTick(ctx), commentsNamingNoNode(t, database); wait != BlockIndexReconcileInterval || left != 0 {
		t.Errorf("the next tick asked for the next one after %s and left %d comment(s) naming no node, want %s and none", wait, left, BlockIndexReconcileInterval)
	}
}

func commentsNamingNoNode(t *testing.T, database *store.Store) int {
	t.Helper()
	var left int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where node_kind is null`).Scan(&left); err != nil {
		t.Fatalf("count the comments naming no node: %v", err)
	}
	return left
}
