package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// Every delete from refs_forms_owed relays what it removes into refs_one_source_owed, whoever
// sends it: the release before settles a source's row of the first queue as soon as it has indexed
// the text by its own rule, clears what the Decisions, store forms and result forms relays wrote in
// the statement after it, and knows nothing of the one source queue, so the row relayed there
// stays. Only a source that still exists is relayed, an issue message needs its issue, a delete
// that removes nothing relays nothing, and a row already owed keeps its enqueued_at.
func TestTheRefsFormsDeleteRelaysToTheOneSourceQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	facts.LoadHandWrittenRows(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	const queue = "refs_one_source_owed"
	comment := owedSource{"comment", fixture.comment}
	assertOwedIn(t, store, queue)

	write("delete nothing", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid and enqueued_at < '2000-01-01'`, fixture.comment)
	assertOwedIn(t, store, queue)

	// The settle the release before makes: the one row, by kind and id, in a statement of its own,
	// and the clear of the queues it knows the relays of in the statement after it.
	write("settle the comment as the release before does", `
		with grammar as (delete from refs_grammar_owed where kind = 'comment' and id = $1::uuid)
		delete from refs_forms_owed where kind = 'comment' and id = $1::uuid
	`, fixture.comment)
	write("clear the relayed queues the release before knows", `
		with seed as (delete from refs_decisions_forms_seed_owed where kind = 'comment' and id = $1::uuid),
		     decisions as (delete from refs_decisions_forms_owed where kind = 'comment' and id = $1::uuid),
		     stored as (delete from refs_store_forms_owed where kind = 'comment' and id = $1::uuid)
		delete from refs_result_forms_owed where kind = 'comment' and id = $1::uuid
	`, fixture.comment)
	for _, known := range []string{"refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed"} {
		assertOwedIn(t, store, known)
	}
	owed := assertOwedIn(t, store, queue, comment)

	// A row already owed keeps the enqueued_at it holds.
	write("owe the comment again", `insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)`, fixture.comment)
	write("settle it again", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, fixture.comment)
	if at := readOwedIn(t, store, queue)[comment]; !at.Equal(owed[comment]) {
		t.Fatalf("a second settle moved the relayed comment's enqueued_at to %v, want %v", at, owed[comment])
	}

	// A source that is gone and an issue message with no issue: none is relayed.
	write("drain the queue", `delete from refs_one_source_owed`)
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

	// One statement that deletes every source's row relays each once.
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

// The drain's reads of both queues, exactly as refs.ListOwedAfter runs them, go through each
// queue's own index in the order the index holds, as the forms queue's do
// (TestTheRefsFormsDrainReadsItsIndexInOrder).
func TestTheRefsOneSourceDrainsReadTheirIndexesInOrder(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	for _, queue := range []string{"refs_one_source_owed", "refs_one_source_seed_owed"} {
		requireOwedReadFollowsItsIndex(t, store, queue)
	}
}
