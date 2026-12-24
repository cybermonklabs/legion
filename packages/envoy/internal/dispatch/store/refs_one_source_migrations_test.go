package store

import (
	"context"
	"slices"
	"testing"
)

const beforeRefsOneSource = 20261224031500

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

	write("owe the comment again", `insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)`, fixture.comment)
	write("settle it again", `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, fixture.comment)
	if at := readOwedIn(t, store, queue)[comment]; !at.Equal(owed[comment]) {
		t.Fatalf("a second settle moved the relayed comment's enqueued_at to %v, want %v", at, owed[comment])
	}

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
}

func TestTheRefsOneSourceDrainsReadTheirIndexesInOrder(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	for _, queue := range []string{"refs_one_source_owed", "refs_one_source_seed_owed"} {
		requireOwedReadFollowsItsIndex(t, store, queue)
	}
}
