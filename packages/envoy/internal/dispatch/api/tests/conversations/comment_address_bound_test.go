//go:build testhooks

package conversations_test

import (
	"context"
	crand "crypto/rand"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestACommentWhoseAuthorIsASessionPastTheBoundLeavesOutItsNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, handler, "CA")
	issue := apitest.CreateSpecIssue(t, handler, "CA", "A paragraph of the spec.\n")

	pastSession := randText(3000)
	author := model.Actor{Kind: "session", ID: pastSession}
	commentID := "0f9c2d2b-6a16-4b2f-9b2a-7c5a1a6d4f41"
	at := time.Now().UTC().Truncate(time.Microsecond)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	stored, err := conversationkit.CommentStoredForTest(ctx, tx, commentID, author, at, graphstore.VisibilityProject, nil, nil, "CA", nil)
	if err != nil {
		t.Fatalf("read what the comment states: %v", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, stored)
		return nil
	}); err != nil {
		t.Fatalf("write the comment's node: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into comments (id, issue_key, author, body, node_kind, node_address, created_at)
		values ($1::uuid, $2, $3, 'A remark by a very long session.', $4, $1, $5)
	`, commentID, issue.Key, `{"kind":"session","id":"`+pastSession+`"}`, graphstore.KindComment, at); err != nil {
		t.Fatalf("insert the comment row: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, stored, graphstore.NoEvent); err != nil {
		t.Fatalf("state what the comment is: %v", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		return graphstore.QueueAuthored(b, graphstore.KindComment, commentID, author, at, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("record who wrote the comment: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, commentID); err != nil || !held {
		t.Fatalf("the store holds the comment's node %t (err %v), want it", held, err)
	}
	if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindSession, pastSession); err != nil || held {
		t.Fatalf("the store holds the over-bound session node %t (err %v), want none", held, err)
	}
	requireNoFarEndTuple(t, database, graphstore.KindComment, commentID, graphstore.TupleAuthoredBy)
}

func requireNoFarEndTuple(t *testing.T, database *store.Store, fromKind, fromID, kind string) {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3
	`, fromKind, fromID, kind).Scan(&count); err != nil {
		t.Fatalf("count the %s tuples of %s %s: %v", kind, fromKind, fromID, err)
	}
	if count != 0 {
		t.Fatalf("%s %s states %d %s tuple(s), want none: the far end is past the bound", fromKind, fromID, count, kind)
	}
}

func randText(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	if _, err := crand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}
