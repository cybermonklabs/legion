package store_test

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// storeOn opens a store on the database url names with opts beside the test's own, closed when t
// ends: a second process's connections to the one database.
func storeOn(t *testing.T, url string, opts ...store.OpenOption) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), url, opts...)
	if err != nil {
		t.Fatalf("open a second store on the test's database: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the second store to come back, so the pool closes", database.Pool.Close)
	})
	return database
}

// seedGuardProject writes project GUARD, whose documents these rows write.
func seedGuardProject(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('GUARD', 'Guarded', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
}

// seedGuardDocument writes a document of project GUARD whose slug is slug and answers its id.
func seedGuardDocument(t *testing.T, database *store.Store, slug string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('GUARD', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text
	`, slug).Scan(&id); err != nil {
		t.Fatalf("seed document %s: %v", slug, err)
	}
	return id
}

// seedGuardStatements writes a row of the document $1 into every table the storage guard guards,
// each of them a row the build computes or stores: version 1, a block b1 with its text and its
// mention of GUARD-1, the document's owed mention of GUARD-1 (excerpt_version null), a window and
// its state, and its block index at version 1.
var seedGuardStatements = []string{
	`insert into doc_updates (artifact_id, version, update) values ($1, 1, '\x01')`,
	`insert into doc_snapshots (artifact_id, name, version, state) values ($1, 'snapshot', 1, '\x01')`,
	`insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, 1, '\x01')`,
	`insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, E'# Held\n')`,
	`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1, 'b1', 'GUARD/doc#b1', 'paragraph', 'sum', 'Held', 1, now())`,
	`insert into document_block_texts (artifact_id, block_id, version, text) values ($1, 'b1', 1, 'Held')`,
	`insert into document_indexed_versions (artifact_id, version) values ($1, 1)`,
	`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1, 'b1', 'GUARD/doc#b1', 'issue', 'GUARD-1', 'mentions', 1)`,
	`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1::text, 'issue', 'GUARD-1', 'mentions')`,
	`insert into embeddings (kind, id, text_snapshot, content_hash, covers) values ('document_block', $1::text || '#0', 'Held', 'hash', '{b1}')`,
	`insert into embedding_window_states (kind, owner_key, block_state) values ('document_block', $1::text, '1')`,
	`insert into document_block_versions (artifact_id, version, store_version) values ($1, 1, 1)
		on conflict (artifact_id) do update set version = 1, store_version = 1`,
}

// floorAt gives document its read floor at version.
func floorAt(t *testing.T, database *store.Store, document string, version int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`insert into document_read_floors (artifact_id, read_version) values ($1, $2)`, document, version); err != nil {
		t.Fatalf("give document %s its read floor %d: %v", document, version, err)
	}
}

// guardedWrite is one write the storage guard guards, of table, on a document: inserts on a
// document that holds no row yet, updates and deletes on one that holds seedGuardStatements' rows.
// write answers how many rows it wrote.
type guardedWrite struct {
	name, table string
	onHeld      bool
	write       func(ctx context.Context, tx pgx.Tx, document string) (int64, error)
}

// statementWrite is a guardedWrite of one statement whose $1 is the document's id.
func statementWrite(table, name, statement string, onHeld bool) guardedWrite {
	return guardedWrite{name: name, table: table, onHeld: onHeld, write: func(ctx context.Context, tx pgx.Tx, document string) (int64, error) {
		tag, err := tx.Exec(ctx, statement, document)
		return tag.RowsAffected(), err
	}}
}

// guardedWrites are the writes the storage guard guards, by table, as its migration lists them
// (20261221193000_document_storage_guard), and the record of a document's excerpts over its owed
// mention row (refs.RecordExcerpts), which writes the mention row's excerpt columns.
func guardedWrites() []guardedWrite {
	insert := func(table, statement string) guardedWrite {
		return statementWrite(table, "insert into "+table, statement, false)
	}
	update := func(table, column, statement string) guardedWrite {
		return statementWrite(table, "update of "+table+"."+column, statement, true)
	}
	remove := func(table, statement string) guardedWrite {
		return statementWrite(table, "delete from "+table, statement, true)
	}
	return []guardedWrite{
		insert("doc_updates", `insert into doc_updates (artifact_id, version, update) values ($1, 1, '\x01')`),
		update("doc_updates", "content_changed", `update doc_updates set content_changed = true where artifact_id = $1`),
		remove("doc_updates", `delete from doc_updates where artifact_id = $1`),
		insert("doc_snapshots", `insert into doc_snapshots (artifact_id, name, version, state) values ($1, 'snapshot', 1, '\x01')`),
		update("doc_snapshots", "state", `update doc_snapshots set state = '\x02' where artifact_id = $1`),
		remove("doc_snapshots", `delete from doc_snapshots where artifact_id = $1`),
		insert("doc_checkpoints", `insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, 1, '\x01')`),
		update("doc_checkpoints", "ceiling", `update doc_checkpoints set ceiling = 2 where artifact_id = $1`),
		remove("doc_checkpoints", `delete from doc_checkpoints where artifact_id = $1`),
		insert("artifact_versions", `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, E'# Empty\n')`),
		update("artifact_versions", "summary", `update artifact_versions set summary = 'A summary' where artifact_id = $1`),
		remove("artifact_versions", `delete from artifact_versions where artifact_id = $1`),
		insert("document_blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1, 'b1', 'GUARD/doc#b1', 'paragraph', 'sum', 'Empty', 1, now())`),
		update("document_blocks", "type", `update document_blocks set type = 'heading' where artifact_id = $1`),
		update("document_blocks", "text_sha256", `update document_blocks set text_sha256 = 'other' where artifact_id = $1`),
		update("document_blocks", "excerpt", `update document_blocks set excerpt = 'Other' where artifact_id = $1`),
		update("document_blocks", "changed_version", `update document_blocks set changed_version = 2 where artifact_id = $1`),
		update("document_blocks", "changed_at", `update document_blocks set changed_at = now() where artifact_id = $1`),
		update("document_blocks", "node_id", `update document_blocks set node_id = 'other' where artifact_id = $1`),
		update("document_blocks", "node_kind", `update document_blocks set node_kind = 'block' where artifact_id = $1`),
		update("document_blocks", "node_address", `update document_blocks set node_address = 'other' where artifact_id = $1`),
		update("document_blocks", "parent_block_id", `update document_blocks set parent_block_id = 'b0' where artifact_id = $1`),
		remove("document_blocks", `delete from document_blocks where artifact_id = $1`),
		insert("document_block_texts", `insert into document_block_texts (artifact_id, block_id, version, text) values ($1, 'b1', 1, 'Empty')`),
		update("document_block_texts", "text", `update document_block_texts set text = 'Other' where artifact_id = $1`),
		remove("document_block_texts", `delete from document_block_texts where artifact_id = $1`),
		insert("document_indexed_versions", `insert into document_indexed_versions (artifact_id, version) values ($1, 1)`),
		update("document_indexed_versions", "version", `update document_indexed_versions set version = 2 where artifact_id = $1`),
		remove("document_indexed_versions", `delete from document_indexed_versions where artifact_id = $1`),
		insert("block_refs", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			values ($1, 'b1', 'GUARD/doc#b1', 'issue', 'GUARD-1', 'mentions', 1)`),
		update("block_refs", "created_version", `update block_refs set created_version = 2 where artifact_id = $1`),
		update("block_refs", "to_types", `update block_refs set to_types = '{issue}' where artifact_id = $1`),
		update("block_refs", "from_node", `update block_refs set from_node = 'other' where artifact_id = $1`),
		update("block_refs", "node_kind", `update block_refs set node_kind = 'block' where artifact_id = $1`),
		update("block_refs", "node_address", `update block_refs set node_address = 'other' where artifact_id = $1`),
		remove("block_refs", `delete from block_refs where artifact_id = $1`),
		insert("refs", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1::text, 'issue', 'GUARD-1', 'mentions')`),
		update("refs", "excerpt_version", `update refs set excerpt_version = 1 where from_kind = 'artifact' and from_id = $1::text`),
		remove("refs", `delete from refs where from_kind = 'artifact' and from_id = $1::text`),
		insert("embeddings", `insert into embeddings (kind, id, text_snapshot, content_hash, covers) values ('document_block', $1::text || '#0', 'Empty', 'hash', '{b1}')`),
		update("embeddings", "text_snapshot", `update embeddings set text_snapshot = 'Other' where kind = 'document_block' and id = $1::text || '#0'`),
		update("embeddings", "content_hash", `update embeddings set content_hash = 'other' where kind = 'document_block' and id = $1::text || '#0'`),
		update("embeddings", "covers", `update embeddings set covers = '{b2}' where kind = 'document_block' and id = $1::text || '#0'`),
		update("embeddings", "project_key", `update embeddings set project_key = 'GUARD' where kind = 'document_block' and id = $1::text || '#0'`),
		remove("embeddings", `delete from embeddings where kind = 'document_block' and id = $1::text || '#0'`),
		insert("embedding_window_states", `insert into embedding_window_states (kind, owner_key, block_state) values ('document_block', $1::text, '1')`),
		update("embedding_window_states", "block_state", `update embedding_window_states set block_state = '2' where kind = 'document_block' and owner_key = $1::text`),
		remove("embedding_window_states", `delete from embedding_window_states where kind = 'document_block' and owner_key = $1::text`),
		statementWrite("document_block_versions", "insert into document_block_versions of a version",
			`insert into document_block_versions (artifact_id, version) values ($1, 1)`, false),
		statementWrite("document_block_versions", "insert into document_block_versions of a store version",
			`insert into document_block_versions (artifact_id, store_version) values ($1, 1)`, false),
		update("document_block_versions", "version", `update document_block_versions set version = 2 where artifact_id = $1`),
		update("document_block_versions", "store_version", `update document_block_versions set store_version = 2 where artifact_id = $1`),
		{name: "the record of the document's excerpts over its owed mention row (refs.RecordExcerpts)", table: "refs", onHeld: true,
			write: func(ctx context.Context, tx pgx.Tx, document string) (int64, error) {
				if _, err := refs.RecordExcerpts(ctx, tx, document, 1, nil); err != nil {
					return 0, err
				}
				var recorded int64
				err := tx.QueryRow(ctx, `select count(*) from refs where from_kind = 'artifact' and from_id = $1::text and excerpt_version = 1`, document).Scan(&recorded)
				return recorded, err
			}},
	}
}

