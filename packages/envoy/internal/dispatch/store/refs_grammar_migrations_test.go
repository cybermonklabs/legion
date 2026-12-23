package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	beforeRefsGrammar      = 20261101183525
	lastRefsGrammarTrigger = 20261103205041
)

type owedSource struct{ kind, id string }

func readOwedIn(t *testing.T, store *Store, queue string) map[owedSource]time.Time {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select kind, id::text, enqueued_at from `+queue)
	if err != nil {
		t.Fatalf("read %s: %v", queue, err)
	}
	defer rows.Close()
	owed := map[owedSource]time.Time{}
	for rows.Next() {
		var source owedSource
		var at time.Time
		if err := rows.Scan(&source.kind, &source.id, &at); err != nil {
			t.Fatalf("scan %s: %v", queue, err)
		}
		owed[source] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s: %v", queue, err)
	}
	return owed
}

func assertOwedIn(t *testing.T, store *Store, queue string, want ...owedSource) map[owedSource]time.Time {
	t.Helper()
	owed := readOwedIn(t, store, queue)
	got := map[owedSource]bool{}
	for source := range owed {
		got[source] = true
	}
	wanted := map[owedSource]bool{}
	for _, source := range want {
		wanted[source] = true
	}
	if !reflect.DeepEqual(got, wanted) {
		t.Fatalf("%s holds %v, want %v", queue, got, wanted)
	}
	return owed
}

type refsGrammarFixture struct {
	document, image, ask, comment, message, direct string
}

func writeRefsGrammarFixture(t *testing.T, store *Store) refsGrammarFixture {
	t.Helper()
	seedBlockIndexIssue(t, store)
	fixture := refsGrammarFixture{}
	fixture.document = insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`)
	if _, err := store.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, 'Blocked on CORE-1.')
	`, fixture.document); err != nil {
		t.Fatalf("write version 1: %v", err)
	}
	fixture.image = insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'photo-png', 'photo.png', 'image', '{"kind":"user","id":"alice"}')
		returning id::text`)
	if _, err := store.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, content, mime) values ($1, 1, '\x89504e47', 'image/png')
	`, fixture.image); err != nil {
		t.Fatalf("write the image's version: %v", err)
	}
	fixture.ask = insertReturningID(t, store, `
		insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"session","id":"s1"}', 'After CORE-1?')
		returning id::text`)
	fixture.comment = insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Blocked on CORE-1.')
		returning id::text`)
	fixture.message = insertReturningID(t, store, `
		insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"session","id":"s1"}', 'See #q1.')
		returning id::text`)
	fixture.direct = insertReturningID(t, store, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'CORE-1?', 'session:s1')
		returning id::text`)
	return fixture
}

// Text stored before this release was indexed without the whole grammar - the bare issue keys, the
// `#id`s and the short ids it resolves - so the seed owes a re-index to every comment, every ask,
// every issue message and every document with a markdown version, and to each such document's
// scope, with no edit and no command run. An image's version and a direct message, which no
// mention is indexed from, are owed nothing.
func TestTheRefsGrammarSeedOwesTextStoredBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeRefsGrammar)
	fixture := writeRefsGrammarFixture(t, store)

	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	assertOwedIn(t, store, "refs_grammar_owed",
		owedSource{"artifact", fixture.document},
		owedSource{"scope", fixture.document},
		owedSource{"ask", fixture.ask},
		owedSource{"comment", fixture.comment},
		owedSource{"message", fixture.message})
}

// The triggers are live before the seed runs, so a write that lands between them is owed by its
// trigger and keeps the enqueued_at that write gave it: the seed adds the rows it finds missing
// and rewrites none.
func TestTheRefsGrammarSeedKeepsWhatATriggerAlreadyOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, lastRefsGrammarTrigger)
	fixture := writeRefsGrammarFixture(t, store)
	owed := readOwedIn(t, store, "refs_grammar_owed")
	enqueued, ok := owed[owedSource{"comment", fixture.comment}]
	if !ok {
		t.Fatalf("the triggers owed %v, want the comment among them", owed)
	}

	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	after := assertOwedIn(t, store, "refs_grammar_owed",
		owedSource{"artifact", fixture.document},
		owedSource{"scope", fixture.document},
		owedSource{"ask", fixture.ask},
		owedSource{"comment", fixture.comment},
		owedSource{"message", fixture.message})
	if at := after[owedSource{"comment", fixture.comment}]; !at.Equal(enqueued) {
		t.Fatalf("the seed moved the comment's enqueued_at to %v, want the trigger's %v", at, enqueued)
	}
}

