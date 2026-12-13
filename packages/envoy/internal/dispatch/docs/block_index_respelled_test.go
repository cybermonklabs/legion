package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// respelledThisBuild is a document of blocks this build's writer, the editor's engine, and the Go
// writer of the release before it spell differently, as this build writes it, and respelledByGo
// the same tree as that Go writer wrote it (pmdoc's testdata/go-spelled-versions.json, "mixed v1").
const (
	respelledThisBuild = "See [**RFC** \\[7231\\]](https://x.test) for details.\n\n| header |\n| ------ |\n| cell   |\n\n* a\n* b\n\nfirst\n\n***\n\n" +
		"> * quoted\n> * list\n\n* outer\n  * inner one\n  * inner two\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- in\n- callout\n:::\n\nClosing paragraph.\n"
	respelledByGo = "See [**RFC** [7231]](https://x.test) for details.\n\n| header |\n| --- |\n| cell |\n\n- a\n- b\n\nfirst\n\n---\n\n" +
		"> - quoted\n> - list\n\n- outer\n  - inner one\n  - inner two\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- in\n- callout\n:::\n\nClosing paragraph.\n"
)

// A version the Go writer of the release before this build's stored, in its own spelling of the
// tree this build renders, is indexed by this build's owed pass in the bytes it holds: each block's
// row holds the sum of its slice of the stored version. So when that build writes the next version
// in its spelling, rewording one paragraph, and this build then writes the same tree in its own,
// each block neither reworded keeps version 1.
func TestAnOwedPassIndexesAnotherBuildsVersionInItsOwnBytes(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	id := createOwedDocument(t, database, service, "CORE-1", "", "respelled", respelledThisBuild, respelledByGo)
	settle(t, database, id)
	reconcileBlockIndex(t, service, "")
	if at := blockIndexAt(t, database, id); at == nil || *at != 1 {
		t.Fatalf("the owed pass leaves the block index at %v, want version 1", at)
	}
	rendering, blocks, err := service.TextWithBlocks(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if rendering != respelledThisBuild {
		t.Fatalf("this build renders the document as %q, the test needs %q", rendering, respelledThisBuild)
	}
	stored, placed := pmdoc.PlacedIn(respelledByGo, rendering, blocks)
	if !placed {
		t.Fatalf("the Go writer's %q is not placed as this build's %q with blocks %+v", respelledByGo, rendering, blocks)
	}
	for _, block := range stored {
		var sum string
		if err := database.Pool.QueryRow(ctx, `select text_sha256 from document_blocks where artifact_id = $1 and block_id = $2`,
			id, block.ID).Scan(&sum); err != nil {
			t.Fatalf("read block %s: %v", block.ID, err)
		}
		if body := respelledByGo[block.From:block.To]; sum != refs.BlockTextSum(body) {
			t.Errorf("the %s the stored version holds as %q is indexed with sum %s, want its own %s", block.Type, body, sum, refs.BlockTextSum(body))
		}
	}

	const closing, reworded = "Closing paragraph.", "Closing paragraph, reworded."
	closingAt := strings.Index(rendering, closing)
	thisBuild := strings.Replace(rendering, closing, reworded, 1)
	thisBuildBlocks := make([]model.ArtifactBlock, len(blocks))
	closingID := ""
	for index, block := range blocks {
		thisBuildBlocks[index] = block
		if block.From == closingAt {
			closingID = block.ID
		}
		if block.To >= closingAt+len(closing) {
			thisBuildBlocks[index].To += len(reworded) - len(closing)
		}
	}
	other := strings.Replace(respelledByGo, closing, reworded, 1)
	otherBlocks, placed := pmdoc.PlacedIn(other, thisBuild, thisBuildBlocks)
	if !placed {
		t.Fatalf("the Go writer's %q is not placed as this build's %q", other, thisBuild)
	}
	versionTwoAt := time.Now().Add(time.Hour)
	indexStoredBytes(t, database, id, 2, pmdoc.RendererVersion-1, versionTwoAt, other, otherBlocks)
	indexStoredBytes(t, database, id, 3, pmdoc.RendererVersion, versionTwoAt.Add(time.Hour), thisBuild, thisBuildBlocks)
	for _, block := range thisBuildBlocks {
		want := 1
		if block.ID == closingID {
			want = 2
		}
		var version int
		if err := database.Pool.QueryRow(ctx, `select changed_version from document_blocks where artifact_id = $1 and block_id = $2`,
			id, block.ID).Scan(&version); err != nil {
			t.Fatalf("read block %s: %v", block.ID, err)
		}
		if version != want {
			t.Errorf("the %s written %q at version 3 stands at version %d, want %d", block.Type, thisBuild[block.From:block.To], version, want)
		}
	}
}

// indexStoredBytes stores markdown as version number of document id, as a build of renderer
// version stamp writes it at at, and indexes blocks for it in one transaction.
func indexStoredBytes(t *testing.T, database *store.Store, id string, number, stamp int, at time.Time, markdown string, blocks []model.ArtifactBlock) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version, created_at)
		values ($1, $2, $3, '[{"kind":"user","id":"alice"}]', $4, $5)
	`, id, number, markdown, stamp, at); err != nil {
		t.Fatalf("store version %d: %v", number, err)
	}
	if _, won, _, err := refs.IndexBlocks(ctx, tx, id, number, at, markdown, blocks, nil, nil, text.Origins{}, refs.TypedFacts{}); err != nil || !won {
		t.Fatalf("index version %d: won %t, %v", number, won, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
