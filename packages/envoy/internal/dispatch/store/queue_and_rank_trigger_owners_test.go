package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const queueAndRankTriggerOwners = 20261229080241

var queueAndRankTables = []string{
	"refs_forms_owed", "refs_grammar_owed", "refs_decisions_forms_owed",
	"delivery_rank_issue_revisions", "delivery_rank_project_revisions",
}

const queueAndRankRowsSQL = `select coalesce(string_agg(entry, ' ' order by entry collate "C"), '') from (
	select 'forms:' || kind || ':' || right(id::text, 2) as entry from refs_forms_owed
	union all select 'grammar:' || kind || ':' || right(id::text, 2) from refs_grammar_owed
	union all select 'decisions:' || kind || ':' || right(id::text, 2) from refs_decisions_forms_owed
	union all select issue_key || '=' || revision from delivery_rank_issue_revisions
	union all select project_key || '=' || revision from delivery_rank_project_revisions) stored`

var queueAndRankWrites = []struct {
	name, function, before, write, stored string
}{
	{name: "a comment queues its forms", function: "refs_forms_owe()",
		write:  `insert into comments (id, issue_key, author, body) values ('@c2', 'CORE-1', '@alice', 'See CORE-2')`,
		stored: "forms:comment:c2 grammar:comment:c2"},
	{name: "an edited comment queues its grammar", function: "refs_grammar_owe()",
		write:  `update comments set body = 'See CORE-2' where id = '@c1'`,
		stored: "forms:comment:c1 grammar:comment:c1"},
	{name: "a message queues both", function: "refs_forms_owe()",
		write:  `insert into messages (id, issue_key, author, body) values ('@e1', 'CORE-1', '@alice', 'See CORE-2')`,
		stored: "forms:message:e1 grammar:message:e1"},
	{name: "a document version queues its forms", function: "refs_forms_owe_version()",
		write:  `insert into artifact_versions (artifact_id, number, markdown) values ('@d1', 1, 'See CORE-2')`,
		stored: "forms:artifact:d1 grammar:artifact:d1 grammar:scope:d1"},
	{name: "a document version queues its grammar and scope", function: "refs_grammar_owe_version()",
		write:  `insert into artifact_versions (artifact_id, number, markdown) values ('@d1', 1, 'See CORE-2')`,
		stored: "forms:artifact:d1 grammar:artifact:d1 grammar:scope:d1"},
	{name: "an ask that moves queues both documents", function: "refs_grammar_owe_ask_scope()",
		write:  `update asks set block_artifact_id = '@d2', block_id = 'q2' where id = '@a1'`,
		stored: "forms:ask:a1 grammar:ask:a1 grammar:scope:d1 grammar:scope:d2"},
	{name: "deleted references queue their sources", function: "refs_forms_owe_deleted()",
		before: `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '@c1', 'issue', 'CORE-2'), ('ask', '@a1', 'issue', 'CORE-2')`,
		write:  `delete from refs where to_kind = 'issue' and to_id = 'CORE-2'`,
		stored: "forms:ask:a1 forms:comment:c1"},
	{name: "a document's link to decisions is queued", function: "refs_decisions_forms_owe_inserted_block_refs()",
		write:  `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ('@d1', 'b1', 'node#b1', 'artifact', 'CORE-1/decisions-md', 1)`,
		stored: "decisions:artifact:d1"},
	{name: "a comment's link to decisions is queued", function: "refs_decisions_forms_owe_inserted_comment_block_refs()",
		write:  `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ('@c1', 'b1', 'node#b1', 'artifact', 'CORE-1/decisions-md')`,
		stored: "decisions:comment:c1"},
	{name: "an ask's link to decisions is queued", function: "refs_decisions_forms_owe_inserted_ask_block_refs()",
		write:  `insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id) values ('@a1', 'b1', 'node#b1', 'artifact', 'CORE-1/decisions-md')`,
		stored: "decisions:ask:a1"},
	{name: "a rank change is counted", function: "delivery_rank_issue_revision()",
		write: `update issues set rank = 'c' where key = 'CORE-1'`, stored: "CORE-1=1"},
	{name: "a priority is counted", function: "delivery_rank_issue_revision()",
		write: `update issues set priority = 2 where key = 'CORE-1'`, stored: "CORE-1=1"},
	{name: "a parent is counted", function: "delivery_rank_issue_revision()",
		write: `update issues set parent_key = 'CORE-2' where key = 'CORE-1'`, stored: "CORE-1=1"},
	{name: "a blocker is counted", function: "delivery_rank_link_revision()",
		write: `insert into issue_links (issue_key, kind, target_key) values ('CORE-1', 'blocked_by', 'CORE-2')`, stored: "CORE-1=1"},
	{name: "a blocker that changes hands is counted twice", function: "delivery_rank_link_revision()",
		before: `insert into issue_links (issue_key, kind, target_key) values ('CORE-1', 'blocked_by', 'CORE-2')`,
		write:  `update issue_links set issue_key = 'CORE-2', target_key = 'CORE-1' where issue_key = 'CORE-1'`,
		stored: "CORE-1=1 CORE-2=1"},
	{name: "a rank order is counted", function: "delivery_rank_setting_revision()",
		write: `insert into project_rank_orders (project_key, rank_order) values ('CORE', 'board_rank_alone')`, stored: "CORE=1"},
	{name: "a visibility is counted", function: "delivery_rank_visibility_revision()",
		write: `update projects set visibility = 'private' where key = 'CORE'`, stored: "CORE=1"},
}

