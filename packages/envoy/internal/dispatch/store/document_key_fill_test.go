package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// keyDocument is one document the key tests write, of one kind of owner: its insert, as
// QueueNewArtifact (docs/new_document.go) writes one, its address, an update of a column that is no
// key of it, as renameArtifactTo (api/artifact_rename.go) runs one, and the key it holds. unmoved
// says its key is no issue's.
type keyDocument struct {
	ref, insert, update string
	want                []string
	unmoved             bool
}

// keyDocuments are a document of each kind of owner, over seedKeyWorld's world: an issue's of
// PUB-1, a project's of PUB, and a conversation file of a session agent_sessions places in PRIV and
// of one it places in none, which session_owners ties to alice.
var keyDocuments = []keyDocument{
	{
		ref: "PUB-1/seed-key-issue",
		insert: `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('PUB-1', 'PUB', 'seed-key-issue', 'seed-key-issue', 'doc', '{"kind":"user","id":"alice"}')`,
		want: []string{"PUB", keyNull, keyNull},
	},
	{
		ref: "PUB/seed-key-project",
		insert: `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values (null, 'PUB', 'seed-key-project', 'seed-key-project', 'doc', '{"kind":"user","id":"alice"}')`,
		want:    []string{"PUB", keyNull, keyNull},
		unmoved: true,
	},
	{
		ref: "agent/ses_doc_placed/seed-key-placed",
		insert: `insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_doc_placed', 'seed-key-placed', 'seed-key-placed', 'doc', '{"kind":"user","id":"alice"}')`,
		want:    []string{"PRIV", keyNull, keyNull},
		unmoved: true,
	},
	{
		ref: "agent/ses_doc_unplaced/seed-key-unplaced",
		insert: `insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_doc_unplaced', 'seed-key-unplaced', 'seed-key-unplaced', 'doc', '{"kind":"user","id":"alice"}')`,
		want:    []string{keyNull, "session:ses_doc_unplaced", "{session:ses_doc_unplaced,person:alice}"},
		unmoved: true,
	},
}

// keyDocumentWorld is what keyDocuments need written before them: the session placed in PRIV, and
// the tie of the session of no project to its person.
var keyDocumentWorld = []string{
	`insert into agent_sessions (id, project_key) values ('ses_doc_placed', 'PRIV')`,
	`insert into session_owners (session_id, login) values ('ses_doc_unplaced', 'alice')`,
}

// documentTableSeed is how the key tests write one row of a table a document owns, as its writers
// on main write one: insert, where and update hold {DOC}, the document's id. Each row stores
// project_key, owner and parties; block_refs' also stores target_project_key, which its seed's
// target, PRIV-1, makes PRIV.
type documentTableSeed struct {
	table, insert, where, update string
}

