package refs

import (
	"context"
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
	listed    func(who model.Actor) []string
	footnotes int
	unread    func(reader referencedByReader) []string
}

const movedDocumentEpoch = `timestamptz '2026-11-01 00:00:00+00'`

var (
	movedDocumentBlocks   = []string{"MOV-1/moved#b1", "MOV-1/moved#b2", "MOV-1/moved#b3"}
	stayingDocumentBlocks = []string{"MOV-1/stays#b1", "MOV-1/stays#b2", "MOV-1/stays#b3"}
)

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
			listed: func(who model.Actor) []string {
				if who == privateAuthor {
					return stays[:1]
				}
				return nil
			},
			unread: func(reader referencedByReader) []string {
				if reader.who == privateAuthor {
					return nil
				}
				return stays[:1]
			},
		},
		{
			name: "a block of the moved document beside a newer block reserved for alice",
			database: shapeMovedDocument(t, map[string][]string{BlockNodeKind: stays[:1]},
				`delete from block_refs where from_node not in ('MOV-1/moved#b1', 'MOV-1/stays#b1')`,
				`update block_refs set created_at = `+movedDocumentEpoch+` + case when from_node = 'MOV-1/stays#b1' then interval '2 minutes' else interval '1 minute' end`),
			stated: []string{moved[0], stays[0]},
			listed: func(who model.Actor) []string {
				if who == privateAuthor {
					return stays[:1]
				}
				return nil
			},
			unread: func(reader referencedByReader) []string {
				if reader.who == privateAuthor {
					return nil
				}
				return stays[:1]
			},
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
			listed: func(who model.Actor) []string {
				if who == privateAuthor {
					return []string{moved[0], "MOV-2/moved#b9"}
				}
				return moved[:1]
			},
			unread: func(reader referencedByReader) []string {
				if reader.who == privateAuthor {
					return nil
				}
				return []string{"MOV-2/moved#b9"}
			},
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
			stated: []string{moved[0], "PRIV/secret#b1"}, listed: every([]string{"PRIV/secret#b1"}),
			unread: func(reader referencedByReader) []string {
				if reader.viewer.All || slices.Contains(reader.viewer.Sees, "PRIV") {
					return nil
				}
				return []string{"PRIV/secret#b1"}
			},
		},
		{
			name: "a block of the moved document beside a block of a document reserved for alice",
			database: shapeMovedDocument(t, map[string][]string{"artifact": {"MOV-1/stays"}},
				`delete from block_refs where from_node not in ('MOV-1/moved#b1', 'MOV-1/stays#b1')`),
			stated: []string{moved[0], stays[0]}, listed: every(stays[:1]),
			unread: func(reader referencedByReader) []string {
				if reader.who == privateAuthor {
					return nil
				}
				return stays[:1]
			},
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
			stated: moved[:1], listed: every(moved[:1]),
			unread: func(reader referencedByReader) []string {
				if reader.who == privateAuthor {
					return nil
				}
				return moved[:1]
			},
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
	if want := sorted(seed.stated); !slices.Equal(sorted(stated), want) {
		t.Fatalf("the statement of MOV-1 holds the blocks %v; the seed means %v", sorted(stated), want)
	}
	if want := sorted(seed.listed(who)); !slices.Equal(sorted(listed), want) {
		t.Fatalf("the whole read of MOV-1 lists the blocks %v; the seed means %v", sorted(listed), want)
	}
}

func movedDocumentOracle(t *testing.T, seed movedDocumentSeed, reader referencedByReader, query ReferencedByQuery) referencedByList {
	t.Helper()
	var unread []string
	if seed.unread != nil {
		unread = seed.unread(reader)
	}
	if len(unread) == 0 {
		return referencedByOracle(t, seed.database.Pool, reader.who, query)
	}
	ctx := context.Background()
	tx, err := seed.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read without %v: %v", unread, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	deleted, err := tx.Exec(ctx, `delete from block_refs where from_node = any($1::text[])`, unread)
	if err != nil || deleted.RowsAffected() != int64(len(unread)) {
		t.Fatalf("delete the links of %v: %d deleted, %v", unread, deleted.RowsAffected(), err)
	}
	return referencedByOracle(t, tx, reader.who, query)
}

