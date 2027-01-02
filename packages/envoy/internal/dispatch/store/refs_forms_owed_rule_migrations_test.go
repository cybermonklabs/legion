package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	beforeTheRefsFormsRule        = 20270101045899
	refsScopesOweBothQueues       = 20270101050001
	refsFormsOwedTakesWaitingRows = 20270101050002
)

var queuesNoBuildDrains = []string{
	"refs_grammar_owed", "block_grammar_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
	"refs_store_forms_owed", "refs_result_forms_owed", "refs_one_source_owed", "refs_one_source_seed_owed",
}

func storedQueueRows(stored string, queues ...string) []string {
	var rows []string
	for entry := range strings.FieldsSeq(stored) {
		if queue, row, _ := strings.Cut(entry, ":"); slices.Contains(queues, queue) {
			rows = append(rows, row)
		}
	}
	slices.Sort(rows)
	return slices.Compact(rows)
}

func TestTheFormsQueueOwesWhatAWriteOwedInTheGrammarQueues(t *testing.T) {
	t.Parallel()
	earlier, current := openMigratedTestStore(t, beforeTheRefsFormsRule), openTestStore(t)
	facts.LoadHandWrittenRows(t, earlier.Pool)
	facts.LoadHandWrittenRows(t, current.Pool)
	seedQueueRows(t, earlier)
	seedQueueRows(t, current)
	const thread = `insert into comments (id, issue_key, author, body, ask_id, reply_to) values
		('@c3', 'CORE-1', '@alice', 'On it', '@a1', null), ('@c4', 'CORE-1', '@alice', 'Yes', null, '@c3')`
	for _, test := range []struct{ name, before, write, owed string }{
		{name: "a comment", owed: "block:comment:c2 grammar:comment:c2",
			write: `insert into comments (id, issue_key, author, body) values ('@c2', 'CORE-1', '@alice', 'See dispatch://CORE-1/spec#b-one')`},
		{name: "a comment's text", owed: "block:comment:c1 grammar:comment:c1",
			write: `update comments set body = 'See dispatch://CORE-1/spec#b-one' where id = '@c1'`},
		{name: "a comment that names a question", owed: "grammar:comment:c1",
			write: `update comments set body = 'See #q1' where id = '@c1'`},
		{name: "a comment's thread", owed: "grammar:comment:c4", before: thread,
			write: `update comments set reply_to = '@c1' where id = '@c4'`},
		{name: "a comment's ask", owed: "grammar:comment:c1",
			write: `update comments set ask_id = '@a1' where id = '@c1'`},
		{name: "a comment's anchor", owed: "grammar:comment:c1",
			write: `update comments set anchor = jsonb_build_object('artifact_id', '@d1', 'quote', 'Blocked') where id = '@c1'`},
		{name: "a comment's issue", owed: "grammar:comment:c1",
			write: `update comments set issue_key = 'CORE-2' where id = '@c1'`},
		{name: "a comment's document", owed: "grammar:comment:c1",
			write: `update comments set issue_key = null, artifact_id = '@d1' where id = '@c1'`},
		{name: "a message", owed: "block:comment:e1 block:message:e1 grammar:comment:e1 grammar:message:e1",
			write: `insert into messages (id, issue_key, author, body) values ('@e1', 'CORE-1', '@alice', 'See dispatch://CORE-1/spec#b-one')`},
		{name: "a message's text", owed: "block:comment:e1 block:message:e1 grammar:comment:e1 grammar:message:e1",
			before: `insert into messages (id, issue_key, author, body) values ('@e1', 'CORE-1', '@alice', 'First')`,
			write:  `update messages set body = 'See dispatch://CORE-1/spec#b-one' where id = '@e1'`},
		{name: "an ask", owed: "block:ask:a2 grammar:ask:a2",
			write: `insert into asks (id, issue_key, author, question) values ('@a2', 'CORE-1', '@alice', 'Keep dispatch://CORE-1/spec#b-one?')`},
		{name: "an ask's question", owed: "block:ask:a1 grammar:ask:a1",
			write: `update asks set question = 'Keep dispatch://CORE-1/spec#b-one?' where id = '@a1'`},
		{name: "an ask's anchor", owed: "grammar:ask:a1",
			write: `update asks set anchor = jsonb_build_object('artifact_id', '@d1', 'quote', 'Blocked') where id = '@a1'`},
		{name: "an ask's issue", owed: "grammar:ask:a1",
			write: `update asks set issue_key = 'CORE-2' where id = '@a1'`},
		{name: "a question of a document", owed: "grammar:ask:a2 grammar:scope:d2",
			write: `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ('@a2', 'CORE-1', '@alice', 'Which?', '@d2', 'q2')`},
		{name: "a question's block", owed: "grammar:scope:d1",
			write: `update asks set block_id = 'q2' where id = '@a1'`},
		{name: "a question's document", owed: "grammar:ask:a1 grammar:comment:c3 grammar:comment:c4 grammar:scope:d1 grammar:scope:d2", before: thread,
			write: `update asks set block_artifact_id = '@d2' where id = '@a1'`},
		{name: "a document's version", owed: "grammar:artifact:d1 grammar:scope:d1",
			write: `insert into artifact_versions (artifact_id, number, markdown) values ('@d1', 1, 'See CORE-2')`},
		{name: "a comment's other fields", before: `update comments set body = 'See CORE-2' where id = '@c1'`,
			write: `update comments set resolved = true where id = '@c1'`},
		{name: "an ask's other fields", write: `update asks set urgency = 'high' where id = '@a1'`},
	} {
		stored := map[*Store]string{}
		for _, database := range []*Store{earlier, current} {
			inQueueTx(t, database, test.before, func(tx pgx.Tx) {
				queueExec(t, tx, test.write)
				stored[database] = queueRows(t, tx)
			})
		}
		if grammar := storedQueueRows(stored[earlier], "grammar", "block"); !slices.Equal(grammar, storedQueueRows(test.owed, "grammar", "block")) {
			t.Errorf("%s: the release before stores %q, want %q in its grammar queues", test.name, stored[earlier], test.owed)
		}
		if before, after := storedQueueRows(stored[earlier], "forms", "grammar", "block"), storedQueueRows(stored[current], "forms"); !slices.Equal(after, before) {
			t.Errorf("%s: refs_forms_owed owes %v, want all that the release before owed in its queues, %v", test.name, after, before)
		}
	}
}

