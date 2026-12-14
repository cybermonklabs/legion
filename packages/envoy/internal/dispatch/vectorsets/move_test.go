package vectorsets

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// RC4's move to the next set once it is whole, under the check cc-next-set-queue of
// dispatch://INFRA-5538: the move waits for a row in the next set of every item the current set's
// counts count whose source search still reads, and the per-kind counts are not enough for it.

// moveText is one text of a document and its blocks, as a renderer hands them to the block index
// and to the window write.
type moveText struct {
	markdown string
	blocks   []model.ArtifactBlock
}

// headings is n headings, each a block of its own and so a window of its own, under the ids
// name1 to name<n>: a heading always starts a window (itemblocks.Windows).
func headings(name string, n int) moveText {
	paragraphs := make([][3]string, n)
	for i := range paragraphs {
		paragraphs[i] = [3]string{fmt.Sprintf("%s%d", name, i+1), "heading", fmt.Sprintf("## %s %d", name, i+1)}
	}
	markdown, blocks := markdownOf(paragraphs...)
	return moveText{markdown: markdown, blocks: blocks}
}

// moveOwner is one project document of a move world: the version the block index holds
// (document_blocks), the text whose windows the embeddings store holds, what the window arm hands
// the write of the next set, and what the world must hold of it once the arm has run.
type moveOwner struct {
	name                   string
	indexed, current, next moveText
	want                   ownerRows
}

// ownerRows is what a move world holds of one owner: its block rows, its rows in the embeddings
// store whose text has something to embed (the items the counts count) and those whose text has
// not, its rows in the next set, and its owed marks.
type ownerRows struct {
	blockRows, currentItems, currentBlank, nextRows, marks int64
}

// The owners the move worlds are built of. lost's two windows are in the current set, and the
// window arm hands the write of the next set its stored markdown under no block, as
// docs.windowDocument does for a stored version heldVersionBlocks finds no block of: the next set
// holds none of them. surplus holds one window in the current set and three in the next. plain
// holds its one window in each. empty is one block of an empty range, which the block index holds
// and the writers window into neither set.
var (
	lostOwner = moveOwner{
		name: "lost", indexed: headings("lost", 2), current: headings("lost", 2), next: moveText{markdown: headings("lost", 2).markdown},
		want: ownerRows{blockRows: 2, currentItems: 2, nextRows: 0},
	}
	surplusOwner = moveOwner{
		name: "surplus", indexed: headings("surplus", 3), current: headings("surplus", 1), next: headings("surplus", 3),
		want: ownerRows{blockRows: 3, currentItems: 1, nextRows: 3},
	}
	plainOwner = moveOwner{
		name: "plain", indexed: headings("plain", 1), current: headings("plain", 1), next: headings("plain", 1),
		want: ownerRows{blockRows: 1, currentItems: 1, nextRows: 1},
	}
	emptyOwner = moveOwner{
		name:    "empty",
		indexed: moveText{blocks: []model.ArtifactBlock{{ID: "empty1", Type: "paragraph", From: 0, To: 0}}},
		current: moveText{blocks: []model.ArtifactBlock{{ID: "empty1", Type: "paragraph", From: 0, To: 0}}},
		next:    moveText{blocks: []model.ArtifactBlock{{ID: "empty1", Type: "paragraph", From: 0, To: 0}}},
		want:    ownerRows{blockRows: 1},
	}
)

// moveWorld is a process configured with the embeddings store's set current and a set of the new
// store at text version 2 and 1,024 dimensions next, over its owners' project documents, each with
// its first version and indexed and windowed by the real writers: the embeddings store's windows
// written before the next set exists, then the backfill (MarkOwners) and the window arm over the
// owners it lists (refs.DocumentsOwedWindows, refs.DocumentsMarkedWindows), every row of the next
// set embedded, its issues recorded filled (RecordIssuesFilled) and its indexes built.
type moveWorld struct {
	database      *store.Store
	sets          *Sets
	current, next Set
	owners        []moveOwner
	ids           map[string]string
}

