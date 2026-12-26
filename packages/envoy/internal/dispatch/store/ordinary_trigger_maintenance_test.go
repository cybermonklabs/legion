package store

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var ordinaryTriggerFunctions = []string{
	"refs_forms_owe()",
	"refs_forms_owe_version()",
	"refs_grammar_owe()",
	"refs_grammar_owe_version()",
	"refs_grammar_owe_ask_scope()",
	"refs_forms_owe_deleted()",
	"refs_forms_owe_deleted_block_refs()",
	"refs_forms_owe_deleted_comment_block_refs()",
	"refs_forms_owe_deleted_message_block_refs()",
	"refs_forms_owe_deleted_ask_block_refs()",
	"refs_decisions_forms_owe_inserted_block_refs()",
	"refs_decisions_forms_owe_inserted_comment_block_refs()",
	"refs_decisions_forms_owe_inserted_message_block_refs()",
	"refs_decisions_forms_owe_inserted_ask_block_refs()",
	"refs_decisions_forms_relay()",
	"refs_store_forms_relay()",
	"refs_result_forms_relay()",
	"refs_one_source_relay()",
	"document_blocks_owe_asks_added()",
	"document_blocks_owe_asks_gone()",
	"document_blocks_owe_asks_moved()",
	"delivery_rank_issue_revision()",
	"delivery_rank_link_revision()",
	"delivery_rank_setting_revision()",
	"delivery_rank_visibility_revision()",
	"task_progress_owe()",
}

var ordinaryTriggerQueues = []string{
	"refs_forms_owed", "refs_grammar_owed", "refs_decisions_forms_owed",
	"refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed",
	"delivery_rank_issue_revisions", "delivery_rank_project_revisions", "task_progress_owed",
}

type ordinaryTriggerFixture struct {
	refsGrammarFixture
	notes, otherAsk string
}

func seedOrdinaryTriggerFixture(t *testing.T, database *Store) ordinaryTriggerFixture {
	t.Helper()
	seedCoreWithADefaultAssignee(t, database)
	fixture := ordinaryTriggerFixture{refsGrammarFixture: writeRefsGrammarFixture(t, database)}
	fixture.notes = insertReturningID(t, database, `insert into artifacts
		(issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`)
	fixture.otherAsk = insertReturningID(t, database, `insert into asks
		(issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Other question') returning id::text`)
	graphRelationshipExec(t, database.Pool, fixture.sql(`
		update asks set block_artifact_id = '@document@', block_id = 'q1' where id = '@ask@';
		update asks set block_artifact_id = '@notes@', block_id = 'q2' where id = '@otherAsk@';
		insert into artifact_versions (artifact_id, number, markdown) values ('@notes@', 1, 'Notes');
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'decisions-md', 'decisions.md', 'doc', '{"kind":"user","id":"alice"}');
		update issues set tasks_version = 1, tasks_total = 0, tasks_done = 0 where key = 'CORE-1';
		insert into issue_task_progress_rules (issue_key, counted_version, rule) values ('CORE-1', 1, 'fixture')
		on conflict (issue_key) do update set counted_version = 1;
	`))
	return fixture
}

func (fixture ordinaryTriggerFixture) sql(statement string) string {
	return strings.NewReplacer(
		"@document@", fixture.document, "@image@", fixture.image,
		"@ask@", fixture.ask, "@comment@", fixture.comment,
		"@message@", fixture.message, "@direct@", fixture.direct,
		"@notes@", fixture.notes, "@otherAsk@", fixture.otherAsk,
	).Replace(statement)
}

func ordinaryTriggerPrivate(t *testing.T, tx pgx.Tx, tables ...string) {
	t.Helper()
	for _, table := range tables {
		graphRelationshipExec(t, tx, `alter table public.`+table+` enable row level security`)
		graphRelationshipExec(t, tx, `create policy ordinary_trigger_probe on public.`+table+
			` as restrictive to dispatch_app using (false) with check (false)`)
	}
}

