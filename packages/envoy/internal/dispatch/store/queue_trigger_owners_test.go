package store

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const queueTriggerOwners = 20261229080241

var queueTables = []string{
	"refs_forms_owed", "refs_grammar_owed", "refs_decisions_forms_owed",
}

const queueRowsSQL = `select coalesce(string_agg(entry, ' ' order by entry collate "C"), '') from (
	select 'forms:' || kind || ':' || right(id::text, 2) as entry from refs_forms_owed
	union all select 'grammar:' || kind || ':' || right(id::text, 2) from refs_grammar_owed
	union all select 'decisions:' || kind || ':' || right(id::text, 2) from refs_decisions_forms_owed) stored`

type queueWrite struct {
	name, function, before, write, stored, bridged string
}

var queueWrites = []queueWrite{
	{name: "a comment queues its forms", function: "refs_forms_owe()",
		write:  `insert into comments (id, issue_key, author, body) values ('@c2', 'CORE-1', '@alice', 'See CORE-2')`,
		stored: "forms:comment:c2 grammar:comment:c2"},
	{name: "an edited comment queues its grammar", function: "refs_grammar_owe()",
		write:  `update comments set body = 'See CORE-2' where id = '@c1'`,
		stored: "forms:comment:c1 grammar:comment:c1"},
	{name: "a message queues both", function: "refs_forms_owe()",
		write:   `insert into messages (id, issue_key, author, body) values ('@e1', 'CORE-1', '@alice', 'See CORE-2')`,
		stored:  "forms:message:e1 grammar:message:e1",
		bridged: "forms:comment:e1 forms:message:e1 grammar:comment:e1 grammar:message:e1"},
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
}

// storedByTheSet is what a write stores in a database of every migration, whose bridge makes a message's comment and
// copies what its message owes.
func storedByTheSet(stored, bridged string) string {
	return cmp.Or(bridged, stored)
}

var movedAskThread = queueWrite{
	name: "an ask that moves queues its comments and their replies", function: "refs_grammar_owe_ask_scope()",
	before: `insert into comments (id, issue_key, author, body, ask_id, reply_to) values
		('@c3', 'CORE-1', '@alice', 'On it', '@a1', null), ('@c4', 'CORE-1', '@alice', 'Yes', null, '@c3'), ('@c5', 'CORE-1', '@alice', 'No', null, '@c4')`,
	write:  `update asks set block_artifact_id = '@d2' where id = '@a1'`,
	stored: "forms:ask:a1 grammar:ask:a1 grammar:comment:c3 grammar:comment:c4 grammar:comment:c5 grammar:scope:d1 grammar:scope:d2",
}

func queueSQL(statement string) string {
	return strings.NewReplacer("'@alice'", `'{"kind":"user","id":"alice"}'`, "'@", "'00000000-0000-4000-8000-0000000000").Replace(statement)
}

func seedQueueRows(t *testing.T, database *Store) {
	t.Helper()
	execFixture(t, t.Context(), database, "seed the rows whose writes are queued", queueSQL(`
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'First', '@alice', 'a'), ('CORE-2', 'CORE', 2, 'Second', '@alice', 'b');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
			('@d1', 'CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '@alice'),
			('@d2', 'CORE-1', 'CORE', 'notes-md', 'notes.md', 'doc', false, '@alice');
		insert into comments (id, issue_key, author, body) values ('@c1', 'CORE-1', '@alice', 'First');
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ('@a1', 'CORE-1', '@alice', 'Which?', '@d1', 'q1')`))
}

func inQueueTx(t *testing.T, database *Store, before string, run func(pgx.Tx)) {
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
	for _, table := range queueTables {
		statements = append(statements, "delete from "+table)
	}
	for _, statement := range statements {
		queueExec(t, tx, statement)
	}
	run(tx)
}