func newMoveWorld(t *testing.T, owners ...moveOwner) *moveWorld {
	t.Helper()
	ctx := context.Background()
	w := &moveWorld{database: storetest.Open(t), owners: owners, ids: make(map[string]string, len(owners))}
	byID := make(map[string]moveOwner, len(owners))
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('MOVE', 'MOVE project', 'alice')`); err != nil {
			return err
		}
		for _, owner := range owners {
			var id string
			if err := tx.QueryRow(ctx, `insert into artifacts (project_key, slug, name, kind, created_by)
				values ('MOVE', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`, owner.name).Scan(&id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[]')`,
				id, owner.indexed.markdown); err != nil {
				return fmt.Errorf("write the version of %s: %w", owner.name, err)
			}
			if _, _, _, err := refs.IndexBlocks(ctx, tx, id, 1, time.Now(), owner.indexed.markdown, owner.indexed.blocks, nil, nil, text.Origins{}, refs.TypedFacts{}); err != nil {
				return fmt.Errorf("index %s: %w", owner.name, err)
			}
			w.ids[owner.name], byID[id] = id, owner
		}
		return nil
	}); err != nil {
		t.Fatalf("write the owners: %v", err)
	}
	for _, owner := range owners {
		w.windowDocument(t, w.ids[owner.name], owner.current)
	}

	w.sets = register(t, w.database, Setup{
		Current: key("azure:example.services.ai.azure.com/embed-v-4-0", itemblocks.TextOne, 1536),
		Next:    key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024),
	})
	w.current, w.next = *w.sets.State().Current, *w.sets.State().Next
	if err := MarkOwners(ctx, w.database); err != nil {
		t.Fatalf("mark the owners of the next set: %v", err)
	}
	for pass := 0; ; pass++ {
		if pass > 10 {
			t.Fatalf("the window arm still lists owners after %d passes", pass)
		}
		owed, err := refs.DocumentsOwedWindows(ctx, w.database.Pool, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		marked, err := refs.DocumentsMarkedWindows(ctx, w.database.Pool, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		listed := append(owed, marked...)
		if len(listed) == 0 {
			break
		}
		for _, id := range listed {
			owner, ok := byID[id]
			if !ok {
				t.Fatalf("the window arm lists the document %s, which the test did not write", id)
			}
			w.windowDocument(t, id, owner.next)
		}
	}
	embedSet(t, w.database, w.next)
	if err := RecordIssuesFilled(ctx, w.database, w.next); err != nil {
		t.Fatal(err)
	}
	buildIndexes(t, w.database)
	return w
}

// windowDocument writes the windows of the document id at version, as the window arm writes them
// (refs.WriteDocumentWindows): into the embeddings store, and into each set its marks owe them.
func (w *moveWorld) windowDocument(t *testing.T, id string, version moveText) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), w.database.Pool, func(tx pgx.Tx) error {
		return refs.WriteDocumentWindows(context.Background(), tx, id, version.markdown, version.blocks)
	}); err != nil {
		t.Fatalf("window the document %s: %v", id, err)
	}
}

// embedSet gives every row of set that holds no vector of its text one, as its queue would.
func embedSet(t *testing.T, database *store.Store, set Set) {
	t.Helper()
	mustExec(t, database, fmt.Sprintf(`update embedding_set_rows set embedding = array_fill(0.25::real, array[%[1]d])::vector(%[1]d), embedded_hash = content_hash
		where set_id = $1 and embedded_hash is distinct from content_hash`, set.Dimension), set.ID)
}

// foldAndMove runs one fold of the counts loop (embedqueue's CountsDeps.fold): CountsLock, Fold and
// Move in one transaction, and answers whether Move recorded the move.
func foldAndMove(t *testing.T, database *store.Store, sets *Sets) bool {
	t.Helper()
	ctx := context.Background()
	var moved bool
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, CountsLock); err != nil {
			return err
		}
		if err := Fold(ctx, tx); err != nil {
			return err
		}
		var err error
		moved, err = Move(ctx, tx, sets)
		return err
	}); err != nil {
		t.Fatalf("fold and move: %v", err)
	}
	return moved
}

