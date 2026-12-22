package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// basePost is an issue message as the release before this one writes it: by SQL into messages,
// message_block_state and message_blocks, each write in a transaction of its own, which the
// mirror carries to the comment with the same id. A carried write bumps the comment's revision
// once and queues the blocks it changed or removed for the texts arm, which no test here runs.
type basePost struct {
	t        *testing.T
	database *store.Store
	id       string
}

func (p *basePost) commit(what string, write func(ctx context.Context, tx pgx.Tx) error) {
	p.t.Helper()
	ctx := context.Background()
	tx, err := p.database.Pool.Begin(ctx)
	if err != nil {
		p.t.Fatalf("%s: begin: %v", what, err)
	}
	defer tx.Rollback(ctx)
	if err := write(ctx, tx); err != nil {
		p.t.Fatalf("%s: %v", what, err)
	}
	if err := tx.Commit(ctx); err != nil {
		p.t.Fatalf("%s: commit: %v", what, err)
	}
}

// newBasePost writes the message and the base's index of its body, one block for each block the
// body splits into, b1 onwards.
func newBasePost(t *testing.T, database *store.Store, issueKey, body string) *basePost {
	t.Helper()
	p := &basePost{t: t, database: database}
	p.commit("write the base's message", func(ctx context.Context, tx pgx.Tx) error {
		if err := p.insertMessage(ctx, tx, issueKey, body); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into message_block_state (message_id, body_sha256) values ($1::uuid, $2)
			on conflict (message_id) do update set body_sha256 = excluded.body_sha256, owed_at = null`, p.id, itemblocks.BodySHA256(body)); err != nil {
			return err
		}
		ids := make([]string, len(itemblocks.Split(body)))
		for index := range ids {
			ids[index] = fmt.Sprintf("b%d", index+1)
		}
		return p.writeBlocks(ctx, tx, body, ids)
	})
	return p
}

// newBaseMessage writes the message alone, as the base stored one before its index read blocks.
func newBaseMessage(t *testing.T, database *store.Store, issueKey, body string) *basePost {
	t.Helper()
	p := &basePost{t: t, database: database}
	p.commit("write the base's message", func(ctx context.Context, tx pgx.Tx) error {
		return p.insertMessage(ctx, tx, issueKey, body)
	})
	return p
}

func (p *basePost) insertMessage(ctx context.Context, tx pgx.Tx, issueKey, body string) error {
	return tx.QueryRow(ctx, `insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text`,
		issueKey, body).Scan(&p.id)
}

// cite writes the base's mention of the node toKind toID: the message's own refs row, and the
// link of its block block where block is not "".
func (p *basePost) cite(block, toKind, toID string) {
	p.t.Helper()
	p.commit("write the base's mention", func(ctx context.Context, tx pgx.Tx) error {
		if block != "" {
			if _, err := tx.Exec(ctx, `
				insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id)
				values ($1::uuid, $2, 'message/' || $1 || '#' || $2, $3, $4)`, p.id, block, toKind, toID); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, $2, $3)`, p.id, toKind, toID)
		return err
	})
}

// writeBlocks writes one message_blocks row for each block of body, under the id ids holds at its
// position: a new block, or one whose text changed, takes the write's time as its changed_at, and
// every other moves its position alone, as the base's index writes them.
func (p *basePost) writeBlocks(ctx context.Context, tx pgx.Tx, body string, ids []string) error {
	for index, block := range itemblocks.Split(body) {
		if _, err := tx.Exec(ctx, `
			insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ($1::uuid, $2, 'message/' || $1 || '#' || $2, $3, $4, $5, $6, now(), now())
			on conflict (message_id, block_id) do update set
				position = excluded.position, type = excluded.type, text_sha256 = excluded.text_sha256, excerpt = excluded.excerpt,
				changed_at = case when message_blocks.text_sha256 is distinct from excluded.text_sha256 then excluded.changed_at else message_blocks.changed_at end,
				removed_at = null`,
			p.id, ids[index], index, block.Type, block.Hash, BlockExcerpt(block.Text, testOrigins)); err != nil {
			return err
		}
	}
	return nil
}