func queueAndRankSQL(statement string) string {
	return strings.NewReplacer("'@alice'", `'{"kind":"user","id":"alice"}'`, "'@", "'00000000-0000-4000-8000-0000000000").Replace(statement)
}

func seedQueueAndRankRows(t *testing.T, database *Store) {
	t.Helper()
	execFixture(t, t.Context(), database, "seed the rows whose writes are queued and counted", queueAndRankSQL(`
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'First', '@alice', 'a'), ('CORE-2', 'CORE', 2, 'Second', '@alice', 'b');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
			('@d1', 'CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '@alice'),
			('@d2', 'CORE-1', 'CORE', 'notes-md', 'notes.md', 'doc', false, '@alice');
		insert into comments (id, issue_key, author, body) values ('@c1', 'CORE-1', '@alice', 'First');
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ('@a1', 'CORE-1', '@alice', 'Which?', '@d1', 'q1');
		delete from project_rank_orders`))
}

func inQueueAndRankTx(t *testing.T, database *Store, before string, run func(pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	statements := []string{}
	if before != "" {
		statements = append(statements, before)
	}
	for _, table := range queueAndRankTables {
		statements = append(statements, "delete from "+table)
	}
	for _, statement := range statements {
		queueAndRankExec(t, tx, statement)
	}
	run(tx)
}

func queueAndRankExec(t *testing.T, tx pgx.Tx, statement string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), queueAndRankSQL(statement)); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func queueAndRankRows(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var stored string
	if err := tx.QueryRow(t.Context(), queueAndRankRowsSQL).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func closeQueueAndRankTables(t *testing.T, tx pgx.Tx) {
	t.Helper()
	for _, table := range queueAndRankTables {
		queueAndRankExec(t, tx, "alter table "+table+" enable row level security")
	}
}

func queueAndRankRequest(t *testing.T, tx pgx.Tx) {
	t.Helper()
	queueAndRankExec(t, tx, `select set_config('dispatch.viewer_sees', 'CORE', true), set_config('dispatch.viewer_open', 'true', true)`)
	queueAndRankExec(t, tx, "set local role dispatch_app")
}

func wantQueueAndRankRefusal(t *testing.T, what string, err error) {
	t.Helper()
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
		t.Errorf("%s: %v, want SQLSTATE %s", what, err, pgerrcode.InsufficientPrivilege)
	}
}