// requireEveryOtherGate fails the test unless every condition of the move but its check of each
// item holds (moveCounts): the next set filled and indexed, no owner owed, nothing lacking, no
// failed item, and the document windows the current and the next set count are currentItems and
// nextItems; and unless the world holds of each owner what the owner's want says.
func (w *moveWorld) requireEveryOtherGate(t *testing.T, currentItems, nextItems int64) {
	t.Helper()
	ctx := context.Background()
	var filled bool
	var owed, lacking, failed, current, next int64
	if err := w.database.Pool.QueryRow(ctx, `
		with next_classes as (
		       select kind, matched, dead, items from embedding_set_counts where set_id = $1
		       union all select kind, matched, dead, items from embedding_set_count_deltas where set_id = $1),
		     current_classes as (
		       select kind, matched, dead, items from search_coverage_counts
		       union all select kind, matched, dead, items from search_coverage_deltas)
		select (select filled_at is not null from embedding_sets where id = $1),
		       (select count(*) from embedding_windows_owed where set_id = $1),
		       (select coalesce(sum(items) filter (where not matched and not dead), 0) from next_classes),
		       (select coalesce(sum(items) filter (where dead), 0) from next_classes)
		         + (select coalesce(sum(items) filter (where dead), 0) from current_classes),
		       (select coalesce(sum(items), 0) from current_classes where kind = 'document_block'),
		       (select coalesce(sum(items), 0) from next_classes where kind = 'document_block')`, w.next.ID).
		Scan(&filled, &owed, &lacking, &failed, &current, &next); err != nil {
		t.Fatalf("read the gates of the move: %v", err)
	}
	if indexed := isIndexed(t, w.database, w.next); !filled || !indexed || owed != 0 || lacking != 0 || failed != 0 {
		t.Fatalf("filled=%t indexed=%t owed owners=%d lacking=%d failed=%d: a gate other than the check of each item refuses the move",
			filled, indexed, owed, lacking, failed)
	}
	if current != currentItems || next != nextItems {
		t.Fatalf("the document_block items are current %d, next %d; the world is built for current %d, next %d", current, next, currentItems, nextItems)
	}
	for _, owner := range w.owners {
		var got ownerRows
		if err := w.database.Pool.QueryRow(ctx, `select
			(select count(*) from document_blocks where artifact_id = $1::text::uuid),
			(select count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1 and text_snapshot ~ '[^[:space:]]'),
			(select count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1 and text_snapshot !~ '[^[:space:]]'),
			(select count(*) from embedding_set_rows where set_id = $2 and kind = 'document_block' and split_part(id, '#', 1) = $1),
			(select count(*) from embedding_windows_owed where owner_key = $1)`, w.ids[owner.name], w.next.ID).
			Scan(&got.blockRows, &got.currentItems, &got.currentBlank, &got.nextRows, &got.marks); err != nil {
			t.Fatalf("read what the world holds of %s: %v", owner.name, err)
		}
		if got != owner.want {
			t.Fatalf("the world holds %+v of %s; it is built for %+v", got, owner.name, owner.want)
		}
	}
}

// heldMissing is the items Move holds as missing (Sets.missing), each "<kind> <id>", sorted.
func heldMissing(sets *Sets) []string {
	sets.moving.Lock()
	defer sets.moving.Unlock()
	held := make([]string, 0, len(sets.missing))
	for _, kept := range sets.missing {
		held = append(held, kept.kind+" "+kept.id)
	}
	slices.Sort(held)
	return held
}

