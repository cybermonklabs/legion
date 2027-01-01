package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	beforeRefsForms      = 20261115182525
	lastRefsFormsTrigger = 20261117025904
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

type owedTextsFixture struct {
	document, image, ask, comment, message, direct string
}

func writeOwedTexts(t *testing.T, store *Store) owedTextsFixture {
	t.Helper()
	seedBlockIndexIssue(t, store)
	fixture := owedTextsFixture{}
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

func TestTheRefsFormsSeedOwesTextStoredBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeRefsForms)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeOwedTexts(t, store)

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	assertOwedIn(t, store, "refs_forms_owed",
		owedSource{"artifact", fixture.document},
		owedSource{"scope", fixture.document},
		owedSource{"ask", fixture.ask},
		owedSource{"comment", fixture.comment},
		owedSource{"message", fixture.message})
}

func TestTheRefsFormsSeedKeepsWhatATriggerAlreadyOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, lastRefsFormsTrigger)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeOwedTexts(t, store)
	owed := readOwedIn(t, store, "refs_forms_owed")
	enqueued, ok := owed[owedSource{"comment", fixture.comment}]
	if !ok {
		t.Fatalf("the triggers owed %v, want the comment among them", owed)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	after := assertOwedIn(t, store, "refs_forms_owed",
		owedSource{"artifact", fixture.document},
		owedSource{"scope", fixture.document},
		owedSource{"ask", fixture.ask},
		owedSource{"comment", fixture.comment},
		owedSource{"message", fixture.message})
	if at := after[owedSource{"comment", fixture.comment}]; !at.Equal(enqueued) {
		t.Fatalf("the seed moved the comment's enqueued_at to %v, want the trigger's %v", at, enqueued)
	}
}

func TestTheRefsFormsTriggersOweWhatAnyBuildWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	facts.LetRowsDiffer(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeOwedTexts(t, store)
	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	drain := func() { t.Helper(); write("drain the queue", `delete from refs_forms_owed`) }

	const queue = "refs_forms_owed"
	document := owedSource{"artifact", fixture.document}
	scope := owedSource{"scope", fixture.document}
	comment := owedSource{"comment", fixture.comment}
	ask := owedSource{"ask", fixture.ask}
	message := owedSource{"message", fixture.message}
	assertOwedIn(t, store, queue, document, scope, comment, ask, message)

	drain()
	write("resolve the comment", `update comments set resolved = true where id = $1`, fixture.comment)
	write("raise the ask's urgency", `update asks set urgency = 'high' where id = $1`, fixture.ask)
	assertOwedIn(t, store, queue)
	write("edit the comment", `update comments set body = body || ' See dispatch://CORE-1/plan.' where id = $1`, fixture.comment)
	write("edit the message", `update messages set body = body || ' See dispatch://CORE-1/plan.' where id = $1`, fixture.message)
	write("edit the direct message", `update messages set body = body || ' See dispatch://CORE-1/plan.' where id = $1`, fixture.direct)
	write("edit the ask's question", `update asks set question = question || ' See dispatch://CORE-1/plan.' where id = $1`, fixture.ask)
	assertOwedIn(t, store, queue, comment, message, ask)

	past := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	write("age the owed comment", `update refs_forms_owed set enqueued_at = $2 where kind = 'comment' and id = $1`, fixture.comment, past)
	write("edit the comment again", `update comments set body = body || ' Again.' where id = $1`, fixture.comment)
	if at := readOwedIn(t, store, queue)[comment]; !at.After(past) {
		t.Fatalf("an edited owed comment kept enqueued_at %v, want it moved past %v", at, past)
	}

	drain()
	write("edit the ask's options alone", `update asks set options = '[{"label":"dispatch://CORE-1/plan"}]' where id = $1`, fixture.ask)
	assertOwedIn(t, store, queue, ask)
	drain()
	write("answer the ask", `
		update asks set state = 'answered', answer = '{"user":"bob","selected":["dispatch://CORE-1/plan"],"at":"2026-01-01T00:00:00Z"}'
		where id = $1`, fixture.ask)
	assertOwedIn(t, store, queue, ask)
	drain()
	write("write the options and the answer back as they stand", `update asks set options = options, answer = answer where id = $1`, fixture.ask)
	assertOwedIn(t, store, queue)

	notes := insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`)
	for _, item := range []struct {
		table string
		id    string
		owed  owedSource
	}{{"comments", fixture.comment, comment}, {"asks", fixture.ask, ask}} {
		drain()
		write("anchor the "+item.owed.kind, `update `+item.table+`
			set anchor = jsonb_build_object('artifact_id', $2::text, 'quote', 'Blocked')
			where id = $1`, item.id, fixture.document)
		assertOwedIn(t, store, queue, item.owed)

		drain()
		write("move the "+item.owed.kind+"'s quote", `update `+item.table+`
			set anchor = jsonb_set(jsonb_set(anchor, '{quote}', to_jsonb('Moved'::text)), '{orphaned}', to_jsonb(true))
			where id = $1`, item.id)
		write("record the "+item.owed.kind+"'s anchor block", `update `+item.table+`
			set anchor = jsonb_set(anchor, '{block_id}', to_jsonb('b2'::text), true)
			where id = $1`, item.id)
		assertOwedIn(t, store, queue)

		write("move the "+item.owed.kind+"'s anchor to another document", `update `+item.table+`
			set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text))
			where id = $1`, item.id, notes)
		assertOwedIn(t, store, queue, item.owed)
	}

	drain()
	write("rewrite the comment's body as it stands", `update comments set body = body where id = $1`, fixture.comment)
	assertOwedIn(t, store, queue)
	reply := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'A reply.')
		returning id::text`)
	drain()
	write("make the comment a reply", `update comments set reply_to = $2 where id = $1`, fixture.comment, reply)
	assertOwedIn(t, store, queue, comment)

	drain()
	write("write version 2", `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, 'See https://dispatch.example/issues/CORE-1/plan.')
	`, fixture.document)
	write("write the image's second version", `
		insert into artifact_versions (artifact_id, number, content, mime) values ($1, 2, '\x89504e47', 'image/png')
	`, fixture.image)
	assertOwedIn(t, store, queue, document, scope)

	drain()
	write("put the ask in a block", `update asks set block_id = 'q1', block_artifact_id = $2 where id = $1`, fixture.ask, fixture.document)
	assertOwedIn(t, store, queue, ask, scope)
	drain()
	write("rename the question block", `update asks set block_id = 'q2' where id = $1`, fixture.ask)
	assertOwedIn(t, store, queue, scope)

	assertOwedIn(t, store, "refs_grammar_owed", scope)
	assertOwedIn(t, store, "block_grammar_owed")
}