// documentTableSeeds are a row of each of the 25 tables a document owns, artifact_versions before
// artifact_reviews, whose insert trigger hashes the version the review names. A table main gives
// no update writer takes an update that writes a column as it stands, which leaves the row as it
// was. The block rows leave node_kind and node_address null, as a release before the graph
// projections wrote them, so they need no graph node.
var documentTableSeeds = []documentTableSeed{
	{
		table: "artifact_versions",
		// versionInsert (docs/mutation.go); accepted_from as commentActionAs (api/comment_actions.go) sets it.
		insert: `insert into artifact_versions (artifact_id, number, markdown, authors, named, summary)
			values ({DOC}, 1, 'seed', '[{"kind":"user","id":"alice"}]', true, 'seed')`,
		where:  `artifact_id = {DOC} and number = 1`,
		update: `update artifact_versions set accepted_from = gen_random_uuid() where artifact_id = {DOC} and number = 1`,
	},
	{
		table: "artifact_reviews",
		// queueReview (docs/approval_review.go).
		insert: `insert into artifact_reviews (artifact_id, version, state, kind, carries_version, actor, reason)
			values ({DOC}, 1, 'approved', 'person', null, '{"kind":"user","id":"alice"}', 'seed')`,
		where:  `artifact_id = {DOC} and reason = 'seed'`,
		update: `update artifact_reviews set event_seq = 7 where artifact_id = {DOC} and reason = 'seed'`,
	},
	{
		// main writes no row of artifact_deletions (api/artifact_removal.go); this is the row a build of
		// the marked delete wrote, its mark and its count together.
		table: "artifact_deletions",
		insert: `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			values ({DOC}, now(), '{"kind":"user","id":"alice"}', 1)`,
		where:  `artifact_id = {DOC}`,
		update: `update artifact_deletions set delete_count = delete_count where artifact_id = {DOC}`,
	},
	{
		table:  "artifact_retirements",
		insert: `insert into artifact_retirements (artifact_id) values ({DOC})`,
		where:  `artifact_id = {DOC}`,
		update: `update artifact_retirements set last_retired_at = last_retired_at where artifact_id = {DOC}`,
	},
	{
		table: "block_refs",
		// queueBlockRefs and queueCopied (refs/block_nodes.go).
		insert: `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select a.id, 'seed', a.ref_key || '#seed', 'issue', 'PRIV-1', 'mentions', 1 from artifacts a where a.id = {DOC}`,
		where:  `artifact_id = {DOC} and block_id = 'seed'`,
		update: `update block_refs set source_seq = 7 where artifact_id = {DOC} and block_id = 'seed'`,
	},
	{
		table: "decision_keeps",
		// keepDecisionHeading (api/decisions.go).
		insert: `insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
			values ({DOC}, 'seed', repeat('a', 64), 1, 'alice')`,
		where:  `artifact_id = {DOC} and block_id = 'seed'`,
		update: `update decision_keeps set text_sha256 = repeat('b', 64), changed_version = 2, kept_at = now() where artifact_id = {DOC} and block_id = 'seed'`,
	},
	{
		table: "doc_ask_block_authors",
		// askAuthorsStatement (docs/ask_authors.go).
		insert: `insert into doc_ask_block_authors (artifact_id, block_id, actor) values ({DOC}, 'seed', '{"kind":"user","id":"alice"}')`,
		where:  `artifact_id = {DOC} and block_id = 'seed'`,
		update: `update doc_ask_block_authors set recorded_at = now() where artifact_id = {DOC} and block_id = 'seed'`,
	},
	{
		table: "doc_checkpoints",
		// PruneAfter and RefuseGuarded (docs/persistence.go, docs/guarded_markers.go).
		insert: `insert into doc_checkpoints (artifact_id, ceiling, state) values ({DOC}, 0, decode('0000', 'hex'))`,
		where:  `artifact_id = {DOC}`,
		update: `update doc_checkpoints set state = decode('0000', 'hex') where artifact_id = {DOC}`,
	},
	{
		table: "doc_closed_edit_sources",
		// clearSettlementPendingStatement (docs/persistence.go).
		insert: `insert into doc_closed_edit_sources (artifact_id, last_actor) values ({DOC}, '{"kind":"user","id":"alice"}')`,
		where:  `artifact_id = {DOC}`,
		update: `update doc_closed_edit_sources set last_actor = '{"kind":"user","id":"bob"}' where artifact_id = {DOC}`,
	},
	{
		table: "doc_conditional_edit_queue",
		// conditionalEditQueueWrite (docs/conditional_edit_queue.go).
		insert: `insert into doc_conditional_edit_queue (artifact_id, process_id, queued)
			values ({DOC}, '61680000-0000-4000-8000-000000000004', 1)`,
		where:  `artifact_id = {DOC}`,
		update: `update doc_conditional_edit_queue set queued = 2 where artifact_id = {DOC}`,
	},
	{
		table: "doc_pending_authors",
		// pendingAuthorsStatement (docs/pending_author_rows.go).
		insert: `insert into doc_pending_authors (artifact_id, actor_kind, actor_id, actor, written_through)
			values ({DOC}, 'user', 'alice', '{"kind":"user","id":"alice"}', 1)`,
		where:  `artifact_id = {DOC}`,
		update: `update doc_pending_authors set actor = actor - 'proven' where artifact_id = {DOC}`,
	},
	{
		table: "doc_retired_clients",
		// rebuildUpload (docs/upload_rebuild.go).
		insert: `insert into doc_retired_clients (artifact_id, client) values ({DOC}, 6168004)`,
		where:  `artifact_id = {DOC}`,
		update: `update doc_retired_clients set client = client where artifact_id = {DOC}`,
	},
	{
		table: "doc_snapshots",
		// CaptureSnapshot (docs/persistence.go).
		insert: `insert into doc_snapshots (artifact_id, name, version, state) values ({DOC}, 'seed', 1, decode('0000', 'hex'))`,
		where:  `artifact_id = {DOC} and name = 'seed'`,
		update: `update doc_snapshots set version = 1, state = decode('0000', 'hex'), created_at = now() where artifact_id = {DOC} and name = 'seed'`,
	},
	{
		table: "doc_updates",
		// RebuildTx and writeCompaction (docs/persistence.go, docs/compaction.go).
		insert: `insert into doc_updates (artifact_id, version, update, content_changed) values ({DOC}, 6168, decode('0000', 'hex'), true)`,
		where:  `artifact_id = {DOC} and version = 6168`,
		update: `update doc_updates set update = decode('0000', 'hex'), content_changed = false where artifact_id = {DOC} and version = 6168`,
	},
	{
		table: "document_block_texts",
		// BlockIndexing.Queue (refs/blocks.go).
		insert: `insert into document_block_texts (artifact_id, block_id, version, text) values ({DOC}, 'seed', 6168, 'seed')`,
		where:  `artifact_id = {DOC} and block_id = 'seed'`,
		update: `update document_block_texts set text = 'seed again' where artifact_id = {DOC} and block_id = 'seed'`,
	},
	{
		table: "document_block_versions",
		// oweDocumentIndex (docs/block_index.go) and WriteDocumentWindows (refs/blocks.go); the
		// version's insert trigger has written the document's row already.
		insert: `insert into document_block_versions (artifact_id, store_owed_at, store_owed_rule) values ({DOC}, now(), 1)
			on conflict (artifact_id) do update set version = null, store_owed_at = excluded.store_owed_at`,
		where:  `artifact_id = {DOC}`,
		update: `update document_block_versions set windows_owed_at = null where artifact_id = {DOC}`,
	},
	{
		table: "document_blocks",
		// BlockIndexing.Queue (refs/blocks.go).
		insert: `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, 'seed', a.ref_key || '#seed', 'paragraph', repeat('a', 64), 'seed', 1, now() from artifacts a where a.id = {DOC}`,
		where:  `artifact_id = {DOC} and block_id = 'seed'`,
		update: `update document_blocks set text_sha256 = repeat('b', 64), excerpt = 'seed again' where artifact_id = {DOC} and block_id = 'seed'`,
	},
	{
		table: "document_edit_notices",
		// openEditNotice (docs/edit_notices.go): a notice with a due time, which its notify trigger
		// announces on every write it fires for.
		insert: `insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
			values ({DOC}, 0, 1, '["alice"]', '{"kind":"user","id":"alice"}', now() + interval '30 seconds')`,
		where:  `artifact_id = {DOC}`,
		update: `update document_edit_notices set to_version = 2, due_at = now() + interval '30 seconds' where artifact_id = {DOC}`,
	},
	{
		table: "document_indexed_versions",
		// BlockIndexing.Queue (refs/blocks.go).
		insert: `insert into document_indexed_versions (artifact_id, version) values ({DOC}, 6168)`,
		where:  `artifact_id = {DOC} and version = 6168`,
		update: `update document_indexed_versions set version = version where artifact_id = {DOC} and version = 6168`,
	},
	{
		table: "document_search",
		// fillDocumentSearchBatchQuery (store/document_search_fill.go); the version's insert trigger
		// has written the document's row already.
		insert: `insert into document_search (artifact_id, number, created_at, search) values ({DOC}, 6168, now(), to_tsvector('simple', 'seed'))
			on conflict (artifact_id) do update set number = excluded.number, created_at = excluded.created_at, search = excluded.search`,
		where:  `artifact_id = {DOC}`,
		update: `update document_search set created_at = now(), search = to_tsvector('simple', 'seed again') where artifact_id = {DOC}`,
	},
	{
		table: "question_document_revisions",
		// The insert question_document_bump makes on a key with no row (20261203165018).
		insert: `insert into question_document_revisions (artifact_id, weight) values ({DOC}, 1)`,
		where:  `artifact_id = {DOC}`,
		update: `update question_document_revisions set weight = weight where artifact_id = {DOC}`,
	},
	{
		table: "question_version_revisions",
		// The insert question_version_bump makes on a key with no row (20261203165018).
		insert: `insert into question_version_revisions (artifact_id, number, weight) values ({DOC}, 6168, 1)`,
		where:  `artifact_id = {DOC} and number = 6168`,
		update: `update question_version_revisions set weight = weight where artifact_id = {DOC} and number = 6168`,
	},
	{
		table: "reference_excerpt_freshness",
		// raiseFreshness (refs/excerpts.go).
		insert: `insert into reference_excerpt_freshness (artifact_id, version) values ({DOC}, 6168)`,
		where:  `artifact_id = {DOC}`,
		update: `update reference_excerpt_freshness set version = 6169 where artifact_id = {DOC} and version < 6169`,
	},
	{
		table: "reference_excerpt_owed",
		// OweExcerpts (refs/excerpts.go).
		insert: `insert into reference_excerpt_owed (artifact_id, version) values ({DOC}, 6168)`,
		where:  `artifact_id = {DOC}`,
		update: `update reference_excerpt_owed set version = 6169 where artifact_id = {DOC} and version < 6169`,
	},
	{
		table: "user_document_reads",
		// writeDocumentRead (api/decisions.go).
		insert: `insert into user_document_reads (login, artifact_id, version) values ('alice', {DOC}, 1)`,
		where:  `artifact_id = {DOC} and login = 'alice'`,
		update: `update user_document_reads set version = 2, read_at = now() where artifact_id = {DOC} and login = 'alice'`,
	},
}

