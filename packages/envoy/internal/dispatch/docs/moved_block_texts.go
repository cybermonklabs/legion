package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// movedTextsBatch is the most moved posts one tick's texts arm drains, and movedTextsBudget how
// long it goes on starting posts, as objectPassBatches bounds the object pass: the copy queues
// revision 1 of every indexed moved post, so a first deploy's whole queue never holds the
// block-index lease in one tick. A tick that leaves revisions of posts that stand queued is full,
// and the next comes blockIndexStep later.
const (
	movedTextsBatch  = 200
	movedTextsBudget = 2 * time.Second
)

// errTextsQueueGone is a read or write of comment_block_texts_owed that Postgres answered
// undefined_table: the build that deletes the message tables dropped the queue, which it drops
// only once it is empty, so the arm reads it as an empty queue.
var errTextsQueueGone = errors.New("the moved posts' block-text queue is gone")

// textsQueueGone answers errTextsQueueGone for err where Postgres answered undefined_table, and
// err otherwise.
func textsQueueGone(err error) error {
	if store.ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		return errTextsQueueGone
	}
	return err
}

// movedTextBlock is one block a queued revision of a moved post changed or removed, as the copy
// and the mirror list it in comment_block_texts_owed.blocks: its id, and the hash of its text
// (itemblocks.Hash), nil for a block the revision removed.
type movedTextBlock struct {
	BlockID    string  `json:"block_id"`
	TextSHA256 *string `json:"text_sha256"`
}

// movedTextRevision is one queued revision of a moved post: its number, the hash of the body it
// was indexed from (itemblocks.BodySHA256) and the blocks it changed or removed.
type movedTextRevision struct {
	revision int
	bodySum  string
	blocks   []movedTextBlock
}

// drainMovedBlockTexts is the block-index tick's texts arm. The copy and the mirror carry a moved
// post's blocks to its comment from the message side, which keeps no block texts, and SQL cannot
// split a body as itemblocks.Split does, so for each revision they make of a comment that stands
// they queue a row of comment_block_texts_owed, and this arm records the texts of that revision's
// blocks in comment_block_texts, as the comment's own index records them (refs.IndexItem). It
// writes no block, no body_sha256, no owed mark and no window, so it counts as no index; until it
// drains a revision, the readers fall back to the body.
//
// It reads the queue only while the catalog holds it, and reads a queue Postgres answers is gone
// (undefined_table) as empty too, since the drop can commit between the catalog's read and its
// own: the build that deletes the message tables drops it once it is empty, while this build may
// still serve. It drains at most movedTextsBatch posts (Service.movedTextsPosts where a test sets
// it) for movedTextsBudget, each in a transaction of its own (drainMovedPostTexts), counts the
// revisions it drained in tick.BlockTexts and answers whether it left revisions of posts that
// stand queued: a full batch, a budget run out, or a post it failed on, which it logs and leaves.
func (s *Service) drainMovedBlockTexts(ctx context.Context, tick *BlockIndexTick) (left bool, err error) {
	var queued bool
	if err := s.store.Pool.QueryRow(ctx, `select to_regclass('public.comment_block_texts_owed') is not null`).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the catalog holds the moved posts' block-text queue: %w", err)
	}
	if s.afterTextsQueueCheck != nil {
		s.afterTextsQueueCheck()
	}
	if !queued {
		return false, nil
	}
	limit := cmp.Or(s.movedTextsPosts, movedTextsBatch)
	rows, err := s.store.Pool.Query(ctx, `select distinct comment_id::text from comment_block_texts_owed order by 1 limit $1`, limit)
	if err == nil {
		var posts []string
		posts, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err == nil {
			return s.drainMovedPosts(ctx, tick, posts, len(posts) == limit)
		}
	}
	if err := textsQueueGone(err); !errors.Is(err, errTextsQueueGone) {
		return false, fmt.Errorf("list the moved posts with queued block texts: %w", err)
	}
	return false, nil
}

