package docs

// The schema-install rows of the edit cost: what an agent edit after an install renders whole,
// with which cause, and what the next edit and its block index do.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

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

func wholeRendersOf(work blockWork) []blockWorkWhole {
	var renders []blockWorkWhole
	for _, whole := range work.Whole {
		if !wholeReadSites[whole.Site] {
			renders = append(renders, whole)
		}
	}
	return renders
}

func requireOneInstallRender(t *testing.T, what string, work blockWork, site string) {
	t.Helper()
	renders := wholeRendersOf(work)
	if len(renders) != 1 || renders[0].Site != site || renders[0].Cause != wholeCauseSchemaInstall {
		t.Errorf("%s recorded the whole renders %+v, want one at %s with cause %q", what, renders, site, wholeCauseSchemaInstall)
	}
}

func ownerSchema(t *testing.T, server bool) pmdoc.BlockSchema {
	t.Helper()
	schema := servedBlockSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name != "plan_task" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			if attribute := &schema.Types[index].Attributes[attr]; attribute.Name == "owner" {
				attribute.Server = server
				return schema
			}
		}
	}
	t.Fatal("the served schema declares no plan_task owner attribute")
	return schema
}

// One transaction holds an agent operation, an install that changes the document's token, an
// operation that changes nothing and the version: the version stores the token of the document
// under the schema the process serves.
//
//nolint:paralleltest // It installs block schemas for the whole process.
func TestAVersionAfterAnInstallAndAnOperationThatChangesNothingStoresTheServedToken(t *testing.T) {
	pmdoctest.UseBlockSchema(t, ownerSchema(t, false))
	const markdown = "First paragraph.\n\n:::plan_task{#task owner=\"alice\"}\nWork.\n:::\n\nSecond paragraph.\n"
	service, artifactID := editCostRoom(t, markdown)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	before, err := pmdoc.CompileSchemaContext(ownerSchema(t, false))
	if err != nil {
		t.Fatal(err)
	}
	err = joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{schemaInstallReplace("First paragraph.", "First paragraph changed.")}, editCostActor, nil); err != nil {
			return err
		}
		installNow(t, service, ownerSchema(t, true))
		outcome, err := service.ApplyOps(ctx, artifactID, []model.EditOp{schemaInstallReplace("Second paragraph.", "Second paragraph.")}, editCostActor, nil)
		if err != nil {
			return err
		}
		if outcome.Changed {
			t.Error("the operation that replaces a phrase with itself changed the document")
		}
		_, err = service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	})
	if err != nil {
		t.Fatalf("the transaction: %v", err)
	}
	tree := liveTree(t, service, artifactID)
	want, err := nodeTokenSchema(pmdoc.CurrentSchemaContext(), tree)
	if err != nil {
		t.Fatal(err)
	}
	if earlier, err := nodeTokenSchema(before, tree); err != nil || earlier == want {
		t.Fatalf("the install leaves the document's token %q (%v); the row needs an install that changes it", want, err)
	}
	var stored string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(document_token, '') from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&stored); err != nil {
		t.Fatalf("read the version's token: %v", err)
	}
	if stored != want {
		t.Errorf("the version stored the token %q, want %q, the document's token under the served schema", stored, want)
	}
}

// A warm room, an install that respells its document, an agent edit that changes nothing, then an
// agent edit of one block: the edit that changes nothing renders the room's document whole once,
// with the cause of the install, and the room takes that render, so the next edit renders the
// room's document whole no more; it renders whole at most the latest version, in its other
// spelling.
//
//nolint:paralleltest // It installs block schemas for the whole process and records every document render (countRenders).
func TestAnEditThatChangesNothingAfterAnInstallLeavesTheNextEditNoWholeRender(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, artifactID := schemaInstallCostRoom(t)
	met := liveTree(t, service, artifactID)
	spelled, err := documentMarkdown(met)
	if err != nil {
		t.Fatal(err)
	}
	installNow(t, service, sizeSchema(t, false))
	requireRespelled(t, met, spelled)
	renders := countRenders(t)
	outcome, err := editCostApply(service, artifactID, []model.EditOp{schemaInstallReplace("First paragraph.", "First paragraph.")}, nil)
	if err != nil || outcome.Changed {
		t.Fatalf("the edit that replaces a phrase with itself: changed=%t, error %v; want it taken, changing nothing", outcome.Changed, err)
	}
	nothing, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's service holds no block-work recorder")
	}
	requireOneInstallRender(t, "the edit that changes nothing", nothing, "schema install")
	next := schemaInstallEditOf(t, service, artifactID, schemaInstallReplace("Second paragraph.", "Second paragraph changed."))
	for _, whole := range wholeRendersOf(next) {
		if whole.Cause != wholeCauseRespelledVersion {
			t.Errorf("the edit after the one that changed nothing recorded a whole render at %s with cause %q, want none but its latest version's (%q): %+v", whole.Site, whole.Cause, wholeCauseRespelledVersion, next.Whole)
		}
	}
	if rendered := renders(); len(rendered) > 2 {
		t.Errorf("the two edits rendered the document whole %d times:\n%s\nwant the room's document and its latest version once each", len(rendered), renderedList(rendered))
	}
}

