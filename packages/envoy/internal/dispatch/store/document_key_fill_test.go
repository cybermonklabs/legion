package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// keyDocument is one document the key tests write, of one kind of owner: its insert, as
// QueueNewArtifact (docs/new_document.go) writes one, its address and the key it holds. unmoved
// says its key is no issue's.
type keyDocument struct {
	name, ref, insert string
	want              []string
	unmoved           bool
}

// keyDocuments are a document of each kind of owner, over seedKeyWorld's world: an issue's of
// PUB-1, a project's of PUB, and a conversation file of a session agent_sessions places in PRIV and
// of one it places in none, which session_owners ties to alice.
var keyDocuments = []keyDocument{
	{
		name: "an issue's document", ref: "PUB-1/seed-key-issue",
		insert: `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('PUB-1', 'PUB', 'seed-key-issue', 'seed-key-issue', 'doc', '{"kind":"user","id":"alice"}')`,
		want: []string{"PUB", keyNull, keyNull},
	},
	{
		name: "a project's document", ref: "PUB/seed-key-project",
		insert: `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values (null, 'PUB', 'seed-key-project', 'seed-key-project', 'doc', '{"kind":"user","id":"alice"}')`,
		want:    []string{"PUB", keyNull, keyNull},
		unmoved: true,
	},
	{
		name: "a conversation file of a session with a project", ref: "agent/ses_doc_placed/seed-key-placed",
		insert: `insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_doc_placed', 'seed-key-placed', 'seed-key-placed', 'doc', '{"kind":"user","id":"alice"}')`,
		want:    []string{"PRIV", keyNull, keyNull},
		unmoved: true,
	},
	{
		name: "a conversation file of a session with no project", ref: "agent/ses_doc_unplaced/seed-key-unplaced",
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
// project_key, owner and parties, and a row of a link table also stores target_project_key, which
// its seed's target makes target.
type documentTableSeed struct {
	table, insert, where, update, target string
}

// documentTableSeeds are a row of each of the 27 tables a document owns, artifact_versions before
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
		table: "block_refs", target: "PRIV",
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
		table: "doc_guarded_ranges",
		// insertGuardedRangesStatement and the trim of a refused marker (docs/guarded_markers.go).
		insert: `insert into doc_guarded_ranges (artifact_id, version, client, clock, length) values ({DOC}, 1, 6168005, 0, 10)`,
		where:  `artifact_id = {DOC}`,
		update: `update doc_guarded_ranges set length = 5 - clock where artifact_id = {DOC} and client = 6168005 and clock < 5 and clock + length > 5`,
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
		// main writes no update of doc_refused_clients (docs/guarded_markers.go inserts its rows).
		table:  "doc_refused_clients",
		insert: `insert into doc_refused_clients (artifact_id, client, from_clock, cause) values ({DOC}, 6168006, 0, 'seed')`,
		where:  `artifact_id = {DOC}`,
		update: `update doc_refused_clients set cause = cause where artifact_id = {DOC}`,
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
			// A rename, as renameArtifactTo (api/artifact_rename.go) runs one.
			update: fmt.Sprintf(`update artifacts set name = name || ' renamed' where %s`, where),
		}
		for _, table := range documentTableSeeds {
			keys, want := []string{"project_key", "owner", "parties"}, slices.Clone(document.want)
			if table.target != "" {
				keys, want = append(keys, "target_project_key"), append(want, table.target)
			}
			row := keySeed{
				table: table.table, keys: keys, want: want,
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

// TestTheArtifactFillKeysEveryKindOfDocument: keyDocuments, a document of each kind of owner,
// written by seedKeyWorld and then left as the release before stored them (unkeySeededRows), are
// keyed by FillKeys: an issue's document holds its issue's project in subject_project, a project's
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
	seedKeyWorld(t, ctx, database)
	if !unkeySeededRows(t, ctx, database)["artifacts"] {
		t.Fatal("the seeded documents could not be left unkeyed, so this test reads no fill")
	}
	documentKeys := []string{"subject_project", "owner", "parties"}
	for _, document := range keyDocuments {
		if got := readKeys(t, ctx, database.Pool, "artifacts", "ref_key = '"+document.ref+"'", documentKeys); slices.ContainsFunc(got, func(value string) bool { return value != keyNull }) {
			t.Fatalf("%s still holds the keys %v after they were written null, so this test would read a key the fill did not write", document.ref, got)
		}
	}

	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("FillKeys: %v", err)
	}
	for _, document := range keyDocuments {
		t.Run(document.name, func(t *testing.T) {
			got := readKeys(t, ctx, database.Pool, "artifacts", "ref_key = '"+document.ref+"'", documentKeys)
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

// checkCensusOf fails t for each of tables whose census counts a row, that holds no row, or that
// the census does not read, so a census over an empty or unread table is not read as a pass.
func checkCensusOf(t *testing.T, ctx context.Context, database *Store, after string, tables ...string) {
	t.Helper()
	census, err := KeyCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("%s: read the key census: %v", after, err)
	}
	counts, err := TableRowCounts(ctx, database.Pool, tables)
	if err != nil {
		t.Fatalf("%s: count the rows: %v", after, err)
	}
	for _, table := range tables {
		index := slices.IndexFunc(census, func(row KeyCensusRow) bool { return row.Table == table && row.Checked })
		switch {
		case index < 0:
			t.Errorf("%s: the census reads no count of %s", after, table)
		case counts[table] == 0:
			t.Errorf("%s: %s holds no row, so its census reads nothing", after, table)
		case census[index].Rows != 0:
			t.Errorf("%s: the census counts %d rows of %s", after, census[index].Rows, table)
		}
	}
}

// TestABlockReferenceToAnItemWrittenLaterTakesItsTarget: a block of PUB's document that cites a
// document, a block of it and an issue before any of them exists stores a null target for each;
// once the document PUB/later and the issue PUB-9 are written, each stores PUB; once the document
// is renamed, the citations of its old address and of its block store null again, and the issue's
// keeps PUB. block_refs' census counts no row at any step.
//
// Controls: artifacts_reread_citations_written not created fails it on the document's and the
// block's citations after the document is written; issues_reread_block_ref_targets not created
// fails it on the issue's.
func TestABlockReferenceToAnItemWrittenLaterTakesItsTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the project and the citing document",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice')`,
		`insert into artifacts (project_key, slug, name, kind, created_by)
			values ('PUB', 'linking', 'linking', 'doc', '{"kind":"user","id":"alice"}')`)
	citations := []struct{ kind, id string }{{"artifact", "PUB/later"}, {"block", "PUB/later#b1"}, {"issue", "PUB-9"}}
	for index, citation := range citations {
		if _, err := database.Pool.Exec(ctx, `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select a.id, $1, a.ref_key || '#' || $1, $2, $3, 'mentions', 1 from artifacts a where a.ref_key = 'PUB/linking'`,
			fmt.Sprintf("c%d", index+1), citation.kind, citation.id); err != nil {
			t.Fatalf("cite %s %s: %v", citation.kind, citation.id, err)
		}
	}
	check := func(after string, want ...string) {
		t.Helper()
		for index, citation := range citations {
			where := fmt.Sprintf("to_kind = '%s' and to_id = '%s'", citation.kind, citation.id)
			if got := readKeys(t, ctx, database.Pool, "block_refs", where, []string{"target_project_key"}); !slices.Equal(got, []string{want[index]}) {
				t.Errorf("%s: the citation of %s %s stores the target %v, want %s", after, citation.kind, citation.id, got, want[index])
			}
		}
		checkCensusOf(t, ctx, database, after, "block_refs")
	}
	check("before the items exist", keyNull, keyNull, keyNull)
	keyExec(t, ctx, database.Pool, "write the document and the issue",
		`insert into artifacts (project_key, slug, name, kind, created_by)
			values ('PUB', 'later', 'later', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PUB-9', 'PUB', 9, 'Nine', '{"kind":"user","id":"alice"}', 'U0009')`)
	check("after the document and the issue are written", "PUB", "PUB", "PUB")
	keyExec(t, ctx, database.Pool, "rename the document", `update artifacts set slug = 'renamed' where ref_key = 'PUB/later'`)
	check("after the document is renamed", keyNull, keyNull, "PUB")
}

// TestAWriteSuggestionOfAnItemWrittenLaterTakesItsTarget: a write suggestion of PUB-1 that names
// the document PUB/later and one that names the issue PUB-9, before either exists, store a null
// target_project_key; once the document and the issue are written, each stores PUB; once the
// document is renamed, the suggestion of its old address stores null again, and the issue's keeps
// PUB. write_suggestions' census counts no row at any step.
//
// Control: the write_suggestions update removed from dispatch_reread_issue_citations and from
// dispatch_reread_document_citations fails it at both suggestions after the items are written.
func TestAWriteSuggestionOfAnItemWrittenLaterTakesItsTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the project and the suggesting issue",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`)
	suggestions := []struct{ kind, id string }{{"artifact", "PUB/later"}, {"issue", "PUB-9"}}
	for _, suggestion := range suggestions {
		if _, err := database.Pool.Exec(ctx, `
			insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				role, rank, suggested_kind, suggested_id, suggested_issue_key)
			values ('issue', 'PUB-1', null, null, 'user', 'alice', 'related', 0, $1, $2, null)`, suggestion.kind, suggestion.id); err != nil {
			t.Fatalf("suggest %s %s: %v", suggestion.kind, suggestion.id, err)
		}
	}
	check := func(after string, want ...string) {
		t.Helper()
		for index, suggestion := range suggestions {
			where := fmt.Sprintf("suggested_kind = '%s' and suggested_id = '%s'", suggestion.kind, suggestion.id)
			if got := readKeys(t, ctx, database.Pool, "write_suggestions", where, []string{"target_project_key"}); !slices.Equal(got, []string{want[index]}) {
				t.Errorf("%s: the suggestion of %s %s stores the target %v, want %s", after, suggestion.kind, suggestion.id, got, want[index])
			}
		}
		checkCensusOf(t, ctx, database, after, "write_suggestions")
	}
	check("before the items exist", keyNull, keyNull)
	keyExec(t, ctx, database.Pool, "write the document and the issue",
		`insert into artifacts (project_key, slug, name, kind, created_by)
			values ('PUB', 'later', 'later', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PUB-9', 'PUB', 9, 'Nine', '{"kind":"user","id":"alice"}', 'U0009')`)
	check("after the document and the issue are written", "PUB", "PUB")
	keyExec(t, ctx, database.Pool, "rename the document", `update artifacts set slug = 'renamed' where ref_key = 'PUB/later'`)
	check("after the document is renamed", keyNull, "PUB")
}

// TestASessionPlacedOrTiedLaterTakesItsConversationFiles: a conversation file of a session that
// has no project and no person, a row it owns and a citation of it hold owner session:<id> with
// that session alone as parties, and a null target; once session_owners ties the session to alice,
// the file and its row hold alice among their parties; once the session is placed in PRIV, by an
// update of its row and, for a second session, by its row's first insert, each file, its row and
// the citation hold PRIV. The census of artifacts, document_search and block_refs counts no row at
// any step.
//
// Control: the three triggers of 20261219002211 and 20261219002212 not created fail it at the
// file's keys after the tie.
func TestASessionPlacedOrTiedLaterTakesItsConversationFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the project, the sessions and their files",
		`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`,
		`insert into agent_sessions (id) values ('ses_late')`,
		`insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_late', 'late', 'late', 'doc', '{"kind":"user","id":"alice"}'),
			('ses_new', 'new', 'new', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into document_search (artifact_id, number, created_at, search)
			select id, 1, now(), to_tsvector('simple', 'late') from artifacts where session_id in ('ses_late', 'ses_new')`,
		`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select a.id, 'cite', a.ref_key || '#cite', 'artifact', 'agent/ses_late/late', 'mentions', 1
			from artifacts a where a.ref_key = 'agent/ses_new/new'`)
	documentKeys := []string{"subject_project", "owner", "parties"}
	check := func(after string, session string, want []string) {
		t.Helper()
		file := fmt.Sprintf("(select id from artifacts where session_id = '%s')", session)
		if got := readKeys(t, ctx, database.Pool, "artifacts", "id = "+file, documentKeys); !slices.Equal(got, want) {
			t.Errorf("%s: %s's file holds the keys %v, want %v", after, session, got, want)
		}
		if got := readKeys(t, ctx, database.Pool, "document_search", "artifact_id = "+file, []string{"project_key", "owner", "parties"}); !slices.Equal(got, want) {
			t.Errorf("%s: the document_search row of %s's file holds the keys %v, want %v", after, session, got, want)
		}
	}
	census := func(after string) {
		t.Helper()
		checkCensusOf(t, ctx, database, after, "artifacts", "document_search", "block_refs")
	}
	check("before the tie", "ses_late", []string{keyNull, "session:ses_late", "{session:ses_late}"})
	census("before the tie")
	keyExec(t, ctx, database.Pool, "tie ses_late to alice", `insert into session_owners (session_id, login) values ('ses_late', 'alice')`)
	check("after the tie", "ses_late", []string{keyNull, "session:ses_late", "{session:ses_late,person:alice}"})
	census("after the tie")
	keyExec(t, ctx, database.Pool, "place ses_late in PRIV", `update agent_sessions set project_key = 'PRIV' where id = 'ses_late'`)
	check("after ses_late is placed", "ses_late", []string{"PRIV", keyNull, keyNull})
	if got := readKeys(t, ctx, database.Pool, "block_refs", "to_id = 'agent/ses_late/late'", []string{"target_project_key"}); !slices.Equal(got, []string{"PRIV"}) {
		t.Errorf("after ses_late is placed, the citation of its file stores the target %v, want PRIV", got)
	}
	keyExec(t, ctx, database.Pool, "place ses_new in PRIV by its first row", `insert into agent_sessions (id, project_key) values ('ses_new', 'PRIV')`)
	check("after ses_new is placed", "ses_new", []string{"PRIV", keyNull, keyNull})
	census("after both sessions are placed")
}

