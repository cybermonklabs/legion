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

type movedTextBlock struct {
	BlockID    string `json:"block_id"`
	TextSHA256 string `json:"text_sha256"`
}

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

const copiedRevision = 1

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