func TestTheRefsFormsDeleteTriggerOwesEverySourceADeleteTouches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	facts.LoadHandWrittenRows(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeOwedTexts(t, store)
	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	const queue = "refs_forms_owed"
	upper := strings.ToUpper(fixture.message)
	write("write edges", `
		insert into refs (from_kind, from_id, to_kind, to_id) values
			('comment', $1, 'issue', 'CORE-1'), ('comment', $1, 'issue', 'CORE-2'),
			('artifact', $2, 'issue', 'CORE-1'),
			('ask', $3, 'issue', 'CORE-1'),
			('comment', 'not-a-uuid', 'issue', 'CORE-1'),
			('message', $4, 'issue', 'CORE-1'),
			('project', $1, 'issue', 'CORE-1')
	`, fixture.comment, fixture.document, fixture.ask, upper)
	write("drain the queue", `delete from refs_forms_owed`)

	write("delete nothing", `delete from refs where from_kind = 'comment' and from_id = $1 and to_id = 'CORE-9'`, fixture.comment)
	assertOwedIn(t, store, queue)

	write("delete as an older build re-indexes", `
		delete from refs where (from_kind = 'comment' and from_id = $1) or (from_kind = 'artifact' and from_id = $2)
	`, fixture.comment, fixture.document)
	owed := assertOwedIn(t, store, queue, owedSource{"comment", fixture.comment}, owedSource{"artifact", fixture.document})

	write("write the comment's edge again", `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'CORE-1')`, fixture.comment)
	write("delete it again", `delete from refs where from_kind = 'comment' and from_id = $1`, fixture.comment)
	if at := readOwedIn(t, store, queue)[owedSource{"comment", fixture.comment}]; !at.Equal(owed[owedSource{"comment", fixture.comment}]) {
		t.Fatalf("a second delete moved the owed comment's enqueued_at to %v, want %v", at, owed[owedSource{"comment", fixture.comment}])
	}

	write("drain the queue", `delete from refs_forms_owed`)
	write("delete the edges of no source", `
		delete from refs where from_id in ('not-a-uuid', $1) or from_kind = 'project'
	`, upper)
	assertOwedIn(t, store, queue)
	var left int
	if err := store.Pool.QueryRow(ctx, `select count(*) from refs where from_kind <> 'ask'`).Scan(&left); err != nil {
		t.Fatalf("count the edges left: %v", err)
	}
	if left != 0 {
		t.Fatalf("%d edges of no source survived their delete, want none", left)
	}

	write("delete the ask's edge", `delete from refs where from_kind = 'ask'`)
	assertOwedIn(t, store, queue, owedSource{"ask", fixture.ask})
}

func TestTheRefsFormsDrainReadsItsIndexInOrder(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	const index = "refs_forms_owed_enqueued"
	setup := []string{
		`insert into refs_forms_owed (kind, id, enqueued_at)
			select 'comment', gen_random_uuid(), '2026-02-01T00:00:00Z'::timestamptz + n * interval '1 second' from generate_series(1, 5000) n`,
		`analyze refs_forms_owed`,
	}
	read := `select o.kind, o.id::text, o.enqueued_at from refs_forms_owed o where o.rule <= 1 order by o.enqueued_at, o.kind, o.id limit 200`
	plan := explainWithoutSeqScan(t, store, read, setup...)
	if !strings.Contains(plan, index) || strings.Contains(plan, "Sort") {
		t.Errorf("the owed read's plan does not read %s in order:\n%s", index, plan)
	}
	past := `select o.kind, o.id::text, o.enqueued_at from refs_forms_owed o
		where o.rule <= 1 and (o.enqueued_at, o.kind, o.id) > ('2026-01-01T00:00:00Z'::timestamptz, 'comment', '00000000-0000-4000-8000-000000000000'::uuid)
		order by o.enqueued_at, o.kind, o.id limit 200`
	plan = explainWithoutSeqScan(t, store, past, setup...)
	if !strings.Contains(plan, index) || strings.Contains(plan, "Sort") ||
		!strings.Contains(plan, "Index Cond: (ROW(enqueued_at, kind, id)") || !strings.Contains(plan, "Filter: (rule <= 1)") {
		t.Errorf("the read past a cursor does not start at the cursor in %s:\n%s", index, plan)
	}
}
