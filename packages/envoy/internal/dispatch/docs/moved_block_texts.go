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

const movedTextsBatch = 200

const droppedCommentsNamed = 5

type movedTextBlock struct {
	BlockID    string `json:"block_id"`
	TextSHA256 string `json:"text_sha256"`
}

func movedBlockTexts(ctx context.Context, body string, listed []movedTextBlock) (ids, texts []string, err error) {
	hashes := make([]string, len(listed))
	for index, block := range listed {
		hashes[index] = block.TextSHA256
	}
	if spans, ok := itemblocks.Place(body, hashes); ok {
		for index, span := range spans {
			ids, texts = append(ids, listed[index].BlockID), append(texts, body[span.From:span.To])
		}
		return ids, texts, nil
	}
	blocks, err := itemblocks.Split(ctx, nil, body)
	if err != nil {
		return nil, nil, err
	}
	for _, block := range listed {
		for index := range blocks {
			if blocks[index].Hash == block.TextSHA256 {
				ids, texts = append(ids, block.BlockID), append(texts, blocks[index].Text)
				break
			}
		}
	}
	return ids, texts, nil
}

const copiedRevision = 1

const selectCopiedTexts = `
	select o.comment_id::text, c.deleted_at is not null, (
	         select jsonb_agg(l.block order by b.position, l.place)
	         from jsonb_array_elements(o.blocks) with ordinality l (block, place)
	         left join comment_blocks b on b.comment_id = o.comment_id and b.block_id = l.block->>'block_id'),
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

type droppedTexts struct {
	comment string
	blocks  int
}

type drainedBatch struct {
	posts     []string
	revisions int
	dropped   []droppedTexts
}

type copiedTextRevision struct {
	post    string
	deleted bool
	blocks  []movedTextBlock
	body    *string
}

// DrainCopiedBlockTexts records the block texts of the revisions the copy queued
// (comment_block_texts_owed), which SQL cannot, since it cannot find the blocks of a body.
// envoy-dispatch migrate runs it after the copy and before it marks the copy done, so before
// any process of this build serves. No later write queues a revision: only a comment made from an
// indexed message owes one, and once the copy has ended every message has its comment.
//
// A block is recorded only where its text stands in the body by the hash the message's build stored
// (itemblocks.Place), or where the split of today gives a block of that hash, and a post only where one of its stored texts has the queued sum. Search finds no other
// block's text, so the pass ends with one warning that counts those blocks and their posts and names
// the first droppedCommentsNamed of the posts.
//
// It drains the queued posts movedTextsBatch at a time, in id order, each batch in a transaction of
// its own (drainCopiedBatch), and answers how many revisions it drained. It stops at the first
// error, ctx's among them, and a later run goes on from the posts still queued.
func DrainCopiedBlockTexts(ctx context.Context, pool *store.Pool) (drained int, err error) {
	var dropped []droppedTexts
	defer func() { warnOfDroppedTexts(dropped) }()
	after := "00000000-0000-0000-0000-000000000000"
	for {
		batch, last, err := drainCopiedBatch(ctx, pool, after)
		if err != nil {
			return drained, fmt.Errorf("record the copied block texts of the moved posts past %s: %w", after, err)
		}
		drained, dropped = drained+batch.revisions, append(dropped, batch.dropped...)
		if last {
			return drained, nil
		}
		after = batch.posts[len(batch.posts)-1]
	}
}

func warnOfDroppedTexts(dropped []droppedTexts) {
	if len(dropped) == 0 {
		return
	}
	blocks := 0
	var named []string
	for _, post := range dropped {
		blocks += post.blocks
		if len(named) < droppedCommentsNamed {
			named = append(named, post.comment)
		}
	}
	slog.Default().Warn("dispatch: the migrate step recorded no text of these blocks of copied posts, so search does not find them",
		"blocks", blocks, "posts", len(dropped), "comments", named)
}

func drainCopiedBatch(ctx context.Context, pool *store.Pool, after string) (batch drainedBatch, last bool, err error) {
	limit := movedTextsBatch
	err = store.InMovedPostsBatch(ctx, pool, "the drain of the copied block texts", func(tx pgx.Tx) error {
		batch, err = drainCopiedPosts(ctx, tx, after, limit)
		if errors.Is(err, store.ErrLockBound) {
			limit = max(limit/2, 1)
		}
		return err
	})
	if err != nil {
		return drainedBatch{}, false, err
	}
	return batch, len(batch.posts) < limit, nil
}

func drainCopiedPosts(ctx context.Context, tx pgx.Tx, after string, limit int) (drainedBatch, error) {
	rows, err := tx.Query(ctx, `
		select comment_id::text from comment_block_texts_owed
		where comment_id > $1::uuid and revision = $2
		order by comment_id limit $3`, after, copiedRevision, limit)
	if err != nil {
		return drainedBatch{}, fmt.Errorf("list the posts: %w", err)
	}
	posts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return drainedBatch{}, fmt.Errorf("list the posts: %w", err)
	}
	if len(posts) == 0 {
		return drainedBatch{}, nil
	}
	if err := refs.LockCommentOwnersWithin(ctx, tx, posts, store.MovedPostsLockBound); err != nil {
		return drainedBatch{}, err
	}
	rows, err = tx.Query(ctx, selectCopiedTexts, posts, copiedRevision)
	if err != nil {
		return drainedBatch{}, fmt.Errorf("read the posts' revisions: %w", err)
	}
	revisions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (copiedTextRevision, error) {
		var revision copiedTextRevision
		err := row.Scan(&revision.post, &revision.deleted, &revision.blocks, &revision.body)
		return revision, err
	})
	if err != nil {
		return drainedBatch{}, fmt.Errorf("read the posts' revisions: %w", err)
	}

	read := make([]string, len(revisions))
	var dropped []droppedTexts
	var textPosts, blockIDs, texts []string
	for index, revision := range revisions {
		read[index] = revision.post
		if revision.deleted {
			continue
		}
		var ids, recorded []string
		if revision.body != nil {
			if ids, recorded, err = movedBlockTexts(ctx, *revision.body, revision.blocks); err != nil {
				return drainedBatch{}, fmt.Errorf("divide the text of post %s: %w", revision.post, err)
			}
		}
		for range ids {
			textPosts = append(textPosts, revision.post)
		}
		blockIDs, texts = append(blockIDs, ids...), append(texts, recorded...)
		if lost := len(revision.blocks) - len(ids); lost > 0 {
			dropped = append(dropped, droppedTexts{comment: revision.post, blocks: lost})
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
		return drainedBatch{}, fmt.Errorf("record the posts' texts: %w", err)
	}
	return drainedBatch{posts: posts, revisions: len(read), dropped: dropped}, nil
}