func ordinaryTriggerRequest(t *testing.T, tx pgx.Tx) pgx.Tx {
	t.Helper()
	graphRelationshipExec(t, tx, `set local role dispatch_app`)
	if err := SetViewer(t.Context(), tx, Viewer{Person: "alice", Session: "s1", Sees: []string{"CORE"}, Open: true}); err != nil {
		t.Fatal(err)
	}
	return &requestTx{Tx: tx, role: &txRole{}}
}

func ordinaryTriggerState(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var state string
	if err := tx.QueryRow(t.Context(), `select jsonb_build_array(current_user,
		current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_person'),
		current_setting('dispatch.viewer_session'), current_setting('dispatch.viewer_project'),
		current_setting('dispatch.viewer_open'))::text`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func ordinaryTriggerHidden(t *testing.T, tx pgx.Tx, tables ...string) {
	t.Helper()
	for _, table := range tables {
		var rows int
		if err := tx.QueryRow(t.Context(), `select count(*) from public.`+table).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("request reads %d rows of %s: %v", rows, table, err)
		}
	}
}

func ordinaryTriggerWant(t *testing.T, tx pgx.Tx, query string) {
	t.Helper()
	var matches bool
	if err := tx.QueryRow(t.Context(), query).Scan(&matches); err != nil || !matches {
		t.Fatalf("derived effect did not match: %s: %v", query, err)
	}
}

type ordinaryTriggerCase struct {
	name, function, setup, statement, want string
	rows                                   int64
}

func ordinaryTriggerCases(t *testing.T, database *Store, fixture ordinaryTriggerFixture, cases []ordinaryTriggerCase) {
	t.Helper()
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			for _, control := range []bool{false, true} {
				if control && test.function == "" {
					continue
				}
				name := "owner-trigger"
				if control {
					name = "invoker-control"
				}
				t.Run(name, func(t *testing.T) {
					tx := relationshipProbeTransaction(t, database)
					if test.setup != "" {
						graphRelationshipExec(t, tx, fixture.sql(test.setup))
					}
					for _, queue := range ordinaryTriggerQueues {
						graphRelationshipExec(t, tx, `delete from public.`+queue)
					}
					ordinaryTriggerPrivate(t, tx, ordinaryTriggerQueues...)
					if control {
						graphRelationshipExec(t, tx, `alter function public.`+test.function+` security invoker`)
					}
					tx = ordinaryTriggerRequest(t, tx)
					before := ordinaryTriggerState(t, tx)
					tag, err := tx.Exec(t.Context(), fixture.sql(test.statement))
					if control {
						if !refusedByPolicy(err) {
							t.Fatalf("invoker source write = %v, want SQLSTATE 42501", err)
						}
						return
					}
					if err != nil || tag.RowsAffected() != test.rows {
						t.Fatalf("source write affected %d rows, want %d: %v", tag.RowsAffected(), test.rows, err)
					}
					if after := ordinaryTriggerState(t, tx); after != before {
						t.Fatalf("maintenance changed request state: before %s, after %s", before, after)
					}
					ordinaryTriggerHidden(t, tx, ordinaryTriggerQueues...)
					graphRelationshipExec(t, tx, `reset role`)
					ordinaryTriggerWant(t, tx, fixture.sql(test.want))
				})
			}
		})
	}
}

