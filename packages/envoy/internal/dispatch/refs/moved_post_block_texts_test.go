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
// message_block_state and message_blocks, each write in a transaction of its own. The bridge
// carries the message and its text to the comment with the same id, and no block of it.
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

// copy makes the message's comment anew, as the copy makes one of a message the base wrote, indexed
// and linked before this release's migrations: with the message's blocks and references.
func (p *basePost) copy() {
	p.t.Helper()
	p.commit("copy the message", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from comments where id = $1::uuid`, p.id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select message_comments_make(array[$1::uuid])`, p.id)
		return err
	})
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

// edit is the base's edit of the message to body.
func (p *basePost) edit(body string) {
	p.t.Helper()
	p.commit("edit the base's message", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update messages set body = $2, edited_at = now() where id = $1::uuid`, p.id, body)
		return err
	})
}

// index is the comment's own index of body, as the block-index tick makes it.
func (p *basePost) index(body string) {
	p.t.Helper()
	p.commit("index the comment", func(ctx context.Context, tx pgx.Tx) error {
		_, err := IndexItem(ctx, tx, ItemComment, p.id, body, testOrigins, time.Now(), nil, nil)
		return err
	})
}

// blockReads is what each of the three readers of a block's text gives for a block, at a revision
// for the pinned one: CurrentItemBlockText, ItemBlockAt (nil where the revision does not hold the
// block) and BlockTexts (nil where it has no entry).
type blockReads struct {
	current string
	pinned  *string
	batched *string
}

// read is block's reads under kind: by the comment's address, or by the message's.
func (p *basePost) read(kind ItemKind, block string, revision int) blockReads {
	p.t.Helper()
	ctx := context.Background()
	node := itemBlockNodeID(kind, p.id, block)
	var reads blockReads
	var err error
	if reads.current, err = CurrentItemBlockText(ctx, p.database.Pool, kind, node); err != nil {
		p.t.Fatalf("read the current text of %s: %v", node, err)
	}
	at, err := ItemBlockAt(ctx, p.database.Pool, kind, p.id, block, revision)
	if err != nil {
		p.t.Fatalf("read %s at revision %d: %v", node, revision, err)
	}
	reads.pinned = at.Text
	target := Target{Kind: kind.BlockKind(), ID: node}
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
// gives each block of want its text by either address, and gives a block want maps to "" none.
func (p *basePost) requireTexts(step string, revision int, want map[string]string) {
	p.t.Helper()
	if got := p.revision(); got != revision {
		p.t.Fatalf("%s: the comment stands at revision %d, want %d", step, got, revision)
	}
	for _, block := range slices.Sorted(maps.Keys(want)) {
		text, wantHeld := want[block], "<none>"
		if text != "" {
			wantHeld = fmt.Sprintf("%q", text)
		}
		for _, kind := range []ItemKind{ItemComment, ItemMessage} {
			reads := p.read(kind, block, revision)
			if reads.current != text || textOrNone(reads.pinned) != wantHeld || textOrNone(reads.batched) != wantHeld {
				p.t.Errorf("%s: %s of the %s reads current %q, pinned at %d %s, batched %s; want %s from each",
					step, block, kind, reads.current, revision, textOrNone(reads.pinned), textOrNone(reads.batched), wantHeld)
			}
		}
	}
}

// A block of a moved post reads its comment's recorded text, by the comment's address and by the
// message's, through CurrentItemBlockText, ItemBlockAt and BlockTexts alike. The base's own blocks
// of the message reach none of them, a base edit reads once the comment is indexed again, and a
// read pinned to an older revision keeps the text recorded there. A deleted post gives no text at
// any revision, before the comment's index of the empty text and after it.
func TestABlockOfAMovedPostReadsItsCommentsText(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commitFixture(t, database, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
	})
	post := newBasePost(t, database, "CORE-1", "Alpha.\n\nBravo.\n\nCharlie.")
	post.requireTexts("before the comment's index", 0, map[string]string{"b1": "", "b2": "", "b3": ""})
	post.index("Alpha.\n\nBravo.\n\nCharlie.")
	post.requireTexts("once the comment is indexed", 1, map[string]string{"b1": "Alpha.", "b2": "Bravo.", "b3": "Charlie."})

	const edited = "Alpha, again.\n\nBravo."
	post.edit(edited)
	post.index(edited)
	post.requireTexts("after the base's edit", 2, map[string]string{"b1": "Alpha, again.", "b2": "Bravo.", "b3": ""})
	if text := textOrNone(post.read(ItemMessage, "b1", 1).pinned); text != `"Alpha."` {
		t.Errorf("b1 pinned at revision 1 reads %s after the base's edit, want the text it had there", text)
	}

	post.commit("delete the base's message", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update messages set body = '', deleted_at = now(), deleted_by = author where id = $1::uuid`, post.id)
		return err
	})
	requireNone := func(step string) {
		t.Helper()
		for revision := 1; revision <= 3; revision++ {
			for _, block := range []string{"b1", "b2", "b3"} {
				if reads := post.read(ItemComment, block, revision); reads.current != "" || reads.pinned != nil || reads.batched != nil {
					t.Errorf("%s: %s reads current %q, pinned at %d %s, batched %s, want none", step, block, reads.current, revision, textOrNone(reads.pinned), textOrNone(reads.batched))
				}
			}
		}
	}
	requireNone("after the base's delete")
	post.index("")
	requireNone("after the index of the deleted post")
}
