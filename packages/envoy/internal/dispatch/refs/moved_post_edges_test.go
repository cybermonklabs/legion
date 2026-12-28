package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// commitFixture runs write in a transaction of its own and commits it.
func commitFixture(t *testing.T, database *store.Store, write func(tx pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	write(tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
}

// A read of the graph reads a message the base wrote as the comment with the same id, which the copy
// made with the message's blocks, block links and refs rows, or whose own index wrote them: an edge
// that starts at the message or at one of its blocks is none of its, so a moved post that cites a
// node is listed and counted once there, from its comment; and an end at the message, or at one of
// its blocks, is the comment, or that comment's block, so a citation written of the message's address
// lists and counts against its comment, and the address resolves to the comment.
func TestAReadOfTheGraphReadsAMovedPostAsItsComment(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	commitFixture(t, database, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		if _, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-2', 'CORE', 2, 'Cited', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
			t.Fatalf("create CORE-2: %v", err)
		}
	})
	const body = "Hello.\n\nSee dispatch://CORE-2."
	post := newBasePost(t, database, "CORE-1", body)
	post.cite("b2", "issue", "CORE-2")
	commitFixture(t, database, func(tx pgx.Tx) {
		indexItemAsAWriteDoes(t, tx, ItemComment, post.id, body, testOrigins, time.Now())
	})
	bare := newBaseMessage(t, database, "CORE-1", "Also dispatch://CORE-2.")
	bare.cite("", "issue", "CORE-2")
	bare.copy()
	var citer, blockCiter string
	commitFixture(t, database, func(tx pgx.Tx) {
		citer = insertIndexedItem(t, tx, ItemComment, "CORE-1", "As dispatch://CORE-1/message/"+post.id+" says.")
		blockCiter = insertIndexedItem(t, tx, ItemComment, "CORE-1", "As dispatch://CORE-1/message/"+post.id+"#b-b2 says.")
	})

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	postBlock := itemBlockNodeID(ItemComment, post.id, "b2")
	requireEdges := func(what string, query Query, want ...string) {
		t.Helper()
		slices.Sort(want)
		if got := edgeSummaries(t, tx, query); !slices.Equal(got, want) {
			t.Errorf("%s = %v; want %v", what, got, want)
		}
	}
	// The lists read mentions alone, so the counts leave out the post's own blocks (part_of).
	requireCount := func(what, kind, id string, want int) {
		t.Helper()
		counts, err := BacklinkCounts(ctx, tx, model.Actor{}, kind, []string{id}, []string{"part_of"})
		if err != nil {
			t.Fatalf("count %s: %v", what, err)
		}
		if counts[id] != want {
			t.Errorf("%s counts %d; want %d", what, counts[id], want)
		}
	}

	mentions := []string{"mentions"}
	requireEdges("CORE-2's backlinks", Query{Direction: "in", Kind: "issue", ID: "CORE-2", Kinds: mentions},
		"in mentions block:"+postBlock+"^comment:"+post.id,
		"in mentions comment:"+bare.id)
	requireCount("CORE-2", "issue", "CORE-2", 2)
	for _, kind := range []string{"comment", "message"} {
		requireEdges("the moved post's links, read as a "+kind, Query{Direction: "out", Kind: kind, ID: post.id, Kinds: mentions},
			"out mentions issue:CORE-2@b2")
		requireEdges("the moved post's backlinks, read as a "+kind, Query{Direction: "in", Kind: kind, ID: post.id, Kinds: mentions},
			"in mentions block:"+itemBlockNodeID(ItemComment, citer, "b1")+"^comment:"+citer,
			"in mentions block:"+itemBlockNodeID(ItemComment, blockCiter, "b1")+"@b2^comment:"+blockCiter)
		requireCount("the moved post, as a "+kind, kind, post.id, 2)
	}
	requireEdges("the citation of the message's address", Query{Direction: "out", Kind: "comment", ID: citer, Kinds: mentions},
		"out mentions comment:"+post.id+"@b1")
	requireEdges("the citation of the message's block", Query{Direction: "out", Kind: "comment", ID: blockCiter, Kinds: mentions},
		"out mentions block:"+postBlock+"@b1^comment:"+post.id)

	if node, found, err := Node(ctx, tx, model.ServerReader, "message", post.id, false); err != nil || !found || node.Kind != "comment" || node.ID != post.id {
		t.Errorf("the message's address resolves to %s %s (found %t, %v); want the comment %s", node.Kind, node.ID, found, err, post.id)
	}
	messageBlock := itemBlockNodeID(ItemMessage, post.id, "b2")
	if node, found, err := Node(ctx, tx, model.ServerReader, ItemMessage.BlockKind(), messageBlock, false); err != nil || !found || node.ID != postBlock {
		t.Errorf("the message's block resolves to %s (found %t, %v); want the comment's block %s", node.ID, found, err, postBlock)
	}
	if text, err := CurrentItemBlockText(ctx, tx, ItemMessage, messageBlock); err != nil || text != "See dispatch://CORE-2." {
		t.Errorf("the message's block reads %q (%v); want its comment's block's text", text, err)
	}
	target := Target{Kind: ItemMessage.BlockKind(), ID: messageBlock}
	if texts, _, err := BlockTexts(ctx, tx, model.Actor{}, []Target{target}); err != nil || texts[target] != "See dispatch://CORE-2." {
		t.Errorf("the batched text of the message's block = %q (%v); want its comment's block's text", texts[target], err)
	}
}