// TestARemovedDocumentsRevisionsStayKeyed: a document removed as removeArtifact removes one, its
// versions and then its row in one transaction, leaves its question revisions keyed by its own
// key, PUB: the version delete's bump writes them while the document stands, and the row delete's
// bump finds that row and writes none (question_document_bump's probe). A bump of its id in a later
// transaction, which folds those rows into one, writes it keyed owner deployment with no parties,
// and so does a search row written for it after its removal, as a racing index writes one; the
// census of the three tables counts none. A document written again with the removed one's id, in
// PRIV, takes every row of that id to its own key, and its revision keeps rising from where it
// stood (TestTheRevisionOfADeletedKeyKeepsRising), with the census still at none.
//
// Controls: the deployment arm removed from dispatch_document_owner fails it at the later bump's
// row and at the search row; artifacts_rekey_reused_rows not created fails it at the rows' keys
// after the id is written again.
func TestARemovedDocumentsRevisionsStayKeyed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	const document = "61680000-0000-4000-8000-000000000007"
	keyExec(t, ctx, database.Pool, "seed the projects, the document and its version",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice'), ('PRIV', 'Private', 'alice')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ('`+document+`', 'PUB', 'removed', 'removed', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors) values ('`+document+`', 1, 'one', '[]')`)
	revisionTables := []string{"question_document_revisions", "question_version_revisions"}
	documentTables := append([]string{"document_search"}, revisionTables...)
	revision := func() int64 {
		t.Helper()
		var weight int64
		if err := database.Pool.QueryRow(ctx, `select coalesce(sum(weight), 0) from question_document_revisions where artifact_id = $1`, document).Scan(&weight); err != nil {
			t.Fatalf("read the document's revision: %v", err)
		}
		return weight
	}
	rowsOf := func(after, table, filter string) int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(ctx, `select count(*) from `+table+` where artifact_id = $1`+filter, document).Scan(&rows); err != nil {
			t.Fatalf("%s: read %s: %v", after, table, err)
		}
		return rows
	}
	for _, table := range revisionTables {
		if rowsOf("before the removal", table, "") == 0 {
			t.Fatalf("%s holds no row of the document before its removal, so this test reads no revision", table)
		}
	}
	before := revision()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	defer tx.Rollback(ctx)
	keyExec(t, ctx, tx, "remove the document as removeArtifact does",
		`delete from artifact_versions where artifact_id = '`+document+`'`,
		`delete from artifacts where id = '`+document+`'`)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}
	for _, table := range revisionTables {
		if other := rowsOf("after the removal", table, ` and (project_key, owner, parties) is distinct from ('PUB', null::text, null::text[])`); other != 0 {
			t.Errorf("after the removal, %d of the document's rows of %s hold a key other than its own, PUB", other, table)
		}
	}
	keyExec(t, ctx, database.Pool, "bump the removed document's revision in a later transaction",
		`select question_document_bump('`+document+`'::uuid)`)
	if rowsOf("after a later bump", "question_document_revisions", "") == 0 {
		t.Fatalf("after a later bump, question_document_revisions holds no row of the removed document, so this test reads no key")
	}
	if other := rowsOf("after a later bump", "question_document_revisions", ` and (project_key, owner, parties) is distinct from (null::text, 'deployment', '{}'::text[])`); other != 0 {
		t.Errorf("after a later bump, %d of the removed document's revision rows hold a key other than owner deployment with no parties", other)
	}
	// The document's search row outlives it (main gives document_search no foreign key), keyed PUB
	// as written while the document stood; it is written again here as an index racing the removal
	// writes it after the row is gone.
	keyExec(t, ctx, database.Pool, "write the removed document's search row again",
		`delete from document_search where artifact_id = '`+document+`'`,
		`insert into document_search (artifact_id, number, created_at, search) values ('`+document+`', 1, now(), to_tsvector('simple', 'late'))`)
	if got := readKeys(t, ctx, database.Pool, "document_search", "artifact_id = '"+document+"'", []string{"project_key", "owner", "parties"}); !slices.Equal(got, []string{keyNull, "deployment", "{}"}) {
		t.Errorf("after the removal, a search row written for the removed document holds the keys %v, want owner deployment and no parties", got)
	}
	checkCensusOf(t, ctx, database, "after the removal", documentTables...)
	removed := revision()
	if removed <= before {
		t.Errorf("the removed document's revision is %d, want more than %d", removed, before)
	}
	keyExec(t, ctx, database.Pool, "write a document with the removed one's id",
		`insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ('`+document+`', 'PRIV', 'reborn', 'reborn', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors) values ('`+document+`', 1, 'reborn', '[]')`)
	for _, table := range documentTables {
		if other := rowsOf("after the id is written again", table, ` and (project_key, owner, parties) is distinct from ('PRIV', null::text, null::text[])`); other != 0 {
			t.Errorf("after the id is written again, %d of its rows of %s hold a key other than the new document's, PRIV", other, table)
		}
	}
	checkCensusOf(t, ctx, database, "after the id is written again", documentTables...)
	if reborn := revision(); reborn <= removed {
		t.Errorf("the reborn document's revision is %d, want more than %d", reborn, removed)
	}
}