func TestOrdinaryReferenceWritesEnqueueBeforeSettlement(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fixture := seedOrdinaryTriggerFixture(t, database)
	ordinaryTriggerCases(t, database, fixture, []ordinaryTriggerCase{
		{name: "comment insert", function: "refs_forms_owe()", rows: 1,
			statement: `insert into comments (id, issue_key, author, body) values ('00000000-0000-4000-8000-000000000301', 'CORE-1', '{"kind":"user","id":"alice"}', 'CORE-1')`,
			want:      `select count(*) = 1 from refs_forms_owed where kind = 'comment' and id = '00000000-0000-4000-8000-000000000301'`},
		{name: "comment grammar", function: "refs_grammar_owe()", rows: 1,
			statement: `update comments set body = 'Changed CORE-1' where id = '@comment@'`,
			want:      `select count(*) = 1 from refs_grammar_owed where kind = 'comment' and id = '@comment@'`},
		{name: "ask insert", rows: 1,
			statement: `insert into asks (id, issue_key, author, question) values ('00000000-0000-4000-8000-000000000302', 'CORE-1', '{"kind":"user","id":"alice"}', 'CORE-1?')`,
			want:      `select (select count(*) from refs_forms_owed where kind = 'ask') = 1 and (select count(*) from refs_grammar_owed where kind = 'ask') = 1`},
		{name: "message insert", rows: 1,
			statement: `insert into messages (id, issue_key, author, body) values ('00000000-0000-4000-8000-000000000303', 'CORE-1', '{"kind":"session","id":"s1"}', 'CORE-1')`,
			want:      `select (select count(*) from refs_forms_owed where kind = 'message') = 1 and (select count(*) from refs_grammar_owed where kind = 'message') = 1`},
		{name: "markdown forms", function: "refs_forms_owe_version()", rows: 1,
			statement: `insert into artifact_versions (artifact_id, number, markdown) values ('@document@', 2, 'New CORE-1')`,
			want:      `select count(*) = 1 from refs_forms_owed where kind = 'artifact' and id = '@document@'`},
		{name: "markdown grammar and scope", function: "refs_grammar_owe_version()", rows: 1,
			statement: `insert into artifact_versions (artifact_id, number, markdown) values ('@document@', 2, 'New CORE-1')`,
			want:      `select count(*) = 2 and bool_and(id = '@document@') from refs_grammar_owed where kind in ('artifact', 'scope')`},
		{name: "ask old and new document scopes", function: "refs_grammar_owe_ask_scope()", rows: 1,
			statement: `update asks set block_artifact_id = '@notes@', block_id = 'q3' where id = '@ask@'`,
			want:      `select count(*) = 2 from refs_grammar_owed where kind = 'scope' and id in ('@document@', '@notes@')`},
		{name: "ask drops its document scope", function: "refs_grammar_owe_ask_scope()", rows: 1,
			statement: `update asks set block_artifact_id = null, block_id = null where id = '@ask@'`,
			want:      `select count(*) = 1 and bool_and(id = '@document@') from refs_grammar_owed where kind = 'scope'`},
		{name: "same body and irrelevant fields owe nothing", rows: 1,
			statement: `update comments set body = body, resolved = true where id = '@comment@'`,
			want:      `select not exists (select from refs_forms_owed) and not exists (select from refs_grammar_owed)`},
		{name: "image version owes no text", rows: 1,
			statement: `insert into artifact_versions (artifact_id, number, content, mime) values ('@image@', 2, '\x89504e47', 'image/png')`,
			want:      `select not exists (select from refs_forms_owed) and not exists (select from refs_grammar_owed)`},
		{name: "direct message owes no text", rows: 1,
			statement: `update messages set body = 'Changed CORE-1' where id = '@direct@'`,
			want:      `select not exists (select from refs_forms_owed) and not exists (select from refs_grammar_owed)`},
	})
}

func TestOrdinaryDocumentBlocksKeepAskObligations(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fixture := seedOrdinaryTriggerFixture(t, database)
	const block = `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
		values ('@document@', 'q1', 'CORE-1/spec#q1', 'ask', repeat('1', 64), 'Question', 1, now(), 1)`
	const owed = `select count(*) = 1 from refs_forms_owed where kind = 'ask' and id = '@ask@'`
	ordinaryTriggerCases(t, database, fixture, []ordinaryTriggerCase{
		{name: "insert", function: "document_blocks_owe_asks_added()", statement: block, want: owed, rows: 1},
		{name: "delete", function: "document_blocks_owe_asks_gone()", setup: block,
			statement: `delete from document_blocks where artifact_id = '@document@' and block_id = 'q1'`, want: owed, rows: 1},
		{name: "move both scopes", function: "document_blocks_owe_asks_moved()", setup: block, rows: 1,
			statement: `update document_blocks set artifact_id = '@notes@', block_id = 'q2', node_id = 'CORE-1/notes-md#q2' where artifact_id = '@document@' and block_id = 'q1'`,
			want:      `select count(*) = 2 from refs_forms_owed where kind = 'ask' and id in ('@ask@', '@otherAsk@')`},
		{name: "non ask with same id", rows: 1,
			statement: strings.Replace(block, "'ask'", "'paragraph'", 1),
			want:      `select not exists (select from refs_forms_owed)`},
		{name: "case distinct id", rows: 1,
			statement: strings.ReplaceAll(block, "q1", "Q1"),
			want:      `select not exists (select from refs_forms_owed)`},
		{name: "irrelevant change", setup: block, rows: 1,
			statement: `update document_blocks set excerpt = 'Other text' where artifact_id = '@document@' and block_id = 'q1'`,
			want:      `select not exists (select from refs_forms_owed)`},
	})
}