func withoutDependsOn(query ReferencedByQuery) ReferencedByQuery {
	query.EdgeKinds = slices.DeleteFunc(slices.Clone(query.EdgeKinds), func(kind string) bool { return kind == "depends_on" })
	return query
}

// The pages of each moved-document seed of a few links (newMovedDocumentSeeds), for each surface
// and each reader of referencedByFirstReaders (alice, a proven session whose list does not name
// PRIV, and bob whose viewer reads every row), of every kind and of no depends_on, at 20 and 3
// rows, join to the rows of the surface's list of the whole read without the links of the blocks
// the reader may not read (movedDocumentOracle), and the moved document's rows are one source whose
// count of citing nodes is their number, as the whole read groups them.
// TestReferencedByPagesOfTheOtherReadersOfAListWithAMovedDocumentJoinToTheWholeRead holds the same
// seeds for referencedByOtherReaders, and
// TestReferencedByOneRowPagesOfAListWithAMovedDocumentJoinToTheWholeRead bob's pages of one row.
func TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, newMovedDocumentSeeds(t), referencedBySurfaces, movedDocumentReadersOf(referencedByFirstReaders...), []int{20, 3},
		everyKindDrawn, noDependsOnDrawn)
}

// The pages of each moved-document seed of a few links (newMovedDocumentSeeds) join as
// TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead's do, for each surface and each
// reader of referencedByOtherReaders (bob, a proven session whose list names PRIV, and alice whose
// viewer reads every row), of every kind and of no depends_on, at 20 and 3 rows.
func TestReferencedByPagesOfTheOtherReadersOfAListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	requireMovedDocumentPagesJoin(t, newMovedDocumentSeeds(t), referencedBySurfaces, movedDocumentReadersOf(referencedByOtherReaders...), []int{20, 3},
		everyKindDrawn, noDependsOnDrawn)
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
							requireMovedShape(t, seed, reader.who)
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
							requirePagesJoinTo(t, ctx, seed.database.Pool, reader.who, query, size, want)
						})
					}
				}
			}
		}
	}
}

// The count of today's surface's list over each moved-document seed is the number of rows its
// pages hold joined, which is the number of rows of the surface's list of the whole read without
// the links of the blocks the reader may not read (movedDocumentOracle), read by every kind the
// page draws and by no depends_on: over each seed of a few links (newMovedDocumentSeeds) for each
// reader, and over the two long seeds, which reserve nothing (newLongMovedDocumentSeed,
// newMovedDocumentInOtherBatchesSeed), for bob, a proven session whose list does not name PRIV and
// bob whose viewer reads every row. The count's filter of the edge and node kinds a page draws is
// held over the fixtures of TestReferencedByCountIsTheRowsItsPagesHold and
// TestReferencedByCountOfEveryArmAndOfRowsANodeReadDecidesIsTheRowsItsPagesHold, and the details
// surface's count over the same seeds by
// TestReferencedByDetailsCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold.
func TestReferencedByCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	requireMovedDocumentCountsAreTheRowsTheirPagesHold(t, ReferencedByHeader)
}

// The count of the details surface's list over each moved-document seed is the rows its pages
// hold, as TestReferencedByCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold holds today's
// surface's, over the same seeds, readers and reads.
func TestReferencedByDetailsCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	requireMovedDocumentCountsAreTheRowsTheirPagesHold(t, ReferencedByDetails)
}

