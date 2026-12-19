package store

import (
	"context"
	"testing"
)

// beforeRefsOneSource is the schema the seed's test stores its text at: the last migration before
// 20261219031705_refs_one_source_owed, which the queues, their relay and the seed follow.
const beforeRefsOneSource = 20261217112821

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

// The seed owes the bootstrap queue each text stored before the release whose edges the one source
// rule can change, with no edit and no command run: every ask a document block holds; every
// document whose latest version holds `:::` and an `answer=` or a `selected=`; and every comment,
// ask, issue message and document whose text holds a code marker - a backtick, `~~~`, four spaces
// in a row (indented code inside a block quote among them) or a tab, an ask's options and answer
// read as the JSON their columns hold. Each kind has a text the seed must pass over beside it: the
// fixture's own texts, which hold no marker, a direct message holding code, which no index reads,
// an image, and a document whose earlier version holds code where its latest does not, since the
// drain indexes the latest. The live queue, which only the relay writes, holds nothing the seed
// wrote.
func TestTheRefsOneSourceSeedOwesTheTextWhoseEdgesItsRuleCanChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeRefsOneSource)
	seedCoreWithADefaultAssignee(t, store)
	writeRefsGrammarFixture(t, store)
	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	document := func(slug string, versions ...string) string {
		t.Helper()
		id := insertReturningID(t, store, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}')
			returning id::text`, slug)
		for number, markdown := range versions {
			write("write version of "+slug, `insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`, id, number+1, markdown)
		}
		return id
	}
	answered := document("answered", "Plain.",
		":::ask{#q1 state=\"answered\" answer=\"Take CORE-1.\"}\nWhich way?\n:::\n")
	spanned := document("spanned", "Run `CORE-1` first.")
	quoted := document("quoted", "> Quoted.\n>\n>     CORE-1\n")
	document("fixed-since", "Run `CORE-1` first.", "Run CORE-1 first.")
	held := insertReturningID(t, store, `
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way for CORE-1?', 'q1', $1)
		returning id::text`, answered)
	codeQuestion := insertReturningID(t, store, `
		insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"session","id":"s1"}', 'Run `+"`CORE-1`"+`?')
		returning id::text`)
	codeOption := insertReturningID(t, store, `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which?', jsonb_build_array(jsonb_build_object('label', E'Go\n\n\tCORE-1')))
		returning id::text`)
	fenced := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', E'~~~\nCORE-1\n~~~\n')
		returning id::text`)
	tabbed := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', E'Prose.\n\n\tCORE-1\n')
		returning id::text`)
	spannedMessage := insertReturningID(t, store, `
		insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"session","id":"s1"}', 'See `+"`CORE-1`"+`.')
		returning id::text`)
	insertReturningID(t, store, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'See `+"`CORE-1`"+`.', 'session:s1')
		returning id::text`)

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	assertOwedIn(t, store, "refs_one_source_seed_owed",
		owedSource{"artifact", answered},
		owedSource{"artifact", spanned},
		owedSource{"artifact", quoted},
		owedSource{"ask", held},
		owedSource{"ask", codeQuestion},
		owedSource{"ask", codeOption},
		owedSource{"comment", fenced},
		owedSource{"comment", tabbed},
		owedSource{"message", spannedMessage})
	assertOwedIn(t, store, "refs_one_source_owed")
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