// The storage guard refuses each write its migration guards, by table and by write, from a
// connection whose declared schema version is below the document's read floor: for a document
// whose floor is 20, every insert, update and delete of guardedWrites, from a connection that
// declares no version and from one declaring 19, is refused with DSG01 naming its table, and so is
// the record of the document's excerpts over its owed mention row (refs.RecordExcerpts). From a
// connection declaring 20 each one writes its row. A document with no read floor takes each of
// them from all three. Each write runs in a transaction of its own, rolled back after it, so each
// meets the rows as seeded.
//
// Negative controls (each a patch of the migration): a guard on doc_updates alone, a guard of
// inserts and deletes alone, a guard that leaves the mention rows' excerpt columns out, and a guard
// that asks only whether a version is declared each fail this row.
func TestTheStorageGuardRefusesEachGuardedWriteBelowTheFloor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	undeclared := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	url := undeclared.Pool.Config().ConnString()
	writers := []struct {
		name     string
		database *store.Store
		declared int
	}{
		{"a connection that declares no version", undeclared, 0},
		{"a connection declaring 19", storeOn(t, url, store.WithSchemaVersion(19)), 19},
		{"a connection declaring 20", storeOn(t, url, store.WithSchemaVersion(20)), 20},
	}
	seedGuardProject(t, undeclared)
	documents := []struct {
		name        string
		floor       int
		held, empty string
	}{
		{name: "a document whose read floor is 20", floor: 20},
		{name: "a document with no read floor"},
	}
	for i := range documents {
		document := &documents[i]
		document.held = seedGuardDocument(t, undeclared, "held-"+strconv.Itoa(i))
		document.empty = seedGuardDocument(t, undeclared, "empty-"+strconv.Itoa(i))
		for _, statement := range seedGuardStatements {
			if _, err := undeclared.Pool.Exec(ctx, statement, document.held); err != nil {
				t.Fatalf("seed %s: %q: %v", document.name, statement, err)
			}
		}
		if document.floor > 0 {
			floorAt(t, undeclared, document.held, document.floor)
			floorAt(t, undeclared, document.empty, document.floor)
		}
	}

	for _, document := range documents {
		for _, writer := range writers {
			refused := writer.declared < document.floor
			for _, write := range guardedWrites() {
				target := document.empty
				if write.onHeld {
					target = document.held
				}
				written, err := func() (int64, error) {
					tx, err := writer.database.Pool.Begin(ctx)
					if err != nil {
						return 0, err
					}
					defer func() { _ = tx.Rollback(ctx) }()
					return write.write(ctx, tx, target)
				}()
				var refusal *pgconn.PgError
				isRefusal := errors.As(err, &refusal) && refusal.Code == store.StorageGuardRefused
				switch {
				case refused && (!isRefusal || refusal.TableName != write.table):
					t.Errorf("%s of %s from %s wrote %d rows and answered %v, want the storage guard's refusal (%s) naming %s",
						write.name, document.name, writer.name, written, err, store.StorageGuardRefused, write.table)
				case !refused && (err != nil || written != 1):
					t.Errorf("%s of %s from %s wrote %d rows and answered %v, want one row written",
						write.name, document.name, writer.name, written, err)
				}
			}
		}
	}
}

