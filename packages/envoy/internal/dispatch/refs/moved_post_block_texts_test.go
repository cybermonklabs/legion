package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type movedPost struct {
	t        *testing.T
	database *store.Store
	id       string
}

func (p *movedPost) commit(what string, write func(ctx context.Context, tx pgx.Tx) error) {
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

func newMovedPost(t *testing.T, database *store.Store, issueKey, body string) *movedPost {
	t.Helper()
	p := &movedPost{t: t, database: database}
	p.commit("write the moved post", func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			insert into comments (issue_key, author, body, moved) values ($1, '{"kind":"user","id":"alice"}', $2, true)
			returning id::text`, issueKey, body).Scan(&p.id)
	})
	return p
}

func (p *movedPost) cite(from ItemKind, toKind, toID string) {
	p.t.Helper()
	p.commit("write the mention from the "+string(from), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, $3, $4)`, string(from), p.id, toKind, toID)
		return err
	})
}

func (p *movedPost) edit(body string) {
	p.t.Helper()
	p.commit("edit the moved post", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update comments set body = $2, edited_at = now() where id = $1::uuid`, p.id, body)
		return err
	})
}

func (p *movedPost) index(body string) {
	p.t.Helper()
	p.commit("index the comment", func(ctx context.Context, tx pgx.Tx) error {
		_, err := IndexItem(ctx, tx, ItemComment, p.id, body, testOrigins, time.Now(), nil, nil)
		return err
	})
}

type blockReads struct {
	current string
	pinned  *string
	batched *string
}

func (p *movedPost) read(kind ItemKind, block string, revision int) blockReads {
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
	texts, _, err := BlockTexts(ctx, p.database.Pool, model.Actor{Viewer: model.ServerViewer}, []Target{target})
	if err != nil {
		p.t.Fatalf("read the batched text of %s: %v", node, err)
	}
	if text, held := texts[target]; held {
		reads.batched = &text
	}
	return reads
}

func (p *movedPost) revision() int {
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

func (p *movedPost) requireTexts(step string, revision int, want map[string]string) {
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
// message's, through CurrentItemBlockText, ItemBlockAt and BlockTexts alike. An edit reads once the
// comment is indexed again, and a read pinned to an older revision keeps the text recorded there. A
// deleted post gives no text at any revision, before the comment's index of the empty text and
// after it.
func TestABlockOfAMovedPostReadsItsCommentsText(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commitFixture(t, database, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
	})
	post := newMovedPost(t, database, "CORE-1", "Alpha.\n\nBravo.\n\nCharlie.")
	post.requireTexts("before the comment's index", 0, map[string]string{"b1": "", "b2": "", "b3": ""})
	post.index("Alpha.\n\nBravo.\n\nCharlie.")
	post.requireTexts("once the comment is indexed", 1, map[string]string{"b1": "Alpha.", "b2": "Bravo.", "b3": "Charlie."})

	const edited = "Alpha, again.\n\nBravo."
	post.edit(edited)
	post.index(edited)
	post.requireTexts("after the edit", 2, map[string]string{"b1": "Alpha, again.", "b2": "Bravo.", "b3": ""})
	if text := textOrNone(post.read(ItemMessage, "b1", 1).pinned); text != `"Alpha."` {
		t.Errorf("b1 pinned at revision 1 reads %s after the edit, want the text it had there", text)
	}

	post.commit("delete the moved post", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update comments set body = '', deleted_at = now(), deleted_by = author where id = $1::uuid`, post.id); err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { return TombstoneItem(b, ItemComment, post.id) })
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
	requireNone("after the delete")
	post.index("")
	requireNone("after the index of the deleted post")
}
