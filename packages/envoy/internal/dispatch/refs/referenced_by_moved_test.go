package refs

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type movedDocumentSeed struct {
	name      string
	database  *store.Store
	stated    []string
	withheld  func(who model.Actor) []string
	listed    func(who model.Actor) []string
	footnotes int
	items     []referencedByItem
}

const movedDocumentEpoch = `timestamptz '2026-11-01 00:00:00+00'`

var (
	movedDocumentBlocks   = []string{"MOV-1/moved#b1", "MOV-1/moved#b2", "MOV-1/moved#b3"}
	stayingDocumentBlocks = []string{"MOV-1/stays#b1", "MOV-1/stays#b2", "MOV-1/stays#b3"}
)

func movedDocumentID(name string) string {
	sum := md5.Sum([]byte(name))
	id := hex.EncodeToString(sum[:])
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
}

func readsPRIVNot(reader referencedByReader) bool {
	return !reader.viewer.All && !slices.Contains(reader.viewer.Sees, "PRIV")
}

func listedForEveryReader(ids ...[]string) func(model.Actor) []string {
	listed := slices.Concat(ids...)
	return func(model.Actor) []string { return listed }
}

func everyMovedDocumentSeed(t *testing.T) []movedDocumentSeed {
	t.Helper()
	return append(newMovedDocumentSeeds(t), newLongMovedDocumentSeed(t), newMovedDocumentInOtherBatchesSeed(t))
}

func newLongMovedDocumentSeed(t *testing.T) movedDocumentSeed {
	t.Helper()
	return movedDocumentSeed{
		name: "the moved document's blocks among 98 more documents",
		database: shapeMovedDocument(t, nil,
			`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
			select md5('mov-fill-' || n)::uuid, 'MOV-1', 'MOV', 'fill-' || n, 'fill ' || n, 'doc', '{"kind":"user","id":"alice"}',
			       `+movedDocumentEpoch+` + make_interval(mins => n)
			from generate_series(1, 98) n`),
		stated: slices.Concat(movedDocumentBlocks, stayingDocumentBlocks), listed: listedForEveryReader(stayingDocumentBlocks),
	}
}

func newMovedDocumentInOtherBatchesSeed(t *testing.T) movedDocumentSeed {
	t.Helper()
	newBlock := []string{"MOV-2/moved#b9"}
	return movedDocumentSeed{
		name: "the moved document's blocks in other batches than its block under its new ref_key",
		database: shapeMovedDocument(t, nil,
			`update block_refs set created_at = `+movedDocumentEpoch+` + make_interval(mins =>
				case when from_node like 'MOV-1/moved#%' then 300 else 200 end + substr(block_id, 2)::int)
			where to_id = 'MOV-1'`,
			`update document_blocks set excerpt = 'Block ' || block_id || ' [^1]' where node_id like 'MOV-1/moved#%'`,
			`update artifacts set created_at = `+movedDocumentEpoch+` + interval '150 minutes' where project_key = 'MOV'`,
			`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
			select md5('mov-fill-' || n)::uuid, 'MOV-1', 'MOV', 'fill-' || n, 'fill ' || n, 'doc', '{"kind":"user","id":"alice"}',
			       `+movedDocumentEpoch+` + make_interval(mins => 100 + n)
			from generate_series(1, 50) n`,
			`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'b9', ref_key || '#b9', 'paragraph', 'sha', 'Block 9', 1, now() from artifacts where project_key = 'MOV' and slug = 'moved'`,
			`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at)
			select id, 'b9', ref_key || '#b9', 'issue', 'MOV-1', 'depends_on', 1, `+movedDocumentEpoch+`
			from artifacts where project_key = 'MOV' and slug = 'moved'`),
		stated:    slices.Concat(movedDocumentBlocks, stayingDocumentBlocks, newBlock),
		listed:    listedForEveryReader(movedDocumentBlocks, stayingDocumentBlocks, newBlock),
		footnotes: 1,
	}
}

