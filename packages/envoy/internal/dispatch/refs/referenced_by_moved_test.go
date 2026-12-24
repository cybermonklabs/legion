package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedDocumentSeed is MOV-1's list after one of its documents moved to MOV-2 (seedMovedDocument),
// in a shape where a read that answers a block by the other blocks of its own call to
// loadBlockNodes can answer otherwise than the whole read, which hands it every block of the list
// in one call. stated is the block ids of the whole read's statement, which are every reader's,
// and listed the block ids the whole read answers for the reader who, so that a seed which lost
// its shape fails (requireMovedShape) rather than passing over a list with no moved block;
// footnotes is how many documents the whole read gives footnotes to; unread is the blocks of the
// statement a reader may not read, whose links the pages' list is the whole read's without
// (movedDocumentOracle).
type movedDocumentSeed struct {
	name      string
	database  *store.Store
	stated    []string
	listed    func(who model.Actor) []string
	footnotes int
	unread    func(reader referencedByReader) []string
}

// movedDocumentEpoch is referencedByEpoch as SQL, the minute 0 of the moved-document seeds.
const movedDocumentEpoch = `timestamptz '2026-11-01 00:00:00+00'`

// newMovedDocumentSeeds writes the moved-document seeds, each over seedMovedDocument:
//
//   - its blocks as written, and 98 more documents attached to MOV-1: the moved document's three
//     blocks are rows of the statement that the whole read drops, since no block of the list names
//     the document's new ref_key;
//   - a fourth block of the moved document, under its new ref_key and the list's oldest link, of
//     the kind depends_on, which a read may leave out, and 50 more documents attached to MOV-1
//     between it and the three: the whole read answers all four, since its list names MOV-2/moved,
//     as one source; the three's excerpts call a footnote;
//   - one block of the moved document alone, which the whole read answers by its node id;
//   - that block beside an older block of the other document reserved for alice: the statement
//     holds both for every reader, so the whole read drops the moved document's block for every
//     reader, and answers the reserved block to alice alone; every other reader's pages answer the
//     moved document's block, as the whole read answers it without the reserved block's link; and
//     the same with the reserved block the newer link, so that it is the first block a page's batch
//     names;
//   - that block beside a newer block reserved for alice under the moved document's new ref_key:
//     the whole read answers the moved document's block to every reader, and the reserved block to
//     alice alone;
//   - that block beside a block of a document of the private project PRIV, which alice and the
//     session whose list names PRIV read: the whole read drops the moved document's block, and the
//     pages of every other reader answer it, as the whole read answers it without the link they may
//     not read;
//   - that block beside a block of the other document of the kind depends_on: the whole read drops
//     the moved document's block, whatever kinds a read draws;
//   - its blocks beside a link from a block under its new ref_key that no document holds: the
//     whole read answers the three, since that link's row names MOV-2/moved, and not the link.
func newMovedDocumentSeeds(t *testing.T) []movedDocumentSeed {
	t.Helper()
	moved := []string{"MOV-1/moved#b1", "MOV-1/moved#b2", "MOV-1/moved#b3"}
	stays := []string{"MOV-1/stays#b1", "MOV-1/stays#b2", "MOV-1/stays#b3"}
	every := func(ids ...[]string) func(model.Actor) []string {
		listed := slices.Concat(ids...)
		return func(model.Actor) []string { return listed }
	}
	return []movedDocumentSeed{
		{
			name: "the moved document's blocks among 98 more documents",
			database: shapeMovedDocument(t, nil,
				`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
				select md5('mov-fill-' || n)::uuid, 'MOV-1', 'MOV', 'fill-' || n, 'fill ' || n, 'doc', '{"kind":"user","id":"alice"}',
				       `+movedDocumentEpoch+` + make_interval(mins => n)
				from generate_series(1, 98) n`),
			stated: slices.Concat(moved, stays), listed: every(stays),
		},
		{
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
			stated: slices.Concat(moved, stays, []string{"MOV-2/moved#b9"}), listed: every(moved, stays, []string{"MOV-2/moved#b9"}),
			footnotes: 1,
		},
		{
			name:     "a block of the moved document alone",
			database: shapeMovedDocument(t, nil, `delete from block_refs where from_node <> 'MOV-1/moved#b1'`),
			stated:   moved[:1], listed: every(moved[:1]),
		},
		{
			name: "a block of the moved document beside a block reserved for alice",
			database: shapeMovedDocument(t, stays[:1],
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
			database: shapeMovedDocument(t, stays[:1],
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
			database: shapeMovedDocument(t, []string{"MOV-2/moved#b9"},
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

// shapeMovedDocument opens a database, writes seedMovedDocument into it, runs statements and reserves
// each block of reserved for alice.
func shapeMovedDocument(t *testing.T, reserved []string, statements ...string) *store.Store {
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
	for _, block := range reserved {
		reserveForAuthor(t, tx, BlockNodeKind, block)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the moved document's shape: %v", err)
	}
	return database
}

// movedDocumentReaders is referencedByReaders, each reading MOV too, the project of
// seedMovedDocument.
func movedDocumentReaders() []referencedByReader {
	readers := slices.Clone(referencedByReaders)
	for index := range readers {
		readers[index].viewer.Sees = append(slices.Clone(readers[index].viewer.Sees), "MOV")
	}
	return readers
}

// requireMovedShape fails t unless the whole read of MOV-1 holds seed's shape for who: its
// statement's block ids are seed.stated, and its answer's block ids seed.listed(who).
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

// movedDocumentOracle is query's surface of reader's whole read of MOV-1 (referencedByOracle),
// read in a transaction that first deletes the links of the blocks seed.unread names for reader,
// and rolled back: the list the whole read would answer if the blocks the reader may not read cited
// nothing, which is what a page holds, since such a block decides no visible block's place.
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

// withoutDependsOn is query drawing every edge kind it draws but depends_on, the kind of the
// moved document's block under its new ref_key (newMovedDocumentSeeds).
func withoutDependsOn(query ReferencedByQuery) ReferencedByQuery {
	query.EdgeKinds = slices.DeleteFunc(slices.Clone(query.EdgeKinds), func(kind string) bool { return kind == "depends_on" })
	return query
}

// The pages of each moved-document seed (newMovedDocumentSeeds), for each surface and reader, of
// every kind and of no depends_on, at 20 and 3 rows and at one row for bob on today's page, join
// to the rows of the surface's list of the whole read without the links of the blocks the reader
// may not read (movedDocumentOracle), and the moved document's rows are one source whose count of
// citing nodes is their number, as the whole read groups them.
func TestReferencedByPagesOfAListWithAMovedDocumentJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, seed := range newMovedDocumentSeeds(t) {
		for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
			for _, reader := range movedDocumentReaders() {
				for _, kinds := range []struct {
					name  string
					query func(ReferencedByQuery) ReferencedByQuery
				}{{"every kind", func(query ReferencedByQuery) ReferencedByQuery { return query }}, {"no depends_on", withoutDependsOn}} {
					sizes := []int{20, 3}
					if reader.name == referencedByBob.name && surface == ReferencedByHeader {
						sizes = append(sizes, 1)
					}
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

// A page of a list with a moved document (newMovedDocumentSeeds) probes its blocks for one once
// (movedBlocksStatement) and never sends the whole read's statement unrestricted, which the count
// alone reads: each of its reads over graph_edges names the keys it reads (Query.onlyEdges), so the
// moved document's scope (readBlockScope) costs a read of a few keys, not one of the whole list.
func TestAPageOfAListWithAMovedDocumentReadsNoWholeStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reader := movedDocumentReaders()[1]
	whole, _, _, err := edgeRowsStatement(reader.who, Query{Direction: "in", Kind: "issue", ID: "MOV-1"})
	if err != nil {
		t.Fatalf("write the whole read's statement: %v", err)
	}
	for _, seed := range newMovedDocumentSeeds(t) {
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
// (newMovedDocumentSeeds) are the whole read's: the moved document's footnoted blocks under its old
// ref_key give it footnotes where the whole read answers them.
func TestReferencedByFootnoteDocumentsOfAListWithAMovedDocumentAreTheWholeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, seed := range newMovedDocumentSeeds(t) {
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
