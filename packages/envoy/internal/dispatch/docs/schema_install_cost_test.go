package docs

// The schema-install rows of the edit cost: what an agent edit after an install renders whole,
// with which cause, and what the next edit and its block index do.

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// wholeReadSites are the sites of the recorder's whole reads (countWholeRead); every other whole
// row is a whole render.
var wholeReadSites = map[string]bool{"treeOf": true, "treeOfUnshared": true, "ReadInTransaction": true, "ReadUnshared": true}

// schemaInstallCostRoom is a warm room holding schemaInstallDocument whose latest version is
// indexed, stamped with this renderer and holds its totals, as an agent edit's version leaves one.
func schemaInstallCostRoom(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := editCostRoom(t, schemaInstallDocument+strings.Repeat("Another paragraph the edits do not touch.\n\n", 24))
	indexSeededVersion(t, service, artifactID)
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	seedVersionTotals(t, service, artifactID)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	return service, artifactID
}

// requireOnlyItsBlock fails unless work holds no whole work and read, copied and rendered no
// top-level block but id.
func requireOnlyItsBlock(t *testing.T, what string, work blockWork, id string) {
	t.Helper()
	if len(work.Whole) != 0 {
		t.Errorf("%s made whole work %+v, want none", what, work.Whole)
	}
	for _, counts := range []map[string]int{work.Read, work.Copied} {
		for block := range counts {
			if block != id {
				t.Errorf("%s read or copied block %s, want only its own %s: read %v copied %v", what, block, id, work.Read, work.Copied)
			}
		}
	}
	for _, rendered := range work.Rendered {
		if rendered.Tag == "" && rendered.Block != id {
			t.Errorf("%s rendered block %s, want only its own %s: %+v", what, rendered.Block, id, work.Rendered)
		}
	}
}

func schemaInstallEditOf(t *testing.T, service *Service, artifactID string, op model.EditOp) blockWork {
	t.Helper()
	if _, err := editCostApply(service, artifactID, []model.EditOp{op}, nil); err != nil {
		t.Fatalf("the edit answered %v, want it taken", err)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's service holds no block-work recorder")
	}
	return work
}

// A warm room, an install that respells its document, then two agent edits of one block each:
// the first renders the room's document and its latest version whole at most once each, every
// such render recorded with the cause of the install or, for the latest version, of its other
// spelling; the second reads, copies and renders only its own block.
//
//nolint:paralleltest // It installs block schemas for the whole process and records every document render (countRenders).
func TestASchemaInstallRendersTheRoomWholeOnceAndTheNextEditSplices(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, artifactID := schemaInstallCostRoom(t)
	met := liveTree(t, service, artifactID)
	spelled, err := documentMarkdown(met)
	if err != nil {
		t.Fatal(err)
	}
	installNow(t, service, sizeSchema(t, false))
	requireRespelled(t, met, spelled)
	respelled, err := documentMarkdown(met)
	if err != nil {
		t.Fatal(err)
	}
	renders := countRenders(t)
	first := schemaInstallEditOf(t, service, artifactID, schemaInstallReplace("First paragraph.", "First paragraph changed."))
	rendered := renders()
	for _, markdown := range rendered {
		if markdown != respelled {
			t.Errorf("the first edit rendered whole %q; want only the document as the install spells it, %q", markdown, respelled)
		}
	}
	if len(rendered) > 2 {
		t.Errorf("the first edit rendered the document whole %d times; want the room's document and its latest version at most once each", len(rendered))
	}
	recorded, install := 0, 0
	for _, whole := range first.Whole {
		if wholeReadSites[whole.Site] {
			continue
		}
		recorded++
		switch whole.Cause {
		case wholeCauseSchemaInstall:
			install++
		case wholeCauseRespelledVersion:
		default:
			t.Errorf("the first edit recorded a whole render at %s with cause %q; want %q, or %q for its latest version", whole.Site, whole.Cause, wholeCauseSchemaInstall, wholeCauseRespelledVersion)
		}
	}
	if install == 0 {
		t.Errorf("the first edit recorded no whole render with cause %q: %+v", wholeCauseSchemaInstall, first.Whole)
	}
	if recorded < len(rendered) {
		t.Errorf("the first edit rendered the document whole %d times and the block-work count recorded %d: %+v", len(rendered), recorded, first.Whole)
	}
	var second blockWork
	_, blocks, _ := pmdoc.RenderActivityForTest(func() {
		second = schemaInstallEditOf(t, service, artifactID, schemaInstallReplace("Second paragraph.", "Second paragraph changed."))
	})
	requireOnlyItsBlock(t, "the second edit", second, met.Children[2].ID())
	if kept := len(met.Children) - 1; blocks >= kept/2 {
		t.Errorf("the second edit rendered %d blocks of a document whose other %d blocks it keeps; want its own block's renders alone", blocks, kept)
	}
}

// A warm room, an install of the schema already served, then an edit: the edit renders nothing
// whole.
//
//nolint:paralleltest // It installs a block schema for the whole process.
func TestAnInstallOfTheServedSchemaCostsTheNextEditNoWholeRender(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, artifactID := schemaInstallCostRoom(t)
	if hook := installAsTheInstaller(t, service, sizeSchema(t, true)); hook != nil {
		t.Fatal("the install of the served schema changed its JSON")
	}
	met := liveTree(t, service, artifactID)
	work := schemaInstallEditOf(t, service, artifactID, schemaInstallReplace("First paragraph.", "First paragraph changed."))
	requireOnlyItsBlock(t, "the edit after the install", work, met.Children[0].ID())
}

// A warm room, an install that respells a block the edit does not touch, a read through each of
// the four reads, then an agent edit of another block: the block index after the edit equals a
// whole index of the edited version.
//
//nolint:paralleltest // It installs block schemas for the whole process.
func TestAnEditAfterAReadTookTheWholeRenderLeavesAWholeIndex(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	f := newEditIndexFixture(t)
	byTheWrite, byTheWholePass := f.document(t, schemaInstallDocument), f.document(t, schemaInstallDocument)
	for _, artifactID := range []string{byTheWrite, byTheWholePass} {
		if err := f.service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatal(err)
		}
	}
	installNow(t, f.service, sizeSchema(t, false))
	for _, artifactID := range []string{byTheWrite, byTheWholePass} {
		schemaInstallReadAll(t, f.service, artifactID)
	}
	ops := []model.EditOp{schemaInstallReplace("Second paragraph.", "Second paragraph changed.")}
	f.indexing(t, byTheWrite, false, ops)
	f.indexing(t, byTheWholePass, true, ops)
	editIndexSame(t, f.database, byTheWrite, byTheWholePass)
}

// schemaInstallReadAll reads artifactID through each of the four resident reads.
func schemaInstallReadAll(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := context.Background()
	blocks, err := service.Blocks(ctx, artifactID)
	if err != nil || len(blocks) == 0 {
		t.Fatalf("Blocks: %d blocks, %v", len(blocks), err)
	}
	if _, _, err := service.TextWithBlocks(ctx, artifactID); err != nil {
		t.Fatalf("TextWithBlocks: %v", err)
	}
	if _, _, _, err := service.TextWithTokenAndBlocks(ctx, artifactID); err != nil {
		t.Fatalf("TextWithTokenAndBlocks: %v", err)
	}
	if _, err := service.BlockPath(ctx, artifactID, blocks[0].ID); err != nil {
		t.Fatalf("BlockPath: %v", err)
	}
}
