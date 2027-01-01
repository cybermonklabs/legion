//go:build testhooks

package conversations_test

import (
	"context"
	crand "crypto/rand"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestACommentOwnedByALongRefKeyLeavesOutItsTuple(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})

	if _, err := database.Pool.Exec(ctx,
		`insert into projects (key, name, default_assignee) values ('CB', 'CB project', 'alice')`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	slug := randText(graphstore.MaxAddressBytes)
	var artifactID, refKey string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('CB', $1, $1, 'doc', '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`, slug).Scan(&artifactID, &refKey); err != nil {
		t.Fatalf("create the long-keyed document: %v", err)
	}
	if graphstore.AddressFits(refKey) {
		t.Fatalf("the document's ref_key fits the store bound, so this proves nothing")
	}

	facts.LetRowsDiffer(t, database.Pool)
	commentID := "0f9c2d2b-6a16-4b2f-9b2a-7c5a1a6d4f40"
	author := model.Actor{Kind: "user", ID: "alice"}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	stored, err := conversationkit.CommentStoredForTest(ctx, tx, commentID, author, time.Now().UTC(), graphstore.VisibilityProject, nil, &artifactID, "CB", nil)
	if err != nil {
		t.Fatalf("read what the comment states: %v", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, conversationkit.CommentStoreWriteWrittenForTest(&stored))
		return nil
	}); err != nil {
		t.Fatalf("write the comment's node: %v", err)
	}
	nodeKind, nodeAddress := conversationkit.CommentStoreWriteRowNodeForTest(stored)
	if _, err := tx.Exec(ctx, `
		insert into comments (id, artifact_id, author, body, node_kind, node_address)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'A remark on a long-keyed document.', $3, $4)
	`, commentID, artifactID, nodeKind, nodeAddress); err != nil {
		t.Fatalf("insert the comment row: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, conversationkit.CommentStoreWriteWrittenForTest(&stored), graphstore.NoEvent); err != nil {
		t.Fatalf("state what the comment is: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireNoAddressPastTheBound(t, database)

	if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, commentID); err != nil || held {
		t.Fatalf("the store holds the comment's node %t (err %v), want none", held, err)
	}
	var nodeKindCol *string
	if err := database.Pool.QueryRow(ctx, `select node_kind from comments where id = $1::uuid`, commentID).Scan(&nodeKindCol); err != nil {
		t.Fatalf("read the comment row's node columns: %v", err)
	}
	if nodeKindCol != nil {
		t.Fatalf("the comment row names node %q, want null columns so the old arm answers it", *nodeKindCol)
	}
	requireNoFarEndTuple(t, database, graphstore.KindComment, commentID, graphstore.TupleOwnedBy)
	requireGraphEdge(t, database, graphstore.KindComment, commentID, graphstore.TupleOwnedBy, refKey)
}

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
		graphstore.QueueNodes(b, conversationkit.CommentStoreWriteWrittenForTest(&stored))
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
	if err := graphstore.Caused(ctx, tx, conversationkit.CommentStoreWriteWrittenForTest(&stored), graphstore.NoEvent); err != nil {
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

func requireGraphEdge(t *testing.T, database *store.Store, fromKind, fromID, kind, toID string) {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_edges where from_kind = $1 and from_id = $2 and kind = $3 and to_id = $4
	`, fromKind, fromID, kind, toID).Scan(&count); err != nil {
		t.Fatalf("count the %s edges of %s %s: %v", kind, fromKind, fromID, err)
	}
	if count != 1 {
		t.Fatalf("graph_edges answers %d %s edge(s) of %s %s, want exactly one from the old arm", count, kind, fromKind, fromID)
	}
}

func requireNoAddressPastTheBound(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var longNodes, longTuples int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_nodes where octet_length(id) > $1`,
		graphstore.MaxAddressBytes).Scan(&longNodes); err != nil {
		t.Fatalf("count the nodes past the bound: %v", err)
	}
	if longNodes != 0 {
		t.Errorf("the store holds %d node(s) whose id is past the %d-byte bound, want none", longNodes, graphstore.MaxAddressBytes)
	}
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples
		where octet_length(from_id) > $1 or (to_kind <> 'value' and octet_length(to_id) > $1)
	`, graphstore.MaxAddressBytes).Scan(&longTuples); err != nil {
		t.Fatalf("count the tuples with an end past the bound: %v", err)
	}
	if longTuples != 0 {
		t.Errorf("the store holds %d tuple(s) with an end past the %d-byte bound, want none", longTuples, graphstore.MaxAddressBytes)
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