// One transaction holds an agent edit, an install that respells the document and the version: the
// version renders the document whole once, counted at the capture with the cause of the install.
//
//nolint:paralleltest // It installs block schemas for the whole process.
func TestAVersionAfterAnInstallInItsTransactionRendersTheDocumentOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, artifactID := schemaInstallCostRoom(t)
	first := schemaInstallReplace("First paragraph.", "First paragraph changed.")
	met := liveTree(t, service, artifactID)
	spelled, err := documentMarkdown(met)
	if err != nil {
		t.Fatal(err)
	}
	var renders int
	err = joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{first}, editCostActor, nil); err != nil {
			return err
		}
		installNow(t, service, sizeSchema(t, false))
		var snapshotErr error
		renders, _, _ = pmdoc.RenderActivityForTest(func() {
			_, snapshotErr = service.SnapshotVersion(ctx, artifactID, editCostActor)
		})
		return snapshotErr
	})
	if err != nil {
		t.Fatalf("the transaction: %v", err)
	}
	requireRespelled(t, met, spelled)
	if renders != 1 {
		t.Errorf("the version rendered the document whole %d times, want once", renders)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's service holds no block-work recorder")
	}
	requireOneInstallRender(t, "the edit and its version", work, "captureWrite")
	_, want, wantErr := editCostAnswerOf(t, met, first)
	if wantErr != nil {
		t.Fatal(wantErr)
	}
	number := latestVersionNumber(t, service, artifactID)
	if stored := versionMarkdown(t, service.store, artifactID, number); stored != want {
		t.Errorf("the version stored %q, want the whole render under the served schema %q", stored, want)
	}
}

// A warm room, an install that respells its document, then a browser commit no write made: the
// room's commit note renders the document whole once, and the block-work count records it at the
// note with the cause of the install.
//
//nolint:paralleltest // It installs block schemas for the whole process.
func TestABrowserCommitAfterAnInstallCountsItsWholeRenderAtTheNote(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, artifactID := schemaInstallCostRoom(t)
	installNow(t, service, sizeSchema(t, false))
	service.startBlockWork()
	editAsPeer(t, service, artifactID, replaceRun("Second paragraph.", "Second paragraph typed."))
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's service holds no block-work recorder")
	}
	requireOneInstallRender(t, "the browser commit", work, "note")
}

// One transaction holds an agent edit, an install that respells the document and a margin
// operation: the margin operation renders the document whole, counted with the cause of the
// install.
//
//nolint:paralleltest // It installs block schemas for the whole process.
func TestAMarginOperationAfterAnInstallCountsItsRenderWithTheInstall(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, artifactID := schemaInstallCostRoom(t)
	var work blockWork
	err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{schemaInstallReplace("First paragraph.", "First paragraph changed.")}, editCostActor, nil); err != nil {
			return err
		}
		installNow(t, service, sizeSchema(t, false))
		if err := service.ProjectMark(ctx, artifactID, "c-install", MarkRecord{
			Kind: "comment", By: ActorRef(editCostActor), CreatedAt: time.Now().UTC().Format(time.RFC3339), Text: "About this.",
		}, editCostActor); err != nil {
			return err
		}
		work, _ = readBlockWork(t, service)
		return nil
	})
	if err != nil {
		t.Fatalf("the transaction: %v", err)
	}
	requireOneInstallRender(t, "the edit and the margin operation", work, "documentMarkdownValidWithOffsets")
}