// The storage guard leaves out the writes that mark a document owed, the queues and the claims,
// which builds write in batches over many documents: on documents whose read floor is 20, from a
// connection that declares no version, RebuildAll's mark of every document owed a block index
// (refs.RebuildMarkStatement) inserts the mark of a document that holds none and sets null the
// version of one that holds one; the stale-excerpt marking (refs.MarkStaleExcerpts) owes the
// mention row of a document stamped below its latest version and moves the freshness of one that
// owes none; the record of the excerpts of a document with no owed or stale mention row
// (refs.RecordExcerpts) moves its freshness; and an embedding's claim, a search-item queue row, a
// compaction mark, a settlement mark and the copy of a tuple position onto a block mention and onto
// a mention row are each written.
//
// Negative controls (each a patch of the migration): a guard of whole rows fails it at the marks
// and the claim, a guard of every document_block_versions insert at the block index mark, and a
// guard of every excerpt update at the stale-excerpt marking.
func TestTheStorageGuardLeavesMarksQueuesAndClaimsUnguarded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	seedGuardProject(t, database)
	stale := seedGuardDocument(t, database, "stale")
	fresh := seedGuardDocument(t, database, "fresh")
	recorded := seedGuardDocument(t, database, "recorded")
	unindexed := seedGuardDocument(t, database, "unindexed")
	for _, document := range []string{stale, fresh, recorded} {
		for _, statement := range seedGuardStatements {
			if _, err := database.Pool.Exec(ctx, statement, document); err != nil {
				t.Fatalf("seed document %s: %q: %v", document, statement, err)
			}
		}
		if _, err := database.Pool.Exec(ctx, `update refs set excerpt_version = 1 where from_kind = 'artifact' and from_id = $1::text`, document); err != nil {
			t.Fatalf("stamp the mention row of %s at version 1: %v", document, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, E'# Held again\n')`, stale); err != nil {
		t.Fatalf("write version 2 of the stale document: %v", err)
	}
	var marked bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from document_block_versions where artifact_id = $1)`, unindexed).Scan(&marked); err != nil || marked {
		t.Fatalf("the unindexed document holds a block index mark (%v, %t), want none, so the mark below inserts one", err, marked)
	}
	for _, document := range []string{stale, fresh, recorded, unindexed} {
		floorAt(t, database, document, 20)
	}

	expect := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s from a connection that declares no version: %v", what, err)
		}
	}
	read := func(what, query string, args ...any) string {
		t.Helper()
		var value *string
		err := database.Pool.QueryRow(ctx, query, args...).Scan(&value)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return "none"
		case err != nil:
			t.Fatalf("read %s: %v", what, err)
		case value == nil:
			return "null"
		}
		return *value
	}

	_, err := database.Pool.Exec(ctx, refs.RebuildMarkStatement, refs.BlockIndexMarkingRule)
	expect("RebuildAll's mark of every document owed a block index", err)
	for _, document := range []string{fresh, unindexed} {
		if version := read("the block index mark", `select coalesce(version::text, 'owed') from document_block_versions where artifact_id = $1`, document); version != "owed" {
			t.Errorf("document %s's block index stands at %s after the mark, want owed", document, version)
		}
	}

	_, err = refs.MarkStaleExcerpts(ctx, database.Pool)
	expect("the stale-excerpt marking", err)
	if version := read("the stale mention row", `select excerpt_version::text from refs where from_kind = 'artifact' and from_id = $1::text`, stale); version != "null" {
		t.Errorf("the stale document's mention row stands at %s after the marking, want owed (null)", version)
	}
	if version := read("the fresh document's freshness", `select version::text from reference_excerpt_freshness where artifact_id = $1`, fresh); version != "1" {
		t.Errorf("the fresh document's freshness stands at %s after the marking, want 1", version)
	}

	if _, err := database.Pool.Exec(ctx, `delete from reference_excerpt_freshness where artifact_id = $1`, recorded); err != nil {
		t.Fatalf("clear the recorded document's freshness: %v", err)
	}
	_, err = refs.RecordExcerpts(ctx, database.Pool, recorded, 1, nil)
	expect("the record of a document with no owed or stale mention row", err)
	if version := read("the recorded document's freshness", `select version::text from reference_excerpt_freshness where artifact_id = $1`, recorded); version != "1" {
		t.Errorf("the recorded document's freshness stands at %s after the record, want 1", version)
	}

	for _, write := range []struct{ what, statement string }{
		{"an embedding's claim", `update embeddings set next_attempt_at = now() + interval '1 minute', attempt_count = attempt_count + 1
			where kind = 'document_block' and id = $1::text || '#0'`},
		{"a search-item queue row", `insert into search_items_queue (kind, item_id) values ('document', $1::text)`},
		{"a compaction mark", `insert into doc_compaction_owed (artifact_id) values ($1)`},
		{"a settlement mark", `insert into doc_settlements_pending (artifact_id) values ($1)`},
		{"a tuple position copied onto a block mention", `update block_refs set source_seq = 1 where artifact_id = $1`},
		{"a tuple position copied onto a mention row", `update refs set source_seq = 1 where from_kind = 'artifact' and from_id = $1::text`},
	} {
		tag, err := database.Pool.Exec(ctx, write.statement, stale)
		if err == nil && tag.RowsAffected() != 1 {
			t.Errorf("%s wrote %d rows, want one", write.what, tag.RowsAffected())
		}
		expect(write.what, err)
	}
}