// drainMovedPosts drains each of posts in turn until movedTextsBudget has passed, and answers
// whether it left revisions of posts that stand queued: full, where posts was a full batch, or a
// post it did not reach or failed on.
func (s *Service) drainMovedPosts(ctx context.Context, tick *BlockIndexTick, posts []string, full bool) (left bool, err error) {
	deadline := time.Now().Add(movedTextsBudget)
	for index, post := range posts {
		if index > 0 && !time.Now().Before(deadline) {
			return true, nil
		}
		drained, err := s.drainMovedPostTexts(ctx, post)
		switch {
		case errors.Is(err, errTextsQueueGone):
			return false, nil
		case ctx.Err() != nil:
			return false, ctx.Err()
		case err != nil:
			s.log().Error("dispatch: block index could not record the block texts of a moved post",
				"comment", post, "error", LoggedError(err))
			left = true
		}
		tick.BlockTexts += drained
	}
	return left || full, nil
}

// drainMovedPostTexts drains every queued revision of moved post post, oldest first, in one
// transaction, under the comment's owner lock (refs.LockCommentOwners), which every writer of the
// post, the mirror's base writer among them, takes; a direct post has no owner lock, and is never
// edited or deleted. A post that is gone took its rows with it. For a post whose deleted_at is set
// it deletes its queued rows and records no text: the delete cleared every text the post holds,
// and a revision left queued would keep the queue from emptying. Otherwise, for each revision, it
// finds the body it was indexed from by its hash, the post's current body or a body its edits and
// its delete kept in post_body_history, splits it as the index splits a body, records the text of
// each block the revision changed, chosen by its text's hash, and a null text for each it removed,
// as refs.IndexItem records them, and deletes the revision's row. A revision whose body matches
// none is deleted with no text recorded and logged at WARN, so the queue still empties and the
// readers fall back to the body. It answers how many revisions it drained.
func (s *Service) drainMovedPostTexts(ctx context.Context, post string) (int, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := refs.LockCommentOwners(ctx, tx, []string{post}); err != nil {
		return 0, err
	}
	var deleted bool
	switch err := tx.QueryRow(ctx, `select deleted_at is not null from comments where id = $1`, post).Scan(&deleted); {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read moved post %s: %w", post, err)
	}
	if deleted {
		dropped, err := tx.Exec(ctx, `delete from comment_block_texts_owed where comment_id = $1`, post)
		if err != nil {
			return 0, textsQueueGone(err)
		}
		return int(dropped.RowsAffected()), tx.Commit(ctx)
	}

	rows, err := tx.Query(ctx, `
		select revision, body_sha256, blocks from comment_block_texts_owed
		where comment_id = $1 order by revision`, post)
	if err != nil {
		return 0, textsQueueGone(err)
	}
	revisions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (movedTextRevision, error) {
		var revision movedTextRevision
		err := row.Scan(&revision.revision, &revision.bodySum, &revision.blocks)
		return revision, err
	})
	if err != nil {
		return 0, textsQueueGone(err)
	}
	sums := make([]string, len(revisions))
	for index, revision := range revisions {
		sums[index] = revision.bodySum
	}
	rows, err = tx.Query(ctx, `
		select b.sum, b.body from (
			select encode(sha256(convert_to(t.body, 'UTF8')), 'hex') as sum, t.body from (
				select body from comments where id = $1
				union all
				select body from post_body_history where comment_id = $1
			) t
		) b
		where b.sum = any($2::text[])`, post, sums)
	if err != nil {
		return 0, fmt.Errorf("read the bodies of moved post %s: %w", post, err)
	}
	bodies := map[string]string{}
	var sum, body string
	if _, err := pgx.ForEachRow(rows, []any{&sum, &body}, func() error {
		bodies[sum] = body
		return nil
	}); err != nil {
		return 0, fmt.Errorf("read the bodies of moved post %s: %w", post, err)
	}

	writes := &pgx.Batch{}
	for _, revision := range revisions {
		body, found := bodies[revision.bodySum]
		if !found {
			s.log().Warn("dispatch: block index found no body of a moved post's queued revision; it records no text of the revision",
				"comment", post, "revision", revision.revision)
		} else if ids, texts := movedBlockTexts(itemblocks.Split(body), revision.blocks); len(ids) > 0 {
			writes.Queue(`
				insert into comment_block_texts (comment_id, block_id, revision, text)
				select $1::uuid, t.id, $2, t.text from unnest($3::text[], $4::text[]) as t (id, text)
				on conflict (comment_id, block_id, revision) do update set text = excluded.text`,
				post, revision.revision, ids, texts)
		}
		writes.Queue(`delete from comment_block_texts_owed where comment_id = $1 and revision = $2`, post, revision.revision)
	}
	if err := tx.SendBatch(ctx, writes).Close(); err != nil {
		return 0, textsQueueGone(err)
	}
	return len(revisions), tx.Commit(ctx)
}

