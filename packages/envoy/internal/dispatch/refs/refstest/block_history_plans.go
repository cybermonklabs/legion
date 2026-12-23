package refstest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The history SeedBlockHistory writes: SeededDocuments documents of one project, each holding one
// list, SeededList, and SeededItems items in it (SeededItem), over SeededVersions versions.
const (
	SeededDocuments = 150
	SeededItems     = 24
	SeededVersions  = 6
	SeededList      = "list"

	seededProject = "BHP"
	// seededRewrittenEvery and seededDeletedEvery say which items a version after the first
	// writes: item n at version v where n + v is a multiple of the first, and the last version
	// deletes every item whose number is a multiple of the second.
	seededRewrittenEvery = 3
	seededDeletedEvery   = 8
)

// SeededItem is the block id of item n, from 1, of a seeded document's list.
func SeededItem(n int) string { return fmt.Sprintf("item-%03d", n) }

// SeededDeleted reports whether the last version of a seeded document deletes item n.
func SeededDeleted(n int) bool { return n%seededDeletedEvery == 0 }

// SeededDocument is one document SeedBlockHistory wrote: its id and its ref_key.
type SeededDocument struct {
	ID, RefKey string
}

// SeedBlockHistory writes into db a block-text history large enough that the
// planner reads it through an index, and analyzes it: the documents the constants above describe,
// in the order it answers them. Every version is indexed, and writes a row for the list and for
// each item it changes: version 1 every item, each later one a third of them, and the last one a
// deletion of every eighth item. An item's text names its document, itself and the version that
// wrote it, and holds a character of two bytes; the list's text is its items' current texts, one
// a line.
//
// The history is in the shape a database holds once this release's copy is done, which is the
// state the contract migrations need (ApplyContract): every key is in both tables, whole in
// document_block_texts, written through write_legacy_block_texts so no document is owed a copy,
// and in document_block_spans in its version's stored form, the list as its own text and each
// item as a span of it. It writes no row of document_blocks, a projected table that only a store
// writer, or a test in its own file, makes rows of: a test that reads the index's current rows
// writes them itself (refs' seedCurrentBlocks).
func SeedBlockHistory(t testing.TB, db Database) []SeededDocument {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seeding the block history: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ($1, 'Block history plans', 'alice')
		on conflict (key) do nothing
	`, seededProject); err != nil {
		t.Fatalf("seed the block history's project: %v", err)
	}
	rows, err := tx.Query(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		select $1, 'history-' || lpad(n::text, 3, '0'), 'history-' || lpad(n::text, 3, '0'), 'doc', '{"kind":"user","id":"alice"}'
		from generate_series(1, $2::int) n
		returning id::text, ref_key
	`, seededProject, SeededDocuments)
	if err != nil {
		t.Fatalf("seed the block history's documents: %v", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SeededDocument])
	if err != nil {
		t.Fatalf("seed the block history's documents: %v", err)
	}
	slices.SortFunc(documents, func(a, b SeededDocument) int { return strings.Compare(a.RefKey, b.RefKey) })
	if err := seedVersions(ctx, tx, documents); err != nil {
		t.Fatalf("seed the block history's versions: %v", err)
	}
	item := `'item-' || lpad(n::text, 3, '0')`
	for _, step := range []struct{ what, statement string }{
		{"the indexed versions", fmt.Sprintf(`
			insert into document_indexed_versions (artifact_id, version)
			select a.id, v from artifacts a cross join generate_series(1, %d) v
			where a.project_key = '%s'`, SeededVersions, seededProject)},
		{"the items' rows", fmt.Sprintf(`
			create temporary table seeded_items on commit drop as
			select a.id as artifact_id, n, v as version,
			       case when v = %[1]d and n %% %[4]d = 0 then null
			            else 'Item ' || n || ' of ' || a.slug || ', as version ' || v || ' écrit it.' end as text
			from artifacts a
			cross join generate_series(1, %[2]d) n
			cross join generate_series(1, %[1]d) v
			where a.project_key = '%[5]s' and (v = 1 or (n + v) %% %[3]d = 0 or (v = %[1]d and n %% %[4]d = 0))`,
			SeededVersions, SeededItems, seededRewrittenEvery, seededDeletedEvery, seededProject)},
		{"the lists' rows", fmt.Sprintf(`
			create temporary table seeded_lists on commit drop as
			select d.artifact_id, v.version, string_agg(i.text, E'\n' order by i.n) as text
			from (select distinct artifact_id from seeded_items) d
			cross join generate_series(1, %d) as v (version)
			cross join lateral (
				select distinct on (s.n) s.n, s.text
				from seeded_items s
				where s.artifact_id = d.artifact_id and s.version <= v.version
				order by s.n, s.version desc
			) i
			where i.text is not null
			group by d.artifact_id, v.version`, SeededVersions)},
		{"the spans", fmt.Sprintf(`
			insert into document_block_spans (artifact_id, block_id, version, text, held_in, start, length)
			select artifact_id, '%[1]s', version, text, null, null, null from seeded_lists
			union all
			select i.artifact_id, %[2]s, i.version, null,
			       case when i.text is not null then '%[1]s' end,
			       strpos(l.text, i.text) - 1, char_length(i.text)
			from seeded_items i join seeded_lists l using (artifact_id, version)`, SeededList, item)},
		{"the old table's rows", fmt.Sprintf(`
			select write_legacy_block_texts(r.artifact_id, r.version, array_agg(r.block_id), array_agg(r.text))
			from (
				select artifact_id, version, %[2]s as block_id, text from seeded_items
				union all
				select artifact_id, version, '%[1]s', text from seeded_lists
			) r
			group by r.artifact_id, r.version`, SeededList, item)},
	} {
		if _, err := tx.Exec(ctx, step.statement); err != nil {
			t.Fatalf("seed the block history, %s: %v", step.what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seeded block history: %v", err)
	}
	if _, err := db.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the seeded block history: %v", err)
	}
	return documents
}