// documentKeyColumns is the key columns of table, a table a document owns.
func documentKeyColumns(table string) []string {
	if table == "block_refs" {
		return []string{"project_key", "owner", "parties", "target_project_key"}
	}
	return []string{"project_key", "owner", "parties"}
}

// documentKeyWant is the keys of a row of table under a document whose key is document.
func documentKeyWant(table string, document []string) []string {
	if table == "block_refs" {
		return append(slices.Clone(document), "PRIV")
	}
	return slices.Clone(document)
}

// documentKeySeeds are keyDocuments as keySeeds, then a row of each table of documentTableSeeds
// under each of them. Each document's seed has, as its children, a row of each of those tables
// written under it while it holds no key: the row its table's seed wrote under it is deleted
// first, so the child takes its place in a table that holds one row of a document.
func documentKeySeeds() []keySeed {
	var documents, rows []keySeed
	for _, document := range keyDocuments {
		doc := fmt.Sprintf(`(select id from artifacts where ref_key = '%s')`, document.ref)
		where := fmt.Sprintf(`ref_key = '%s'`, document.ref)
		seed := keySeed{
			table: "artifacts", keys: []string{"subject_project", "owner", "parties"}, want: document.want,
			insert: document.insert, where: where, unmoved: document.unmoved,
			update: fmt.Sprintf(`update artifacts set name = name || ' renamed' where %s`, where),
		}
		for _, table := range documentTableSeeds {
			row := keySeed{
				table: table.table, keys: documentKeyColumns(table.table), want: documentKeyWant(table.table, document.want),
				insert: strings.ReplaceAll(table.insert, "{DOC}", doc), where: strings.ReplaceAll(table.where, "{DOC}", doc),
				update: strings.ReplaceAll(table.update, "{DOC}", doc), unmoved: document.unmoved,
			}
			rows = append(rows, row)
			seed.children = append(seed.children, keyChild{
				statements: []string{"delete from " + row.table + " where " + row.where, row.insert},
				table:      row.table, where: row.where, keys: row.keys, want: row.want,
			})
		}
		documents = append(documents, seed)
	}
	return append(documents, rows...)
}

