package refs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestASaveOverwritesABlockTextAtItsOwnVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "notes-md")
	if _, err := tx.Exec(ctx, `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		values ($1, 'block', 1, 'The stale text.')`, artifact); err != nil {
		t.Fatal(err)
	}
	want := "The text this save gives the block."
	markdown, blocks := documentOf([]part{{"block", "paragraph", want}})
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, artifact, 1, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatal(err)
	}
	at, err := BlockTextAt(ctx, tx, artifact, "block", 1)
	if err != nil || at.Text == nil || *at.Text != want {
		t.Fatalf("read after the colliding save: %+v, %v, want %q", at, err, want)
	}
}

func indexCompactionVersion(t *testing.T, database *store.Store, artifact string, version int, value string) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	markdown, blocks := documentOf([]part{{"block", "paragraph", value}})
	if _, won, _, err := IndexBlocks(ctx, tx, versions.HeadForm, artifact, version, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version %d: won=%v, %v", version, won, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// A server of the release before this one writes versions and texts without BlockIndexing.Queue's
// time of the write.
func TestAShortPassFindsATextWhoseVersionTurnedOldAfterTheLastOneBegan(t *testing.T) {
	t.Parallel()
	value := strings.Repeat("A paragraph of yesterday. ", 200)
	database, artifact := compactionFixture(t, value)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 3, 'later', '[]')`, artifact)
	exec(`insert into document_block_text_store (artifact_id, block_id, version, kept_text) values ($1, 'block', 3, 'later')`, artifact)
	exec(`update artifact_versions set created_at = now() - case number when 3 then interval '16 hours' else interval '17 hours' end where artifact_id = $1`, artifact)
	exec(`update document_block_versions set texts_written_at = texts_written_at - interval '16 hours' where artifact_id = $1`, artifact)

	exec(`update document_block_text_compaction set changed_since = now() - interval '2 hours'`)
	if after := changedCompactionDocuments(t, database); len(after.documents) != 0 {
		t.Errorf("a short pass that follows one of a version of fifteen hours reads %v, want no document", after.documents)
	}
	exec(`update document_block_text_compaction set changed_since = now() - interval '6 hours'`)
	cursor := changedCompactionDocuments(t, database)
	if want := []string{artifact}; !slices.Equal(cursor.documents, want) {
		t.Fatalf("the first short pass after the version turned twelve hours old reads %v, want %v", cursor.documents, want)
	}
	if batch, err := CompactBlockTextsBatch(t.Context(), database.Pool, cursor); err != nil || !batch.Done || batch.Shortened != 1 {
		t.Errorf("the short pass: %+v, %v, want one text shortened", batch, err)
	}
	requireCompactionText(t, database, artifact, value, true)
}

func changedCompactionDocuments(t *testing.T, database *store.Store) BlockTextCompactionCursor {
	t.Helper()
	cursor, err := ChangedBlockTexts(t.Context(), database.Pool, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return cursor
}

func TestTheNextShortPassFindsATextThatAnIndexingOfAnOldVersionMadePast(t *testing.T) {
	t.Parallel()
	for name, fixture := range map[string]struct {
		onlyVersionOne bool
		shortened      int64
		indexed        int
	}{
		"the second indexing of a shortened text":        {shortened: 1, indexed: 1},
		"a late indexing of the version that follows it": {onlyVersionOne: true, indexed: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			value := strings.Repeat("A paragraph to index again. ", 200)
			database, artifact := compactionFixture(t, value)
			if fixture.onlyVersionOne {
				if _, err := database.Pool.Exec(ctx, `delete from document_block_texts where artifact_id = $1 and version = 2`, artifact); err != nil {
					t.Fatal(err)
				}
			}
			whole, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{Began: time.Now()})
			if err != nil || !whole.Done || whole.Shortened != fixture.shortened {
				t.Fatalf("the pass over the whole table: %+v, %v, want its end and %d texts shortened", whole, err, fixture.shortened)
			}
			if before := changedCompactionDocuments(t, database); len(before.documents) != 0 {
				t.Fatalf("a short pass before the indexing reads %v, want no document", before.documents)
			}

			written := value
			if fixture.indexed == 2 {
				written = "newest"
			}
			indexCompactionVersion(t, database, artifact, fixture.indexed, written)
			requireCompactionText(t, database, artifact, value, false)

			cursor := changedCompactionDocuments(t, database)
			if want := []string{artifact}; !slices.Equal(cursor.documents, want) {
				t.Fatalf("the short pass after the indexing reads %v, want %v", cursor.documents, want)
			}
			batch, err := CompactBlockTextsBatch(ctx, database.Pool, cursor)
			if err != nil || batch.Shortened != 1 {
				t.Errorf("the short pass after the indexing: %+v, %v, want one text shortened", batch, err)
			}
			requireCompactionText(t, database, artifact, value, true)
		})
	}
}