// A room's latest version, which is also its approved version, was re-read by a compare under the
// schema before an install: after the install, the approved version's re-read and the carry that
// follows it render that version once between them.
//
//nolint:paralleltest // It installs block schemas for the whole process and records every document render (countRenders).
func TestAfterAnInstallTheApprovedVersionThatIsLatestRendersOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, artifactID := schemaInstallCostRoom(t)
	number := latestVersionNumber(t, service, artifactID)
	stored := versionMarkdown(t, service.store, artifactID, number)
	reread := func(schema pmdoc.SchemaContext, approved, carry bool) error {
		return joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			version := rereadVersion{artifactID: artifactID, number: number, stored: stored, cause: wholeCauseOtherRenderer, approved: approved}
			if _, err := rereadFacts(ctx, tx, version, schema); err != nil {
				return err
			}
			if !carry {
				return nil
			}
			_, _, err := approvedCarryVersion(ctx, service.log(), tx, artifactID, number, schema)
			return err
		})
	}
	if err := reread(pmdoc.CurrentSchemaContext(), false, false); err != nil {
		t.Fatalf("re-read the latest version before the install: %v", err)
	}
	installNow(t, service, sizeSchema(t, false))
	renders := countRenders(t)
	if err := reread(pmdoc.CurrentSchemaContext(), true, true); err != nil {
		t.Fatalf("re-read the approved version and carry it after the install: %v", err)
	}
	if rendered := renders(); len(rendered) != 1 {
		t.Errorf("the approved version's re-read and its carry rendered it %d times:\n%s\nwant once", len(rendered), renderedList(rendered))
	}
}

// A warm room's schema verdict was measured under the schema before an install: a socket's
// admission after the install takes it for no verdict, renders the document whole once and counts
// that render with the cause of the install; before the install the same admission renders
// nothing.
//
//nolint:paralleltest // It installs block schemas for the whole process.
func TestAnAdmissionAfterAnInstallRendersTheDocumentItsVerdictWasNotMeasuredUnder(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, artifactID := schemaInstallCostRoom(t)
	var renders int
	service.admissionRendered = func(room string) {
		if room == artifactID {
			renders++
		}
	}
	admit := func(what string) {
		t.Helper()
		withdraw, _, err := service.admitDocument(context.Background(), artifactID)
		if err != nil {
			t.Fatalf("%s: the admission answered %v, want the document admitted", what, err)
		}
		withdraw()
	}
	admit("before the install")
	if renders != 0 {
		t.Fatalf("the admission before the install rendered the document %d times, want none: the room measured it under the served schema", renders)
	}
	installNow(t, service, sizeSchema(t, false))
	service.startBlockWork()
	admit("after the install")
	if renders != 1 {
		t.Errorf("the admission after the install rendered the document %d times, want once", renders)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's service holds no block-work recorder")
	}
	requireOneInstallRender(t, "the admission after the install", work, "admitDocument")
}

// A warm room measured its document outside a schema whose callouts hold paragraphs alone; an
// install then admits the callout's list: a socket's admission takes the room's verdict for none
// and admits the document.
//
//nolint:paralleltest // It installs block schemas for the whole process.
func TestAnAdmissionAfterAnInstallThatAdmitsTheDocumentAdmitsIt(t *testing.T) {
	wide := servedBlockSchema(t)
	narrow := servedBlockSchema(t)
	for index := range narrow.Types {
		if narrow.Types[index].Name == "callout" {
			narrow.Types[index].Content = pmdoc.BlockContentParagraphs
		}
	}
	pmdoctest.UseBlockSchema(t, wide)
	ctx := context.Background()
	service, artifactID := editCostRoom(t, ":::callout{}\n- nested\n:::\n\nUnrelated paragraph.\n")
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	installNow(t, service, narrow)
	schemaInstallPeerCommit(t, service, artifactID, 1, func(txn *crdt.Transaction, element *crdt.YXmlElement) bool {
		text, ok := element.Children()[0].(*crdt.YXmlText)
		if ok {
			text.Insert(txn, 0, "x", nil)
			text.Delete(txn, 0, 1)
		}
		return ok
	})
	if held := service.renderingOf(service.srv.GetDoc(artifactID)).verdict.Load(); held == nil || held.verdict != verdictOutsideSchema {
		t.Fatalf("after a commit under the narrow schema the room holds the verdict %+v, want one outside the schema: the row needs a room that measured its document outside the schema", held)
	}
	installNow(t, service, wide)
	withdraw, _, err := service.admitDocument(ctx, artifactID)
	if err != nil {
		t.Fatalf("after the install that admits the callout's list the admission answered %v, want the document admitted", err)
	}
	withdraw()
}