// blankComment is a comment window of whitespace alone, which the embeddings store holds and the
// next set does not: the window's own statement (embeddings_enqueue_window) writes it into the
// embeddings store alone, and its text holds nothing to embed, so no count counts it.
const blankComment = "comment/3e9d4a7b-2c18-4f60-a5b3-8d1e7f2c4a90#b1"

// In each world every condition of the move but its check of each item holds. With lost's two
// windows missing from the next set and surplus's two extra windows there, each kind's count is
// the current set's (3 and 3), and the move still waits; with no surplus the count refuses it
// first, and the check reads no item. Where every counted item of the current set has its row in
// the next set the move is recorded, and so it is where the sets differ only in what the current
// set counts no item of: empty, which the block index holds and neither set windows, and a window
// of whitespace in the current set alone (blankComment). And so it is where lost's document is
// deleted (artifact_deletions), whose windows stay in the current set but no meaning search
// answers.
func TestTheMoveWaitsForARowOfEveryCountedItem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		owners                  []moveOwner
		blank                   bool
		deleted                 string
		currentItems, nextItems int64
		wantMoved               bool
		wantMissing             []string
	}{
		{
			name: "an owner's windows missing behind another owner's surplus", owners: []moveOwner{lostOwner, surplusOwner},
			currentItems: 3, nextItems: 3, wantMissing: []string{"lost#lost1", "lost#lost2"},
		},
		{
			name: "an owner's windows missing with no surplus", owners: []moveOwner{lostOwner, plainOwner},
			currentItems: 3, nextItems: 1,
		},
		{
			name: "every counted item with its row", owners: []moveOwner{surplusOwner, plainOwner},
			currentItems: 2, nextItems: 4, wantMoved: true,
		},
		{
			name: "an owner the current set counts no item of", owners: []moveOwner{emptyOwner, plainOwner}, blank: true,
			currentItems: 1, nextItems: 1, wantMoved: true,
		},
		{
			name: "an owner's windows missing whose document is deleted", owners: []moveOwner{lostOwner, surplusOwner}, deleted: "lost",
			currentItems: 3, nextItems: 3, wantMoved: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newMoveWorld(t, row.owners...)
			if row.blank {
				mustExec(t, w.database, `select embeddings_enqueue_window('comment_block', $1, $2, $3)`, blankComment, " \n", []string{"b1"})
				held := readLines(t, w.database, `select 'embeddings' from embeddings where id = $1
					union all select 'next' from embedding_set_rows where id = $1`, blankComment)
				if !slices.Equal(held, []string{"embeddings"}) {
					t.Fatalf("the window of whitespace is in %q, want the embeddings store alone", held)
				}
			}
			if row.deleted != "" {
				mustExec(t, w.database, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
					values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, w.ids[row.deleted])
			}
			moved := foldAndMove(t, w.database, w.sets)
			w.requireEveryOtherGate(t, row.currentItems, row.nextItems)
			if moved != row.wantMoved {
				t.Errorf("Move answered moved=%t, want %t", moved, row.wantMoved)
			}
			want := make([]string, len(row.wantMissing))
			for i, window := range row.wantMissing {
				owner, block, _ := strings.Cut(window, "#")
				want[i] = refs.DocumentWindowKind + " " + w.ids[owner] + "#" + block
			}
			slices.Sort(want)
			if got := heldMissing(w.sets); !slices.Equal(got, want) {
				t.Errorf("Move holds the items %q as missing, want %q", got, want)
			}
			recorded := readLines(t, w.database, `select from_set_id || ' ' || to_set_id from embedding_set_moves`)
			if wantRecorded := row.wantMoved; (len(recorded) == 1) != wantRecorded {
				t.Errorf("embedding_set_moves holds %q; want a move recorded %t", recorded, wantRecorded)
			}
		})
	}
}