func newMovedDocumentSeeds(t *testing.T) []movedDocumentSeed {
	t.Helper()
	moved, stays, every := movedDocumentBlocks, stayingDocumentBlocks, listedForEveryReader
	return []movedDocumentSeed{
		{
			name:     "a block of the moved document alone",
			database: shapeMovedDocument(t, nil, `delete from block_refs where from_node <> 'MOV-1/moved#b1'`),
			stated:   moved[:1], listed: every(moved[:1]),
		},
		{
			name: "a block of the moved document beside a block reserved for alice",
			database: shapeMovedDocument(t, map[string][]string{BlockNodeKind: stays[:1]},
				`delete from block_refs where from_node not in ('MOV-1/moved#b1', 'MOV-1/stays#b1')`,
				`update block_refs set created_at = `+movedDocumentEpoch+` + case when from_node = 'MOV-1/stays#b1' then interval '1 minute' else interval '2 minutes' end`),
			stated: []string{moved[0], stays[0]},
			withheld: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return nil
				}
				return stays[:1]
			},
			listed: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return stays[:1]
				}
				return moved[:1]
			},
			items: []referencedByItem{referencedByHiddenBlock("the block MOV-1/stays#b1 reserved for alice", reservedForAlice, movedDocumentID("mov-doc-stays"), "b1")},
		},
		{
			name: "a block of the moved document beside a newer block reserved for alice",
			database: shapeMovedDocument(t, map[string][]string{BlockNodeKind: stays[:1]},
				`delete from block_refs where from_node not in ('MOV-1/moved#b1', 'MOV-1/stays#b1')`,
				`update block_refs set created_at = `+movedDocumentEpoch+` + case when from_node = 'MOV-1/stays#b1' then interval '2 minutes' else interval '1 minute' end`),
			stated: []string{moved[0], stays[0]},
			withheld: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return nil
				}
				return stays[:1]
			},
			listed: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return stays[:1]
				}
				return moved[:1]
			},
			items: []referencedByItem{referencedByHiddenBlock("the block MOV-1/stays#b1 reserved for alice", reservedForAlice, movedDocumentID("mov-doc-stays"), "b1")},
		},
		{
			name: "a block of the moved document beside a newer block reserved for alice under its new ref_key",
			database: shapeMovedDocument(t, map[string][]string{BlockNodeKind: {"MOV-2/moved#b9"}},
				`delete from block_refs where from_node <> 'MOV-1/moved#b1'`,
				`update block_refs set created_at = `+movedDocumentEpoch+` + interval '1 minute'`,
				`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				select id, 'b9', ref_key || '#b9', 'paragraph', 'sha', 'Block 9', 1, now() from artifacts where project_key = 'MOV' and slug = 'moved'`,
				`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at)
				select id, 'b9', ref_key || '#b9', 'issue', 'MOV-1', 'mentions', 1, `+movedDocumentEpoch+` + interval '2 minutes'
				from artifacts where project_key = 'MOV' and slug = 'moved'`),
			stated: []string{moved[0], "MOV-2/moved#b9"},
			withheld: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return nil
				}
				return []string{"MOV-2/moved#b9"}
			},
			listed: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return []string{moved[0], "MOV-2/moved#b9"}
				}
				return moved[:1]
			},
			items: []referencedByItem{referencedByHiddenBlock("the block MOV-2/moved#b9 reserved for alice", reservedForAlice, movedDocumentID("mov-doc-moved"), "b9")},
		},
		{
			name: "a block of the moved document beside a block of a private project's document",
			database: shapeMovedDocument(t, nil,
				`delete from block_refs where from_node <> 'MOV-1/moved#b1'`,
				`insert into projects (key, name, default_assignee, owner, visibility) values ('PRIV', 'PRIV', 'alice', 'alice', 'private')`,
				`insert into artifacts (id, project_key, slug, name, kind, created_by)
				values (md5('priv-doc-secret')::uuid, 'PRIV', 'secret', 'secret', 'doc', '{"kind":"user","id":"alice"}')`,
				`insert into artifact_versions (artifact_id, number, authors)
				values (md5('priv-doc-secret')::uuid, 1, '[{"kind":"user","id":"alice"}]')`,
				`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				select id, 'b1', ref_key || '#b1', 'paragraph', 'sha', 'Block 1', 1, now() from artifacts where project_key = 'PRIV'`,
				`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
				select id, 'b1', ref_key || '#b1', 'issue', 'MOV-1', 'mentions', 1 from artifacts where project_key = 'PRIV'`),
			stated: []string{moved[0], "PRIV/secret#b1"},
			withheld: func(who model.Actor) []string {
				if !who.Viewer.All && !slices.Contains(who.Viewer.Sees, "PRIV") {
					return []string{"PRIV/secret#b1"}
				}
				return nil
			},
			listed: func(who model.Actor) []string {
				if !who.Viewer.All && !slices.Contains(who.Viewer.Sees, "PRIV") {
					return moved[:1]
				}
				return []string{"PRIV/secret#b1"}
			},
			items: []referencedByItem{referencedByHiddenDocument("the document PRIV/secret of the private project", readsPRIVNot, movedDocumentID("priv-doc-secret"))},
		},
		{
			name: "a block of the moved document beside a block of a document reserved for alice",
			database: shapeMovedDocument(t, map[string][]string{"artifact": {"MOV-1/stays"}},
				`delete from block_refs where from_node not in ('MOV-1/moved#b1', 'MOV-1/stays#b1')`),
			stated: []string{moved[0], stays[0]},
			withheld: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return nil
				}
				return stays[:1]
			},
			listed: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return stays[:1]
				}
				return moved[:1]
			},
			items: []referencedByItem{referencedByHiddenDocument("the document MOV-1/stays reserved for alice", reservedForAlice, movedDocumentID("mov-doc-stays"))},
		},
		{
			name: "a block of the moved document reserved for alice under the old ref_key a readable document reuses",
			database: shapeMovedDocument(t, map[string][]string{"artifact": {"MOV-2/moved"}},
				`delete from block_refs where from_node <> 'MOV-1/moved#b1'`,
				`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
				values (md5('mov-doc-reused')::uuid, 'MOV-1', 'MOV', 'moved', 'moved', 'doc', '{"kind":"user","id":"alice"}')`,
				`insert into artifact_versions (artifact_id, number, authors)
				values (md5('mov-doc-reused')::uuid, 1, '[{"kind":"user","id":"alice"}]')`,
				`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				values (md5('mov-doc-reused')::uuid, 'b1', 'MOV-1/moved#b1', 'paragraph', 'sha', 'Block 1', 1, now())`),
			stated: moved[:1],
			withheld: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return nil
				}
				return moved[:1]
			},
			listed: func(who model.Actor) []string {
				if who.Kind == privateAuthor.Kind && who.ID == privateAuthor.ID {
					return moved[:1]
				}
				return nil
			},
			items: []referencedByItem{referencedByHiddenDocument("the document MOV-2/moved reserved for alice", reservedForAlice, movedDocumentID("mov-doc-moved"))},
		},
		{
			name: "a block of the moved document beside a block of the kind depends_on",
			database: shapeMovedDocument(t, nil,
				`delete from block_refs where from_node not in ('MOV-1/moved#b1', 'MOV-1/stays#b1')`,
				`update block_refs set kind = 'depends_on' where from_node = 'MOV-1/stays#b1'`),
			stated: []string{moved[0], stays[0]}, listed: every(stays[:1]),
		},
		{
			name: "the moved document's blocks beside a link from a block under its new ref_key that no document holds",
			database: shapeMovedDocument(t, nil,
				`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
				select id, 'b9', ref_key || '#b9', 'issue', 'MOV-1', 'mentions', 1 from artifacts where project_key = 'MOV' and slug = 'moved'`),
			stated: slices.Concat(moved, stays, []string{"MOV-2/moved#b9"}), listed: every(moved, stays),
		},
	}
}

