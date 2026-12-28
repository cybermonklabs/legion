package store

import (
	"context"
	"slices"
	"testing"
)

// This schema has the serving release's tables but none of the one-source repair queues.
const beforeRefsOneSource = 20261224031500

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
	assertOwedIn(t, store, queue)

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
		owedSource{"message", fixture.message})
}

// The migrations owe nothing at migrate time: on a database holding text the one source rule can
// change, a comment writing a key in a code span and an ask a document block holds, migrating
// leaves the bootstrap queue and the live queue empty, and creates the seed's cursor at the start
// of every kind, in the order the forms duty seeds them (refs.SeedOneSourceBatch): ask, comment,
// message, artifact, each with no key read and not finished. The duty seeds in batches of its own
// (INFRA-4847's ruling on #10408); a scan of the source tables here would hold the deploy's
// migrate step for a time that grows with the data.
func TestTheRefsOneSourceMigrationsOweNothingAndStartTheSeedsCursor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeRefsOneSource)
	seedCoreWithADefaultAssignee(t, store)
	writeRefsGrammarFixture(t, store)
	insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Run `+"`CORE-1`"+` first.')
		returning id::text`)
	document := insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'answered', 'answered.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`)
	insertReturningID(t, store, `
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way for CORE-1?', 'q1', $1)
		returning id::text`, document)
	insertReturningID(t, store, `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?', jsonb_build_array(jsonb_build_object('label', $1::text)))
		returning id::text`, `[^a\"b]: ~~~ CORE-1`)

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	assertOwedIn(t, store, "refs_one_source_seed_owed")
	assertOwedIn(t, store, "refs_one_source_owed")
	rows, err := store.Pool.Query(ctx, `
		select kind || ' ' || position || ' ' || coalesce(after_id::text, 'start') || ' ' || coalesce(done_at::text, 'open')
		from refs_one_source_seed_cursor order by position`)
	if err != nil {
		t.Fatalf("read the seed's cursor: %v", err)
	}
	defer rows.Close()
	var cursor []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan the seed's cursor: %v", err)
		}
		cursor = append(cursor, row)
	}
	want := []string{"ask 1 start open", "comment 2 start open", "message 3 start open", "artifact 4 start open"}
	if !slices.Equal(cursor, want) {
		t.Fatalf("the seed's cursor is %v, want %v", cursor, want)
	}
	var catchUpRow string
	if err := store.Pool.QueryRow(ctx, `
		select singleton::text || ' ' || coalesce(after_id::text, 'start') || ' ' || coalesce(done_at::text, 'open')
		from refs_one_source_ask_catchup_cursor`).Scan(&catchUpRow); err != nil {
		t.Fatalf("read the ask catch-up cursor: %v", err)
	}
	if catchUpRow != "true start open" {
		t.Fatalf("the ask catch-up cursor is %q, want %q", catchUpRow, "true start open")
	}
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

func TestTheAskCatchUpMigrationLeavesCompletedSeedCursorUntouched(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 20261225111033)
	seedCoreWithADefaultAssignee(t, store)
	seedBlockIndexIssue(t, store)
	insertReturningID(t, store, `
		insert into asks (issue_key, author, question, answer, state)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which?',
		        jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'text', $1::text, 'at', '2026-12-26T00:00:00Z'),
		        'answered')
		returning id::text`, `[^a""b]: ~~~ CORE-1`)
	if _, err := store.Pool.Exec(ctx, `
		update refs_one_source_seed_cursor
		   set after_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff', done_at = '2026-12-25T00:00:00Z'`); err != nil {
		t.Fatalf("mark seed cursor done before catch-up migration: %v", err)
	}
	var before string
	if err := store.Pool.QueryRow(ctx, `
		select jsonb_agg(to_jsonb(c) order by position)::text from refs_one_source_seed_cursor c`).Scan(&before); err != nil {
		t.Fatalf("read seed cursor before migration: %v", err)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate catch-up cursor: %v", err)
	}

	var after string
	if err := store.Pool.QueryRow(ctx, `
		select jsonb_agg(to_jsonb(c) order by position)::text from refs_one_source_seed_cursor c`).Scan(&after); err != nil {
		t.Fatalf("read seed cursor after migration: %v", err)
	}
	if after != before {
		t.Fatalf("catch-up migration altered refs_one_source_seed_cursor from %s to %s", before, after)
	}
	assertOwedIn(t, store, "refs_one_source_seed_owed")
	assertOwedIn(t, store, "refs_one_source_owed")
	var catchUpRow string
	if err := store.Pool.QueryRow(ctx, `
		select singleton::text || ' ' || coalesce(after_id::text, 'start') || ' ' || coalesce(done_at::text, 'open')
		from refs_one_source_ask_catchup_cursor`).Scan(&catchUpRow); err != nil {
		t.Fatalf("read ask catch-up cursor: %v", err)
	}
	if catchUpRow != "true start open" {
		t.Fatalf("the ask catch-up cursor is %q, want %q", catchUpRow, "true start open")
	}
}