func TestTheFormsQueueTakesTheTextsThatWait(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, refsScopesOweBothQueues)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedQueueRows(t, database)
	setup := []string{
		`insert into comments (id, issue_key, author, body) values ('@c2', 'CORE-1', '@alice', 'A message before')`,
		`update refs_one_source_seed_cursor set done_at = now()`,
		`delete from refs_forms_owed`,
		`insert into refs_forms_owed (kind, id, enqueued_at) values ('comment', '@c1', '2026-01-01T00:00:00Z')`,
	}
	var want []string
	for i, queue := range queuesNoBuildDrains {
		kind, id := "comment", "b"+string(rune('0'+i))
		if queue == "refs_grammar_owed" {
			kind = "scope"
		}
		setup = append(setup, `delete from `+queue, `insert into `+queue+` (kind, id) values ('`+kind+`', '@`+id+`'), ('comment', '@c1')`)
		want = append(want, kind+":"+id)
	}
	setup = append(setup, `insert into refs_one_source_seed_owed (kind, id) values ('message', '@c2'), ('message', '@e9')`)
	for _, statement := range setup {
		execFixture(t, t.Context(), database, "fill the queues", queueSQL(statement))
	}
	want = append(want, "comment:c1", "comment:c2", "message:c2", "message:e9")
	slices.Sort(want)

	migrateThrough(t, database, refsFormsOwedTakesWaitingRows)

	var owed []string
	var kept, waiting int
	if err := database.Pool.QueryRow(t.Context(), `select
		array(select kind || ':' || right(id::text, 2) from refs_forms_owed order by 1),
		(select count(*) from refs_forms_owed where enqueued_at = '2026-01-01T00:00:00Z'),
		(select count(*) from refs_grammar_owed)`).Scan(&owed, &kept, &waiting); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(owed, want) || kept != 1 {
		t.Errorf("refs_forms_owed holds %v with %d of its own times, want %v and the time it held for the comment", owed, kept, want)
	}
	if waiting != 2 {
		t.Errorf("refs_grammar_owed holds %d rows after the copy, want the 2 that the release before still drains", waiting)
	}
}