func shapeMovedDocument(t *testing.T, reserved map[string][]string, statements ...string) *store.Store {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	seedMovedDocument(t, database.Pool)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the moved document's shape: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("shape the moved document: %v\n%s", err, statement)
		}
	}
	for kind, ids := range reserved {
		for _, id := range ids {
			reserveForAuthor(t, tx, kind, id)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the moved document's shape: %v", err)
	}
	return database
}

func movedDocumentReaders() []referencedByReader {
	return movedDocumentReadersOf(referencedByReaders...)
}

func movedDocumentReadersOf(readers ...referencedByReader) []referencedByReader {
	readers = slices.Clone(readers)
	for index := range readers {
		readers[index].viewer.Sees = append(slices.Clone(readers[index].viewer.Sees), "MOV")
	}
	return readers
}

func movedDocumentReadersOfAnUnreservedSeed() []referencedByReader {
	return movedDocumentReadersOf(referencedByBob, referencedByUnlistedSession, referencedByAllBob)
}

func requireMovedShape(t *testing.T, seed movedDocumentSeed, who model.Actor) {
	t.Helper()
	if who.Viewer == nil {
		who = recordedReader(t, seed.database.Pool, who)
	}
	ctx := context.Background()
	query := Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: "MOV-1"}
	rows, err := readEdgeRows(ctx, seed.database.Pool, who, query)
	if err != nil {
		t.Fatalf("read the statement's rows of MOV-1: %v", err)
	}
	stated := []string{}
	for _, row := range rows {
		if row.otherKind == BlockNodeKind {
			stated = append(stated, row.otherID)
		}
	}
	edges, err := Edges(ctx, seed.database.Pool, who, query)
	if err != nil {
		t.Fatalf("read the whole list of MOV-1: %v", err)
	}
	listed := []string{}
	for _, edge := range edges {
		if edge.Node.Kind == BlockNodeKind {
			listed = append(listed, edge.Node.ID)
		}
	}
	sorted := func(ids []string) []string { return slices.Sorted(slices.Values(append([]string{}, ids...))) }
	wantStated := seed.stated
	if seed.withheld != nil {
		withheld := seed.withheld(who)
		wantStated = slices.DeleteFunc(slices.Clone(wantStated), func(id string) bool { return slices.Contains(withheld, id) })
	}
	if want := sorted(wantStated); !slices.Equal(sorted(stated), want) {
		t.Fatalf("the protected statement of MOV-1 holds the blocks %v; the seed means %v for %s %s", sorted(stated), want, who.Kind, who.ID)
	}
	if want := sorted(seed.listed(who)); !slices.Equal(sorted(listed), want) {
		t.Fatalf("the whole read of MOV-1 lists the blocks %v; the seed means %v", sorted(listed), want)
	}
}