func TestOrdinaryDerivedReferencesKeepDeletionAndInsertionWork(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fixture := seedOrdinaryTriggerFixture(t, database)
	cases := []ordinaryTriggerCase{
		{name: "reference delete", function: "refs_forms_owe_deleted()", rows: 2,
			setup:     `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '@comment@', 'issue', 'CORE-1'), ('ask', '@ask@', 'issue', 'CORE-1')`,
			statement: `delete from refs where (from_kind = 'comment' and from_id = '@comment@') or (from_kind = 'ask' and from_id = '@ask@')`,
			want:      `select count(*) = 2 from refs_forms_owed where (kind = 'comment' and id = '@comment@') or (kind = 'ask' and id = '@ask@')`},
		{name: "empty reference delete", rows: 0,
			statement: `delete from refs where from_kind = 'comment' and from_id = '@comment@'`,
			want:      `select not exists (select from refs_forms_owed)`},
	}
	for _, source := range []struct{ table, column, kind, id, extraColumn, extraValue string }{
		{"block_refs", "artifact_id", "artifact", "@document@", ", created_version", ", 1"},
		{"comment_block_refs", "comment_id", "comment", "@comment@", "", ""},
		{"message_block_refs", "message_id", "message", "@message@", "", ""},
		{"ask_block_refs", "ask_id", "ask", "@ask@", "", ""},
	} {
		insert := `insert into ` + source.table + ` (` + source.column + `, block_id, from_node, to_kind, to_id` + source.extraColumn + `)
			values ('` + source.id + `', 'b1', 'node#b1', 'artifact', 'CORE-1/decisions-md'` + source.extraValue + `)`
		cases = append(cases,
			ordinaryTriggerCase{name: source.table + " delete", function: "refs_forms_owe_deleted_" + source.table + "()", setup: insert, rows: 1,
				statement: `delete from ` + source.table + ` where ` + source.column + ` = '` + source.id + `'`,
				want:      `select count(*) = 1 from refs_forms_owed where kind = '` + source.kind + `' and id = '` + source.id + `'`},
			ordinaryTriggerCase{name: source.table + " retired document insert", function: "refs_decisions_forms_owe_inserted_" + source.table + "()", statement: insert, rows: 1,
				want: `select count(*) = 1 from refs_decisions_forms_owed where kind = '` + source.kind + `' and id = '` + source.id + `'`},
			ordinaryTriggerCase{name: source.table + " other target", rows: 1,
				statement: strings.Replace(insert, "'CORE-1/decisions-md'", "'CORE-1/spec'", 1),
				want:      `select not exists (select from refs_decisions_forms_owed)`},
		)
	}
	ordinaryTriggerCases(t, database, fixture, cases)
}