func TestTheFormsQueueTakesEachTextOfAKindTheSeedDidNotFinish(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, refsScopesOweBothQueues)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedCoreWithADefaultAssignee(t, database)
	fixture := writeOwedTexts(t, database)
	for _, statement := range append([]string{
		`update refs_one_source_seed_cursor set done_at = now() where kind = 'comment'`,
		`delete from refs_forms_owed`,
	}, deleteEach(queuesNoBuildDrains)...) {
		execFixture(t, t.Context(), database, "leave the seed unfinished", statement)
	}

	migrateThrough(t, database, refsFormsOwedTakesWaitingRows)

	assertOwedIn(t, database, "refs_forms_owed",
		owedSource{"artifact", fixture.document}, owedSource{"ask", fixture.ask}, owedSource{"message", fixture.message},
		fixture.twin(), fixture.directTwin())
}

func TestTheFormsQueueTakesTheLastBatchOfASeedThatEndsDuringTheCopy(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, refsScopesOweBothQueues)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedCoreWithADefaultAssignee(t, database)
	fixture := writeOwedTexts(t, database)
	for _, statement := range append(deleteEach(queuesNoBuildDrains),
		`delete from refs_forms_owed`,
		`update refs_one_source_seed_cursor set done_at = now() where kind <> 'artifact'`,
		`create function end_the_seed() returns trigger language plpgsql as $$
		begin
			insert into refs_one_source_seed_owed (kind, id) select 'artifact', id from artifacts on conflict do nothing;
			update refs_one_source_seed_cursor set done_at = now() where kind = 'artifact';
			return null;
		end;
		$$`,
		`create trigger end_the_seed before insert on refs_forms_owed for each statement execute function end_the_seed()`,
	) {
		execFixture(t, t.Context(), database, "end the seed once the copy has read the queues", statement)
	}

	migrateThrough(t, database, refsFormsOwedTakesWaitingRows)

	assertOwedIn(t, database, "refs_forms_owed", owedSource{"artifact", fixture.document})
}

func deleteEach(tables []string) []string {
	statements := make([]string, len(tables))
	for i, table := range tables {
		statements[i] = "delete from " + table
	}
	return statements
}

func TestTheCopyWaitsForAScopeOwedByTheFunctionsBefore(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, refsScopesOweBothQueues-1)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedQueueRows(t, database)
	writer, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(t.Context()) }()
	queueExec(t, writer, `delete from refs_forms_owed`)
	queueExec(t, writer, `insert into artifact_versions (artifact_id, number, markdown) values ('@d2', 1, 'See CORE-2')`)

	migrated := make(chan error, 1)
	go func() { migrated <- database.MigrateThrough(t.Context(), refsFormsOwedTakesWaitingRows) }()
	testwait.UntilBeforeAnswer(t, "the copy to wait for refs_grammar_owed", "store.MigrateThrough", migrated, func() (bool, bool) {
		var waits bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_locks where not granted and relation = 'refs_grammar_owed'::regclass and mode = 'ShareLock')`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the copy to end", migrated); err != nil {
		t.Fatal(err)
	}
	var owed bool
	if err := database.Pool.QueryRow(t.Context(), queueSQL(`select exists (select from refs_forms_owed where kind = 'scope' and id = '@d2')`)).Scan(&owed); err != nil || !owed {
		t.Errorf("refs_forms_owed holds the scope of the version written before the copy: %t, %v", owed, err)
	}
}

func TestTheScopesLeaveTheFormsQueueAfterARollback(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, refsFormsOwedTakesWaitingRows)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedQueueRows(t, database)
	down := readMigrationText(t, "20270101050001_refs_scopes_owe_both_queues.down.sql")
	execFixture(t, t.Context(), database, "roll back", down)
	const write = `insert into artifact_versions (artifact_id, number, markdown) values ('@d1', 1, 'See CORE-2')`
	inQueueTx(t, database, "", func(tx pgx.Tx) {
		queueExec(t, tx, write)
		if stored := queueRows(t, tx); stored != "forms:artifact:d1 grammar:artifact:d1 grammar:scope:d1" {
			t.Errorf("after the rollback a version stores %q, want its scope in refs_grammar_owed alone", stored)
		}
	})
	execFixture(t, t.Context(), database, "write a version", queueSQL(write))

	migrateThrough(t, database, refsFormsOwedTakesWaitingRows)

	var owed bool
	if err := database.Pool.QueryRow(t.Context(), queueSQL(`select exists (select from refs_forms_owed where kind = 'scope' and id = '@d1')`)).Scan(&owed); err != nil || !owed {
		t.Errorf("the next deploy owes the scope that waits in refs_grammar_owed: %t, %v", owed, err)
	}
}