// TestTheArtifactFillKeysEveryKindOfDocument: documents of each kind of owner, written as the
// release before writes them (their keys written null as the owner, no trigger firing), are keyed
// by FillKeys: an issue's document holds its issue's project in subject_project, a project's
// document its project_key, a conversation file of a session with a project that project, and a
// conversation file of a session with no project owner session:<id>, with that session and the
// person session_owners ties it to as its parties, and no subject_project. After all four, flip
// slice 4's guard reads no document with neither a key nor an owner, and every document holds
// exactly one of them.
//
// Controls: the artifacts fill restricted to conversation files fails the issue's and the
// project's subtests and the guard; the fill made to skip a document whose key is no project fails
// the fourth subtest.
func TestTheArtifactFillKeysEveryKindOfDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the projects, the issue and the sessions",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice'), ('PRIV', 'Private', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`,
		`insert into agent_sessions (id, project_key) values ('ses_fill_placed', 'PRIV')`,
		`insert into session_owners (session_id, login) values ('ses_fill_unplaced', 'alice')`)
	documents := []struct {
		name, insert, ref string
		want              []string
	}{
		{"an issue's document", `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('PUB-1', 'PUB', 'fill-issue', 'fill-issue', 'doc', '{"kind":"user","id":"alice"}')`,
			"PUB-1/fill-issue", []string{"PUB", keyNull, keyNull}},
		{"a project's document", `insert into artifacts (project_key, slug, name, kind, created_by)
			values ('PRIV', 'fill-project', 'fill-project', 'doc', '{"kind":"user","id":"alice"}')`,
			"PRIV/fill-project", []string{"PRIV", keyNull, keyNull}},
		{"a conversation file of a session with a project", `insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_fill_placed', 'fill-placed', 'fill-placed', 'file', '{"kind":"user","id":"alice"}')`,
			"agent/ses_fill_placed/fill-placed", []string{"PRIV", keyNull, keyNull}},
		{"a conversation file of a session with no project", `insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_fill_unplaced', 'fill-unplaced', 'fill-unplaced', 'file', '{"kind":"user","id":"alice"}')`,
			"agent/ses_fill_unplaced/fill-unplaced", []string{keyNull, "session:ses_fill_unplaced", "{session:ses_fill_unplaced,person:alice}"}},
	}
	for _, document := range documents {
		keyExec(t, ctx, database.Pool, "write "+document.name, document.insert)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the unkeying: %v", err)
	}
	defer tx.Rollback(ctx)
	keyExec(t, ctx, tx, "leave the documents as the release before stored them",
		`set local session_replication_role = replica`,
		`update artifacts set subject_project = null, owner = null, parties = null`)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the unkeying: %v", err)
	}
	var keyed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifacts where num_nonnulls(subject_project, owner, parties) > 0`).Scan(&keyed); err != nil {
		t.Fatalf("read the documents' keys before the fill: %v", err)
	}
	if keyed != 0 {
		t.Fatalf("%d documents hold a key before the fill, so this test would read a key the fill did not write", keyed)
	}

	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("FillKeys: %v", err)
	}
	for _, document := range documents {
		t.Run(document.name, func(t *testing.T) {
			got := readKeys(t, ctx, database.Pool, "artifacts", "ref_key = '"+document.ref+"'", []string{"subject_project", "owner", "parties"})
			if !slices.Equal(got, document.want) {
				t.Errorf("%s (%s) holds subject_project, owner and parties %v after the fill, want %v", document.name, document.ref, got, document.want)
			}
		})
	}
	var unkeyed, notOne int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifacts where subject_project is null and owner is null`).Scan(&unkeyed); err != nil {
		t.Fatalf("read flip slice 4's guard: %v", err)
	}
	if unkeyed != 0 {
		t.Errorf("after the fill, %d documents hold neither subject_project nor owner, which flip slice 4's guard refuses", unkeyed)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifacts where num_nonnulls(subject_project, owner) <> 1`).Scan(&notOne); err != nil {
		t.Fatalf("read the documents holding not exactly one of subject_project and owner: %v", err)
	}
	if notOne != 0 {
		t.Errorf("after the fill, %d documents hold not exactly one of subject_project and owner, which artifacts_subject refuses", notOne)
	}
}

// blockRefLinks are the links of PUB's document the block reference tests write, each with the
// target_project_key it stores and the one it stores once PUB-2 moves to MOVE.
var blockRefLinks = []struct {
	name, kind, id string
	target, moved  string
}{
	{"PRIV's issue", "issue", "PRIV-1", "PRIV", "PRIV"},
	{"an issue of PUB", "issue", "PUB-2", "PUB", "MOVE"},
	{"that issue's document", "artifact", "PUB-2/linked", "PUB", "MOVE"},
	{"a URL", "url", "https://example.test/seed", keyNull, keyNull},
}

// seedBlockRefLinks writes projects PUB, PRIV and MOVE, issues PUB-2 and PRIV-1, PUB's document
// PUB/linking and PUB-2's document PUB-2/linked, and a block of PUB/linking for each of
// blockRefLinks, as queueBlockRefs (refs/block_nodes.go) writes one, and answers a read of a
// link's project_key and target_project_key.
func seedBlockRefLinks(t *testing.T, ctx context.Context, database *Store) func(kind, id string) []string {
	t.Helper()
	keyExec(t, ctx, database.Pool, "seed the projects, the issues and the documents",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice'), ('PRIV', 'Private', 'alice'), ('MOVE', 'Moved', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-2', 'PUB', 2, 'Two', '{"kind":"user","id":"alice"}', 'U0002'),
			('PRIV-1', 'PRIV', 1, 'Hidden', '{"kind":"user","id":"alice"}', 'U0003')`,
		`insert into artifacts (project_key, slug, name, kind, created_by)
			values ('PUB', 'linking', 'linking', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('PUB-2', 'PUB', 'linked', 'linked', 'doc', '{"kind":"user","id":"alice"}')`)
	for index, link := range blockRefLinks {
		if _, err := database.Pool.Exec(ctx, `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select a.id, $1, a.ref_key || '#' || $1, $2, $3, 'mentions', 1 from artifacts a where a.ref_key = 'PUB/linking'`,
			fmt.Sprintf("b%d", index+1), link.kind, link.id); err != nil {
			t.Fatalf("link %s: %v", link.name, err)
		}
	}
	return func(kind, id string) []string {
		t.Helper()
		return readKeys(t, ctx, database.Pool, "block_refs", fmt.Sprintf("to_kind = '%s' and to_id = '%s'", kind, id),
			[]string{"project_key", "target_project_key"})
	}
}

