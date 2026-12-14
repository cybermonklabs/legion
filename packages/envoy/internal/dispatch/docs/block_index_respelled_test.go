package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// A version that a build writing with the editor's engine stored, in its own spelling of the tree
// this build renders and stamped with a renderer version above this build's, is indexed by this
// build's owed pass in the bytes it holds: each block's row holds the sum of its slice of the
// stored version. So when that build writes the next version in its spelling, rewording one
// paragraph, and this build's settlement then writes the same tree in its own, each block neither
// reworded keeps version 1, and no block's reading is unknown or ambiguous.
func TestAnOwedPassIndexesAnotherBuildsVersionInItsOwnBytes(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	respelledByEngine := refstest.EngineSpelling(t, "mixed v1")
	initial, err := pmdoc.ParseRendering(respelledByEngine)
	if err != nil {
		t.Fatal(err)
	}
	respelledThisBuild, err := pmdoc.Render(initial)
	if err != nil {
		t.Fatal(err)
	}
	id := createOwedDocument(t, database, service, "CORE-1", "", "respelled", respelledThisBuild, respelledByEngine)
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set renderer_version = $2 where artifact_id = $1 and number = 1`,
		id, pmdoc.RendererVersion+1); err != nil {
		t.Fatal(err)
	}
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
	stored, placed := pmdoc.PlacedIn(respelledByEngine, rendering, blocks)
	if !placed {
		t.Fatalf("the engine's %q is not placed as this build's %q with blocks %+v", respelledByEngine, rendering, blocks)
	}
	for _, block := range stored {
		var sum string
		if err := database.Pool.QueryRow(ctx, `select text_sha256 from document_blocks where artifact_id = $1 and block_id = $2`,
			id, block.ID).Scan(&sum); err != nil {
			t.Fatalf("read block %s: %v", block.ID, err)
		}
		if body := respelledByEngine[block.From:block.To]; sum != refs.BlockTextSum(body) {
			t.Errorf("the %s the stored version holds as %q is indexed with sum %s, want its own %s", block.Type, body, sum, refs.BlockTextSum(body))
		}
	}

	const closing, reworded = "Closing paragraph.", "Closing paragraph, reworded."
	var closingID string
	editLiveTree(t, service, id, func(tree *pmdoc.Node) *pmdoc.Node {
		edited := rewordClosing(t, tree, closing, reworded)
		closingID = edited.Children[len(edited.Children)-1].ID()
		return edited
	})
	thisBuild, thisBuildBlocks, err := service.TextWithBlocks(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	engine := strings.Replace(respelledByEngine, closing, reworded, 1)
	engineBlocks, placed := pmdoc.PlacedIn(engine, thisBuild, thisBuildBlocks)
	if !placed {
		t.Fatalf("the engine's %q is not placed as this build's %q", engine, thisBuild)
	}
	indexStoredBytes(t, database, id, 2, pmdoc.RendererVersion+1, time.Now(), engine, engineBlocks)
	// This build writes a version only where the content changed, so its settlement rewords one
	// more paragraph; every block it leaves alone it writes in its own spelling.
	var firstID string
	editLiveTree(t, service, id, func(tree *pmdoc.Node) *pmdoc.Node {
		copied := *tree
		copied.Children = append([]*pmdoc.Node(nil), tree.Children...)
		for index, block := range copied.Children {
			if block.Type == "paragraph" && len(block.Children) == 1 && block.Children[0].Text == "first" {
				paragraph, word := *block, *block.Children[0]
				word.Text = "first, again"
				paragraph.Children = []*pmdoc.Node{&word}
				copied.Children[index], firstID = &paragraph, paragraph.ID()
			}
		}
		return &copied
	})
	if firstID == "" {
		t.Fatal("no top-level paragraph reads \"first\"")
	}
	service.readings.take()
	settleBrowserWrite(t, service, id)
	if at := blockIndexAt(t, database, id); at == nil || *at != 3 {
		t.Fatalf("this build's settlement leaves the block index at %v, want version 3", at)
	}
	if readings := service.readings.take(); readings.Unknown != 0 || readings.Ambiguous != 0 || readings.Same == 0 {
		t.Errorf("this build's version 3 answers %+v, want no Unknown or Ambiguous reading and some the same", readings)
	}
	thisBuild, thisBuildBlocks, err = service.TextWithBlocks(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range thisBuildBlocks {
		want := 1
		switch block.ID {
		case closingID:
			want = 2
		case firstID:
			want = 3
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
