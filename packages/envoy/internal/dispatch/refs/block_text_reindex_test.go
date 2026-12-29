package refs

import (
	"context"
	"strings"
	"testing"
	"time"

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

func TestASecondIndexingWritesTheWholeTextAfterCompaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	value := strings.Repeat("A paragraph to index again. ", 200)
	database, artifact := compactionFixture(t, value)
	batch, err := CompactBlockTextsBatch(ctx, database.Pool, BlockTextCompactionCursor{})
	if err != nil || batch.Shortened != 1 {
		t.Fatalf("shorten before the second indexing: %+v, %v", batch, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	markdown, blocks := documentOf([]part{{"block", "paragraph", value}})
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, artifact, 1, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCompactionText(t, database, artifact, value, false)
}