func movedDocumentOracle(t *testing.T, seed movedDocumentSeed, reader referencedByReader, query ReferencedByQuery) referencedByList {
	t.Helper()
	return referencedByR3(t, seed.database.Pool, reader, query, 0, seed.items...).list
}

func withoutDependsOn(query ReferencedByQuery) ReferencedByQuery {
	query.EdgeKinds = slices.DeleteFunc(slices.Clone(query.EdgeKinds), func(kind string) bool { return kind == "depends_on" })
	return query
}

// The pages of today's surface of each moved-document seed of a few links (newMovedDocumentSeeds),
// for each reader of referencedByFirstReaders (alice, a proven session whose list does not name
// PRIV, and bob whose viewer reads every row), of every kind and of no depends_on, at 20 and 3
// rows, join to R3's rows of the surface's list (movedDocumentOracle), and the moved document's rows
// are one source whose count of citing nodes is their number, as the whole read groups them.
// TestReferencedByDetailsPagesOfAListWithAMovedDocumentJoinToTheWholeRead holds the details
// surface alike, TestReferencedByPagesOfTheOtherReadersOfAListWithAMovedDocumentJoinToTheWholeRead
// and TestReferencedByDetailsPagesOfTheOtherReadersOfAListWithAMovedDocumentJoinToTheWholeRead the
// same seeds for referencedByOtherReaders, and
// TestReferencedByOneRowPagesOfAListWithAMovedDocumentJoinToTheWholeRead bob's pages of one row.
func TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, newMovedDocumentSeeds(t), []ReferencedBySurface{ReferencedByHeader},
		movedDocumentReadersOf(referencedByFirstReaders...), []int{20, 3}, everyKindDrawn, noDependsOnDrawn)
}

// The pages of the details surface of each moved-document seed of a few links
// (newMovedDocumentSeeds) join as TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead
// holds today's surface's, for each reader of referencedByFirstReaders, of every kind and of no
// depends_on, at 20 and 3 rows.
func TestReferencedByDetailsPagesOfAListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, newMovedDocumentSeeds(t), []ReferencedBySurface{ReferencedByDetails},
		movedDocumentReadersOf(referencedByFirstReaders...), []int{20, 3}, everyKindDrawn, noDependsOnDrawn)
}

// The pages of today's surface of each moved-document seed of a few links (newMovedDocumentSeeds)
// join as TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead's do, for each reader of
// referencedByOtherReaders (bob, a proven session whose list names PRIV, and alice whose viewer
// reads every row), of every kind and of no depends_on, at 20 and 3 rows.
func TestReferencedByPagesOfTheOtherReadersOfAListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, newMovedDocumentSeeds(t), []ReferencedBySurface{ReferencedByHeader},
		movedDocumentReadersOf(referencedByOtherReaders...), []int{20, 3}, everyKindDrawn, noDependsOnDrawn)
}

