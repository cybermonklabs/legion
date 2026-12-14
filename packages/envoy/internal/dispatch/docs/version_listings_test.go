package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const listedClosing, listedReworded = "Closing paragraph.", "Closing paragraph, reworded."

// listedDocument is a document whose version 1, this build's rendering of the engine fixture
// "mixed v1" after a number of filler paragraphs, the block index holds, with the four spellings a
// test stores after it: this build's rendering and the engine's of the tree as it is, and of the
// tree with its closing paragraph reworded, each with its blocks placed in its own bytes.
type listedDocument struct {
	database                           *store.Store
	service                            *Service
	id, closingID                      string
	thisBuild, reworded                string
	engine, engineReworded             string
	thisBuildBlocks, rewordedBlocks    []model.ArtifactBlock
	engineBlocks, engineRewordedBlocks []model.ArtifactBlock
}

// newListedDocument is the listed document after filler paragraphs that both writers spell alike;
// deferBlockIndexBlocks of them put it above the bound past which a write defers its block index.
func newListedDocument(t *testing.T, filler int) listedDocument {
	t.Helper()
	database, service := blockIndexService(t)
	ctx := context.Background()
	var paragraphs strings.Builder
	for index := range filler {
		fmt.Fprintf(&paragraphs, "Filler paragraph %05d.\n\n", index)
	}
	engine := paragraphs.String() + refstest.EngineSpelling(t, "mixed v1")
	tree, err := pmdoc.ParseRendering(engine)
	if err != nil {
		t.Fatal(err)
	}
	thisBuild, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	id := createOwedDocument(t, database, service, "CORE-1", "", "listed", thisBuild, "")
	settle(t, database, id)
	reconcileBlockIndex(t, service, "")
	if at := blockIndexAt(t, database, id); at == nil || *at != 1 {
		t.Fatalf("the owed pass leaves the block index at %v, want version 1", at)
	}
	rendering, thisBuildBlocks, err := service.TextWithBlocks(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if rendering != thisBuild {
		t.Fatalf("this build renders the document as %q, the test needs %q", rendering, thisBuild)
	}
	document := listedDocument{database: database, service: service, id: id, thisBuild: thisBuild,
		engine: engine, thisBuildBlocks: thisBuildBlocks}
	live, err := service.docTree(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	reworded := rewordClosing(t, live, listedClosing, listedReworded)
	document.closingID = reworded.Children[len(reworded.Children)-1].ID()
	var offsets []pmdoc.BlockOffset
	document.reworded, offsets, err = pmdoc.RenderWithBlockOffsets(reworded)
	if err != nil {
		t.Fatal(err)
	}
	document.rewordedBlocks = offsetBlocks(offsets)
	document.engineReworded = strings.Replace(engine, listedClosing, listedReworded, 1)
	var placed bool
	if document.engineBlocks, placed = pmdoc.PlacedIn(engine, thisBuild, thisBuildBlocks); !placed {
		t.Fatalf("the engine's %q is not placed as this build's %q", engine, thisBuild)
	}
	if document.engineRewordedBlocks, placed = pmdoc.PlacedIn(document.engineReworded, document.reworded, document.rewordedBlocks); !placed {
		t.Fatalf("the engine's %q is not placed as this build's %q", document.engineReworded, document.reworded)
	}
	return document
}

// rewordClosing is a copy of tree whose last paragraph, which reads from, reads text.
func rewordClosing(t *testing.T, tree *pmdoc.Node, from, text string) *pmdoc.Node {
	t.Helper()
	copied := *tree
	copied.Children = append([]*pmdoc.Node(nil), tree.Children...)
	last := len(copied.Children) - 1
	paragraph := *copied.Children[last]
	word := *paragraph.Children[0]
	if word.Text != from {
		t.Fatalf("last paragraph reads %q, want %q", word.Text, from)
	}
	word.Text = text
	paragraph.Children = []*pmdoc.Node{&word}
	copied.Children[last] = &paragraph
	return &copied
}

// storeDeferredVersion stores markdown as version number of document id, as a build of renderer
// version stamp stores a version whose block index its write leaves to the reconciliation: the
// document owed, and blocks recorded as the version's listing unless they are nil, as a build that
// predates the listings leaves it.
func storeDeferredVersion(t *testing.T, document listedDocument, number, stamp int, markdown string, blocks []model.ArtifactBlock) {
	t.Helper()
	ctx := context.Background()
	tx, err := document.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version, created_at)
		values ($1, $2, $3, '[{"kind":"user","id":"alice"}]', $4, $5)
	`, document.id, number, markdown, stamp, time.Now().Add(time.Duration(number)*time.Hour)); err != nil {
		t.Fatalf("store version %d: %v", number, err)
	}
	if blocks != nil {
		if err := recordVersionListing(ctx, tx, document.id, number, blocks); err != nil {
			t.Fatalf("record the listing of version %d: %v", number, err)
		}
	}
	if err := queueDocumentIndexOwed(ctx, tx, document.id, document.service.markingRule); err != nil {
		t.Fatalf("owe version %d: %v", number, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// changedVersions is the changed version of each of blocks, by block id.
func changedVersions(t *testing.T, document listedDocument, blocks []model.ArtifactBlock) map[string]int {
	t.Helper()
	versions := map[string]int{}
	for _, block := range blocks {
		var version int
		if err := document.database.Pool.QueryRow(context.Background(),
			`select changed_version from document_blocks where artifact_id = $1 and block_id = $2`,
			document.id, block.ID).Scan(&version); err != nil {
			t.Fatalf("read block %s: %v", block.ID, err)
		}
		versions[block.ID] = version
	}
	return versions
}

func listingCount(t *testing.T, document listedDocument) int {
	t.Helper()
	var count int
	if err := document.database.Pool.QueryRow(context.Background(),
		`select count(*) from document_version_listings where artifact_id = $1`, document.id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// The block-index reconciliation indexes each version a write left to it in order, with the
// listing that write recorded, so each block's reading is compared between a version and the one
// before it: versions that only respell keep a block's changed version, a real change takes the
// version that made it, and a change followed by an exact revert takes the reverting version. Those
// three rows run on a document above the deferral bound, as does an upload of this build there,
// which leaves the block index owed and records its listing. A version with no listing, an earlier
// build's, carries only the rows whose blocks read the same in their places there; each other row
// takes a new version, dated by the version its text stands since, even where the latest version
// holds the row's bytes again. Every row ends with the latest version indexed and no listing left.
func TestTheReconciliationIndexesEachRecordedVersionInOrder(t *testing.T) {
	t.Parallel()
	// A version is either stored as a deferring write of a build of renderer version stamp stores
	// it, or, where upload is set, uploaded through this build's own write path.
	type stored struct {
		markdown func(listedDocument) string
		blocks   func(listedDocument) []model.ArtifactBlock
		stamp    int
		upload   func(listedDocument) string
	}
	thisBuild := func(d listedDocument) string { return d.thisBuild }
	reworded := func(d listedDocument) string { return d.reworded }
	engine := func(d listedDocument) string { return d.engine }
	engineReworded := func(d listedDocument) string { return d.engineReworded }
	thisBuildBlocks := func(d listedDocument) []model.ArtifactBlock { return d.thisBuildBlocks }
	rewordedBlocks := func(d listedDocument) []model.ArtifactBlock { return d.rewordedBlocks }
	engineBlocks := func(d listedDocument) []model.ArtifactBlock { return d.engineBlocks }
	engineRewordedBlocks := func(d listedDocument) []model.ArtifactBlock { return d.engineRewordedBlocks }
	unlisted := func(listedDocument) []model.ArtifactBlock { return nil }
	switchBuild := pmdoc.RendererVersion + 1
	for _, row := range []struct {
		name     string
		filler   int
		versions []stored
		// closing is the changed version the closing paragraph takes, and others that of every
		// other block.
		closing, others int
	}{
		{
			name:   "two switch-written versions that only respell keep the version",
			filler: deferBlockIndexBlocks,
			versions: []stored{
				{markdown: engine, blocks: engineBlocks, stamp: switchBuild},
				{markdown: engine, blocks: engineBlocks, stamp: switchBuild},
				{markdown: thisBuild, blocks: thisBuildBlocks, stamp: pmdoc.RendererVersion},
			},
			closing: 1, others: 1,
		},
		{
			name:   "a real change in a deferred version takes that version",
			filler: deferBlockIndexBlocks,
			versions: []stored{
				{markdown: engineReworded, blocks: engineRewordedBlocks, stamp: switchBuild},
				{markdown: reworded, blocks: rewordedBlocks, stamp: pmdoc.RendererVersion},
			},
			closing: 2, others: 1,
		},
		{
			name:   "a change and then its exact revert take the reverting version",
			filler: deferBlockIndexBlocks,
			versions: []stored{
				{markdown: reworded, blocks: rewordedBlocks, stamp: pmdoc.RendererVersion},
				{markdown: thisBuild, blocks: thisBuildBlocks, stamp: pmdoc.RendererVersion},
			},
			closing: 3, others: 1,
		},
		{
			// An upload gives the paragraph it rewords a new id, so this row shows the write path
			// deferring and listing; the rows above, whose listings keep the ids, show the comparison.
			name:   "this build's upload above the bound defers, lists its blocks and is indexed in order",
			filler: deferBlockIndexBlocks,
			versions: []stored{
				{upload: reworded},
			},
			closing: 2, others: 1,
		},
		{
			name: "an unlisted version that changes a block, then its revert, gives the block a new version",
			versions: []stored{
				{markdown: reworded, blocks: unlisted, stamp: pmdoc.RendererVersion},
				{markdown: thisBuild, blocks: thisBuildBlocks, stamp: pmdoc.RendererVersion},
			},
			closing: 3, others: 1,
		},
		{
			name: "an unlisted version keeps the blocks it leaves alone, and dates the one it changes",
			versions: []stored{
				{markdown: reworded, blocks: unlisted, stamp: pmdoc.RendererVersion},
				{markdown: reworded, blocks: rewordedBlocks, stamp: pmdoc.RendererVersion},
			},
			closing: 2, others: 1,
		},
		{
			name: "two unlisted versions carry only the rows both leave alone",
			versions: []stored{
				{markdown: reworded, blocks: unlisted, stamp: pmdoc.RendererVersion},
				{markdown: thisBuild, blocks: unlisted, stamp: pmdoc.RendererVersion},
				{markdown: thisBuild, blocks: thisBuildBlocks, stamp: pmdoc.RendererVersion},
			},
			closing: 3, others: 1,
		},
		{
			name: "an unlisted version that only respells carries every row",
			versions: []stored{
				{markdown: engine, blocks: unlisted, stamp: switchBuild},
				{markdown: thisBuild, blocks: thisBuildBlocks, stamp: pmdoc.RendererVersion},
			},
			closing: 1, others: 1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			document := newListedDocument(t, row.filler)
			for index, version := range row.versions {
				if version.upload == nil {
					storeDeferredVersion(t, document, index+2, version.stamp, version.markdown(document), version.blocks(document))
					continue
				}
				upload := version.upload(document)
				var written WrittenText
				token := liveDocumentToken(t, document.service, document.id)
				if err := joinedWrite(document.service, func(ctx context.Context) (err error) {
					written, err = WriteDocumentText(ctx, document.service, document.id, upload, model.Actor{Kind: "user", ID: "alice"}, nil, false, token)
					return err
				}); err != nil {
					t.Fatalf("upload version %d: %v", index+2, err)
				}
				if written.Version.Number != index+2 || written.Markdown != upload {
					t.Fatalf("the upload wrote version %d as %d bytes, want version %d as the %d bytes uploaded", written.Version.Number, len(written.Markdown), index+2, len(upload))
				}
				if at := blockIndexAt(t, document.database, document.id); at != nil {
					t.Fatalf("this build's upload of version %d leaves the block index at version %d, want it owed with the write deferred", index+2, *at)
				}
				if listed := listingCount(t, document); listed != index+1 {
					t.Fatalf("after this build's upload of version %d, %d listings are recorded, want %d", index+2, listed, index+1)
				}
			}
			latest := len(row.versions) + 1
			document.service.readings.take()
			// The reconciliation takes each version below the latest in its own step, in ascending
			// order (indexRecordedVersions), before the latest: a listed version is indexed, and an
			// unlisted one has the index's rows carried through it (recordCarriedRows).
			for want := 2; want < latest; want++ {
				if done, err := document.service.advanceBlockIndex(context.Background(), document.id); err != nil || done {
					t.Fatalf("the step to version %d answered done %t, %v", want, done, err)
				}
				var held int
				var carried bool
				if err := document.database.Pool.QueryRow(context.Background(), `
					select coalesce((select max(version) from document_indexed_versions where artifact_id = $1), 0),
					       exists (select 1 from document_version_listings where artifact_id = $1 and version = $2 and carried)
				`, document.id, want).Scan(&held, &carried); err != nil || (held != want && !carried) {
					t.Fatalf("a step leaves the index holding version %d and version %d carried %t (%v), want version %d taken", held, want, carried, err, want)
				}
			}
			reconcileBlockIndex(t, document.service, "")
			readings := document.service.readings.take()
			if at := blockIndexAt(t, document.database, document.id); at == nil || *at != latest {
				t.Fatalf("the reconciliation leaves the block index at %v, want version %d", at, latest)
			}
			if left := listingCount(t, document); left != 0 {
				t.Errorf("the reconciliation leaves %d listings, want none", left)
			}
			if readings.Unknown != 0 || readings.Ambiguous != 0 {
				t.Errorf("the versions answer %+v, want no Unknown or Ambiguous reading", readings)
			}
			// An upload that rewords the closing paragraph gives it a new id; every other block
			// keeps the id version 1 gave it.
			rendering, live, err := document.service.TextWithBlocks(context.Background(), document.id)
			if err != nil || len(live) != len(document.thisBuildBlocks) {
				t.Fatalf("the live document holds %d blocks (%v), want version 1's %d", len(live), err, len(document.thisBuildBlocks))
			}
			closing := live[len(live)-1].ID
			if row.versions[len(row.versions)-1].upload == nil && closing != document.closingID {
				t.Fatalf("the live document's last block is %s, want the closing paragraph %s", closing, document.closingID)
			}
			versions := changedVersions(t, document, live)
			for index, block := range live {
				want := row.others
				if block.ID == closing {
					want = row.closing
				} else if block.ID != document.thisBuildBlocks[index].ID {
					t.Errorf("block %d is %s, want version 1's %s", index, block.ID, document.thisBuildBlocks[index].ID)
				}
				if got := versions[block.ID]; got != want {
					t.Errorf("the %s written %q stands at version %d, want %d", block.Type, rendering[block.From:block.To], got, want)
				}
			}
		})
	}
}

// A write whose block index does not hold the version before it leaves its own version to the
// reconciliation with its listing, rather than comparing its blocks with a version several writes
// back. The reconciliation then indexes the recorded version below it first and the write's own
// version from its listing, even while the live document has moved past it.
func TestAWriteAfterAnUnindexedVersionLeavesItsBlocksToTheReconciliation(t *testing.T) {
	t.Parallel()
	document := newListedDocument(t, 0)
	storeDeferredVersion(t, document, 2, pmdoc.RendererVersion, document.reworded, document.rewordedBlocks)
	const twice = "Closing paragraph, reworded twice."
	editLiveTree(t, document.service, document.id, func(tree *pmdoc.Node) *pmdoc.Node {
		return rewordClosing(t, tree, listedClosing, twice)
	})
	settleBrowserWrite(t, document.service, document.id)
	var latest int
	if err := document.database.Pool.QueryRow(context.Background(),
		`select max(number) from artifact_versions where artifact_id = $1`, document.id).Scan(&latest); err != nil || latest != 3 {
		t.Fatalf("the settlement wrote version %d (%v), want version 3", latest, err)
	}
	if at := blockIndexAt(t, document.database, document.id); at != nil {
		t.Fatalf("the settlement indexed its version against version 1, leaving the index at %d; want it owed", *at)
	}
	if listed := listingCount(t, document); listed != 2 {
		t.Fatalf("%d listings are recorded, want versions 2 and 3", listed)
	}
	if !listedInItsWrite(t, document, 3) {
		t.Fatalf("version 3 has no listing its own write recorded in the transaction that wrote it")
	}
	editLiveTree(t, document.service, document.id, func(tree *pmdoc.Node) *pmdoc.Node {
		return rewordClosing(t, tree, twice, "Closing paragraph, reworded a third time.")
	})
	document.service.readings.take()
	reconcileBlockIndex(t, document.service, "")
	if at := blockIndexAt(t, document.database, document.id); at == nil || *at != 3 {
		t.Fatalf("the reconciliation leaves the block index at %v with the live document ahead, want version 3", at)
	}
	if readings := document.service.readings.take(); readings.Unknown != 0 || readings.Ambiguous != 0 {
		t.Errorf("the versions answer %+v, want no Unknown or Ambiguous reading", readings)
	}
	for id, version := range changedVersions(t, document, document.thisBuildBlocks) {
		want := 1
		if id == document.closingID {
			want = 3
		}
		if version != want {
			t.Errorf("block %s stands at version %d, want %d", id, version, want)
		}
	}
}

// An upload of exactly the live text changes nothing in the live document, and leaves its version
// owed without rendering it; it still records that version's listing, in the transaction that
// writes the version, from the live tree it read. The live document holds an unsettled third `---`
// rule after version 1's two, so the reconciliation can tell the two rules apart only by the ids that
// listing names: once it has indexed the upload's version and a later settled one, both original
// rules stand at version 1, the added rule at the upload's version and the reworded closing
// paragraph at the settlement's.
func TestAnIdenticalUploadRecordsItsListing(t *testing.T) {
	t.Parallel()
	const (
		original   = "Intro.\n\n---\n\n---\n\nClosing paragraph.\n"
		threeRules = "Intro.\n\n---\n\n---\n\n---\n\nClosing paragraph.\n"
		reworded   = "Intro.\n\n---\n\n---\n\n---\n\nClosing paragraph, reworded.\n"
	)
	ctx := context.Background()
	database, service := blockIndexService(t)
	id := createOwedDocument(t, database, service, "CORE-1", "", "owed-rules", original, "")
	settle(t, database, id)
	reconcileBlockIndex(t, service, "")
	document := listedDocument{database: database, service: service, id: id}
	if at := blockIndexAt(t, database, id); at == nil || *at != 1 {
		t.Fatalf("the owed pass leaves the block index at %v, want version 1", at)
	}
	text, first, err := service.TextWithBlocks(ctx, id)
	if err != nil || text != original || len(first) != 4 {
		t.Fatalf("version 1 reads %q with %d blocks (%v), want %q with four", text, len(first), err, original)
	}
	intro, firstRule, secondRule, closing := first[0].ID, first[1].ID, first[2].ID, first[3].ID

	// The service settles a room only after an hour, so the added rule stays unsettled.
	var addedRule string
	editLiveTree(t, service, id, func(tree *pmdoc.Node) *pmdoc.Node {
		added := &pmdoc.Node{Type: "hr"}
		edited := *tree
		edited.Children = []*pmdoc.Node{tree.Children[0], tree.Children[1], tree.Children[2], added, tree.Children[3]}
		pmdoc.EnsureBlockIDs(&edited)
		addedRule = added.ID()
		return &edited
	})
	live, liveBlocks, err := service.TextWithBlocks(ctx, id)
	if err != nil || live != threeRules {
		t.Fatalf("the live edit reads %q (%v), want %q", live, err, threeRules)
	}
	token := liveDocumentToken(t, service, id)
	var written WrittenText
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		written, err = WriteDocumentText(ctx, service, id, live, model.Actor{Kind: "user", ID: "alice"}, nil, false, token)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if written.Version.Number != 2 || written.Markdown != threeRules {
		t.Fatalf("the upload wrote version %d as %q, want version 2 holding %q", written.Version.Number, written.Markdown, threeRules)
	}
	if at := blockIndexAt(t, database, id); at != nil {
		t.Fatalf("the upload indexed version 2, leaving the index at %d; want it owed", *at)
	}
	if !listedInItsWrite(t, document, 2) {
		t.Errorf("the upload left version 2 owed with no listing written in its own transaction")
	}
	if listed := recordedListing(t, document, 2); !sameBlockPlaces(listed, liveBlocks) {
		t.Errorf("version 2 lists the blocks %v, want the live document's %v", blockPlaces(listed), blockPlaces(liveBlocks))
	}
	var unstamped bool
	if err := database.Pool.QueryRow(ctx, `select renderer_version is null and document_token is null from artifact_versions where artifact_id = $1 and number = 2`,
		id).Scan(&unstamped); err != nil || !unstamped {
		t.Errorf("the upload stamped version 2 (%v), want it unstamped, as a version with no rendering of its own is", err)
	}

	editLiveTree(t, service, id, func(tree *pmdoc.Node) *pmdoc.Node {
		return rewordClosing(t, tree, listedClosing, listedReworded)
	})
	settleBrowserWrite(t, service, id)
	settled, settledBlocks, err := service.TextWithBlocks(ctx, id)
	if err != nil || settled != reworded {
		t.Fatalf("the settled document reads %q (%v), want %q", settled, err, reworded)
	}
	service.readings.take()
	reconcileBlockIndex(t, service, "")
	if at := blockIndexAt(t, database, id); at == nil || *at != 3 {
		t.Fatalf("the reconciliation leaves the block index at %v, want version 3", at)
	}
	if readings := service.readings.take(); readings.Unknown != 0 || readings.Ambiguous != 0 {
		t.Errorf("the versions answer %+v, want no Unknown or Ambiguous reading", readings)
	}
	versions := changedVersions(t, document, settledBlocks)
	for _, block := range []struct {
		name, id string
		want     int
	}{{"intro", intro, 1}, {"first rule", firstRule, 1}, {"second rule", secondRule, 1}, {"added rule", addedRule, 2}, {"closing paragraph", closing, 3}} {
		if got := versions[block.id]; got != block.want {
			t.Errorf("the %s %s stands at version %d, want %d", block.name, block.id, got, block.want)
		}
	}
}

// An upload whose two renders disagree - the rendering its live write recorded of the tree it left
// is not the version's markdown - indexes no blocks from that rendering, leaves its version owed,
// and records the version's listing from the replacement's own rendering of the stored text, with
// the ids the replacement wrote. A recorded replacement rendering of any other text lists nothing,
// so no listing names offsets into bytes the version does not store. No input is known to make
// the renders disagree, so each row stands one in: it rewrites the recorded rendering of the live
// write, and of the replacement too in the second row, between ReplaceText and the version's
// index, the steps WriteDocumentText takes.
func TestAVersionWhoseRendersDisagreeRecordsItsListing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		staleReplace bool
	}{
		{"the replacement's rendering lists the version", false},
		{"a replacement rendering of another text lists nothing", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			id := createOwedDocument(t, database, service, "CORE-1", "", "disagreeing", "Intro.\n\nClosing paragraph.\n", "")
			settle(t, database, id)
			reconcileBlockIndex(t, service, "")
			document := listedDocument{database: database, service: service, id: id}
			alice := model.Actor{Kind: "user", ID: "alice"}
			var replacement []model.ArtifactBlock
			if err := joinedWrite(service, func(ctx context.Context) error {
				stored, err := service.ReplaceText(ctx, id, "Intro.\n\nClosing paragraph, reworded.\n", alice, nil)
				if err != nil {
					return err
				}
				ledger := ledgerFrom(ctx)
				write := ledger.liveWriteFor(id)
				recorded := ledger.textRenderings[id]
				if write == nil || write.tree == nil || recorded.markdown != stored {
					return fmt.Errorf("the upload recorded no live rendering, or a replacement rendering of %q rather than %q", recorded.markdown, stored)
				}
				write.markdown += "\nDisagreeing.\n"
				replacement = offsetBlocks(recorded.offsets)
				if row.staleReplace {
					recorded.markdown += "\nAnother text.\n"
					ledger.textRenderings[id] = recorded
				}
				version, err := ledger.QueueVersion(ctx, id, stored, []model.Actor{alice}, nil)
				if err != nil {
					return err
				}
				_, _, err = service.IndexDocumentReferences(ctx, id, version.Number, stored)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if at := blockIndexAt(t, database, id); at != nil {
				t.Fatalf("the write indexed version 2, leaving the index at %d; want it owed", *at)
			}
			listed := recordedListing(t, document, 2)
			switch {
			case row.staleReplace && listed != nil:
				t.Errorf("version 2 lists %v from a rendering of another text, want no listing", blockPlaces(listed))
			case !row.staleReplace && (!listedInItsWrite(t, document, 2) || !sameBlockPlaces(listed, replacement)):
				t.Errorf("version 2 lists %v, want the replacement's %v, recorded in its own write", blockPlaces(listed), blockPlaces(replacement))
			}
		})
	}
}

// listedInItsWrite is whether version number of document has a listing of its own, not one the
// reconciliation carried, written by the transaction that wrote the version's row.
func listedInItsWrite(t *testing.T, document listedDocument, number int) bool {
	t.Helper()
	var listed bool
	if err := document.database.Pool.QueryRow(context.Background(), `
		select exists (
			select 1 from artifact_versions v
			join document_version_listings l on l.artifact_id = v.artifact_id and l.version = v.number
			where v.artifact_id = $1 and v.number = $2 and not l.carried and l.xmin = v.xmin
		)
	`, document.id, number).Scan(&listed); err != nil {
		t.Fatalf("read the listing of version %d: %v", number, err)
	}
	return listed
}

// recordedListing is the listing version number of document's own write recorded, nil where it
// recorded none.
func recordedListing(t *testing.T, document listedDocument, number int) []model.ArtifactBlock {
	t.Helper()
	var encoded []byte
	err := document.database.Pool.QueryRow(context.Background(),
		`select blocks from document_version_listings where artifact_id = $1 and version = $2 and not carried`,
		document.id, number).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the listing of version %d: %v", number, err)
	}
	blocks, err := listingBlocks(encoded)
	if err != nil {
		t.Fatalf("decode the listing of version %d: %v", number, err)
	}
	return blocks
}

// sameBlockPlaces is whether listed and want name the same blocks, each with the same id, type
// and byte range, in the same order.
func sameBlockPlaces(listed, want []model.ArtifactBlock) bool {
	return slices.EqualFunc(listed, want, func(a, b model.ArtifactBlock) bool {
		return a.ID == b.ID && a.Type == b.Type && a.From == b.From && a.To == b.To
	})
}

// blockPlaces is each of blocks for a message: its id, type and byte range.
func blockPlaces(blocks []model.ArtifactBlock) []string {
	places := make([]string, len(blocks))
	for index, block := range blocks {
		places[index] = fmt.Sprintf("%s %s %d-%d", block.ID, block.Type, block.From, block.To)
	}
	return places
}

// A backlog of 300 owed versions, half of them with no listing, is worked through in one tick, one
// version per transaction: an unlisted revert deep in the chain still gives the block it reverts a
// new version, and every block no version changed keeps version 1.
func TestTheReconciliationWorksThroughALongChainOfOwedVersions(t *testing.T) {
	t.Parallel()
	document := newListedDocument(t, 0)
	const last = 301
	for number := 2; number <= last; number++ {
		markdown, blocks := document.thisBuild, document.thisBuildBlocks
		if number == 150 {
			markdown, blocks = document.reworded, document.rewordedBlocks
		}
		if number%2 == 1 && number != last {
			blocks = nil
		}
		storeDeferredVersion(t, document, number, pmdoc.RendererVersion, markdown, blocks)
	}
	reconcileBlockIndex(t, document.service, "")
	if at := blockIndexAt(t, document.database, document.id); at == nil || *at != last {
		t.Fatalf("the reconciliation leaves the block index at %v, want version %d", at, last)
	}
	if left := listingCount(t, document); left != 0 {
		t.Errorf("the reconciliation leaves %d listings, want none", left)
	}
	for id, version := range changedVersions(t, document, document.thisBuildBlocks) {
		want := 1
		if id == document.closingID {
			want = 151
		}
		if version != want {
			t.Errorf("block %s stands at version %d, want %d", id, version, want)
		}
	}
}

// The block-index reconciliation decides a quoted list's changed version from each version the
// supported writes leave to it. Version 1, indexed, holds the list in this build's spelling or,
// where an older renderer wrote it, the other bullet's, indexed in its own bytes. An upload of
// exactly the live text and then a settled edit of the closing paragraph keep a respelled list's
// version and time and record no later text of it. A change a deferring write stored, then an
// upload of the live text that restores the list, take the restoring version, whichever renderer
// wrote version 1. Behind a settled edit of the closing paragraph, a version 2 that is missing,
// that the parser refuses, or that holds the list twice shows no continuity: the list takes the
// version its text stands since, with that version's time and its text recorded there, and the
// reconciliation counts each of the edit's five blocks different and none the same.
func TestTheReconciliationDatesAQuotedListByTheHistoryItReads(t *testing.T) {
	t.Parallel()
	const unreadable = ":::unknown{#b1}\nBody.\n:::\n"
	if _, err := pmdoc.ReadVersion(unreadable); err == nil {
		t.Fatalf("the parser reads %q whole; the test needs a version it refuses", unreadable)
	}
	if _, err := pmdoc.ParseRendering(unreadable); err == nil {
		t.Fatalf("the renderer reads %q back; the test needs a version it refuses", unreadable)
	}
	tree, err := pmdoc.ParseRendering("> - alpha\n> - bravo\n\nClosing paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	rendering, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	var respelled string
	switch {
	case strings.Contains(rendering, "> - alpha\n"):
		respelled = strings.ReplaceAll(rendering, "> - ", "> * ")
	case strings.Contains(rendering, "> * alpha\n"):
		respelled = strings.ReplaceAll(rendering, "> * ", "> - ")
	default:
		t.Fatalf("this build renders the quoted list as %q, with neither bullet", rendering)
	}
	type history int
	const (
		respelling history = iota
		changeAndRestore
		missing
		refused
		listedTwice
	)
	for _, row := range []struct {
		name string
		// legacy has an older renderer write version 1 in the other bullet's spelling.
		legacy  bool
		history history
		// list and closing are the versions the list and the closing paragraph end at, and texts
		// the versions the list's text is recorded at.
		list, closing int
		texts         []int32
	}{
		{name: "a respelling upload and an unrelated edit keep the list's version", legacy: true, history: respelling,
			list: 1, closing: 3, texts: []int32{1}},
		{name: "a change and then a restoring upload take the restoring version", history: changeAndRestore,
			list: 3, closing: 1, texts: []int32{1, 2, 3}},
		{name: "an older renderer's list changed and then restored takes the restoring version", legacy: true, history: changeAndRestore,
			list: 3, closing: 1, texts: []int32{1, 2, 3}},
		{name: "a missing version 2 shows no continuity", legacy: true, history: missing,
			list: 3, closing: 3, texts: []int32{1, 3}},
		{name: "a version 2 the parser refuses shows no continuity", legacy: true, history: refused,
			list: 3, closing: 3, texts: []int32{1, 3}},
		{name: "a version 2 holding the list twice shows no continuity", legacy: true, history: listedTwice,
			list: 2, closing: 3, texts: []int32{1, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, service := blockIndexService(t)
			stored, stamp := "", pmdoc.RendererVersion
			if row.legacy {
				stored, stamp = respelled, pmdoc.RendererVersion-1
			}
			id := createOwedDocument(t, database, service, "CORE-1", "", "quoted-history", rendering, stored)
			if _, err := database.Pool.Exec(ctx, `update artifact_versions set renderer_version = $2 where artifact_id = $1 and number = 1`,
				id, stamp); err != nil {
				t.Fatal(err)
			}
			settle(t, database, id)
			reconcileBlockIndex(t, service, "")
			if at := blockIndexAt(t, database, id); at == nil || *at != 1 {
				t.Fatalf("the owed pass leaves the block index at %v, want version 1", at)
			}
			live, blocks, err := service.TextWithBlocks(ctx, id)
			if err != nil || live != rendering || len(blocks) != 5 || blocks[1].Type != "bullet_list" {
				t.Fatalf("the document reads %q with the blocks %v (%v), want %q with a quote, its list, two items' paragraphs and a closing paragraph",
					live, blockPlaces(blocks), err, rendering)
			}
			list, closing := blocks[1].ID, blocks[4].ID
			if row.legacy {
				placed, ok := pmdoc.PlacedIn(respelled, rendering, blocks)
				var sum string
				if err := database.Pool.QueryRow(ctx, `select text_sha256 from document_blocks where artifact_id = $1 and block_id = $2`,
					id, list).Scan(&sum); err != nil {
					t.Fatal(err)
				}
				if !ok || sum != refs.BlockTextSum(respelled[placed[1].From:placed[1].To]) {
					t.Fatalf("version 1's list is indexed with sum %s; the test needs it indexed in the older renderer's bytes, %q", sum, respelled)
				}
			}
			document := listedDocument{database: database, service: service, id: id}
			switch row.history {
			case respelling:
				uploadLiveText(t, document, 2)
				rewordAndSettle(t, document, 3)
			case changeAndRestore:
				storeDeferredVersion(t, document, 2, pmdoc.RendererVersion, strings.Replace(rendering, "bravo", "brava", 1), blocks)
				uploadLiveText(t, document, 3)
			case missing:
				storeDeferredVersion(t, document, 2, pmdoc.RendererVersion, rendering, nil)
				rewordAndSettle(t, document, 3)
				if _, err := database.Pool.Exec(ctx, `delete from artifact_versions where artifact_id = $1 and number = 2`, id); err != nil {
					t.Fatalf("lose version 2: %v", err)
				}
			case refused:
				storeDeferredVersion(t, document, 2, pmdoc.RendererVersion, unreadable, nil)
				rewordAndSettle(t, document, 3)
			case listedTwice:
				quote := rendering[:strings.Index(rendering, "\n\n"+listedClosing)]
				storeDeferredVersion(t, document, 2, pmdoc.RendererVersion, quote+"\n\n"+rendering, nil)
				rewordAndSettle(t, document, 3)
			}
			service.readings.take()
			reconcileBlockIndex(t, service, "")
			readings := service.readings.take()
			if at := blockIndexAt(t, database, id); at == nil || *at != 3 {
				t.Fatalf("the reconciliation leaves the block index at %v, want version 3", at)
			}
			if left := listingCount(t, document); left != 0 {
				t.Errorf("the reconciliation leaves %d listings, want none", left)
			}
			switch row.history {
			case respelling, changeAndRestore:
				if readings.Unknown != 0 || readings.Ambiguous != 0 {
					t.Errorf("the versions answer %+v, want no Unknown or Ambiguous reading", readings)
				}
			default:
				if readings != (refs.ReadingCounts{Different: 5}) {
					t.Errorf("the versions answer %+v, want each of version 3's five blocks different and none the same", readings)
				}
			}
			for _, block := range []struct {
				name, id string
				version  int
				texts    []int32
			}{{"quoted list", list, row.list, row.texts}, {"closing paragraph", closing, row.closing, nil}} {
				var version int
				var versionTime bool
				var texts []int32
				if err := database.Pool.QueryRow(ctx, `
					select b.changed_version, b.changed_at = v.created_at,
					       coalesce((select array_agg(t.version order by t.version) from document_block_texts t
					                 where t.artifact_id = b.artifact_id and t.block_id = b.block_id), '{}')
					from document_blocks b
					join artifact_versions v on v.artifact_id = b.artifact_id and v.number = b.changed_version
					where b.artifact_id = $1 and b.block_id = $2
				`, id, block.id).Scan(&version, &versionTime, &texts); err != nil {
					t.Fatalf("read the %s %s: %v", block.name, block.id, err)
				}
				if version != block.version || !versionTime || (block.texts != nil && !slices.Equal(texts, block.texts)) {
					t.Errorf("the %s stands at version %d, at that version's time %t, with texts recorded at %v; want version %d at its time, texts at %v",
						block.name, version, versionTime, texts, block.version, block.texts)
				}
			}
		})
	}
}

// uploadLiveText uploads exactly the live text of document as its version number, as the upload
// route writes it (WriteDocumentText).
func uploadLiveText(t *testing.T, document listedDocument, number int) {
	t.Helper()
	live, _, err := document.service.TextWithBlocks(context.Background(), document.id)
	if err != nil {
		t.Fatal(err)
	}
	token := liveDocumentToken(t, document.service, document.id)
	var written WrittenText
	if err := joinedWrite(document.service, func(ctx context.Context) (err error) {
		written, err = WriteDocumentText(ctx, document.service, document.id, live, model.Actor{Kind: "user", ID: "alice"}, nil, false, token)
		return err
	}); err != nil {
		t.Fatalf("upload version %d: %v", number, err)
	}
	if written.Version.Number != number || written.Markdown != live {
		t.Fatalf("the upload wrote version %d as %q, want version %d as the live text %q", written.Version.Number, written.Markdown, number, live)
	}
}

// rewordAndSettle rewords document's closing paragraph in the live room and settles it, which
// writes version number.
func rewordAndSettle(t *testing.T, document listedDocument, number int) {
	t.Helper()
	editLiveTree(t, document.service, document.id, func(tree *pmdoc.Node) *pmdoc.Node {
		return rewordClosing(t, tree, listedClosing, listedReworded)
	})
	settleBrowserWrite(t, document.service, document.id)
	var latest int
	if err := document.database.Pool.QueryRow(context.Background(),
		`select max(number) from artifact_versions where artifact_id = $1`, document.id).Scan(&latest); err != nil || latest != number {
		t.Fatalf("the settlement leaves version %d (%v) the latest, want version %d", latest, err, number)
	}
}