func queueExec(t *testing.T, tx pgx.Tx, statement string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), queueSQL(statement)); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func queueRows(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var stored string
	if err := tx.QueryRow(t.Context(), queueRowsSQL).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func closeQueueTables(t *testing.T, tx pgx.Tx) {
	t.Helper()
	for _, table := range queueTables {
		queueExec(t, tx, "alter table "+table+" enable row level security")
	}
}

func queueRequest(t *testing.T, tx pgx.Tx) {
	t.Helper()
	queueExec(t, tx, `select set_config('dispatch.viewer_sees', 'CORE', true), set_config('dispatch.viewer_open', 'true', true)`)
	queueExec(t, tx, "set local role dispatch_app")
}

func wantInsufficientPrivilege(t *testing.T, what string, err error) {
	t.Helper()
	if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("%s: %v, want SQLSTATE %s", what, err, pgerrcode.InsufficientPrivilege)
	}
}

func TestARequestsWriteQueuesInTablesClosedToIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedQueueRows(t, database)
	for _, test := range append(slices.Clone(queueWrites), movedAskThread) {
		t.Run(test.name, func(t *testing.T) {
			inQueueTx(t, database, test.before, func(tx pgx.Tx) {
				closeQueueTables(t, tx)
				queueRequest(t, tx)
				queueExec(t, tx, test.write)
				if visible := queueRows(t, tx); visible != "" {
					t.Errorf("the request reads %q itself, want nothing", visible)
				}
				queueExec(t, tx, "reset role")
				if stored := queueRows(t, tx); stored != storedByTheSet(test.stored, test.bridged) {
					t.Errorf("the write stores %q, want %q", stored, storedByTheSet(test.stored, test.bridged))
				}
			})
			inQueueTx(t, database, test.before, func(tx pgx.Tx) {
				closeQueueTables(t, tx)
				queueExec(t, tx, "alter function public."+test.function+" security invoker")
				queueRequest(t, tx)
				_, err := tx.Exec(t.Context(), queueSQL(test.write))
				wantInsufficientPrivilege(t, "the write while "+test.function+" has the rights of its caller", err)
			})
		})
	}
}

func TestTheServersOwnWritesQueueTheRowsOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	earlier, current := openMigratedTestStore(t, queueTriggerOwners-1), openTestStore(t)
	facts.LoadHandWrittenRows(t, current.Pool)
	seedQueueRows(t, earlier)
	seedQueueRows(t, current)
	for _, test := range queueWrites {
		stored := map[*Store]string{}
		for _, database := range []*Store{earlier, current} {
			inQueueTx(t, database, test.before, func(tx pgx.Tx) {
				queueExec(t, tx, test.write)
				stored[database] = queueRows(t, tx)
			})
		}
		if now := storedByTheSet(test.stored, test.bridged); stored[earlier] != test.stored || stored[current] != now {
			t.Errorf("%s: stored %q before the migration and %q after every one, want %q and %q", test.name, stored[earlier], stored[current], test.stored, now)
		}
	}
}

func TestNoLoginCallsTheQueueFunctionsItself(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, test := range queueWrites {
		var callers []string
		var ownedWithTheTables bool
		if err := database.Pool.QueryRow(t.Context(), `select
			array(select login from unnest(array['dispatch_app', 'dispatch_row_limited', 'dispatch_reader', 'public']) login where has_function_privilege(login, p.oid, 'execute')),
			(select bool_and(c.relowner = p.proowner) from pg_class c where c.oid = any($2::text[]::regclass[]))
			from pg_proc p where p.oid = $1::regprocedure`, "public."+test.function, queueTables).Scan(&callers, &ownedWithTheTables); err != nil {
			t.Fatal(err)
		}
		if len(callers) != 0 || !ownedWithTheTables {
			t.Errorf("%s: %v may call it, and its owner owns the tables it writes: %t", test.function, callers, ownedWithTheTables)
		}
	}
}

func TestTheQueueTriggersChangeOwnerBesideHeldTables(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, queueTriggerOwners-1)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	queueExec(t, holder, `lock table comments, asks, messages, artifact_versions, refs, block_refs, comment_block_refs, ask_block_refs, `+strings.Join(queueTables, ", ")+` in access exclusive mode`)
	migrateThrough(t, database, queueTriggerOwners)
	var owners int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_proc where prosecdef and proname = 'refs_forms_owe'`).Scan(&owners); err != nil || owners != 1 {
		t.Fatalf("after the migration %d functions refs_forms_owe run as their owner: %v, want 1", owners, err)
	}
}