func TestARequestsWriteQueuesAndCountsInTablesClosedToIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedQueueAndRankRows(t, database)
	for _, test := range queueAndRankWrites {
		t.Run(test.name, func(t *testing.T) {
			inQueueAndRankTx(t, database, test.before, func(tx pgx.Tx) {
				closeQueueAndRankTables(t, tx)
				queueAndRankRequest(t, tx)
				queueAndRankExec(t, tx, test.write)
				if visible := queueAndRankRows(t, tx); visible != "" {
					t.Errorf("the request reads %q itself, want nothing", visible)
				}
				queueAndRankExec(t, tx, "reset role")
				if stored := queueAndRankRows(t, tx); stored != test.stored {
					t.Errorf("the write stores %q, want %q", stored, test.stored)
				}
			})
			inQueueAndRankTx(t, database, test.before, func(tx pgx.Tx) {
				closeQueueAndRankTables(t, tx)
				queueAndRankExec(t, tx, "alter function public."+test.function+" security invoker")
				if strings.HasPrefix(test.function, "delivery_rank_") {
					queueAndRankExec(t, tx, "grant execute on function delivery_rank_advance_issue(text), delivery_rank_advance_project(text) to dispatch_app")
				}
				queueAndRankRequest(t, tx)
				_, err := tx.Exec(t.Context(), queueAndRankSQL(test.write))
				wantQueueAndRankRefusal(t, "the write while "+test.function+" has the rights of its caller", err)
			})
		})
	}
}

func TestTheServersOwnWritesStoreTheRowsOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	earlier, current := openMigratedTestStore(t, queueAndRankTriggerOwners-1), openTestStore(t)
	seedQueueAndRankRows(t, earlier)
	seedQueueAndRankRows(t, current)
	for _, test := range queueAndRankWrites {
		stored := map[*Store]string{}
		for _, database := range []*Store{earlier, current} {
			inQueueAndRankTx(t, database, test.before, func(tx pgx.Tx) {
				queueAndRankExec(t, tx, test.write)
				stored[database] = queueAndRankRows(t, tx)
			})
		}
		if stored[earlier] != test.stored || stored[current] != test.stored {
			t.Errorf("%s: stored %q before the migration and %q after it, want %q both times", test.name, stored[earlier], stored[current], test.stored)
		}
	}
}

func TestNoLoginCallsTheQueueAndRankFunctionsItself(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	functions := []string{"delivery_rank_advance_issue(text)", "delivery_rank_advance_project(text)"}
	for _, test := range queueAndRankWrites {
		functions = append(functions, test.function)
	}
	for _, function := range functions {
		var callers []string
		var ownedWithTheTables bool
		if err := database.Pool.QueryRow(t.Context(), `select
			array(select login from unnest(array['dispatch_app', 'dispatch_row_limited', 'dispatch_reader', 'public']) login where has_function_privilege(login, p.oid, 'execute')),
			(select bool_and(c.relowner = p.proowner) from pg_class c where c.oid = any($2::text[]::regclass[]))
			from pg_proc p where p.oid = $1::regprocedure`, "public."+function, queueAndRankTables).Scan(&callers, &ownedWithTheTables); err != nil {
			t.Fatal(err)
		}
		if len(callers) != 0 || !ownedWithTheTables {
			t.Errorf("%s: %v may call it, and its owner owns the tables it writes: %t", function, callers, ownedWithTheTables)
		}
	}
	for _, call := range []string{`select public.delivery_rank_advance_issue('CORE-1')`, `select public.delivery_rank_advance_project('CORE')`} {
		inQueueAndRankTx(t, database, "", func(tx pgx.Tx) {
			queueAndRankRequest(t, tx)
			_, err := tx.Exec(t.Context(), call)
			wantQueueAndRankRefusal(t, call, err)
		})
	}
}

func TestTheQueueAndRankTriggersChangeOwnerBesideHeldTables(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, queueAndRankTriggerOwners-1)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	queueAndRankExec(t, holder, `lock table comments, asks, messages, artifact_versions, refs, block_refs, comment_block_refs, ask_block_refs,
		issues, issue_links, project_rank_orders, projects, `+strings.Join(queueAndRankTables, ", ")+` in access exclusive mode`)
	migrateThrough(t, database, queueAndRankTriggerOwners)
	var owners int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_proc where prosecdef and proname = 'refs_forms_owe'`).Scan(&owners); err != nil || owners != 1 {
		t.Fatalf("after the migration %d functions refs_forms_owe run as their owner: %v, want 1", owners, err)
	}
}
