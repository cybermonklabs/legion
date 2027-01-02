package refs

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// commentListsRaise is the key under which every index of a batch names its item for the batch's
// one mark of comments (store.WriteBatch.QueueLast).
const commentListsRaise = "mark the comments whose lists answer what a batch indexed"

// raisedItem is a comment or an ask whose index changed what a list of comments answers.
type raisedItem struct {
	kind ItemKind
	id   string
	// quoted is whether what a reply shows of one of the item's blocks changed, and own whether the
	// item is a comment that its own list answers otherwise.
	quoted, own bool
}

// OutsideItsWrite is the index as a transaction queues it that does not write the item's own row:
// the repair of an item that is owed its index, and a re-index. A list answers the revision of a
// comment's words, and the triggers that mark a comment watch its row, its mentions and its
// deliveries, so such an index marks the comment itself. An index within the comment's own write
// does not: the row's trigger marks it at the commit, and a mark before that would hold the list's
// watermark against every other writer of the list.
func (i ItemIndexing) OutsideItsWrite() ItemIndexing {
	i.outsideItsWrite = true
	return i
}

// raisesOwnList leaves out a comment's first index. That one marks nothing, in this build and in
// the one before it: the list's validator names the comments that are owed it.
func (i ItemIndexing) raisesOwnList() bool {
	return i.outsideItsWrite && i.kind == ItemComment && i.revision > 1
}

// queueCommentListsRaise names the item for the mark of each comment whose list answers what this
// index changed (comment_list_mark), which raises the list's watermark and marks the comment with
// it. A reply carries the text of the block it answers, and whether it is removed, read from these
// rows (ReplyBlocks): a block of the comment it answers, or a part of the ask it was asked under.
// The list's validator stands on that watermark (api's ReadCommentListBasis), and an index of an
// item's blocks writes none of the tables whose triggers raise it. The mark names the comment, as a
// write of its own row would, so a list kept at the old watermark is read again from the marked
// rows (core.CommentList.ContinuedBy refuses a raise that marks no comment). A message's blocks are
// named by message replies alone, and no message list answers under this watermark.
//
// The mark holds each list's watermark row until the transaction commits, and a writer of a
// comment marks under the same row at its own commit, while it may hold a row this batch takes
// later: the state row of the next item the batch indexes, an item of another owner where no one
// owner lock covers the batch, as at the boot's restoration, which holds the copy locks alone. So
// the batch marks every comment once, in one statement sent after every other statement of the
// batch (store.WriteBatch.QueueLast), in the order of the comments' lists.
func (i ItemIndexing) queueCommentListsRaise(b *store.WriteBatch) {
	if i.kind != ItemComment && i.kind != ItemAsk {
		return
	}
	b.QueueLast(commentListsRaise, raisedItem{kind: i.kind, id: i.itemID, quoted: i.replyShown, own: i.raisesOwnList()}, commentListsRaiseStatement)
}

// commentListsRaiseStatement is the one statement of the batch's mark over the items its indexes
// named (queueCommentListsRaise): the replies are read by their indexed replies_to_block, so items
// whose blocks no reply names mark none, and each comment is marked once, in the order of its list
// and then of its id. The mark is volatile, so Postgres runs it after the sort
// (make_sort_input_target), comment by comment in that order.
func commentListsRaiseStatement(values []any) (string, string, []any) {
	comments, asks, own := []string{}, []string{}, []string{}
	for _, value := range values {
		item := value.(raisedItem)
		switch {
		case item.kind == ItemAsk:
			asks = append(asks, item.id)
		case item.quoted:
			comments = append(comments, item.id)
		}
		if item.own {
			own = append(own, item.id)
		}
	}
	return fmt.Sprintf("mark %d comments and the replies naming the blocks of %d comments and %d asks", len(own), len(comments), len(asks)), `
		select comment_list_mark(marked.issue_key, marked.artifact_id, marked.id)
		from (
			select reply.issue_key, reply.artifact_id, reply.id
			from comment_blocks b join comments reply on reply.replies_to_block = b.node_id
			where b.comment_id = any($1::uuid[])
			union
			select reply.issue_key, reply.artifact_id, reply.id
			from ask_blocks b join comments reply on reply.replies_to_block = b.node_id
			where b.ask_id = any($2::uuid[])
			union
			select own.issue_key, own.artifact_id, own.id from comments own where own.id = any($3::uuid[])
		) marked
		order by marked.issue_key, marked.artifact_id, marked.id
	`, []any{comments, asks, own}
}