// edit is the base's edit of the message to body, its blocks under ids, and the removal of the
// blocks removed names.
func (p *basePost) edit(body string, ids []string, removed ...string) {
	p.t.Helper()
	p.commit("edit the base's message", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update messages set body = $2, edited_at = now() where id = $1::uuid`, p.id, body); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update message_block_state set body_sha256 = $2, owed_at = null where message_id = $1::uuid`, p.id, itemblocks.BodySHA256(body)); err != nil {
			return err
		}
		if err := p.writeBlocks(ctx, tx, body, ids); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update message_blocks set position = null, removed_at = now() where message_id = $1::uuid and block_id = any($2)`, p.id, removed)
		return err
	})
}

// recordTexts records, as the texts arm records a revision it drains, each block's text at
// revision, and takes the revision off the queue.
func (p *basePost) recordTexts(revision int, texts map[string]string) {
	p.t.Helper()
	p.commit("record the texts of a carried revision", func(ctx context.Context, tx pgx.Tx) error {
		for block, text := range texts {
			if _, err := tx.Exec(ctx, `insert into comment_block_texts (comment_id, block_id, revision, text) values ($1::uuid, $2, $3, $4)`,
				p.id, block, revision, text); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `delete from comment_block_texts_owed where comment_id = $1::uuid and revision = $2`, p.id, revision)
		return err
	})
}

// editAsComment is an edit of the comment through its own route: the new body, and the comment's
// index of it, which records the text of each block it changed at its own revision at once.
func (p *basePost) editAsComment(body string) {
	p.t.Helper()
	p.commit("edit the comment through its route", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update comments set body = $2, edited_at = now() where id = $1::uuid`, p.id, body); err != nil {
			return err
		}
		_, err := IndexItem(ctx, tx, ItemComment, p.id, body, testOrigins, time.Now(), nil, nil)
		return err
	})
}

// read is what each of the three readers of a block's text gives for block, at revision for the
// pinned one: CurrentItemBlockText, ItemBlockAt (nil where the revision does not hold the block)
// and BlockTexts (nil where it has no entry).
type blockReads struct {
	current string
	pinned  *string
	batched *string
}

func (p *basePost) read(block string, revision int) blockReads {
	p.t.Helper()
	ctx := context.Background()
	node := itemBlockNodeID(ItemComment, p.id, block)
	var reads blockReads
	var err error
	if reads.current, err = CurrentItemBlockText(ctx, p.database.Pool, ItemComment, node); err != nil {
		p.t.Fatalf("read the current text of %s: %v", node, err)
	}
	at, err := ItemBlockAt(ctx, p.database.Pool, ItemComment, p.id, block, revision)
	if err != nil {
		p.t.Fatalf("read %s at revision %d: %v", node, revision, err)
	}
	reads.pinned = at.Text
	target := Target{Kind: ItemComment.BlockKind(), ID: node}
	texts, _, err := BlockTexts(ctx, p.database.Pool, model.Actor{}, []Target{target})
	if err != nil {
		p.t.Fatalf("read the batched text of %s: %v", node, err)
	}
	if text, held := texts[target]; held {
		reads.batched = &text
	}
	return reads
}

// revision is the comment's current revision.
func (p *basePost) revision() int {
	p.t.Helper()
	at, err := ItemBlockAt(context.Background(), p.database.Pool, ItemComment, p.id, "b1", 0)
	if err != nil {
		p.t.Fatalf("read the revision of comment %s: %v", p.id, err)
	}
	return at.Current
}

func textOrNone(text *string) string {
	if text == nil {
		return "<none>"
	}
	return fmt.Sprintf("%q", *text)
}