func TestOrdinaryRankWritesAdvanceOnlyChangedInputs(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fixture := seedOrdinaryTriggerFixture(t, database)
	graphRelationshipExec(t, database.Pool, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-2', 'CORE', 2, 'Other', '{"kind":"user","id":"alice"}', 'V')`)
	ordinaryTriggerCases(t, database, fixture, []ordinaryTriggerCase{
		{name: "issue rank", function: "delivery_rank_issue_revision()", rows: 1,
			statement: `update issues set rank = 'W' where key = 'CORE-1'`,
			want:      `select count(*) = 1 and min(revision) = 1 from delivery_rank_issue_revisions where issue_key = 'CORE-1'`},
		{name: "issue priority", function: "delivery_rank_issue_revision()", rows: 1,
			statement: `update issues set priority = 2 where key = 'CORE-1'`,
			want:      `select count(*) = 1 and min(revision) = 1 from delivery_rank_issue_revisions where issue_key = 'CORE-1'`},
		{name: "issue parent", function: "delivery_rank_issue_revision()", rows: 1,
			statement: `update issues set parent_key = 'CORE-2' where key = 'CORE-1'`,
			want:      `select count(*) = 1 and min(revision) = 1 from delivery_rank_issue_revisions where issue_key = 'CORE-1'`},
		{name: "issue completes", function: "delivery_rank_issue_revision()", rows: 1,
			statement: `update issues set status = 'done' where key = 'CORE-1'`,
			want:      `select count(*) = 1 and min(revision) = 1 from delivery_rank_issue_revisions where issue_key = 'CORE-1'`},
		{name: "dependency insert", function: "delivery_rank_link_revision()", rows: 1,
			statement: `insert into issue_links (issue_key, kind, target_key) values ('CORE-1', 'blocked_by', 'CORE-2')`,
			want:      `select count(*) = 1 and min(issue_key) = 'CORE-1' and min(revision) = 1 from delivery_rank_issue_revisions`},
		{name: "dependency deletion", function: "delivery_rank_link_revision()", rows: 1,
			setup:     `insert into issue_links (issue_key, kind, target_key) values ('CORE-1', 'blocked_by', 'CORE-2')`,
			statement: `delete from issue_links where issue_key = 'CORE-1' and kind = 'blocked_by'`,
			want:      `select count(*) = 1 and min(issue_key) = 'CORE-1' and min(revision) = 1 from delivery_rank_issue_revisions`},
		{name: "dependency moves between dependents", function: "delivery_rank_link_revision()", rows: 1,
			setup:     `insert into issue_links (issue_key, kind, target_key) values ('CORE-1', 'blocked_by', 'CORE-2')`,
			statement: `update issue_links set issue_key = 'CORE-2', target_key = 'CORE-1' where issue_key = 'CORE-1' and kind = 'blocked_by'`,
			want:      `select count(*) = 2 and min(revision) = 1 and max(revision) = 1 from delivery_rank_issue_revisions where issue_key in ('CORE-1', 'CORE-2')`},
		{name: "dependency no op", rows: 1,
			setup:     `insert into issue_links (issue_key, kind, target_key) values ('CORE-1', 'blocked_by', 'CORE-2')`,
			statement: `update issue_links set target_key = target_key where issue_key = 'CORE-1' and kind = 'blocked_by'`,
			want:      `select not exists (select from delivery_rank_issue_revisions)`},
		{name: "rank setting", function: "delivery_rank_setting_revision()", rows: 1,
			setup:     `delete from project_rank_orders where project_key = 'CORE'`,
			statement: `insert into project_rank_orders (project_key, rank_order) values ('CORE', 'board_rank_alone')`,
			want:      `select count(*) = 1 and min(revision) = 1 from delivery_rank_project_revisions where project_key = 'CORE'`},
		{name: "rank setting removed", function: "delivery_rank_setting_revision()", rows: 1,
			setup:     `insert into project_rank_orders (project_key, rank_order) values ('CORE', 'board_rank_alone') on conflict (project_key) do update set rank_order = excluded.rank_order`,
			statement: `delete from project_rank_orders where project_key = 'CORE'`,
			want:      `select count(*) = 1 and min(revision) = 1 from delivery_rank_project_revisions where project_key = 'CORE'`},
		{name: "default setting is no change", rows: 1,
			setup:     `delete from project_rank_orders where project_key = 'CORE'`,
			statement: `insert into project_rank_orders (project_key, rank_order) values ('CORE', 'priority_first')`,
			want:      `select not exists (select from delivery_rank_project_revisions)`},
		{name: "visibility", function: "delivery_rank_visibility_revision()", rows: 1,
			statement: `update projects set visibility = 'private' where key = 'CORE'`,
			want:      `select count(*) = 1 and min(revision) = 1 from delivery_rank_project_revisions where project_key = 'CORE'`},
		{name: "unchanged visibility", rows: 1,
			statement: `update projects set visibility = visibility where key = 'CORE'`,
			want:      `select not exists (select from delivery_rank_project_revisions)`},
		{name: "unchanged rank and unrelated title", rows: 1,
			statement: `update issues set rank = rank, title = 'Other title' where key = 'CORE-1'`,
			want:      `select not exists (select from delivery_rank_issue_revisions)`},
	})
}

func TestOrdinaryReferenceSettlementKeepsRelaysInsideOwnerPhase(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fixture := seedOrdinaryTriggerFixture(t, database)
	t.Run("invoker settlement misses the relays", func(t *testing.T) {
		tx := relationshipProbeTransaction(t, database)
		for _, queue := range []string{"refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed"} {
			graphRelationshipExec(t, tx, `delete from `+queue)
		}
		ordinaryTriggerPrivate(t, tx, ordinaryTriggerQueues...)
		tx = ordinaryTriggerRequest(t, tx)
		tag, err := tx.Exec(t.Context(), fixture.sql(`delete from refs_forms_owed where kind = 'comment' and id = '@comment@'`))
		if err != nil || tag.RowsAffected() != 0 {
			t.Fatalf("unprivileged settlement affected %d rows: %v", tag.RowsAffected(), err)
		}
		graphRelationshipExec(t, tx, `reset role`)
		for _, queue := range []string{"refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed"} {
			ordinaryTriggerWant(t, tx, `select not exists (select from `+queue+`)`)
		}
	})
	tx := relationshipProbeTransaction(t, database)
	ordinaryTriggerPrivate(t, tx, ordinaryTriggerQueues...)
	tx = ordinaryTriggerRequest(t, tx)
	before := ordinaryTriggerState(t, tx)
	if err := AsOwner(t.Context(), tx, OwnerWritesTextReferences, func(owner pgx.Tx) error {
		_, err := owner.Exec(t.Context(), fixture.sql(`delete from refs_forms_owed where kind = 'comment' and id = '@comment@'`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if after := ordinaryTriggerState(t, tx); after != before {
		t.Fatalf("settlement changed request state: before %s, after %s", before, after)
	}
	ordinaryTriggerHidden(t, tx, ordinaryTriggerQueues...)
	graphRelationshipExec(t, tx, `reset role`)
	for _, queue := range []string{"refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed"} {
		ordinaryTriggerWant(t, tx, fixture.sql(`select count(*) = 1 from `+queue+` where kind = 'comment' and id = '@comment@'`))
	}
	tx = ordinaryTriggerRequest(t, tx)
	if err := AsOwner(t.Context(), tx, OwnerWritesTextReferences, func(owner pgx.Tx) error {
		for _, queue := range []string{"refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed"} {
			if _, err := owner.Exec(t.Context(), fixture.sql(`delete from `+queue+` where kind = 'comment' and id = '@comment@'`)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	graphRelationshipExec(t, tx, `reset role`)
	for _, queue := range []string{"refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed"} {
		ordinaryTriggerWant(t, tx, fixture.sql(`select not exists (select from `+queue+` where kind = 'comment' and id = '@comment@')`))
	}
}

func TestOrdinaryTaskProgressEnqueuesAfterOwnerRestoration(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fixture := seedOrdinaryTriggerFixture(t, database)
	for _, test := range []struct{ name, statement string }{
		{"version", fixture.sql(`insert into artifact_versions (artifact_id, number, markdown) values ('@document@', 2, '- [ ] New task')`)},
		{"issue", `insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-2', 'CORE', 2, 'Uncounted', '{"kind":"user","id":"alice"}', 'V')`},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, control := range []bool{false, true} {
				name := "owner-trigger"
				if control {
					name = "invoker-control"
				}
				t.Run(name, func(t *testing.T) {
					tx := relationshipProbeTransaction(t, database)
					graphRelationshipExec(t, tx, `delete from task_progress_owed`)
					ordinaryTriggerPrivate(t, tx, "task_progress_owed")
					if control {
						graphRelationshipExec(t, tx, `alter function public.task_progress_owe() security invoker`)
					}
					tx = ordinaryTriggerRequest(t, tx)
					before := ordinaryTriggerState(t, tx)
					graphRelationshipExec(t, tx, test.statement)
					if err := AsOwner(t.Context(), tx, OwnerWritesTextReferences, func(owner pgx.Tx) error {
						var queued int
						if err := owner.QueryRow(t.Context(), `select count(*) from task_progress_owed`).Scan(&queued); err != nil {
							return err
						}
						if queued != 0 {
							t.Fatalf("deferred work ran before restoration: %d rows", queued)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					if after := ordinaryTriggerState(t, tx); after != before {
						t.Fatalf("owner phase changed request state: before %s, after %s", before, after)
					}
					_, err := tx.Exec(t.Context(), `set constraints all immediate`)
					if control {
						if !refusedByPolicy(err) {
							t.Fatalf("deferred invoker work = %v, want SQLSTATE 42501", err)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if after := ordinaryTriggerState(t, tx); after != before {
						t.Fatalf("deferred maintenance changed request state: before %s, after %s", before, after)
					}
					ordinaryTriggerHidden(t, tx, "task_progress_owed")
					graphRelationshipExec(t, tx, `reset role`)
					ordinaryTriggerWant(t, tx, `select count(*) = 1 from task_progress_owed`)
				})
			}
		})
	}
	t.Run("count and stamp suppress drift", func(t *testing.T) {
		tx := relationshipProbeTransaction(t, database)
		graphRelationshipExec(t, tx, `delete from task_progress_owed`)
		ordinaryTriggerPrivate(t, tx, "task_progress_owed")
		tx = ordinaryTriggerRequest(t, tx)
		graphRelationshipExec(t, tx, fixture.sql(`insert into artifact_versions (artifact_id, number, markdown) values ('@document@', 2, '- [ ] Counted task')`))
		graphRelationshipExec(t, tx, `update issues set tasks_version = 2, tasks_total = 1, tasks_done = 0 where key = 'CORE-1'`)
		graphRelationshipExec(t, tx, `update issue_task_progress_rules set counted_version = 2 where issue_key = 'CORE-1'`)
		graphRelationshipExec(t, tx, `set constraints all immediate`)
		graphRelationshipExec(t, tx, `reset role`)
		ordinaryTriggerWant(t, tx, `select not exists (select from task_progress_owed)`)
	})
	for _, test := range []struct{ name, prepare, statement string }{
		{"matching count without stamp is owed",
			`delete from issue_task_progress_rules where issue_key = 'CORE-1'`,
			`insert into artifact_versions (artifact_id, number, markdown) values ('@document@', 2, 'Counted version')`},
		{"non primary version is inert", "",
			`insert into artifact_versions (artifact_id, number, markdown) values ('@notes@', 2, 'Other document')`},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			graphRelationshipExec(t, tx, `delete from task_progress_owed`)
			if test.prepare != "" {
				graphRelationshipExec(t, tx, test.prepare)
			}
			ordinaryTriggerPrivate(t, tx, "task_progress_owed")
			tx = ordinaryTriggerRequest(t, tx)
			graphRelationshipExec(t, tx, fixture.sql(test.statement))
			if test.prepare != "" {
				graphRelationshipExec(t, tx, `update issues set tasks_version = 2 where key = 'CORE-1'`)
			}
			graphRelationshipExec(t, tx, `set constraints all immediate`)
			graphRelationshipExec(t, tx, `reset role`)
			if test.prepare != "" {
				ordinaryTriggerWant(t, tx, `select count(*) = 1 from task_progress_owed where issue_key = 'CORE-1'`)
			} else {
				ordinaryTriggerWant(t, tx, `select not exists (select from task_progress_owed)`)
			}
		})
	}
}

func TestOrdinaryMaintenanceFunctionsAndStorageStayClosed(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fixture := seedOrdinaryTriggerFixture(t, database)
	functions := append(append([]string(nil), ordinaryTriggerFunctions...), "delivery_rank_advance_issue(text)", "delivery_rank_advance_project(text)")
	for _, signature := range functions {
		var request, limited, reader, public, pinned, definer bool
		if err := database.Pool.QueryRow(t.Context(), `select
			has_function_privilege('dispatch_app', p.oid, 'execute'),
			has_function_privilege('dispatch_row_limited', p.oid, 'execute'),
			has_function_privilege('dispatch_reader', p.oid, 'execute'),
			exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a where a.grantee = 0 and a.privilege_type = 'EXECUTE'),
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false), p.prosecdef
			from pg_proc p where p.oid = $1::regprocedure`, "public."+signature).
			Scan(&request, &limited, &reader, &public, &pinned, &definer); err != nil || request || limited || reader || public || !pinned ||
			definer == (strings.HasPrefix(signature, "delivery_rank_advance_") || strings.HasSuffix(signature, "_relay()")) {
			t.Fatalf("%s privileges request=%t limited=%t reader=%t public=%t pinned=%t definer=%t: %v", signature, request, limited, reader, public, pinned, definer, err)
		}
	}
	statements := []string{
		`select public.delivery_rank_advance_issue('CORE-1')`,
		`select public.delivery_rank_advance_project('CORE')`,
		`insert into task_progress_owed (issue_key) values ('CORE-1')`,
		`insert into delivery_rank_issue_revisions (issue_key, revision) values ('CORE-1', 999)`,
		`insert into delivery_rank_project_revisions (project_key, revision) values ('CORE', 999)`,
	}
	for _, queue := range ordinaryTriggerQueues[:6] {
		statements = append(statements, fixture.sql(`insert into `+queue+` (kind, id) values ('comment', '@comment@')`))
	}
	for _, signature := range ordinaryTriggerFunctions {
		statements = append(statements, `select public.`+signature)
	}
	for _, statement := range statements {
		t.Run(statement, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			ordinaryTriggerPrivate(t, tx, ordinaryTriggerQueues...)
			tx = ordinaryTriggerRequest(t, tx)
			if _, err := tx.Exec(t.Context(), statement); !refusedByPolicy(err) {
				t.Fatalf("direct maintenance statement = %v, want SQLSTATE 42501", err)
			}
		})
	}
}

func TestOrdinaryTriggerMigrationPreservesDefinitionsAndRestoresProperties(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261226095000-1)
	tx := relationshipProbeTransaction(t, database)
	apply := func(suffix string) {
		t.Helper()
		body, err := fs.ReadFile(migrationFiles, "migrations/20261226095000_ordinary_trigger_maintenance."+suffix+".sql")
		if err != nil {
			t.Fatal(err)
		}
		graphRelationshipExec(t, tx, string(body))
	}
	snapshot := func(properties bool) string {
		t.Helper()
		var state string
		if err := tx.QueryRow(t.Context(), `select jsonb_object_agg(p.oid::regprocedure::text,
			jsonb_build_array(p.prosrc, p.prolang, p.provolatile, p.proisstrict, p.proparallel, p.proleakproof,
				case when $2 then p.prosecdef end, case when $2 then p.proconfig end,
				case when $2 then (select jsonb_agg(a::text order by a::text) from unnest(coalesce(p.proacl, acldefault('f', p.proowner))) a) end,
				(select jsonb_agg(pg_get_triggerdef(t.oid) order by t.tgname) from pg_trigger t where t.tgfoid = p.oid)))::text
			from pg_proc p where p.oid = any(array(select signature::regprocedure from unnest($1::text[]) signature))`,
			append(append([]string(nil), ordinaryTriggerFunctions...), "delivery_rank_advance_issue(text)", "delivery_rank_advance_project(text)"), properties).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	definitions := snapshot(false)
	original := snapshot(true)
	for _, signature := range append(append([]string(nil), ordinaryTriggerFunctions...), "delivery_rank_advance_issue(text)", "delivery_rank_advance_project(text)") {
		ordinaryTriggerWant(t, tx, `select not prosecdef and proconfig is null and
			has_function_privilege('dispatch_app', oid, 'execute') from pg_proc where oid = 'public.`+signature+`'::regprocedure`)
	}
	apply("up")
	apply("down")
	if got := snapshot(true); got != original {
		t.Fatalf("down changed original function properties: before %s, after %s", original, got)
	}
	apply("up")
	if got := snapshot(false); got != definitions {
		t.Fatalf("up changed function bodies or trigger definitions: before %s, after %s", definitions, got)
	}
	apply("down")
	if got := snapshot(true); got != original {
		t.Fatalf("down changed original function properties: before %s, after %s", original, got)
	}
}