// The pages of the details surface of each moved-document seed of a few links
// (newMovedDocumentSeeds) join as TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead's
// do, for each reader of referencedByOtherReaders, of every kind and of no depends_on, at 20 and 3
// rows.
func TestReferencedByDetailsPagesOfTheOtherReadersOfAListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, newMovedDocumentSeeds(t), []ReferencedBySurface{ReferencedByDetails},
		movedDocumentReadersOf(referencedByOtherReaders...), []int{20, 3}, everyKindDrawn, noDependsOnDrawn)
}

// Bob's pages of one row on today's surface of each moved-document seed of a few links
// (newMovedDocumentSeeds), of every kind and of no depends_on, join as
// TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead's pages of 20 and 3 rows do.
func TestReferencedByOneRowPagesOfAListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, newMovedDocumentSeeds(t), []ReferencedBySurface{ReferencedByHeader}, movedDocumentReadersOf(referencedByBob), []int{1},
		everyKindDrawn, noDependsOnDrawn)
}

// The pages of today's surface of a list whose moved document's blocks stand among the links of 98
// more documents (newLongMovedDocumentSeed), which reserves nothing and holds no depends_on link,
// join as TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead's do, read by every
// kind, at 20 and 3 rows, for bob, a proven session whose list does not name PRIV and bob whose
// viewer reads every row.
// TestReferencedByDetailsPagesOfALongListWithAMovedDocumentJoinToTheWholeRead holds the details
// surface alike, and
// TestReferencedByOneRowPagesOfALongListWithAMovedDocumentJoinToTheWholeRead bob's pages of one row.
func TestReferencedByPagesOfALongListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, []movedDocumentSeed{newLongMovedDocumentSeed(t)}, []ReferencedBySurface{ReferencedByHeader},
		movedDocumentReadersOfAnUnreservedSeed(), []int{20, 3}, everyKindDrawn)
}

// The pages of the details surface of a list whose moved document's blocks stand among the links
// of 98 more documents (newLongMovedDocumentSeed) join as
// TestReferencedByPagesOfALongListWithAMovedDocumentJoinToTheWholeRead holds today's surface's, read
// by every kind, at 20 and 3 rows, for bob, a proven session whose list does not name PRIV and bob
// whose viewer reads every row.
func TestReferencedByDetailsPagesOfALongListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, []movedDocumentSeed{newLongMovedDocumentSeed(t)}, []ReferencedBySurface{ReferencedByDetails},
		movedDocumentReadersOfAnUnreservedSeed(), []int{20, 3}, everyKindDrawn)
}

// Bob's pages of one row on today's surface of a list whose moved document's blocks stand among the
// links of 98 more documents (newLongMovedDocumentSeed), read by every kind, join as
// TestReferencedByPagesOfALongListWithAMovedDocumentJoinToTheWholeRead's pages of 20 and 3 rows do.
func TestReferencedByOneRowPagesOfALongListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, []movedDocumentSeed{newLongMovedDocumentSeed(t)}, []ReferencedBySurface{ReferencedByHeader},
		movedDocumentReadersOf(referencedByBob), []int{1}, everyKindDrawn)
}

// The pages of today's surface of a list whose moved document's blocks stand in other batches than
// its block under its new ref_key, a depends_on link (newMovedDocumentInOtherBatchesSeed), which
// reserves nothing, join as TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead's do,
// read by every kind and by no depends_on, at 20 and 3 rows, for bob, a proven session whose list
// does not name PRIV and bob whose viewer reads every row.
// TestReferencedByDetailsPagesOfAListWithAMovedDocumentInOtherBatchesJoinToTheWholeRead holds the
// details surface alike, and
// TestReferencedByOneRowPagesOfAListWithAMovedDocumentInOtherBatchesJoinToTheWholeRead bob's pages
// of one row.
func TestReferencedByPagesOfAListWithAMovedDocumentInOtherBatchesJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, []movedDocumentSeed{newMovedDocumentInOtherBatchesSeed(t)}, []ReferencedBySurface{ReferencedByHeader},
		movedDocumentReadersOfAnUnreservedSeed(), []int{20, 3}, everyKindDrawn, noDependsOnDrawn)
}

