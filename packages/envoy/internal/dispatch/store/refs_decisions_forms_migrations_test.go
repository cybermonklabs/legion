package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestTheRefsFormsDeleteRelaysToTheDecisionsQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	facts.LoadHandWrittenRows(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	const queue = "refs_decisions_forms_owed"
	comment := owedSource{"comment", fixture.comment}
	assertOwedIn(t, store, queue)

	write("delete nothing", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid and enqueued_at < '2000-01-01'`, fixture.comment)
	assertOwedIn(t, store, queue)

	write("settle the comment as an older build does", `
		with grammar as (delete from refs_grammar_owed where kind = 'comment' and id = $1::uuid)
		delete from refs_forms_owed where kind = 'comment' and id = $1::uuid
	`, fixture.comment)
	owed := assertOwedIn(t, store, queue, comment)

	write("owe the comment again", `insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)`, fixture.comment)
	write("settle it again", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, fixture.comment)
	if at := readOwedIn(t, store, queue)[comment]; !at.Equal(owed[comment]) {
		t.Fatalf("a second settle moved the relayed comment's enqueued_at to %v, want %v", at, owed[comment])
	}

	write("drain the queue", `delete from refs_decisions_forms_owed`)
	var gone string
	if err := store.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&gone); err != nil {
		t.Fatalf("draw a uuid: %v", err)
	}
	write("owe the gone sources and the direct message", `
		insert into refs_forms_owed (kind, id) values
			('artifact', $1::uuid), ('ask', $1::uuid), ('comment', $1::uuid), ('message', $1::uuid), ('message', $2::uuid)
	`, gone, fixture.direct)
	write("settle them", `delete from refs_forms_owed where id in ($1::uuid, $2::uuid)`, gone, fixture.direct)
	assertOwedIn(t, store, queue, fixture.directTwin())

	write("owe every source", `
		insert into refs_forms_owed (kind, id) values
			('artifact', $1::uuid), ('ask', $2::uuid), ('comment', $3::uuid), ('message', $4::uuid)
		on conflict (kind, id) do nothing
	`, fixture.document, fixture.ask, fixture.comment, fixture.message)
	write("settle every row", `delete from refs_forms_owed`)
	assertOwedIn(t, store, queue,
		owedSource{"artifact", fixture.document},
		owedSource{"ask", fixture.ask},
		owedSource{"comment", fixture.comment},
		owedSource{"message", fixture.message},
		fixture.twin(),
		fixture.directTwin())
}

func TestAClearOfTheRelayedRowBesideItsDeleteLeavesTheRowOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	facts.LoadHandWrittenRows(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	comment := owedSource{"comment", fixture.comment}
	const queue = "refs_decisions_forms_owed"
	write := func(what, query string) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, fixture.comment); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	write("settle the comment's row", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`)
	assertOwedIn(t, store, queue, comment)
	write("owe the comment again", `insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)`)

	write("settle it with the clear beside the delete", `
		with cleared as (delete from refs_decisions_forms_owed where kind = 'comment' and id = $1::uuid)
		delete from refs_forms_owed where kind = 'comment' and id = $1::uuid
	`)
	assertOwedIn(t, store, queue, comment)

	write("owe the comment again", `insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)`)
	write("settle it", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`)
	write("clear the row in a statement of its own", `delete from refs_decisions_forms_owed where kind = 'comment' and id = $1::uuid`)
	assertOwedIn(t, store, queue)
}

func TestTheRefsDecisionsFormsDrainReadsItsIndexesInOrder(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	for _, queue := range []string{"refs_decisions_forms_owed", "refs_decisions_forms_seed_owed"} {
		requireOwedReadFollowsItsIndex(t, store, queue)
	}
}