// requireTexts fails unless, at the comment's current revision, which is revision, every reader
// gives each block of want its text, and gives a block want maps to "" none.
func (p *basePost) requireTexts(step string, revision int, want map[string]string) {
	p.t.Helper()
	if got := p.revision(); got != revision {
		p.t.Fatalf("%s: the comment stands at revision %d, want %d", step, got, revision)
	}
	for _, block := range slices.Sorted(maps.Keys(want)) {
		reads, text := p.read(block, revision), want[block]
		wantHeld := "<none>"
		if text != "" {
			wantHeld = fmt.Sprintf("%q", text)
		}
		if reads.current != text || textOrNone(reads.pinned) != wantHeld || textOrNone(reads.batched) != wantHeld {
			p.t.Errorf("%s: %s reads current %q, pinned at %d %s, batched %s; want %s from each",
				step, block, reads.current, revision, textOrNone(reads.pinned), textOrNone(reads.batched), wantHeld)
		}
	}
}

// requirePinned fails unless ItemBlockAt gives block at revision want, "" for none.
func (p *basePost) requirePinned(step, block string, revision int, want string) {
	p.t.Helper()
	wantHeld := "<none>"
	if want != "" {
		wantHeld = fmt.Sprintf("%q", want)
	}
	if got := textOrNone(p.read(block, revision).pinned); got != wantHeld {
		p.t.Errorf("%s: %s pinned at revision %d reads %s, want %s", step, block, revision, got, wantHeld)
	}
}

// Each reader of a moved post's block text in refs - CurrentItemBlockText, ItemBlockAt and
// BlockTexts - judges each block by its own changed_revision: a block whose text the comment
// side records at that revision reads it, and one whose revision the texts arm has not drained
// reads the current body's split, so a base edit still queued and a comment-route edit after it
// leave every block with the text the post holds now. A block a base edit removed has no current
// text, and a read pinned to the post's current revision answers that the revision does not hold
// it, whether or not the arm recorded the removal; a read pinned to an older revision reads the
// latest text recorded at or before it. A deleted post gives no text at any revision.
func TestEachReaderJudgesEachBlockOfAMovedPostByItsOwnRevision(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	post := newBasePost(t, database, "CORE-1", "Alpha.\n\nBravo.\n\nCharlie.")
	post.recordTexts(1, map[string]string{"b1": "Alpha.", "b2": "Bravo.", "b3": "Charlie."})
	post.requireTexts("as the base wrote it and the arm drained it", 1, map[string]string{"b1": "Alpha.", "b2": "Bravo.", "b3": "Charlie."})

	// R1, the base's edit of b1, is queued: no text is recorded at its revision.
	post.edit("Alpha, again.\n\nBravo.\n\nCharlie.", []string{"b1", "b2", "b3"})
	post.requireTexts("after the base's edit R1, queued", 2, map[string]string{"b1": "Alpha, again.", "b2": "Bravo.", "b3": "Charlie."})

	// R2, the comment route's edit of b2, records b2's text at its revision at once.
	post.editAsComment("Alpha, again.\n\nBravo, again.\n\nCharlie.")
	post.requireTexts("after the comment route's edit R2", 3, map[string]string{"b1": "Alpha, again.", "b2": "Bravo, again.", "b3": "Charlie."})
	post.requirePinned("after R2", "b1", 1, "Alpha.")
	post.requirePinned("after R2", "b2", 2, "Bravo.")
	post.requirePinned("after R2", "b1", 2, "Alpha, again.")

	// The base's edit that removes b3, queued.
	post.edit("Alpha, again.\n\nBravo, again.", []string{"b1", "b2"}, "b3")
	post.requireTexts("after the base's edit that removes b3, queued", 4, map[string]string{"b1": "Alpha, again.", "b2": "Bravo, again.", "b3": ""})
	post.requirePinned("after the removal", "b3", 3, "Charlie.")

	// The base's delete, before its index of the empty body takes the blocks out of the post.
	post.commit("delete the base's message", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update messages set body = '', deleted_at = now(), deleted_by = author where id = $1::uuid`, post.id)
		return err
	})
	post.requireTexts("after the base's delete", 4, map[string]string{"b1": "", "b2": "", "b3": ""})
	for revision := 1; revision <= 4; revision++ {
		for _, block := range []string{"b1", "b2", "b3"} {
			post.requirePinned("after the delete", block, revision, "")
		}
	}
}