// movedBlockTexts is the text each block of listed holds in blocks, a body's split, by its text's
// hash as a message block's text is chosen (the first block of that hash), and nil for a block
// the revision removed. A block whose hash no block of the body holds, which no revision the copy
// or the mirror queues lists, takes no row, and the readers fall back to the body for it.
func movedBlockTexts(blocks []itemblocks.Block, listed []movedTextBlock) (ids []string, texts []*string) {
	for _, block := range listed {
		if block.TextSHA256 == nil {
			ids, texts = append(ids, block.BlockID), append(texts, nil)
			continue
		}
		for index := range blocks {
			if blocks[index].Hash == *block.TextSHA256 {
				ids, texts = append(ids, block.BlockID), append(texts, &blocks[index].Text)
				break
			}
		}
	}
	return ids, texts
}

// copiedRevision is the revision the copy (20261223091206_comment_block_state_copy) queues of each
// moved post the base indexed, the one DrainCopiedBlockTexts drains.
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

// DrainCopiedBlockTexts records the block texts of the revisions the copy queued (copiedRevision).
// envoy-dispatch migrate runs it after the migrations, before any release-1 process serves: until
// a revision is recorded, a base process reads each block of its post by the comment's address
// with no text and refuses a quote of it, and the texts arm, at most movedTextsBatch posts a tick
// and only in a tick a release-1 process wins, would leave a large project's queue for many ticks.
// It drains the posts that hold copiedRevision movedTextsBatch at a time, in id order, each batch
// in a transaction of its own (drainCopiedBatch), and answers how many revisions it drained. It
// stops at the first error, ctx's among them, leaving the rest to the arm.
func DrainCopiedBlockTexts(ctx context.Context, pool *store.Pool) (drained int, err error) {
	// The nil uuid sorts before every comment's id.
	after := "00000000-0000-0000-0000-000000000000"
	for {
		posts, revisions, err := drainCopiedBatch(ctx, pool, after)
		if err != nil {
			return drained, fmt.Errorf("record the copied block texts of the moved posts past %s: %w", after, err)
		}
		drained += revisions
		if len(posts) < movedTextsBatch {
			return drained, nil
		}
		after = posts[len(posts)-1]
	}
}

// drainCopiedBatch drains copiedRevision of the first movedTextsBatch posts past after that hold
// it, in one transaction of the same statements however many posts it holds, since the migrate
// step waits for each round trip. It lists the posts, takes their owner locks as the arm takes one
// post's (refs.LockCommentOwners: the owners in one statement, in the key-hash order every owner
// lock takes, and the rows of the posts no owner holds in id order), reads their revisions and
// bodies (selectCopiedTexts), splits each body as the index splits a body and chooses each listed
// block's text by its hash (movedBlockTexts), then records every text in one insert and deletes the
// revisions it read in one delete. A deleted post's revision is deleted with no text recorded, as
// the arm deletes it, and so is a revision whose body matches none, which it logs at WARN. A later
// revision, which a base edit queues, stays for the arm. It takes no lease: an arm that drains one
// of the posts beside it, in a release-1 process that serves while migrate runs again, waits for
// the post's owner lock and then finds its row gone. It answers the posts it listed and how many
// revisions it drained.
func drainCopiedBatch(ctx context.Context, pool *store.Pool, after string) (posts []string, drained int, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		select comment_id::text from comment_block_texts_owed
		where comment_id > $1::uuid and revision = $2
		order by comment_id limit $3`, after, copiedRevision, movedTextsBatch)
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
	if err := refs.LockCommentOwners(ctx, tx, posts); err != nil {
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
	var textPosts, blockIDs []string
	var texts []*string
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
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return posts, len(read), nil
}
