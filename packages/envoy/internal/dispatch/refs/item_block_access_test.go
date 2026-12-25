package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	itemReservedComment     = "acce5500-0000-4000-8000-000000000701"
	itemConversationComment = "acce5500-0000-4000-8000-000000000702"
	itemReservedReply       = "acce5500-0000-4000-8000-000000000703"
	itemLinkedIssue         = "PUB-3"
)

var itemServerViewed = model.Actor{Kind: "user", ID: "bob", Viewer: model.ServerViewer}

func itemBlockOf(item ItemKind, id, blockID string) string {
	return string(item) + "/" + id + "#" + blockID
}

// seedItemBlockAccess writes, beside seedNodeAccess's comment and message of PRIV, a comment of
// PUB-1 reserved for alice whose block links PUB-3, a comment on the conversation file of the
// session of PRIV, which is tied to alice alone, and bob's reply to the reserved comment's block.
// Each of the two comments holds a current block b1 and a removed block b2, as PRIV's comment does.
func seedItemBlockAccess(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedNodeAccess(t, ctx, pool)
	const alice = `'{"kind":"user","id":"alice"}'`
	reservedBlock := itemBlockOf(ItemComment, itemReservedComment, "b1")
	seedInOneTransaction(t, ctx, pool, "item block access fixture", []struct{ what, statement string }{
		{"create the linked issue", `insert into issues (key, project_key, number, title, created_by, rank) values
			('` + itemLinkedIssue + `', 'PUB', 3, 'The issue the reserved block links', ` + alice + `, 'U')`},
		{"create the comments", `insert into comments (id, issue_key, artifact_id, author, body) values
			('` + itemReservedComment + `', '` + accessIssue + `', null, ` + alice + `, 'A comment reserved for alice that cites PUB-3'),
			('` + itemConversationComment + `', null, '` + accessConversationFile + `', ` + alice + `, 'A comment on the conversation file of PRIV')`},
		{"index the comments' blocks", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at, removed_at)
			select c.id, b.block_id, 'comment/' || c.id || '#' || b.block_id, b.position, 'paragraph', 'sha', 'Block of a comment', 1, now(),
				case when b.position is null then now() end
			from comments c cross join (values ('b1', 0), ('b2', null)) b (block_id, position)
			where c.id in ('` + itemReservedComment + `', '` + itemConversationComment + `')`},
		{"link the linked issue from the reserved block", `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind) values
			('` + itemReservedComment + `', 'b1', '` + reservedBlock + `', 'issue', '` + itemLinkedIssue + `', 'mentions')`},
		{"link the linked issue from the reserved comment", `insert into refs (from_kind, from_id, to_kind, to_id) values
			('comment', '` + itemReservedComment + `', 'issue', '` + itemLinkedIssue + `')`},
		{"reply to the reserved block", `insert into comments (id, issue_key, author, body, reply_to, replies_to_block) values
			('` + itemReservedReply + `', '` + accessIssue + `', '{"kind":"user","id":"bob"}', 'A reply to the reserved block',
			'` + itemReservedComment + `', '` + reservedBlock + `')`},
	})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reservation: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	reserveForAuthor(t, tx, graphstore.KindComment, itemReservedComment)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reservation: %v", err)
	}
}

// TestAnItemsBlockHoldsToItsItemsRule holds a block of an ask, a comment or a message to its item's
// own rule: the item's access rule where the read is held, and the item's author reservation on
// every read. bob may not read PRIV and did not write the comment reserved for alice. Held, he
// resolves no block of the reserved comment, of PRIV's comment, of the comment on the conversation
// file of PRIV's session or of PRIV's message, and finds no removed block of the three comments;
// with the server's viewer he reads each of them but the reserved comment's. The reserved
// comment's block is no row of the references statement into the issue it links, and bob's reply
// to that block names its own issue as its parent, not the block, held or not. alice reads every
// one of them.
func TestAnItemsBlockHoldsToItsItemsRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedItemBlockAccess(t, ctx, database.Pool)
	pool := database.Pool

	reservedBlock := itemBlockOf(ItemComment, itemReservedComment, "b1")
	privateBlock := itemBlockOf(ItemComment, accessPrivateComment, "b1")
	conversationBlock := itemBlockOf(ItemComment, itemConversationComment, "b1")
	messageBlock := itemBlockOf(ItemMessage, accessPrivateMessage, "b1")
	rows := []edgeRow{
		{otherKind: ItemComment.BlockKind(), otherID: reservedBlock},
		{otherKind: ItemComment.BlockKind(), otherID: privateBlock},
		{otherKind: ItemComment.BlockKind(), otherID: conversationBlock},
		{otherKind: ItemMessage.BlockKind(), otherID: messageBlock},
	}
	comments := []string{itemReservedComment, accessPrivateComment, itemConversationComment}
	for _, read := range []struct {
		name string
		who  model.Actor
		want []string
	}{
		{"bob, held", accessOutsider, nil},
		{"bob, with the server's viewer", itemServerViewed, []string{privateBlock, conversationBlock, messageBlock}},
		{"alice, held", accessInsider, []string{reservedBlock, privateBlock, conversationBlock, messageBlock}},
	} {
		nodes, err := resolveNodes(ctx, pool, read.who, false, allScopes, rows)
		if err != nil {
			t.Fatalf("resolve the item blocks for %s: %v", read.name, err)
		}
		var got []string
		for key := range nodes {
			got = append(got, key[1])
		}
		slices.Sort(got)
		want := slices.Sorted(slices.Values(read.want))
		if !slices.Equal(got, want) {
			t.Errorf("%s resolves the item blocks %v, want %v", read.name, got, want)
		}
		for _, comment := range comments {
			removed := itemBlockOf(ItemComment, comment, "b2")
			_, found, err := RemovedItemBlockNode(ctx, pool, read.who, ItemComment, removed, 2)
			if err != nil {
				t.Fatalf("read the removed block %s for %s: %v", removed, read.name, err)
			}
			if want := slices.Contains(read.want, itemBlockOf(ItemComment, comment, "b1")); found != want {
				t.Errorf("%s finds the removed block %s %t, want %t", read.name, removed, found, want)
			}
		}
	}

	linkedRow := "comment " + itemReservedComment + " [mentions]"
	for _, read := range []struct {
		name   string
		who    model.Actor
		listed bool
	}{
		{"bob, held", accessOutsider, false},
		{"bob, with the server's viewer", itemServerViewed, false},
		{"alice, held", accessInsider, true},
	} {
		if _, in := closureStatementLines(t, ctx, pool, read.who, itemLinkedIssue); slices.Contains(in, linkedRow) != read.listed {
			t.Errorf("%s: the links-in statement of %s sends %v, want the reserved comment's row %q %t", read.name, itemLinkedIssue, in, linkedRow, read.listed)
		}
		references, err := Closure(ctx, pool, read.who, itemLinkedIssue, text.Origins{})
		if err != nil {
			t.Fatalf("read the references of %s for %s: %v", itemLinkedIssue, read.name, err)
		}
		listed := slices.ContainsFunc(slices.Concat(references.Links, references.LinkedFrom), func(link model.ReferenceLink) bool {
			return link.Node.ID == itemReservedComment || link.Node.ID == reservedBlock
		})
		if listed != read.listed {
			t.Errorf("%s: Closure of %s lists the reserved comment or its block %t, want %t", read.name, itemLinkedIssue, listed, read.listed)
		}
	}

	for _, read := range []struct {
		name, parent string
		who          model.Actor
	}{
		{"bob, held", graphstore.KindIssue + " " + accessIssue, accessOutsider},
		{"bob, not held", graphstore.KindIssue + " " + accessIssue, openOutsider},
		{"alice, held", BlockNodeKind + " " + reservedBlock, accessInsider},
	} {
		nodes, err := resolveNodes(ctx, pool, read.who, false, allScopes, []edgeRow{{otherKind: graphstore.KindComment, otherID: itemReservedReply}})
		if err != nil {
			t.Fatalf("resolve the reply for %s: %v", read.name, err)
		}
		reply, found := nodes[[2]string{graphstore.KindComment, itemReservedReply}]
		if !found {
			t.Fatalf("%s resolves no reply %s", read.name, itemReservedReply)
		}
		parent := "none"
		if reply.Parent != nil {
			parent = reply.Parent.Kind + " " + reply.Parent.ID
		}
		if parent != read.parent || reply.ParentVersion != nil {
			t.Errorf("%s reads the reply's parent %s at version %v, want %s with no version", read.name, parent, reply.ParentVersion, read.parent)
		}
	}
}