func requireMovedDocumentCountsAreTheRowsTheirPagesHold(t *testing.T, surface ReferencedBySurface) {
	t.Helper()
	type countedSeed struct {
		seed    movedDocumentSeed
		readers []referencedByReader
	}
	var seeds []countedSeed
	for _, seed := range newMovedDocumentSeeds(t) {
		seeds = append(seeds, countedSeed{seed, movedDocumentReaders()})
	}
	for _, seed := range []movedDocumentSeed{newLongMovedDocumentSeed(t), newMovedDocumentInOtherBatchesSeed(t)} {
		seeds = append(seeds, countedSeed{seed, movedDocumentReadersOfAnUnreservedSeed()})
	}
	for _, counted := range seeds {
		for _, reader := range counted.readers {
			for _, kinds := range []referencedByDrawn{everyKindDrawn, noDependsOnDrawn} {
				t.Run(counted.seed.name+"/"+string(surface)+"/"+reader.name+"/"+kinds.name, func(t *testing.T) {
					requireMovedShape(t, counted.seed, reader.who)
					query := kinds.query(referencedByQueryFor("MOV-1", surface, reader))
					requireCountIsTheRowsItsPagesHold(t, counted.seed.database, reader.who, query, movedDocumentOracle(t, counted.seed, reader, query))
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
	whole, _, _, _, err := edgeRowsStatement(reader.who, Query{Direction: "in", Kind: "issue", ID: "MOV-1"})
	if err != nil {
		t.Fatalf("write the whole read's statement: %v", err)
	}
	for _, seed := range everyMovedDocumentSeed(t) {
		t.Run(seed.name, func(t *testing.T) {
			recorder := &statementRecorder{Queryer: seed.database.Pool}
			if _, err := ReferencedByRows(ctx, recorder, reader.who, referencedByQueryFor("MOV-1", ReferencedByHeader, reader), 0, 20); err != nil {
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
// (everyMovedDocumentSeed) are the whole read's: the moved document's footnoted blocks under its old
// ref_key give it footnotes where the whole read answers them.
func TestReferencedByFootnoteDocumentsOfAListWithAMovedDocumentAreTheWholeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, seed := range everyMovedDocumentSeed(t) {
		for _, reader := range movedDocumentReaders() {
			t.Run(seed.name+"/"+reader.name, func(t *testing.T) {
				requireMovedShape(t, seed, reader.who)
				want := oracleFootnoteDocuments(t, seed.database.Pool, reader.who, "MOV-1", 16, referencedByWithheld{})
				if len(want) != seed.footnotes {
					t.Fatalf("the whole read gives footnotes to %d documents; the seed means %d", len(want), seed.footnotes)
				}
				got, err := ReferencedByFootnoteDocuments(ctx, seed.database.Pool, reader.who, referencedByQueryFor("MOV-1", ReferencedByDetails, reader), 16)
				if err != nil {
					t.Fatalf("read the footnote documents: %v", err)
				}
				if !slices.Equal(got, want) {
					t.Errorf("the page read's footnote documents are %v; the whole read's are %v", got, want)
				}
			})
		}
	}
}

type writtenLinkCase struct {
	name, issue, row string
	pinned           bool
	withheld         referencedByWithheld
}

func newWrittenLinkSeed(t *testing.T) (*store.Store, []writtenLinkCase) {
	t.Helper()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-11", "ACME-12", "ACME-13", "ACME-21", "ACME-22", "ACME-31", "ACME-32",
		"ACME-41", "ACME-42", "ACME-43"} {
		s.issue(key, nil, s.at(0))
	}

	held, _ := s.document("ACME-11", "moved-md", s.at(1))
	s.blockRow(held, "b1", "ACME-11/moved-md#b1", "A held note[^1].", s.at(1))
	s.moveDocument(held, "ACME-12")
	writer, _ := s.document("ACME-13", "moved-md", s.at(2))
	s.blockRow(writer, "b1", "ACME-13/moved-md#b1", "A written note.", s.at(2))
	reserveForAuthor(t, s.tx, graphstore.KindArtifact, s.moveDocument(writer, "ACME-11"))
	s.blockLink(writer, "b1", "ACME-11/moved-md#b1", "ACME-1", s.at(3))

	away, _ := s.document("ACME-21", "reused-md", s.at(4))
	s.blockRow(away, "b1", "ACME-21/reused-md#b1", "A note moved away.", s.at(4))
	reserveForAuthor(t, s.tx, graphstore.KindArtifact, s.moveDocument(away, "ACME-22"))
	reusing, _ := s.document("ACME-21", "reused-md", s.at(5))
	s.blockRow(reusing, "b1", "ACME-21/reused-md#b1", "A note under the reused address.", s.at(5))
	s.blockLink(reusing, "b1", "ACME-21/reused-md#b1", "ACME-2", s.at(6))

	kept, _ := s.document("ACME-41", "kept-md", s.at(4))
	s.blockRow(kept, "b1", "ACME-41/kept-md#b1", "A kept note.", s.at(4))
	s.moveDocument(kept, "ACME-42")
	reservedWriter, _ := s.document("ACME-43", "kept-md", s.at(5))
	s.blockRow(reservedWriter, "b1", "ACME-43/kept-md#b1", "A note reserved for alice.", s.at(5))
	reserveForAuthor(t, s.tx, BlockNodeKind, "ACME-43/kept-md#b1")
	execFixture(t, s.tx, "make alice the author of ACME-43/kept-md#b1", `
		update graph_nodes set made_by = '{"kind":"user","id":"alice"}' where kind = 'block' and id = 'ACME-43/kept-md#b1'`)
	s.moveDocument(reservedWriter, "ACME-41")
	s.blockLink(reservedWriter, "b1", "ACME-41/kept-md#b1", "ACME-4", s.at(6))

	pinned, _ := s.document("ACME-31", "pinned-md", s.at(7))
	s.blockRow(pinned, "b1", "ACME-31/pinned-md#b1", "A pinned note.", s.at(7))
	s.moveDocument(pinned, "ACME-32")
	retired, retiredKey := s.document("ACME-31", "pinned-md", s.at(8))
	execFixture(t, s.tx, "version the retired document twice", `
		insert into artifact_versions (artifact_id, number, authors) values ($1::uuid, 1, '[]'), ($1::uuid, 2, '[]')`, retired)
	execFixture(t, s.tx, "retire the document", `insert into artifact_retirements (artifact_id) values ($1::uuid)`, retired)
	reserveForAuthor(t, s.tx, graphstore.KindArtifact, retiredKey)
	const risk = "55555555-5555-4555-8555-555555555551"
	s.storeNode(graphstore.KindRisk, risk, "ACME", s.at(9))
	s.storeTuple(graphstore.KindRisk, risk, graphstore.TuplePartOf, BlockNodeKind, "ACME-31/pinned-md#b1", s.at(9))
	s.mention(graphstore.KindRisk, risk, "ACME-3", s.at(9))
	s.commit()
	return database, []writtenLinkCase{
		{name: "a link a reserved document wrote from the old address of a readable one after two moves", issue: "ACME-1",
			row: "ACME-11/moved-md#b1", withheld: referencedByWithheld{rows: []string{"ACME-11/moved-md#b1"}}},
		{name: "a link a readable document wrote from the address a reserved one held before it moved", issue: "ACME-2",
			row: "ACME-21/reused-md#b1", withheld: referencedByWithheld{names: []string{away}}},
		{name: "a risk pinned through a reused address to a retired document reserved for alice", issue: "ACME-3",
			row: risk, pinned: true, withheld: referencedByWithheld{names: []string{"ACME-31/pinned-md#b1"}}},
		{name: "a link a readable document wrote from its block reserved for alice under the old address of a readable one", issue: "ACME-4",
			row: "ACME-41/kept-md#b1", withheld: referencedByWithheld{rows: []string{"ACME-41/kept-md#b1"}}},
	}
}

// The pages, the count and the footnote documents decide each block link by the document and the
// block row that wrote it (block_refs' artifact_id and block_id), and a pinned parent by the
// document it pins, never by the address a block's id spells, which moves keep and later writes
// and documents reuse (newWrittenLinkSeed): a link a document reserved for alice wrote, after two
// moves, from the address a readable document's block still holds is withheld from bob with its
// footnote; a link a readable document wrote from the address a document reserved for alice held
// before it moved is bob's; a readable risk pinned, through an address a retired document reserved
// for alice reuses, to that document's last version answers bob with no parent; and a link a
// readable document wrote, after a move, from its block reserved for alice under the address a
// readable document's block still holds is withheld from bob. For each reader the pages join to the
// whole read less what the reader may not read, and the count is their rows.
func TestReferencedByPagesAndCountDecideEachBlockLinkByItsWriter(t *testing.T) {
	t.Parallel()
	database, cases := newWrittenLinkSeed(t)
	ctx := context.Background()
	for _, written := range cases {
		for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
			t.Run(written.name+"/"+reader.name, func(t *testing.T) {
				whole, err := Edges(ctx, database.Pool, reader.who, Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: written.issue})
				if err != nil {
					t.Fatalf("read the whole list of %s: %v", written.issue, err)
				}
				at := slices.IndexFunc(whole, func(edge Edge) bool { return edge.Node.ID == written.row })
				if at < 0 || written.pinned && whole[at].Node.ParentVersion == nil {
					t.Fatalf("the whole read of %s answers %s; the seed means a row of %s, pinned %t", written.issue, edgeNames(whole), written.row, written.pinned)
				}
				var withheld referencedByWithheld
				if reader.who != privateAuthor {
					withheld = written.withheld
				}
				query := referencedByQueryFor(written.issue, ReferencedByHeader, reader)
				want := referencedByOracleWithout(t, database.Pool, reader.who, query, withheld)
				requirePagesJoinTo(t, ctx, database.Pool, reader.who, query, 20, want)
				count, err := ReferencedByCount(ctx, database.Pool, reader.who, query)
				if err != nil {
					t.Fatalf("count the list: %v", err)
				}
				if count != len(want.edges) {
					t.Errorf("the count is %d; the whole read's list less what %s may not read holds %d", count, reader.name, len(want.edges))
				}
				footnotes, err := ReferencedByFootnoteDocuments(ctx, database.Pool, reader.who, query, 16)
				if err != nil {
					t.Fatalf("read the footnote documents: %v", err)
				}
				if wantFootnotes := oracleFootnoteDocuments(t, database.Pool, reader.who, written.issue, 16, withheld); !slices.Equal(footnotes, wantFootnotes) {
					t.Errorf("the page read's footnote documents are %v; the whole read's less what %s may not read are %v", footnotes, reader.name, wantFootnotes)
				}
			})
		}
	}
}

// A reasoning node's place among the blocks of a document that moved is decided as the whole
// read decides it, from every placement of its kind in the list, whatever candidates a page's
// batches hold: a risk on a block a moved document keeps under its old address and a risk on a
// block of a document that stays, 31 comments reserved for alice between them, which put the
// first risk alone in the first batch of a page of 20, answer each reader with the parents the
// whole read gives them.
func TestReferencedByPagesPlaceAReasoningNodeAsTheWholeListPlacesIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-2", "ACME-11", "ACME-12", "ACME-13"} {
		s.issue(key, nil, s.at(0))
	}
	moved, _ := s.document("ACME-11", "moved-md", s.at(1))
	s.blockRow(moved, "b1", "ACME-11/moved-md#b1", "A moved note.", s.at(1))
	s.moveDocument(moved, "ACME-12")
	stays, _ := s.document("ACME-13", "stays-md", s.at(2))
	s.blockRow(stays, "b1", "ACME-13/stays-md#b1", "A note that stays.", s.at(2))
	const onMoved, onStays = "55555555-5555-4555-8555-555555555561", "55555555-5555-4555-8555-555555555562"
	for _, placed := range []struct {
		risk, block string
		minute      int
	}{{onMoved, "ACME-11/moved-md#b1", 100}, {onStays, "ACME-13/stays-md#b1", 50}} {
		s.storeNode(graphstore.KindRisk, placed.risk, "ACME", s.at(placed.minute))
		s.storeTuple(graphstore.KindRisk, placed.risk, graphstore.TuplePartOf, BlockNodeKind, placed.block, s.at(placed.minute))
		s.mention(graphstore.KindRisk, placed.risk, "ACME-1", s.at(placed.minute))
	}
	for minute := 99; minute > 68; minute-- {
		comment := s.comment("ACME-2", nil, s.at(minute))
		s.mention("comment", comment, "ACME-1", s.at(minute))
		reserveForAuthor(t, s.tx, "comment", comment)
	}
	s.commit()
	ctx := context.Background()
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		t.Run(reader.name, func(t *testing.T) {
			query := referencedByQueryFor("ACME-1", ReferencedByHeader, reader)
			want := referencedByOracle(t, database.Pool, reader.who, query)
			parents := map[string]bool{}
			for _, edge := range want.edges {
				parents[edge.Node.ID] = edge.Node.Parent != nil
			}
			if parents[onMoved] || !parents[onStays] {
				t.Fatalf("the whole read places the risk on the moved block %t and the risk on the block that stays %t; the seed means false and true",
					parents[onMoved], parents[onStays])
			}
			requirePagesJoinTo(t, ctx, database.Pool, reader.who, query, 20, want)
		})
	}
}