// seededSchemaVersion is the schema version each seeded version records: its text is one
// paragraph, an element every version of the block manifest reads, for which pmdoc.DocumentSince
// answers 1.
const seededSchemaVersion = 1

// seedVersions writes SeededVersions versions of each of documents in tx, each whole and dated at
// tx's start, version v of a document reading "Version v of <its slug>", through the version
// accessor's bulk write (versions.Form.CopyVersions), which writes each version's form row beside
// it.
func seedVersions(ctx context.Context, tx pgx.Tx, documents []SeededDocument) error {
	var at time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&at); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `select id::text, slug from artifacts where project_key = $1`, seededProject)
	if err != nil {
		return err
	}
	slugs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		return pair, row.Scan(&pair[0], &pair[1])
	})
	if err != nil {
		return err
	}
	slugOf := make(map[string]string, len(slugs))
	for _, pair := range slugs {
		slugOf[pair[0]] = pair[1]
	}
	copied := make([][]any, 0, len(documents)*SeededVersions)
	for _, document := range documents {
		for number := 1; number <= SeededVersions; number++ {
			row, err := versions.HeadForm.CopyRow(uuid.NewString(), document.ID, number,
				fmt.Sprintf("Version %d of %s", number, slugOf[document.ID]), `[{"kind":"user","id":"alice"}]`, false, at, seededSchemaVersion)
			if err != nil {
				return err
			}
			copied = append(copied, row)
		}
	}
	return versions.HeadForm.CopyVersions(ctx, tx, copied)
}

// The two tables a block-text history is stored in: BlockTextsTable until the contract migrations
// drop it, and BlockSpansTable, which document_block_history reads after them.
const (
	BlockTextsTable = "document_block_texts"
	BlockSpansTable = "document_block_spans"
)

// RequireReadThroughItsKey fails t unless plan, one plan of subject, a statement that reads the
// block history, reads table, BlockTextsTable or BlockSpansTable, and reads it only through its
// primary key under a condition on the key's first column, the document: by an index scan, or by
// a bitmap every index scan of which is one. Any other scan of it, a sequential one first of all,
// reads every document's texts. The plan reads nothing of the other of the two tables either: the
// view reads the old table alone until the contract migrations, and the spans alone after them.
// It reports each failure through t.Errorf, so a control's plan can be held to failing it
// (explaintest.RequireControlFails).
func RequireReadThroughItsKey(t testing.TB, keys *explaintest.IndexKeys, plan json.RawMessage, table, subject string) {
	t.Helper()
	key := table + "_pkey"
	keyed := func(scan, index, cond string) {
		t.Helper()
		switch {
		case index != key:
			t.Errorf("%s reads %s by %s, not through %s:\n%s", subject, table, scan, key, explaintest.Outline(t, plan))
		case !explaintest.CondNamesFirstKey(cond, keys.FirstKey(t, key)):
			t.Errorf("%s reads %s by %s on `%s`, which names nothing of the key's first column:\n%s",
				subject, table, scan, cond, explaintest.Outline(t, plan))
		}
	}
	other := BlockSpansTable
	if table == BlockSpansTable {
		other = BlockTextsTable
	}
	read := 0
	for _, node := range explaintest.Nodes(t, plan) {
		switch {
		case node.Relation == other:
			t.Errorf("%s reads %s, by %s, where the block history is %s:\n%s", subject, other, node, table, explaintest.Outline(t, plan))
		case node.Relation != table || node.Type == "Bitmap Heap Scan":
		case node.Type == "Index Scan" || node.Type == "Index Only Scan":
			read++
			keyed(node.String(), node.Index, node.IndexCond)
		default:
			read++
			t.Errorf("%s reads %s by %s, not through %s:\n%s", subject, table, node, key, explaintest.Outline(t, plan))
		}
	}
	for _, heap := range explaintest.BitmapHeapScans(t, plan, table) {
		read++
		if len(heap.BitmapIndexScans) == 0 {
			t.Errorf("%s reads %s by %s over a bitmap no index scan builds:\n%s", subject, table, heap.Scan, explaintest.Outline(t, plan))
		}
		for _, index := range heap.BitmapIndexScans {
			keyed(index.String(), index.Index, index.IndexCond)
		}
	}
	if read == 0 {
		t.Errorf("%s reads no %s, so its plan says nothing of how it reads the block history:\n%s", subject, table, explaintest.Outline(t, plan))
	}
}