// ready answers whether the counts hold the move from sets' current set to its next one
// (readyStatement), which is where Move goes on to the items it holds as missing.
func ready(t *testing.T, database *store.Store, sets *Sets) bool {
	t.Helper()
	state := sets.State()
	statement, args := readyStatement(*state.Current, *state.Next, sets.CurrentIdentity())
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from (`+statement+`) ready`, args...).Scan(&rows); err != nil {
		t.Fatalf("read whether the counts hold the move: %v", err)
	}
	return rows == 1
}

// The move's check of each item reads the whole current set under the counts lock, so once it has
// found items missing, each later fold probes those alone, and reads every item again only once
// none of them is still missing: once the next set holds a row of each, or once the current set
// counts them no more, either of which is a write. The world is lost's and surplus's, which the
// check finds lost's two windows missing from. One of the two is then given its row in the next
// set, or taken out of the current set, where the counts still hold the move: the fold holds the
// same two items, where a check that ran would hold the other alone. Once the second is given its
// row, or taken out, the next fold reads every item, finds none missing and records the move.
func TestTheMoveReadsEveryItemAgainOnlyOnceNoItemItFoundIsMissing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// close closes each of blocks, the blocks of lost closed so far.
		close func(t *testing.T, w *moveWorld, blocks ...string)
	}{
		{
			name: "the next set gains a row of each",
			close: func(t *testing.T, w *moveWorld, blocks ...string) {
				w.nextWindows(t, "lost", blocks...)
			},
		},
		{
			name: "the current set counts them no more",
			close: func(t *testing.T, w *moveWorld, blocks ...string) {
				var kept [][3]string
				for _, block := range []string{"lost1", "lost2"} {
					if !slices.Contains(blocks, block) {
						kept = append(kept, [3]string{block, "heading", "## " + block})
					}
				}
				markdown, written := markdownOf(kept...)
				w.windowDocument(t, w.ids["lost"], moveText{markdown: markdown, blocks: written})
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newMoveWorld(t, lostOwner, surplusOwner)
			both := []string{
				refs.DocumentWindowKind + " " + w.ids["lost"] + "#lost1",
				refs.DocumentWindowKind + " " + w.ids["lost"] + "#lost2",
			}
			if foldAndMove(t, w.database, w.sets) {
				t.Fatalf("the first fold moved search with lost's windows missing from the next set")
			}
			if got := heldMissing(w.sets); !slices.Equal(got, both) {
				t.Fatalf("after the first fold Move holds %q as missing, want %q", got, both)
			}

			row.close(t, w, "lost1")
			if !ready(t, w.database, w.sets) {
				t.Fatalf("the counts refuse the move once lost1 is closed: the test cannot tell a held item from a refusal of the counts")
			}
			for fold := 1; fold <= 2; fold++ {
				if foldAndMove(t, w.database, w.sets) {
					t.Fatalf("fold %d after lost1 was closed moved search while lost2 is missing", fold)
				}
				if got := heldMissing(w.sets); !slices.Equal(got, both) {
					t.Fatalf("fold %d after lost1 was closed holds %q as missing, want %q: the check of every item ran while lost2 was missing", fold, got, both)
				}
			}

			row.close(t, w, "lost1", "lost2")
			if !foldAndMove(t, w.database, w.sets) {
				t.Fatalf("the fold after lost2 was closed did not move search; Move holds %q as missing", heldMissing(w.sets))
			}
			if got := heldMissing(w.sets); len(got) != 0 {
				t.Errorf("after the move Move holds %q as missing, want none", got)
			}
		})
	}
}

// nextWindows writes a row of each of owner's blocks into the next set, embedded, as the window
// arm and the next set's queue would: a window of the block's heading at the next set's text.
func (w *moveWorld) nextWindows(t *testing.T, owner string, blocks ...string) {
	t.Helper()
	for _, block := range blocks {
		mustExec(t, w.database, `select embedding_set_enqueue_window($1, 'document_block', $2, $3, $4)`,
			w.next.ID, w.ids[owner]+"#"+block, owner+".md\n\n## "+block, []string{block})
	}
	embedSet(t, w.database, w.next)
}

// Only the move's whole check records the move. Once every item a fold held as missing has its
// row, the fold reads every key again rather than recording the move, so an item the current set
// gained since the check that held them holds the move back: here surplus's window surplus9,
// written into the embeddings store alone after the first fold, as a build that writes no set of
// the new store writes it. The fold records no move and holds surplus9; once surplus9 has its row
// too, the next fold records the move.
func TestTheMoveIsRecordedByTheWholeCheckAloneOnceItsHeldItemsHaveTheirRows(t *testing.T) {
	t.Parallel()
	w := newMoveWorld(t, lostOwner, surplusOwner)
	if foldAndMove(t, w.database, w.sets) {
		t.Fatalf("the first fold moved search with lost's windows missing from the next set")
	}
	held := []string{
		refs.DocumentWindowKind + " " + w.ids["lost"] + "#lost1",
		refs.DocumentWindowKind + " " + w.ids["lost"] + "#lost2",
	}
	if got := heldMissing(w.sets); !slices.Equal(got, held) {
		t.Fatalf("after the first fold Move holds %q as missing, want %q", got, held)
	}

	gained := w.ids["surplus"] + "#surplus9"
	mustExec(t, w.database, `select embeddings_enqueue_window('document_block', $1, $2, $3)`, gained, "## surplus 9", []string{"surplus9"})
	w.nextWindows(t, "lost", "lost1", "lost2")
	if !ready(t, w.database, w.sets) {
		t.Fatalf("the counts refuse the move: the test cannot tell the whole check from a refusal of the counts")
	}
	if foldAndMove(t, w.database, w.sets) {
		t.Fatalf("the fold moved search once the held items had their rows, with %s missing from the next set", gained)
	}
	if recorded := readLines(t, w.database, `select from_set_id || ' ' || to_set_id from embedding_set_moves`); len(recorded) != 0 {
		t.Fatalf("embedding_set_moves holds %q, want no move", recorded)
	}
	if got, want := heldMissing(w.sets), []string{refs.DocumentWindowKind + " " + gained}; !slices.Equal(got, want) {
		t.Fatalf("Move holds %q as missing, want %q", got, want)
	}

	w.nextWindows(t, "surplus", "surplus9")
	if !foldAndMove(t, w.database, w.sets) {
		t.Fatalf("the fold did not move search once %s had its row; Move holds %q as missing", gained, heldMissing(w.sets))
	}
}

// A move whose statement a bound ends (embedqueue's fold bounds it behind a savepoint) keeps the
// items it held as missing: the next fold probes them as before. Another session holds
// embedding_set_moves in share mode, which lets every read of the move run and holds its insert,
// once lost's two held windows have their rows, until the move's bound of 300 ms ends it.
func TestAMoveTheBoundEndsKeepsTheItemsItHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newMoveWorld(t, lostOwner, surplusOwner)
	if foldAndMove(t, w.database, w.sets) {
		t.Fatalf("the first fold moved search with lost's windows missing from the next set")
	}
	held := heldMissing(w.sets)
	w.nextWindows(t, "lost", "lost1", "lost2")

	holder, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.WithoutCancel(ctx))
	if _, err := holder.Exec(ctx, `lock table embedding_set_moves in share mode`); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, CountsLock+"; "+store.StatementTimeoutSetting(300*time.Millisecond)); err != nil {
			return err
		}
		if err := Fold(ctx, tx); err != nil {
			return err
		}
		_, err := Move(ctx, tx, w.sets)
		return err
	}); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("the bounded move answered %v, want its statement ended by the bound (57014)", err)
	}
	if got := heldMissing(w.sets); !slices.Equal(got, held) {
		t.Fatalf("after a move the bound ended Move holds %q as missing, want %q, the items it held before", got, held)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !foldAndMove(t, w.database, w.sets) {
		t.Fatalf("the fold after the lock was released did not move search; Move holds %q as missing", heldMissing(w.sets))
	}
}

// From a set of the new store too, the move waits for a row in the next set of every item the
// current set's counts count, its rows whose text has something to embed (recountSet), whose
// source stands. Both sets hold the rows of the issues NEW-1 and NEW-2, which the issue triggers
// write into every live set, and the next set's row of NEW-1 is then deleted. The next set also
// holds rows of GONE-1 and GONE-2, and the current set one of GONE-3, none of them an issue that
// stands, and the current set a comment window of whitespace alone; every row of both sets is
// embedded, so each counts 3 issues. The move waits for NEW-1 alone: GONE-3 is counted, but no
// meaning search answers an issue that is gone, and the window of whitespace is counted by
// nothing. Once the next set holds NEW-1 again the move is recorded.
func TestTheMoveFromASetOfTheNewStoreWaitsForARowOfEveryCountedItemThatStands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sets := register(t, database, Setup{
		Current: key("azure:example.services.ai.azure.com/embed-v-5-0", itemblocks.TextTwo, 1024),
		Next:    key("vertex:us-west1/gemini-embedding-001", itemblocks.TextTwo, 768),
	})
	current, next := *sets.State().Current, *sets.State().Next
	if current.Store != SetRowsStore {
		t.Fatalf("the current set is %s, want a set of the new store", current)
	}
	mustExec(t, database, `insert into projects (key, name, default_assignee) values ('NEW', 'NEW project', 'alice')`)
	mustExec(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('NEW-1', 'NEW', 1, 'The issue the next set loses', '{"kind":"user","id":"alice"}', 'A'),
		       ('NEW-2', 'NEW', 2, 'The issue both sets hold', '{"kind":"user","id":"alice"}', 'B')`)
	mustExec(t, database, `delete from embedding_set_rows where set_id = $1 and kind = 'issue' and id = 'NEW-1'`, next.ID)
	enqueue := func(set Set, kind, id, text string) {
		mustExec(t, database, `select embedding_set_enqueue($1, $2, $3, $4, null, null)`, set.ID, kind, id, text)
	}
	enqueue(next, "issue", "GONE-1", "GONE-1: An issue that is gone")
	enqueue(next, "issue", "GONE-2", "GONE-2: Another issue that is gone")
	enqueue(current, "issue", "GONE-3", "GONE-3: A third issue that is gone")
	enqueue(current, "comment_block", "comment/9f4b2c1d-7a6e-4d3b-8c5f-1e2a3b4c5d33#b1", " \n\t")
	embedSet(t, database, current)
	embedSet(t, database, next)
	if err := MarkOwners(context.Background(), database); err != nil {
		t.Fatalf("mark the owners of the sets: %v", err)
	}
	if err := RecordIssuesFilled(context.Background(), database, next); err != nil {
		t.Fatal(err)
	}
	buildIndexes(t, database)
	counts := `select coalesce(sum(items), 0) from (
		select items from embedding_set_counts where set_id = $1 and kind = 'issue'
		union all select items from embedding_set_count_deltas where set_id = $1 and kind = 'issue') kept`
	if got := [2][]string{readLines(t, database, counts, current.ID), readLines(t, database, counts, next.ID)}; !slices.Equal(got[0], []string{"3"}) || !slices.Equal(got[1], []string{"3"}) {
		t.Fatalf("the sets count %v issues, want 3 and 3", got)
	}

	if foldAndMove(t, database, sets) {
		t.Fatalf("the fold moved search with NEW-1, an issue that stands, missing from the next set")
	}
	if got, want := heldMissing(sets), []string{"issue NEW-1"}; !slices.Equal(got, want) {
		t.Fatalf("Move holds %q as missing, want %q", got, want)
	}

	enqueue(next, "issue", "NEW-1", "NEW-1: The issue the next set loses")
	embedSet(t, database, next)
	if !foldAndMove(t, database, sets) {
		t.Fatalf("the fold did not move search once the next set held every counted item that stands; Move holds %q as missing", heldMissing(sets))
	}
}
