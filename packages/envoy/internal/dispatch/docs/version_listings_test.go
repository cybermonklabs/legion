package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const listedClosing, listedReworded = "Closing paragraph.", "Closing paragraph, reworded."

// listedDocument is a document whose version 1, this build's rendering of the engine fixture
// "mixed v1", the block index holds, with the four spellings a test stores after it: this build's
// rendering and the engine's of the tree as it is, and of the tree with its closing paragraph
// reworded, each with its blocks placed in its own bytes.
type listedDocument struct {
	database                           *store.Store
	service                            *Service
	id, closingID                      string
	thisBuild, reworded                string
	engine, engineReworded             string
	thisBuildBlocks, rewordedBlocks    []model.ArtifactBlock
	engineBlocks, engineRewordedBlocks []model.ArtifactBlock
}

func newListedDocument(t *testing.T) listedDocument {
	t.Helper()
	database, service := blockIndexService(t)
	ctx := context.Background()
	engine := refstest.EngineSpelling(t, "mixed v1")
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

// changedVersions is the changed version of each block of this build's rendering, by block id.
func changedVersions(t *testing.T, document listedDocument) map[string]int {
	t.Helper()
	versions := map[string]int{}
	for _, block := range document.thisBuildBlocks {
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
// version that made it, and a change followed by an exact revert takes the reverting version. A
// version with no listing, an earlier build's, carries only the rows whose blocks read the same in
// their places there; each other row takes a new version, dated by the version its text stands
// since, even where the latest version holds the row's bytes again. Every row ends with the latest
// version indexed and no listing left.
func TestTheReconciliationIndexesEachRecordedVersionInOrder(t *testing.T) {
	t.Parallel()
	type stored struct {
		markdown func(listedDocument) string
		blocks   func(listedDocument) []model.ArtifactBlock
		stamp    int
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
		versions []stored
		// closing is the changed version the closing paragraph takes, and others that of every
		// other block.
		closing, others int
	}{
		{
			name: "two switch-written versions that only respell keep the version",
			versions: []stored{
				{engine, engineBlocks, switchBuild},
				{engine, engineBlocks, switchBuild},
				{thisBuild, thisBuildBlocks, pmdoc.RendererVersion},
			},
			closing: 1, others: 1,
		},
		{
			name: "a real change in a deferred version takes that version",
			versions: []stored{
				{engineReworded, engineRewordedBlocks, switchBuild},
				{reworded, rewordedBlocks, pmdoc.RendererVersion},
			},
			closing: 2, others: 1,
		},
		{
			name: "a change and then its exact revert take the reverting version",
			versions: []stored{
				{reworded, rewordedBlocks, pmdoc.RendererVersion},
				{thisBuild, thisBuildBlocks, pmdoc.RendererVersion},
			},
			closing: 3, others: 1,
		},
		{
			name: "an unlisted version that changes a block, then its revert, gives the block a new version",
			versions: []stored{
				{reworded, unlisted, pmdoc.RendererVersion},
				{thisBuild, thisBuildBlocks, pmdoc.RendererVersion},
			},
			closing: 3, others: 1,
		},
		{
			name: "an unlisted version keeps the blocks it leaves alone, and dates the one it changes",
			versions: []stored{
				{reworded, unlisted, pmdoc.RendererVersion},
				{reworded, rewordedBlocks, pmdoc.RendererVersion},
			},
			closing: 2, others: 1,
		},
		{
			name: "two unlisted versions carry only the rows both leave alone",
			versions: []stored{
				{reworded, unlisted, pmdoc.RendererVersion},
				{thisBuild, unlisted, pmdoc.RendererVersion},
				{thisBuild, thisBuildBlocks, pmdoc.RendererVersion},
			},
			closing: 3, others: 1,
		},
		{
			name: "an unlisted version that only respells carries every row",
			versions: []stored{
				{engine, unlisted, switchBuild},
				{thisBuild, thisBuildBlocks, pmdoc.RendererVersion},
			},
			closing: 1, others: 1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			document := newListedDocument(t)
			for index, version := range row.versions {
				storeDeferredVersion(t, document, index+2, version.stamp, version.markdown(document), version.blocks(document))
			}
			latest := len(row.versions) + 1
			document.service.readings.take()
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
			versions := changedVersions(t, document)
			for _, block := range document.thisBuildBlocks {
				want := row.others
				if block.ID == document.closingID {
					want = row.closing
				}
				if got := versions[block.ID]; got != want {
					t.Errorf("the %s written %q at version 1 stands at version %d, want %d", block.Type, document.thisBuild[block.From:block.To], got, want)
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
	document := newListedDocument(t)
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
	editLiveTree(t, document.service, document.id, func(tree *pmdoc.Node) *pmdoc.Node {
		return rewordClosing(t, tree, twice, "Closing paragraph, reworded a third time.")
	})
	reconcileBlockIndex(t, document.service, "")
	if at := blockIndexAt(t, document.database, document.id); at == nil || *at != 3 {
		t.Fatalf("the reconciliation leaves the block index at %v with the live document ahead, want version 3", at)
	}
	for id, version := range changedVersions(t, document) {
		want := 1
		if id == document.closingID {
			want = 3
		}
		if version != want {
			t.Errorf("block %s stands at version %d, want %d", id, version, want)
		}
	}
}

// A backlog of 300 owed versions, half of them with no listing, is worked through in one tick, one
// version per transaction: an unlisted revert deep in the chain still gives the block it reverts a
// new version, and every block no version changed keeps version 1.
func TestTheReconciliationWorksThroughALongChainOfOwedVersions(t *testing.T) {
	t.Parallel()
	document := newListedDocument(t)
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
	for id, version := range changedVersions(t, document) {
		want := 1
		if id == document.closingID {
			want = 151
		}
		if version != want {
			t.Errorf("block %s stands at version %d, want %d", id, version, want)
		}
	}
}