// The pages of the details surface of a list whose moved document's blocks stand in other batches
// than its block under its new ref_key (newMovedDocumentInOtherBatchesSeed) join as
// TestReferencedByPagesOfAListWithAMovedDocumentInOtherBatchesJoinToTheWholeRead holds today's
// surface's, read by every kind and by no depends_on, at 20 and 3 rows, for bob, a proven session
// whose list does not name PRIV and bob whose viewer reads every row.
func TestReferencedByDetailsPagesOfAListWithAMovedDocumentInOtherBatchesJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, []movedDocumentSeed{newMovedDocumentInOtherBatchesSeed(t)}, []ReferencedBySurface{ReferencedByDetails},
		movedDocumentReadersOfAnUnreservedSeed(), []int{20, 3}, everyKindDrawn, noDependsOnDrawn)
}

// Bob's pages of one row on today's surface of a list whose moved document's blocks stand in other
// batches than its block under its new ref_key (newMovedDocumentInOtherBatchesSeed), read by every
// kind and by no depends_on, join as
// TestReferencedByPagesOfAListWithAMovedDocumentInOtherBatchesJoinToTheWholeRead's pages of 20 and 3
// rows do.
func TestReferencedByOneRowPagesOfAListWithAMovedDocumentInOtherBatchesJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, []movedDocumentSeed{newMovedDocumentInOtherBatchesSeed(t)}, []ReferencedBySurface{ReferencedByHeader},
		movedDocumentReadersOf(referencedByBob), []int{1}, everyKindDrawn, noDependsOnDrawn)
}

func requireMovedDocumentPagesJoin(t *testing.T, seeds []movedDocumentSeed, surfaces []ReferencedBySurface, readers []referencedByReader, sizes []int,
	reads ...referencedByDrawn) {
	t.Helper()
	ctx := context.Background()
	for _, seed := range seeds {
		for _, surface := range surfaces {
			for _, reader := range readers {
				for _, kinds := range reads {
					for _, size := range sizes {
						t.Run(fmt.Sprintf("%s/%s/%s/%s/%d", seed.name, surface, reader.name, kinds.name, size), func(t *testing.T) {
							requireMovedShape(t, seed, reader.actor())
							query := kinds.query(referencedByQueryFor("MOV-1", surface, reader))
							want := movedDocumentOracle(t, seed, reader, query)
							var moved []ReferencedBySource
							for index, edge := range want.edges {
								if strings.HasPrefix(edge.Node.ID, "MOV-1/moved#") || strings.HasPrefix(edge.Node.ID, "MOV-2/moved#") {
									moved = append(moved, want.sources[index])
								}
							}
							if len(moved) > 0 && (slices.ContainsFunc(moved, func(source ReferencedBySource) bool { return source != moved[0] }) || moved[0].Nodes != len(moved)) {
								t.Fatalf("the whole read groups the moved document's %d rows as %v; want one source of %d nodes", len(moved), moved, len(moved))
							}
							requirePagesJoinTo(t, ctx, seed.database.Pool, reader.actor(), query, size, want)
						})
					}
				}
			}
		}
	}
}

// The count of today's surface's list over each moved-document seed is the number of rows its
// pages hold joined, which is the number of R3's rows of the surface's list (movedDocumentOracle),
// read by every kind the page draws and by no depends_on: over each seed of a few links
// (newMovedDocumentSeeds) for each reader of referencedByFirstReaders, and over the two long seeds,
// which reserve nothing (newLongMovedDocumentSeed, newMovedDocumentInOtherBatchesSeed), for bob, a
// proven session whose list does not name PRIV and bob whose viewer reads every row. The count's
// filter of the edge and node kinds a page draws is held over the fixtures of
// TestReferencedByCountIsTheRowsItsPagesHold and
// TestReferencedByCountOfEveryArmAndOfRowsANodeReadDecidesIsTheRowsItsPagesHold;
// TestReferencedByCountOfTheOtherReadersOfAListWithAMovedDocumentIsTheRowsItsPagesHold counts the
// seeds of a few links for referencedByOtherReaders, and
// TestReferencedByDetailsCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold and
// TestReferencedByDetailsCountOfTheOtherReadersOfAListWithAMovedDocumentIsTheRowsItsPagesHold the
// details surface alike.
func TestReferencedByCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	requireMovedDocumentCountsAreTheRowsTheirPagesHold(t, ReferencedByHeader, movedDocumentReadersOf(referencedByFirstReaders...), true)
}