// TestABlockReferenceStoresItsTarget: a block of PUB's document stores the project of what it
// links as its target_project_key, whatever its own: a link to PRIV's issue stores PRIV, one to an
// issue of PUB and one to that issue's document store PUB, and one to a URL stores null; each
// stores PUB, its document's project, as its key.
//
// Control: the target arm removed from dispatch_keys_of_block_ref fails it on the first row (a
// null where PRIV is due).
func TestABlockReferenceStoresItsTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	read := seedBlockRefLinks(t, ctx, openMigratedTestStore(t, latestVersion))
	for _, link := range blockRefLinks {
		if got, want := read(link.kind, link.id), []string{"PUB", link.target}; !slices.Equal(got, want) {
			t.Errorf("a block of PUB's document linking %s stores the keys %v, want %v", link.name, got, want)
		}
	}
}

// TestAnIssueMoveRekeysTheBlockReferencesThatNameIt: when PUB-2 moves to MOVE, a block of PUB's
// document that links PUB-2, or PUB-2's document, stores MOVE as its target, while the links to
// PRIV's issue and to a URL keep theirs and every link keeps PUB, its document's project, as its
// key. Each link's target is written first as its key trigger writes it, so this reads the move
// alone.
//
// Control: issues_rekey_block_ref_targets dropped fails it on the issue's and its document's rows.
func TestAnIssueMoveRekeysTheBlockReferencesThatNameIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	read := seedBlockRefLinks(t, ctx, database)
	for _, link := range blockRefLinks {
		var target any
		if link.target != keyNull {
			target = link.target
		}
		if _, err := database.Pool.Exec(ctx, `update block_refs set target_project_key = $1 where to_kind = $2 and to_id = $3`,
			target, link.kind, link.id); err != nil {
			t.Fatalf("write the target of the link to %s: %v", link.name, err)
		}
	}
	keyExec(t, ctx, database.Pool, "move PUB-2 to MOVE", `update issues set project_key = 'MOVE' where key = 'PUB-2'`)
	for _, link := range blockRefLinks {
		if got, want := read(link.kind, link.id), []string{"PUB", link.moved}; !slices.Equal(got, want) {
			t.Errorf("after PUB-2 moved to MOVE, a block of PUB's document linking %s stores the keys %v, want %v", link.name, got, want)
		}
	}
}
