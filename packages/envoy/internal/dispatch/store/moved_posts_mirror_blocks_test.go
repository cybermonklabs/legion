package store_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// mirrorOrigins are the origins the moved posts' indexes cut their excerpts around.
var mirrorOrigins = text.NewOrigins("https://dispatch.example")

// mirrorPosts is a database the block tests write moved posts on, as both builds write them: the
// base by its message routes and its message index, release 1 by its comment routes and its
// comment index, each in a transaction of its own.
type mirrorPosts struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
}

const (
	mirrorAlice = `{"kind":"user","id":"alice"}`
	mirrorBob   = `{"kind":"user","id":"bob"}`
)

func newMirrorPosts(t *testing.T, database *store.Store) *mirrorPosts {
	t.Helper()
	p := &mirrorPosts{t: t, ctx: context.Background(), database: database}
	p.write("write the issue", func(tx pgx.Tx) error {
		if _, err := tx.Exec(p.ctx, `insert into projects (key, name, default_assignee) values ('MIRROR', 'Mirror', 'alice')`); err != nil {
			return err
		}
		_, err := tx.Exec(p.ctx, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('MIRROR-1', 'MIRROR', 1, 'Mirror', $1, 'U0001')`, mirrorAlice)
		return err
	})
	return p
}

// write runs write in a transaction of its own and commits it.
func (p *mirrorPosts) write(what string, write func(tx pgx.Tx) error) {
	p.t.Helper()
	tx, err := p.database.Pool.Begin(p.ctx)
	if err != nil {
		p.t.Fatalf("%s: begin: %v", what, err)
	}
	if err := write(tx); err != nil {
		_ = tx.Rollback(p.ctx)
		p.t.Fatalf("%s: %v", what, err)
	}
	if err := tx.Commit(p.ctx); err != nil {
		p.t.Fatalf("%s: commit: %v", what, err)
	}
}

// basePost writes a message on the issue and the base's index of it, as its message route does
// (storetest.IndexBaseMessage).
func (p *mirrorPosts) basePost(id, body string) {
	p.t.Helper()
	p.write("the base's post "+id, func(tx pgx.Tx) error {
		if _, err := tx.Exec(p.ctx, `insert into messages (id, issue_key, author, body) values ($1, 'MIRROR-1', $2, $3)`, id, mirrorAlice, body); err != nil {
			return err
		}
		return storetest.IndexBaseMessage(p.ctx, tx, id, time.Now(), mirrorOrigins)
	})
}

// baseEdit is the base's edit of message id: the body it replaces kept, the new body and the
// index of it, as PATCH /api/v1/messages/{id} writes them.
func (p *mirrorPosts) baseEdit(id, body string) {
	p.t.Helper()
	p.write("the base's edit of "+id, func(tx pgx.Tx) error {
		if _, err := tx.Exec(p.ctx, `insert into post_body_history (message_id, body, edited_by) select id, body, $2 from messages where id = $1`,
			id, mirrorAlice); err != nil {
			return err
		}
		if _, err := tx.Exec(p.ctx, `update messages set body = $2, edited_at = now() where id = $1`, id, body); err != nil {
			return err
		}
		return storetest.IndexBaseMessage(p.ctx, tx, id, time.Now(), mirrorOrigins)
	})
}

// releaseOneEdit is release 1's edit of comment id, as its comment route writes it.
func (p *mirrorPosts) releaseOneEdit(id, body string) {
	p.t.Helper()
	p.write("release 1's edit of "+id, func(tx pgx.Tx) error {
		if _, err := tx.Exec(p.ctx, `insert into post_body_history (comment_id, body, edited_by) select id, body, $2 from comments where id = $1`,
			id, mirrorBob); err != nil {
			return err
		}
		if _, err := tx.Exec(p.ctx, `update comments set body = $2, edited_at = now() where id = $1`, id, body); err != nil {
			return err
		}
		_, err := refs.IndexItem(p.ctx, tx, refs.ItemComment, id, body, mirrorOrigins, time.Now(), nil, nil)
		return err
	})
}

// deleteOn is a delete of post id through the routes of kind, as api's clearDeletedPostBody
// writes it for a comment and the base's message route for a message: the body kept, the row
// cleared and stamped, the index of the empty body, and the copies of the body that do not follow
// the row taken out of them (refs.TombstoneItem, storetest.TombstoneBaseMessage).
func (p *mirrorPosts) deleteOn(kind refs.ItemKind, id string) {
	p.t.Helper()
	items, column := "comments", "comment_id"
	if kind == refs.ItemMessage {
		items, column = "messages", "message_id"
	}
	p.write(fmt.Sprintf("the delete of %s %s", kind, id), func(tx pgx.Tx) error {
		if _, err := tx.Exec(p.ctx, `insert into post_body_history (`+column+`, body, edited_by) select id, body, $2 from `+items+` where id = $1`,
			id, mirrorAlice); err != nil {
			return err
		}
		if _, err := tx.Exec(p.ctx, `update `+items+` set body = '', deleted_at = now(), deleted_by = $2 where id = $1`, id, mirrorAlice); err != nil {
			return err
		}
		if kind == refs.ItemMessage {
			if err := storetest.IndexBaseMessage(p.ctx, tx, id, time.Now(), mirrorOrigins); err != nil {
				return err
			}
			return storetest.TombstoneBaseMessage(p.ctx, tx, id)
		}
		if _, err := refs.IndexItem(p.ctx, tx, kind, id, "", mirrorOrigins, time.Now(), nil, nil); err != nil {
			return err
		}
		return store.RunWrite(p.ctx, tx, func(b *store.WriteBatch) error { return refs.TombstoneItem(b, kind, id) })
	})
	if kind == refs.ItemMessage {
		// The mirror of a base delete takes the post's queued revisions with its texts; a release-1
		// delete leaves them to the texts arm, which deletes a deleted post's rows recording nothing.
		if queued := p.value(p.t, `select count(*)::text from comment_block_texts_owed where comment_id = $1`, id); queued != "0" {
			p.t.Errorf("the base's delete of %s leaves %s queued revisions, which the texts arm would record the deleted text at", id, queued)
		}
	}
}

// blocks is each current block of comment id, by its id, with the text_sha256 it holds.
func (p *mirrorPosts) blocks(id string) map[string]string {
	p.t.Helper()
	rows, err := p.database.Pool.Query(p.ctx, `select block_id, text_sha256 from comment_blocks where comment_id = $1 and position is not null`, id)
	if err != nil {
		p.t.Fatalf("read the blocks of %s: %v", id, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		return pair, row.Scan(&pair[0], &pair[1])
	})
	if err != nil {
		p.t.Fatalf("read the blocks of %s: %v", id, err)
	}
	blocks := map[string]string{}
	for _, pair := range held {
		blocks[pair[0]] = pair[1]
	}
	return blocks
}

// value reads the one value query answers as text, "<null>" for a null.
func (p *mirrorPosts) value(t *testing.T, query string, args ...any) string {
	t.Helper()
	var value *string
	if err := p.database.Pool.QueryRow(p.ctx, query, args...).Scan(&value); err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	if value == nil {
		return "<null>"
	}
	return *value
}

func (p *mirrorPosts) revision(t *testing.T, id string) string {
	t.Helper()
	return p.value(t, `select revision::text from comment_block_state where comment_id = $1`, id)
}

// TestAMovedPostKeepsItsBlockIdsOnAReleaseOneEdit writes a moved post the base indexed, and one the
// base indexed and then edited, as the base's message route and index write them, and edits each on
// release 1's comment route and index: every block the post held keeps its id and its text, the new
// block takes the next number, and the message side takes the new block, whose made_at the comment
// index leaves null. Each base index the mirror carries is one revision of the comment, and queues
// that revision's block texts with the sum of the body it read. Production change that fails it: a
// mirror that leaves the carried post's revision at 0, so release 1's index reads it as never indexed
// and numbers its blocks from b1 again, or one that writes message_blocks.made_at null.
func TestAMovedPostKeepsItsBlockIdsOnAReleaseOneEdit(t *testing.T) {
	t.Parallel()
	p := newMirrorPosts(t, store.OpenLatestMigratedTestStore(t))
	const indexed, edited = "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000a2"

	p.basePost(indexed, "The first paragraph.\n\nThe second paragraph.")
	if got := p.revision(t, indexed); got != "1" {
		t.Errorf("the base's index of the post is revision %s of its comment, want 1", got)
	}
	p.basePost(edited, "One paragraph.\n\nAnother paragraph.")
	p.baseEdit(edited, "One paragraph.\n\nAnother paragraph, rewritten at length.\n\nA third paragraph.")
	if got := p.revision(t, edited); got != "2" {
		t.Errorf("the base's index and edit of the post are revision %s of its comment, want 2", got)
	}
	for _, id := range []string{indexed, edited} {
		revision := p.revision(t, id)
		p.expectQueuedTexts(t, id, revision)
	}

	for _, id := range []string{indexed, edited} {
		t.Run(id, func(t *testing.T) {
			before := p.blocks(id)
			revision := p.revision(t, id)
			body := p.value(t, `select body from comments where id = $1`, id)
			p.releaseOneEdit(id, body+"\n\nA paragraph release 1 adds.")
			after := p.blocks(id)
			for _, block := range slices.Sorted(maps.Keys(before)) {
				if after[block] != before[block] {
					t.Errorf("block %s held text %q before release 1's edit and %q after it", block, before[block], after[block])
				}
			}
			added := slices.DeleteFunc(slices.Sorted(maps.Keys(after)), func(block string) bool { _, held := before[block]; return held })
			highest := 0
			for block := range before {
				var number int
				if _, err := fmt.Sscanf(block, "b%d", &number); err == nil && number > highest {
					highest = number
				}
			}
			if want := []string{fmt.Sprintf("b%d", highest+1)}; !slices.Equal(added, want) {
				t.Errorf("release 1's edit added blocks %v, want %v after the blocks %v the post held", added, want, slices.Sorted(maps.Keys(before)))
			}
			if got, want := p.revision(t, id), fmt.Sprint(mustAtoi(t, revision)+1); got != want {
				t.Errorf("release 1's edit made revision %s, want %s", got, want)
			}
			for _, block := range added {
				if got := p.value(t, `select (made_at = changed_at)::text from message_blocks where message_id = $1 and block_id = $2`, id, block); got != "true" {
					t.Errorf("the message side's block %s: made_at = changed_at is %s, want true", block, got)
				}
			}
		})
	}
}

// expectQueuedTexts holds the comment_block_texts_owed row of post id's revision to the index the
// mirror carried: the sum of the body the index read, each block that revision wrote with the
// text_sha256 it holds, and beside them only blocks the revision removed, each with none.
func (p *mirrorPosts) expectQueuedTexts(t *testing.T, id, revision string) {
	t.Helper()
	if got, want := p.value(t, `select body_sha256 from comment_block_texts_owed where comment_id = $1 and revision = $2::integer`, id, revision),
		p.value(t, `select body_sha256 from message_block_state where message_id = $1`, id); got != want {
		t.Errorf("revision %s of %s queues the body's sum %s, want %s", revision, id, got, want)
	}
	if got, want := p.value(t, `select coalesce(string_agg(e->>'block_id' || '=' || coalesce(e->>'text_sha256', '-'), ' ' order by e->>'block_id'), '')
			from comment_block_texts_owed o, jsonb_array_elements(o.blocks) e, comment_blocks b
			where o.comment_id = $1 and o.revision = $2::integer and b.comment_id = o.comment_id and b.block_id = e->>'block_id'
			  and (b.position is not null or e->>'text_sha256' is not null)`, id, revision),
		p.value(t, `select coalesce(string_agg(block_id || '=' || text_sha256, ' ' order by block_id), '')
			from comment_blocks where comment_id = $1 and changed_revision = $2::integer and position is not null`, id, revision); got != want {
		t.Errorf("revision %s of %s queues the written blocks %s, want %s", revision, id, got, want)
	}
}

func mustAtoi(t *testing.T, value string) int {
	t.Helper()
	var number int
	if _, err := fmt.Sscan(value, &number); err != nil {
		t.Fatalf("read %q as a number: %v", value, err)
	}
	return number
}

// mirrorDeletedWord is a word only the deleted bodies hold, which no row may hold once they are
// deleted.
const mirrorDeletedWord = "zanzibar"

// expectNoCopyOfTheDeletedText holds post id to what its delete leaves on both sides: an empty body
// stamped deleted, no current block and no stored excerpt, no recorded block text, no window, and no
// search vector or search row that holds the deleted word.
func (p *mirrorPosts) expectNoCopyOfTheDeletedText(t *testing.T, id string) {
	t.Helper()
	if _, err := p.database.DrainSearchItemsQueue(p.ctx, versions.HeadForm); err != nil {
		t.Fatalf("drain the search items queue: %v", err)
	}
	for _, check := range []struct{ what, query string }{
		{"the comment's body", `select body = '' and deleted_at is not null from comments where id = $1`},
		{"the message's body", `select body = '' and deleted_at is not null from messages where id = $1`},
		{"the comment's blocks", `select bool_and(position is null and excerpt = '') is not false from comment_blocks where comment_id = $1`},
		{"the message's blocks", `select bool_and(position is null and excerpt = '') is not false from message_blocks where message_id = $1`},
		{"the comment's recorded block texts", `select not exists (select from comment_block_texts where comment_id = $1 and text is not null)`},
		{"the post's windows", `select not exists (select from embeddings where kind in ('comment_block', 'message_block')
			and (id like 'comment/' || $1::text || '#%' or id like 'message/' || $1::text || '#%'))`},
		{"the search vectors", `select coalesce((select search::text from comments where id = $1), '') || coalesce((select search::text from messages where id = $1), '')
			not like '%` + mirrorDeletedWord + `%'`},
		{"the search rows", `select not exists (select from search_items where kind in ('comment', 'message') and id = $1::text
			and text like '%` + mirrorDeletedWord + `%')`},
	} {
		if got := p.value(t, `select (`+check.query+`)::text`, id); got != "true" {
			t.Errorf("%s of deleted post %s still hold the deleted text", check.what, id)
		}
	}
}

// TestADeleteOnEitherSideLeavesNoCopyOfTheDeletedText deletes moved posts on each side, as each
// build's delete writes it, and holds each to no copy of its text on either side: no body, block
// text, window or search row. The rows: a base delete of a post release 1 had recorded the texts
// of; a release-1 delete; a release-1 edit, then a base edit, then a base delete, so the base
// edit's queued revision is gone with the delete and no revision is left for release 1's texts arm
// to record the deleted text at; a release-1 edit then a base delete; and a post the base deleted
// before release 1's vector pass reached its windows, which the pass then brings back on neither
// side. Production change that fails it: a mirror of a base delete that keeps the comment's recorded
// block texts or its queued revisions, or a delete on either side that leaves its twin's body.
func TestADeleteOnEitherSideLeavesNoCopyOfTheDeletedText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
	p := newMirrorPosts(t, database)
	const unreached = "00000000-0000-4000-8000-0000000000b0"
	p.write("a message whose window the vector pass has not reached", func(tx pgx.Tx) error {
		body := "A message about " + mirrorDeletedWord + "."
		if _, err := tx.Exec(ctx, `insert into messages (id, issue_key, author, body) values ($1, 'MIRROR-1', $2, $3)`, unreached, mirrorAlice, body); err != nil {
			return err
		}
		if err := storetest.IndexBaseMessage(ctx, tx, unreached, time.Now(), mirrorOrigins); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, covers, embedded_hash, model, embedding, embedded_at)
			values ('message_block', 'message/' || $1::text || '#b1', $2, 'hash-b0', array['message/' || $1::text || '#b1'], 'hash-b0', 'model-a',
			        array_fill(0.25::real, array[1536])::vector, now())`, unreached, body)
		return err
	})
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply this release's migrations: %v", err)
	}
	storetest.CopyMovedPosts(t, database)

	body := func(id string) string {
		return "A post about " + mirrorDeletedWord + " " + id + ".\n\nIts second paragraph."
	}
	rows := []struct {
		name  string
		id    string
		write func(id string)
	}{
		{"a base delete of a post whose texts release 1 recorded", "00000000-0000-4000-8000-0000000000b1", func(id string) {
			p.basePost(id, body(id))
			p.write("release 1's texts arm records revision 1", func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `insert into comment_block_texts (comment_id, block_id, revision, text)
					select comment_id, block_id, 1, 'A post about `+mirrorDeletedWord+`' from comment_blocks where comment_id = $1`, id)
				return err
			})
			p.deleteOn(refs.ItemMessage, id)
		}},
		{"a release-1 delete", "00000000-0000-4000-8000-0000000000b2", func(id string) {
			p.basePost(id, body(id))
			p.deleteOn(refs.ItemComment, id)
		}},
		{"a release-1 edit, then a base edit, then a base delete", "00000000-0000-4000-8000-0000000000b3", func(id string) {
			p.basePost(id, body(id))
			p.releaseOneEdit(id, body(id)+"\n\nRelease 1 adds "+mirrorDeletedWord+" again.")
			p.baseEdit(id, body(id)+"\n\nThe base rewrites "+mirrorDeletedWord+" once more.")
			if got := p.value(t, `select count(*)::text from comment_block_texts_owed where comment_id = $1`, id); got == "0" {
				t.Errorf("the base edit queued no revision of %s, so the row proves nothing of the delete", id)
			}
			p.deleteOn(refs.ItemMessage, id)
		}},
		{"a release-1 edit then a base delete", "00000000-0000-4000-8000-0000000000b4", func(id string) {
			p.basePost(id, body(id))
			p.releaseOneEdit(id, body(id)+"\n\nRelease 1 adds "+mirrorDeletedWord+" again.")
			p.deleteOn(refs.ItemMessage, id)
		}},
		{"a base delete of a post the vector pass has not reached", unreached, func(id string) {
			p.deleteOn(refs.ItemMessage, id)
			for {
				done, err := docs.CopyMovedEmbeddings(ctx, database.Pool)
				if err != nil {
					t.Fatalf("run the vector pass: %v", err)
				}
				if done {
					break
				}
			}
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			row.write(row.id)
			p.expectNoCopyOfTheDeletedText(t, row.id)
		})
	}
}