// The count of today's surface's list over each moved-document seed of a few links is the rows its
// pages hold, as TestReferencedByCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold holds it, for
// each reader of referencedByOtherReaders.
func TestReferencedByCountOfTheOtherReadersOfAListWithAMovedDocumentIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	requireMovedDocumentCountsAreTheRowsTheirPagesHold(t, ReferencedByHeader, movedDocumentReadersOf(referencedByOtherReaders...), false)
}

// The count of the details surface's list over each moved-document seed is the rows its pages
// hold, as TestReferencedByCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold holds today's
// surface's, over the same seeds, readers and reads.
func TestReferencedByDetailsCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	requireMovedDocumentCountsAreTheRowsTheirPagesHold(t, ReferencedByDetails, movedDocumentReadersOf(referencedByFirstReaders...), true)
}

// The count of the details surface's list over each moved-document seed of a few links is the
// rows its pages hold, as TestReferencedByCountOfTheOtherReadersOfAListWithAMovedDocumentIsTheRowsItsPagesHold
// holds today's surface's, for each reader of referencedByOtherReaders.
func TestReferencedByDetailsCountOfTheOtherReadersOfAListWithAMovedDocumentIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	requireMovedDocumentCountsAreTheRowsTheirPagesHold(t, ReferencedByDetails, movedDocumentReadersOf(referencedByOtherReaders...), false)
}

func requireMovedDocumentCountsAreTheRowsTheirPagesHold(t *testing.T, surface ReferencedBySurface, readers []referencedByReader, longSeeds bool) {
	t.Helper()
	type countedSeed struct {
		seed    movedDocumentSeed
		readers []referencedByReader
	}
	var seeds []countedSeed
	for _, seed := range newMovedDocumentSeeds(t) {
		seeds = append(seeds, countedSeed{seed, readers})
	}
	if longSeeds {
		for _, seed := range []movedDocumentSeed{newLongMovedDocumentSeed(t), newMovedDocumentInOtherBatchesSeed(t)} {
			seeds = append(seeds, countedSeed{seed, movedDocumentReadersOfAnUnreservedSeed()})
		}
	}
	for _, counted := range seeds {
		for _, reader := range counted.readers {
			for _, kinds := range []referencedByDrawn{everyKindDrawn, noDependsOnDrawn} {
				t.Run(counted.seed.name+"/"+string(surface)+"/"+reader.name+"/"+kinds.name, func(t *testing.T) {
					requireMovedShape(t, counted.seed, reader.actor())
					query := kinds.query(referencedByQueryFor("MOV-1", surface, reader))
					requireCountIsTheRowsItsPagesHold(t, counted.seed.database, reader.actor(), query, movedDocumentOracle(t, counted.seed, reader, query))
				})
			}
		}
	}
}

// A page of a list with a moved document (everyMovedDocumentSeed) probes its blocks for one once
// (movedBlocksStatement) and never sends the whole read's statement unrestricted, which the count
// alone reads: each of its reads over graph_edges names the keys it reads (Query.onlyEdges), so the
// moved document's scope (readBlockScope) costs a read of a few keys, not one of the whole list.
func TestAPageOfAListWithAMovedDocumentReadsNoWholeStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reader := movedDocumentReaders()[1]
	whole, _, _, _, err := edgeRowsStatement(reader.actor(), Query{Direction: "in", Kind: "issue", ID: "MOV-1"})
	if err != nil {
		t.Fatalf("write the whole read's statement: %v", err)
	}
	for _, seed := range everyMovedDocumentSeed(t) {
		t.Run(seed.name, func(t *testing.T) {
			recorder := &statementRecorder{Queryer: seed.database.Pool}
			if _, err := ReferencedByRows(ctx, recorder, reader.actor(), referencedByQueryFor("MOV-1", ReferencedByHeader, reader), 0, 20); err != nil {
				t.Fatalf("read the first page: %v", err)
			}
			probes := 0
			for _, statement := range recorder.statements {
				if strings.Contains(statement.sql, whole) {
					t.Errorf("the first page sent the whole read's statement:\n%s", statement.sql)
				}
				if statement.sql == movedBlocksStatement {
					probes++
				}
			}
			if probes != 1 {
				t.Errorf("the first page probed its blocks for a moved one %d times, want once", probes)
			}
		})
	}
}