// What a build that predates the whole grammar writes during the roll is owed a re-index by the
// triggers, whatever its text says: no SQL predicate finds a bare issue key, a `#id` or a short
// id. A comment, an ask and an issue message are owed on insert and on an edit of the text or of
// the columns that say which document a `#id` in it resolves against; a document version owes its
// document and its scope; an ask that gains a question block owes that document's scope; and an
// image's version, a direct message, an update of a column the index does not read and a write
// that leaves every column it does read as it found it - an anchor refresh - owe nothing.
func TestTheRefsGrammarTriggersOweWhatAnyBuildWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)

	const queue = "refs_grammar_owed"
	document := owedSource{"artifact", fixture.document}
	scope := owedSource{"scope", fixture.document}
	comment := owedSource{"comment", fixture.comment}
	ask := owedSource{"ask", fixture.ask}
	message := owedSource{"message", fixture.message}
	owed := assertOwedIn(t, store, queue, document, scope, comment, ask, message)

	if _, err := store.Pool.Exec(ctx, `delete from refs_grammar_owed`); err != nil {
		t.Fatalf("drain the queue: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `update comments set resolved = true where id = $1`, fixture.comment); err != nil {
		t.Fatalf("resolve the comment: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `update asks set urgency = 'high' where id = $1`, fixture.ask); err != nil {
		t.Fatalf("raise the ask's urgency: %v", err)
	}
	assertOwedIn(t, store, queue)
	if _, err := store.Pool.Exec(ctx, `update comments set body = body || ' And CORE-1.' where id = $1`, fixture.comment); err != nil {
		t.Fatalf("edit the comment: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `update messages set body = body || ' And #q1.' where id = $1`, fixture.message); err != nil {
		t.Fatalf("edit the message: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `update messages set body = body || ' And #q1.' where id = $1`, fixture.direct); err != nil {
		t.Fatalf("edit the direct message: %v", err)
	}
	assertOwedIn(t, store, queue, comment, message)

	past := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.Pool.Exec(ctx, `update refs_grammar_owed set enqueued_at = $2 where kind = 'comment' and id = $1`, fixture.comment, past); err != nil {
		t.Fatalf("age the owed comment: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `update comments set body = body || ' Again.' where id = $1`, fixture.comment); err != nil {
		t.Fatalf("edit the comment again: %v", err)
	}
	if at := readOwedIn(t, store, queue)[comment]; !at.After(past) {
		t.Fatalf("an edited owed comment kept enqueued_at %v, want it moved past %v", at, past)
	}

	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	notes := insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`)
	for _, item := range []struct {
		table string
		id    string
		owed  owedSource
	}{{"comments", fixture.comment, comment}, {"asks", fixture.ask, ask}} {
		write("drain the queue", `delete from refs_grammar_owed`)
		write("anchor the "+item.owed.kind, `update `+item.table+`
			set anchor = jsonb_build_object('artifact_id', $2::text, 'quote', 'Blocked')
			where id = $1`, item.id, fixture.document)
		assertOwedIn(t, store, queue, item.owed)

		write("drain the queue", `delete from refs_grammar_owed`)
		write("move the "+item.owed.kind+"'s quote", `update `+item.table+`
			set anchor = jsonb_set(jsonb_set(anchor, '{quote}', to_jsonb('Moved'::text)), '{orphaned}', to_jsonb(true))
			where id = $1`, item.id)
		write("record the "+item.owed.kind+"'s anchor block", `update `+item.table+`
			set anchor = jsonb_set(anchor, '{block_id}', to_jsonb('b2'::text), true)
			where id = $1`, item.id)
		assertOwedIn(t, store, queue)

		write("anchor the "+item.owed.kind+" to another document", `update `+item.table+`
			set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text))
			where id = $1`, item.id, notes)
		assertOwedIn(t, store, queue, item.owed)
	}
	write("drain the queue", `delete from refs_grammar_owed`)
	write("edit the ask's question", `update asks set question = question || ' And CORE-1.' where id = $1`, fixture.ask)
	assertOwedIn(t, store, queue, ask)

	write("drain the queue", `delete from refs_grammar_owed`)
	write("rewrite the comment's body as it stands", `update comments set body = body where id = $1`, fixture.comment)
	assertOwedIn(t, store, queue)
	reply := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'A reply.')
		returning id::text`)
	write("drain the queue", `delete from refs_grammar_owed`)
	write("make the comment a reply", `update comments set reply_to = $2 where id = $1`, fixture.comment, reply)
	assertOwedIn(t, store, queue, comment)

	if _, err := store.Pool.Exec(ctx, `delete from refs_grammar_owed`); err != nil {
		t.Fatalf("drain the queue: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, 'Blocked on CORE-1, see #q1.')
	`, fixture.document); err != nil {
		t.Fatalf("write version 2: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime) values ($1, 2, '\x89504e47', 'image/png')
	`, fixture.image); err != nil {
		t.Fatalf("write the image's second version: %v", err)
	}
	assertOwedIn(t, store, queue, document, scope)

	if _, err := store.Pool.Exec(ctx, `delete from refs_grammar_owed`); err != nil {
		t.Fatalf("drain the queue: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		update asks set block_id = 'q1', block_artifact_id = $2 where id = $1
	`, fixture.ask, fixture.document); err != nil {
		t.Fatalf("settle the question block: %v", err)
	}
	assertOwedIn(t, store, queue, ask, scope)

	const read = `select o.kind, o.id::text, o.enqueued_at from refs_grammar_owed o order by o.enqueued_at, o.kind, o.id limit 200`
	plan := explainWithoutSeqScan(t, store, read)
	if !strings.Contains(plan, "refs_grammar_owed_enqueued") || strings.Contains(plan, "Sort") {
		t.Errorf("the owed read's plan does not read refs_grammar_owed_enqueued in order:\n%s", plan)
	}
	if len(owed) != 5 {
		t.Fatalf("the fixture owed %v, want one row per source and one scope", owed)
	}
}
