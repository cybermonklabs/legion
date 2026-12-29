package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// movedTextsBatch is the most copied posts one transaction of the drain records.
const movedTextsBatch = 200

// movedTextBlock is one block of a queued revision of a moved post, as the bridge lists it in
// comment_block_texts_owed.blocks: its id, and the hash of its text (itemblocks.Hash).
type movedTextBlock struct {
	BlockID    string `json:"block_id"`
	TextSHA256 string `json:"text_sha256"`
}

// movedBlockTexts is the text each block of listed holds in blocks, a body's split, by its text's
// hash as a message block's text is chosen (the first block of that hash). A block whose hash no
// block of the body holds takes no row, and the readers fall back to the body for it.
func movedBlockTexts(blocks []itemblocks.Block, listed []movedTextBlock) (ids, texts []string) {
	for _, block := range listed {
		for index := range blocks {
			if blocks[index].Hash == block.TextSHA256 {
				ids, texts = append(ids, block.BlockID), append(texts, blocks[index].Text)
				break
			}
		}
	}
	return ids, texts
}

// copiedRevision is the revision a comment made from an indexed message starts at, and the only one
// the bridge queues: a later index of the comment records its own texts (refs.IndexItem).
const copiedRevision = 1

// selectCopiedTexts reads, for each moved post of $1, its queued revision $2: whether the post is
// deleted, the blocks the revision lists, and, for a post that stands, the body the revision was
// indexed from, found by its hash among the post's current body and the bodies its edits kept in
// post_body_history, null where none matches. A post that is gone took its rows with it.
const selectCopiedTexts = `
	select o.comment_id::text, c.deleted_at is not null, o.blocks,
	       case when c.deleted_at is null then (
	         select b.body from (
	           select c.body
	           union all
	           select h.body from post_body_history h where h.comment_id = o.comment_id
	         ) b (body)
	         where encode(sha256(convert_to(b.body, 'UTF8')), 'hex') = o.body_sha256
	         limit 1)
	       end
	from comment_block_texts_owed o
	join comments c on c.id = o.comment_id
	where o.comment_id = any($1::uuid[]) and o.revision = $2`

// copiedTextRevision is one row selectCopiedTexts reads.
type copiedTextRevision struct {
	post    string
	deleted bool
	blocks  []movedTextBlock
	body    *string
}

// DrainCopiedBlockTexts records the block texts of the revisions the copy queued
// (comment_block_texts_owed), which SQL cannot, since it cannot split a body as itemblocks.Split
// does. envoy-dispatch migrate runs it after the copy and before it marks the copy done, so before
// any process of this build serves. No later write queues a revision: only a comment made from an
// indexed message owes one, and once the copy has ended every message has its comment.
//
// It drains the queued posts movedTextsBatch at a time, in id order, each batch in a transaction of
// its own (drainCopiedBatch), and answers how many revisions it drained. It stops at the first
// error, ctx's among them, and a later run goes on from the posts still queued.
func DrainCopiedBlockTexts(ctx context.Context, pool *store.Pool) (drained int, err error) {
	// The nil uuid sorts before every comment's id.
	after := "00000000-0000-0000-0000-000000000000"
	for {
		posts, revisions, last, err := drainCopiedBatch(ctx, pool, after)
		if err != nil {
			return drained, fmt.Errorf("record the copied block texts of the moved posts past %s: %w", after, err)
		}
		drained += revisions
		if last {
			return drained, nil
		}
		after = posts[len(posts)-1]
	}
}

// drainCopiedBatch drains the first movedTextsBatch queued posts past after, in one transaction of
// the same statements however many posts it holds, since the migrate step waits for each round
// trip. The transaction is bounded and tried again as a batch of the copy is
// (store.InMovedPostsBatch), half as many posts after each time its locks together took too long
// (store.MovedPostsLockBound), so busy issues do not hold back the writes of the batch's other
// issues. It lists the posts, takes their owner locks (refs.LockCommentOwnersWithin: the owners in
// one statement, in the key-hash order every owner lock takes, and the rows of the posts no owner
// holds in id order), reads their revisions and bodies (selectCopiedTexts), splits each body as the index
// splits a body and chooses each listed block's text by its hash (movedBlockTexts), then records
// every text in one insert and deletes the revisions it read in one delete. A deleted post's
// revision is deleted with no text recorded, since the delete cleared every text the post holds,
// and so is a revision whose body matches none, which it logs at WARN. It answers the posts it
// listed, how many revisions it drained, and whether no queued post is left after them.
func drainCopiedBatch(ctx context.Context, pool *store.Pool, after string) (posts []string, drained int, last bool, err error) {
	limit := movedTextsBatch
	err = store.InMovedPostsBatch(ctx, pool, "the drain of the copied block texts", func(tx pgx.Tx) error {
		posts, drained, err = drainCopiedPosts(ctx, tx, after, limit)
		if errors.Is(err, store.ErrLockBound) {
			limit = max(limit/2, 1)
		}
		return err
	})
	if err != nil {
		return nil, 0, false, err
	}
	return posts, drained, len(posts) < limit, nil
}

func drainCopiedPosts(ctx context.Context, tx pgx.Tx, after string, limit int) (posts []string, drained int, err error) {
	rows, err := tx.Query(ctx, `
		select comment_id::text from comment_block_texts_owed
		where comment_id > $1::uuid and revision = $2
		order by comment_id limit $3`, after, copiedRevision, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("list the posts: %w", err)
	}
	posts, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, 0, fmt.Errorf("list the posts: %w", err)
	}
	if len(posts) == 0 {
		return nil, 0, nil
	}
	if err := refs.LockCommentOwnersWithin(ctx, tx, posts, store.MovedPostsLockBound); err != nil {
		return nil, 0, err
	}
	rows, err = tx.Query(ctx, selectCopiedTexts, posts, copiedRevision)
	if err != nil {
		return nil, 0, fmt.Errorf("read the posts' revisions: %w", err)
	}
	revisions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (copiedTextRevision, error) {
		var revision copiedTextRevision
		err := row.Scan(&revision.post, &revision.deleted, &revision.blocks, &revision.body)
		return revision, err
	})
	if err != nil {
		return nil, 0, fmt.Errorf("read the posts' revisions: %w", err)
	}

	read := make([]string, len(revisions))
	var textPosts, blockIDs, texts []string
	for index, revision := range revisions {
		read[index] = revision.post
		switch {
		case revision.deleted:
		case revision.body == nil:
			slog.Default().Warn("dispatch: the migrate step found no body of a copied post's revision; it records no text of the revision",
				"comment", revision.post, "revision", copiedRevision)
		default:
			ids, recorded := movedBlockTexts(itemblocks.Split(*revision.body), revision.blocks)
			for range ids {
				textPosts = append(textPosts, revision.post)
			}
			blockIDs, texts = append(blockIDs, ids...), append(texts, recorded...)
		}
	}
	writes := &pgx.Batch{}
	if len(blockIDs) > 0 {
		writes.Queue(`
			insert into comment_block_texts (comment_id, block_id, revision, text)
			select t.post, t.id, $4, t.text from unnest($1::uuid[], $2::text[], $3::text[]) as t (post, id, text)
			on conflict (comment_id, block_id, revision) do update set text = excluded.text`,
			textPosts, blockIDs, texts, copiedRevision)
	}
	writes.Queue(`delete from comment_block_texts_owed where comment_id = any($1::uuid[]) and revision = $2`, read, copiedRevision)
	if err := tx.SendBatch(ctx, writes).Close(); err != nil {
		return nil, 0, fmt.Errorf("record the posts' texts: %w", err)
	}
	return posts, len(read), nil
}