// TestTheFillsKeyAGoneDocumentsRowsDeployment: a row of each of the five tables main gives no
// foreign key to artifacts whose document is gone, stored before the key migrations and so
// unkeyed, is keyed owner deployment with no parties by its table's fill, and the census of the
// five tables counts none after FillKeys.
//
// Control: the deployment arm removed from dispatch_document_owner fails it at the rows' keys and
// at the census.
func TestTheFillsKeyAGoneDocumentsRowsDeployment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	const gone = "61680000-0000-4000-8000-000000000008"
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer tx.Rollback(ctx)
	keyExec(t, ctx, tx, "store a gone document's rows as the release before stored them",
		`set local session_replication_role = replica`,
		`insert into document_search (artifact_id, number, created_at, search) values ('`+gone+`', 1, now(), to_tsvector('simple', 'gone'))`,
		`insert into question_document_revisions (artifact_id, weight) values ('`+gone+`', 3)`,
		`insert into question_version_revisions (artifact_id, number, weight) values ('`+gone+`', 1, 2)`,
		`insert into reference_excerpt_freshness (artifact_id, version) values ('`+gone+`', 1)`,
		`insert into reference_excerpt_owed (artifact_id, version) values ('`+gone+`', 1)`)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	orphanTables := []string{"document_search", "question_document_revisions", "question_version_revisions", "reference_excerpt_freshness", "reference_excerpt_owed"}
	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("FillKeys: %v", err)
	}
	for _, table := range orphanTables {
		if got := readKeys(t, ctx, database.Pool, table, "artifact_id = '"+gone+"'", []string{"project_key", "owner", "parties"}); !slices.Equal(got, []string{keyNull, "deployment", "{}"}) {
			t.Errorf("after FillKeys, the gone document's row of %s holds the keys %v, want owner deployment and no parties", table, got)
		}
	}
	checkCensusOf(t, ctx, database, "after FillKeys", orphanTables...)
}