// The documents a page read gives footnotes to over each moved-document seed
// (everyMovedDocumentSeed) are R3's (referencedByR3): the whole read's with every item the reader
// may not read taken away. The moved document's footnoted blocks under its old ref_key give it
// footnotes where that read answers them.
func TestReferencedByFootnoteDocumentsOfAListWithAMovedDocumentAreTheWholeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, seed := range everyMovedDocumentSeed(t) {
		for _, reader := range movedDocumentReaders() {
			t.Run(seed.name+"/"+reader.name, func(t *testing.T) {
				requireMovedShape(t, seed, reader.actor())
				query := referencedByQueryFor("MOV-1", ReferencedByDetails, reader)
				want := referencedByR3(t, seed.database.Pool, reader, query, 16, seed.items...).footnotes
				if len(want) != seed.footnotes {
					t.Fatalf("R3 gives footnotes to %d documents; the seed means %d", len(want), seed.footnotes)
				}
				got, err := ReferencedByFootnoteDocuments(ctx, seed.database.Pool, reader.actor(), query, 16)
				if err != nil {
					t.Fatalf("read the footnote documents: %v", err)
				}
				if !slices.Equal(got, want) {
					t.Errorf("the page read's footnote documents are %v; R3's are %v", got, want)
				}
			})
		}
	}
}

func TestReferencedByPagesPlaceAReasoningNodeAsTheWholeListPlacesIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-2", "ACME-11", "ACME-12", "ACME-13"} {
		s.issue(key, nil, s.at(0))
	}
	moved, _ := s.indexedDocument("ACME-11", "moved-md", s.at(1), "A moved note.\n")
	s.moveDocument(moved, "ACME-12")
	s.indexedBlockLinks(moved, 2, s.at(2), "A moved note, indexed again.\n")
	stays, _ := s.indexedDocument("ACME-13", "stays-md", s.at(2), "A note that stays.\n")
	const onMoved, onStays = "55555555-5555-4555-8555-555555555561", "55555555-5555-4555-8555-555555555562"
	for _, placed := range []struct {
		risk, block string
		minute      int
	}{{onMoved, "ACME-11/moved-md#b1", 100}, {onStays, "ACME-13/stays-md#b1", 50}} {
		s.storeNode(graphstore.KindRisk, placed.risk, "ACME", s.at(placed.minute))
		s.storeTuple(graphstore.KindRisk, placed.risk, graphstore.TuplePartOf, BlockNodeKind, placed.block, s.at(placed.minute))
		s.mention(graphstore.KindRisk, placed.risk, "ACME-1", s.at(placed.minute))
	}
	hiddenBlock := s.reserveBlock(stays, "b1")
	hiddenBlock.removal = append(hiddenBlock.removal, referencedByBlockPlacementRemoval(graphstore.KindRisk, onStays, "ACME-13/stays-md#b1"))
	items := []referencedByItem{hiddenBlock}
	for minute := 99; minute > 68; minute-- {
		comment := s.comment("ACME-2", nil, s.at(minute))
		s.mention("comment", comment, "ACME-1", s.at(minute))
		reserveForAuthor(t, s.tx, "comment", comment)
		items = append(items, referencedByItem{name: "the comment " + comment + " reserved for alice", hidden: reservedForAlice, removal: []referencedByRemoval{
			{`delete from refs where from_kind = 'comment' and from_id = $1`, []any{comment}},
			{`delete from graph_nodes where kind = 'comment' and id = $1`, []any{comment}},
			{`delete from comments where id = $1::uuid`, []any{comment}},
		}})
	}
	s.commit()
	ctx := context.Background()
	parents := map[string]*model.NodeParent{}
	for _, edge := range referencedByOracle(t, database.Pool, privateAuthor, referencedByQueryFor("ACME-1", ReferencedByHeader, referencedByAlice)).edges {
		parents[edge.Node.ID] = edge.Node.Parent
	}
	if parents[onMoved] != nil || parents[onStays] == nil {
		t.Fatalf("alice's whole read places the risk on the moved block %v and the risk on the block that stays %v; the seed means none and one",
			parents[onMoved], parents[onStays])
	}
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		t.Run(reader.name, func(t *testing.T) {
			query := referencedByQueryFor("ACME-1", ReferencedByHeader, reader)
			t.Run("ordinary whole read matches pages", func(t *testing.T) {
				want := referencedByOracle(t, database.Pool, reader.actor(), query)
				requirePagesJoinTo(t, ctx, database.Pool, reader.actor(), query, 20, want)
			})
			requireR3(t, ctx, database.Pool, reader, query, 20, 16, referencedByR3(t, database.Pool, reader, query, 16, items...))
		})
	}
}
