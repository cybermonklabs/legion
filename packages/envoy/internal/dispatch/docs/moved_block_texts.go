package docs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const movedTextsBatch = 200

// movedTextsWait is how long one batch waits for its posts' owners. A server with no migrate step of its
// own serves nothing before the drain ends, so a lock that is never given back must end its start.
const movedTextsWait = time.Minute

const droppedCommentsNamed = 5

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
// (comment_block_texts_owed), which SQL cannot, since it cannot split a body as itemblocks.Split
// does. envoy-dispatch migrate runs it after the copy and before it marks the copy done, and so does
// a server with no migrate step of its own, before it serves. No later write queues a revision: only
// a comment made from an indexed message owes one, and once the copy has ended every message has its
// comment.
//
// A block is recorded only where the split of today gives a block of the hash the message's build
// stored, and a post only where one of its stored texts has the queued sum. Search finds no other
// block's text, so the pass ends with one warning that counts those blocks and their posts and names
// the first droppedCommentsNamed of the posts.
//
// It drains the queued posts movedTextsBatch at a time, in id order, each batch as a step of its own
// (drainCopiedBatch), and half as many at a time once a step was stopped at its limit. It answers how
// many revisions it drained. It stops at each other error, ctx's among them, and a later run goes on
// from the posts still queued.
func DrainCopiedBlockTexts(ctx context.Context, pool *store.Pool) (drained int, err error) {
	var dropped []droppedTexts
	defer func() { warnOfDroppedTexts(dropped) }()
	ctx = store.WithBackgroundPass(ctx)
	after, size := "00000000-0000-0000-0000-000000000000", movedTextsBatch
	for {
		batch, last, err := drainCopiedBatch(ctx, pool, after, size)
		if stoppedAtLimit(err) && size > 1 {
			size /= 2
			continue
		}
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

func drainCopiedBatch(ctx context.Context, pool *store.Pool, after string, size int) (batch drainedBatch, last bool, err error) {
	var posts []string
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "moved-texts", Wait: movedTextsWait, OutsidePlaces: true,
		Opening: func(ctx context.Context, tx pgx.Tx, most int) (err error) {
			limit := size
			if most > 0 {
				limit = min(limit, most)
			}
			if posts, err = nextCopiedPosts(ctx, tx, after, limit); err != nil {
				return err
			}
			last = len(posts) < limit
			return refs.LockCommentOwners(ctx, tx, posts)
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			batch, err = drainCopiedPosts(ctx, tx, posts)
			return err
		},
	})
	if err != nil {
		return drainedBatch{}, false, err
	}
	return batch, last, nil
}

func nextCopiedPosts(ctx context.Context, tx pgx.Tx, after string, limit int) ([]string, error) {
	rows, err := tx.Query(ctx, `
		select comment_id::text from comment_block_texts_owed
		where comment_id > $1::uuid and revision = $2
		order by comment_id limit $3`, after, copiedRevision, limit)
	if err != nil {
		return nil, fmt.Errorf("list the posts: %w", err)
	}
	posts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the posts: %w", err)
	}
	return posts, nil
}

func drainCopiedPosts(ctx context.Context, tx pgx.Tx, posts []string) (drainedBatch, error) {
	if len(posts) == 0 {
		return drainedBatch{}, nil
	}
	rows, err := tx.Query(ctx, selectCopiedTexts, posts, copiedRevision)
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
		var blocks []itemblocks.Block
		if revision.body != nil {
			blocks = itemblocks.Split(*revision.body)
		}
		ids, recorded := movedBlockTexts(blocks, revision.blocks)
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