// TestAFileWrittenBesideItsSessionsPlacementTakesTheNewKey: a conversation file and a version of an
// earlier file of session ses_race, written in one transaction beside the session's placement into
// PRIV on another connection, both hold PRIV once both commit, in either order: when the writes come
// first, the placement waits on them (the session's key lock, dispatch_lock_session_key against
// dispatch_share_session_key) and re-keys them; when the placement comes first, the writes wait on
// it and read the new key. A row that committed session:ses_race instead would stay readable by
// every full member after the session went into a private project.
//
// Control: dispatch_share_session_key made to take no lock fails both orders at the new file's
// keys: the placement runs past the open insert, or the insert reads the key the open placement
// replaces. The version keeps passing, since its trigger's `for key share` read of the earlier file
// and the placement's update of that file serialize the two without the session-key lock.
func TestAFileWrittenBesideItsSessionsPlacementTakesTheNewKey(t *testing.T) {
	t.Parallel()
	writes := []string{
		`insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_race', 'new', 'new', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, 'one', '[]' from artifacts where ref_key = 'agent/ses_race/old'`,
	}
	const place = `update agent_sessions set project_key = 'PRIV' where id = 'ses_race'`
	for _, order := range []string{"the writes first", "the placement first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			keyExec(t, ctx, database.Pool, "seed the project, the session and its earlier file",
				`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`,
				`insert into agent_sessions (id) values ('ses_race')`,
				`insert into artifacts (session_id, slug, name, kind, created_by)
					values ('ses_race', 'old', 'old', 'doc', '{"kind":"user","id":"alice"}')`)
			first, second := writes, []string{place}
			if order == "the placement first" {
				first, second = second, first
			}
			open, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s: %v", order, err)
			}
			defer func() { _ = open.Rollback(context.Background()) }()
			var openPID int
			if err := open.QueryRow(ctx, `select pg_backend_pid()`).Scan(&openPID); err != nil {
				t.Fatalf("read the open transaction's backend: %v", err)
			}
			keyExec(t, ctx, open, "the open transaction's statements", first...)

			done := make(chan error, 1)
			go func() {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				for _, statement := range second {
					if _, err := tx.Exec(ctx, statement); err != nil {
						done <- fmt.Errorf("%w\n%s", err, statement)
						return
					}
				}
				done <- tx.Commit(ctx)
			}()
			received := false
			waitErr := testwait.Until(t, "the second transaction to finish or to wait on the open one", func() (error, bool) {
				select {
				case err := <-done:
					received = true
					return err, true
				default:
				}
				var waiting bool
				err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity a where $1 = any(pg_blocking_pids(a.pid)))`, openPID).Scan(&waiting)
				return err, err != nil || waiting
			})
			if waitErr != nil {
				t.Fatalf("the second transaction, or the read of what it waits on: %v", waitErr)
			}
			if err := open.Commit(ctx); err != nil {
				t.Fatalf("commit the open transaction: %v", err)
			}
			if !received {
				if err := testwait.Receive(t, "the second transaction to finish once the open one commits", done); err != nil {
					t.Fatalf("the second transaction: %v", err)
				}
			}
			want := []string{"PRIV", keyNull, keyNull}
			if got := readKeys(t, ctx, database.Pool, "artifacts", "ref_key = 'agent/ses_race/new'", []string{"subject_project", "owner", "parties"}); !slices.Equal(got, want) {
				t.Errorf("%s: the file written beside the placement holds the keys %v, want %v", order, got, want)
			}
			if got := readKeys(t, ctx, database.Pool, "artifact_versions", "artifact_id = (select id from artifacts where ref_key = 'agent/ses_race/old')", []string{"project_key", "owner", "parties"}); !slices.Equal(got, want) {
				t.Errorf("%s: the version written beside the placement holds the keys %v, want %v", order, got, want)
			}
			checkCensusOf(t, ctx, database, order, "artifacts", "artifact_versions")
		})
	}
}

// seedSessionFile writes project PRIV, session ses_lock of no project and a conversation file of
// it, and a live process of an earlier build (registerFleetProcess), so an owner lock takes its
// owners' rows beside their advisory locks (lockOwnerRows); it answers the file's id.
func seedSessionFile(t *testing.T, ctx context.Context, database *Store) string {
	t.Helper()
	keyExec(t, ctx, database.Pool, "seed the project, the session and its file",
		`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`,
		`insert into agent_sessions (id) values ('ses_lock')`,
		`insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_lock', 'file', 'file', 'doc', '{"kind":"user","id":"alice"}')`)
	registerFleetProcess(t, database, 0, 0)
	var file string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where ref_key = 'agent/ses_lock/file'`).Scan(&file); err != nil {
		t.Fatalf("read the file's id: %v", err)
	}
	return file
}

// TestAnOwnerLockOnAConversationFileTakesItsSessionKeyFirst: a writer that takes a conversation
// file as its owner beside an earlier build (LockOwner, which then takes the file's row) and then
// writes a version of it, while the file's session is placed into PRIV on another connection,
// commits, and so does the placement, and the file and the version hold PRIV. The placement waits
// on the writer's shared session key lock, which lockOwnerRows took before the row, rather than
// on the row while the writer's key trigger waits on its exclusive one.
//
// Control: lockOwnerRows made to take no session key lock (sharesSessionKeys false) fails it at the
// placement's or the write's error: the two deadlock, and Postgres aborts one with 40P01.
func TestAnOwnerLockOnAConversationFileTakesItsSessionKeyFirst(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, latestVersion)
	file := seedSessionFile(t, ctx, database)
	owner := ArtifactOwner(file)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if err := LockOwner(ctx, writer, owner); err != nil {
		t.Fatalf("lock the file as the writer's owner: %v", err)
	}
	if !ownerRowHeld(t, database, owner) {
		t.Fatal("the writer holds no row of the file, so this test reads no owner row lock")
	}
	placed := make(chan error, 1)
	go func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			placed <- err
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `update agent_sessions set project_key = 'PRIV' where id = 'ses_lock'`); err != nil {
			placed <- err
			return
		}
		placed <- tx.Commit(ctx)
	}()
	writerPID := writer.Conn().PgConn().PID()
	if err := testwait.Until(t, "the placement to queue behind the writer", func() (error, bool) {
		select {
		case err := <-placed:
			return fmt.Errorf("the placement ended before it waited on the writer: %v", err), true
		default:
		}
		var waiting bool
		err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))`, int32(writerPID)).Scan(&waiting)
		return err, err != nil || waiting
	}); err != nil {
		t.Fatalf("the placement beside the writer: %v", err)
	}
	if _, err := writer.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, 1, 'one', '[]')`, file); err != nil {
		t.Fatalf("the writer's version of the file, beside the placement: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := testwait.Receive(t, "the placement to finish once the writer commits", placed); err != nil {
		t.Fatalf("the placement beside the writer: %v", err)
	}
	want := []string{"PRIV", keyNull, keyNull}
	if got := readKeys(t, ctx, database.Pool, "artifacts", "id = '"+file+"'", []string{"subject_project", "owner", "parties"}); !slices.Equal(got, want) {
		t.Errorf("the file holds the keys %v, want %v", got, want)
	}
	if got := readKeys(t, ctx, database.Pool, "artifact_versions", "artifact_id = '"+file+"'", []string{"project_key", "owner", "parties"}); !slices.Equal(got, want) {
		t.Errorf("the version holds the keys %v, want %v", got, want)
	}
}

// TestTheOwnerLockThatSkipsLeavesOutAFileWhoseSessionIsBeingPlaced: beside an earlier build, an
// owner lock that skips (TryLockOwners) leaves out a conversation file whose session's key lock a
// placement holds exclusive, and takes no row of it, without waiting; it takes the file once the
// placement ends. Any row it wrote under the file would wait on that lock in its key trigger while
// holding the file's row, which the placement's re-key of the file waits on.
//
// Control: ownerRowsArtifactsTry made to try no session key lock fails it at the first assertion:
// the file is taken, and its row held.
func TestTheOwnerLockThatSkipsLeavesOutAFileWhoseSessionIsBeingPlaced(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, latestVersion)
	file := seedSessionFile(t, ctx, database)
	owner := ArtifactOwner(file)
	placement, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the placement: %v", err)
	}
	defer func() { _ = placement.Rollback(context.Background()) }()
	// The lock a placement takes before its row (dispatch_lock_session_key), held before it
	// re-keys the file.
	if _, err := placement.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-session-key'), hashtext('ses_lock'))`); err != nil {
		t.Fatalf("take the session's key lock as a placement does: %v", err)
	}
	try := func(after string) []Owner {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the pass: %v", after, err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		taken, err := TryLockOwners(ctx, tx, owner)
		if err != nil {
			t.Fatalf("%s: TryLockOwners: %v", after, err)
		}
		if held := ownerRowHeld(t, database, owner); held != (len(taken) == 1) {
			t.Errorf("%s: the pass took %v and holds the file's row: %t", after, lockKeys(taken), held)
		}
		return taken
	}
	if taken := try("while the placement holds the session's key"); len(taken) != 0 {
		t.Errorf("while the placement holds the session's key, the pass took %v, want the file left out", lockKeys(taken))
	}
	if err := placement.Rollback(ctx); err != nil {
		t.Fatalf("end the placement: %v", err)
	}
	if taken := try("after the placement"); len(taken) != 1 {
		t.Errorf("after the placement, the pass took %v, want the file", lockKeys(taken))
	}
}
