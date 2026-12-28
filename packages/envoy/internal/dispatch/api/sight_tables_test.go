package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
)

// hiddenTableWords are the words of HIDDEN's rows, one for each kind, that stand nowhere else. Each ends in x, which keeps it
// whole as a search word. The answer is written by SEEN's agent, and quotes HIDDEN's agent. The reason retracts a result that a
// hidden issue has for a check of SEEN. The note is Dispatch's own, on SEEN's issue, of an event of a hidden child.
var hiddenTableWords = struct{ document, question, comment, message, answer, run, reason, note string }{
	"quokkadox", "numbatrix", "wombatomix", "bilbyrox", "potoromix", "dunnartex", "echidnix", "kowarix",
}

// seedHiddenTableWords writes a row of each kind that can hold words of HIDDEN, and lets the server's own work copy them.
func seedHiddenTableWords(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	words := hiddenTableWords
	uploadDocument(t, tour.handler, "/api/v1/issues/"+f.hidden.issue, "kept-words.md", "# Kept\n\nThe document says "+words.document+".\n")
	createReferenceAPIAsk(t, tour.handler, f.hidden.issue, "Which way does "+words.question+" go?")
	comment := createReferenceAPIComment(t, tour.handler, f.hidden.issue, "The comment says "+words.comment+".").ID
	requireTaken(t, "edit HIDDEN's comment", dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/comments/"+comment,
		map[string]any{"body": "The comment still says " + words.comment + "."}, "alice"), http.StatusOK)

	seedExec(t, tour.database, "place SEEN's agent", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ($1, $2, true, array[$2::text]) on conflict (id) do update set project_key = excluded.project_key,
			placed_by_broker = excluded.placed_by_broker, target_project_keys = excluded.target_project_keys`, tourRecipient, sightSeen)
	asked, answered, note, request, run := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	seedExec(t, tour.database, "let HIDDEN's agent write to SEEN's", `insert into messages (id, author, body, target)
		values ($1::uuid, jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text), 'The agent says ' || $5::text || '.', 'session:' || $4::text)`,
		asked, f.hiddenSession, sightHidden, tourRecipient, words.message)
	seedExec(t, tour.database, "let SEEN's agent quote it", `insert into messages (id, author, body, target, in_reply_to, replies_to_quote)
		select $1::uuid, jsonb_build_object('kind', 'session', 'id', $3::text, 'project', $4::text), 'The answer says ' || $6::text || '.', 'session:' || $5::text, id, body
		from messages where id = $2::uuid`, answered, asked, tourRecipient, sightSeen, f.hiddenSession, words.answer)
	seedExec(t, tour.database, "edit both messages", `update messages set body = body || ' It stands.' where id in ($1::uuid, $2::uuid)`, asked, answered)
	seedExec(t, tour.database, "tell of the answer", `insert into events (seq, type, actor, payload, notify)
		select 1, 'message.created', author, jsonb_build_object('id', id, 'body', body, 'target', target), false from messages where id = $1::uuid`, answered)
	seedExec(t, tour.database, "ask about a word of the answer", `insert into word_questions (source, text_key, event_id, person, written_at, day, words, state, verdict)
		select 'event', 'event:' || id, id, 'alice', now(), current_date, array[$2::text], 'done', 'asks_word_meaning'
		from events where type = 'message.created' and payload->>'id' = $1`, answered, words.answer)
	for _, row := range []struct {
		what, statement string
		args            []any
	}{
		{"ask the command bar in HIDDEN", `insert into going_requests (id, author, project, words, ends_at)
			values ($1::uuid, '{"kind": "user", "id": "alice"}', $2, 'What does ' || $3::text || ' mean?', now() + interval '1 hour')`, []any{request, sightHidden, words.run}},
		{"name its source", `insert into going_request_sources (request_id, kind, item_id) values ($1::uuid, 'issue', $2)`, []any{request, f.hidden.issue}},
		{"tell its answer", `insert into going_events (request_id, sequence, name, data) values ($1::uuid, 1, 'text', jsonb_build_object('text', $2::text))`,
			[]any{request, words.run}},
		{"send SEEN's comment through it", `insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`, []any{request, f.seen.comment}},
		{"run in HIDDEN", `insert into going_runs (id, author_login, words, context, issues, state, finished_at)
			values ($1::uuid, 'alice', 'Do ' || $3::text, jsonb_build_object('issue', $2::text), array[$2::text], 'done', now())`, []any{run, f.hidden.issue, words.run}},
		{"answer it again without a quote", `insert into messages (id, author, body, target, in_reply_to)
			select gen_random_uuid(), jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text), 'Understood.', 'session:' || $4::text, id
			from messages where id = $1::uuid`, []any{asked, tourRecipient, sightSeen, f.hiddenSession}},
		{"tell of that answer with a preview", `insert into events (seq, type, actor, payload, notify)
			select 1, 'message.created', author, jsonb_build_object('id', id, 'body', body, 'target', target, 'in_reply_to', in_reply_to, 'reply_body', 'The agent says ' || $1::text), false
			from messages where body = 'Understood.'`, []any{words.message}},
		{"keep a hidden child's event that no session took", `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, item_ref, window_opened_at)
			select max(id), 'night-watch', $1, 'child.added', 1, 'expired', 'dispatch://' || $2::text, now() from events where issue_key = $1 and type = 'child.added'`,
			[]any{f.seen.issue, f.hiddenChild}},
		{"note that it was not delivered", `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
			select $1::uuid, issue_key, '{"kind": "system", "id": "dispatch-outbox"}', 'Dispatch did not deliver 1 event ' || $4::text || ': child.added, dispatch://' || $3::text, role, array[event_id]
			from outbox_role_undelivered_notes where issue_key = $2 and role = 'night-watch'`, []any{note, f.seen.issue, f.hiddenChild, words.note}},
		{"say where the note stands", `update outbox_role_undelivered_notes set posted_at = now(), message_id = $1::uuid where issue_key = $2 and role = 'night-watch'`,
			[]any{note, f.seen.issue}},
		{"tell of the note", `insert into events (issue_key, seq, type, actor, payload, notify)
			select issue_key, 100000, 'message.created', author, jsonb_build_object('id', id, 'issue_key', issue_key, 'body', body), false from messages where id = $1::uuid`, []any{note}},
		{"plan in HIDDEN", `insert into going_plans (run_id, plan, step, state, summary, version, proposal)
			values ($1::uuid, 1, 1, 'waiting', 'Do ' || $2::text, 'v', jsonb_build_object('summary', $2::text))`, []any{run, words.run}},
		{"plan a change of HIDDEN's issue", `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
			values ($1::uuid, 1, 0, json_build_object('arguments', json_build_object('key', $2::text)), '{}', 'waiting', json_build_object('item', $2::text))`,
			[]any{run, f.hidden.issue}},
		{"land it", `insert into going_plan_landings (run_id, plan, row, step, call, answer) values ($1::uuid, 1, 0, 1, 1, jsonb_build_object('key', $2::text))`,
			[]any{run, f.hidden.issue}},
		{"keep the state of SEEN's check at a hidden issue, and of HIDDEN's check at SEEN's", `
			insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
			values ($1, 'acme/both', repeat('a', 40), 'k1', $2::uuid, 1, 'yes', 1), ($3, 'acme/both', repeat('b', 40), 'k1', $4::uuid, 1, 'no', 1)`,
			[]any{f.hiddenChild, f.seen.document, f.seen.issue, f.hidden.document}},
		{"keep both sets of states", `insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, event_seq)
			values ($1, 'acme/both', repeat('a', 40), $2::uuid, 1), ($3, 'acme/both', repeat('b', 40), $4::uuid, 1)`,
			[]any{f.hiddenChild, f.seen.document, f.seen.issue, f.hidden.document}},
		{"count SEEN's issue under HIDDEN's root", `insert into issue_facts (project_key, issue_key, root_key) values ($1, $2, $3) on conflict do nothing`,
			[]any{sightSeen, f.seen.issue, f.hidden.issue}},
		{"file SEEN's issue from HIDDEN's", `insert into issue_filings (issue_key, project_key, filed_at, filer_role, filer_issue, class, root_key)
			values ($1, $2, now(), 'architect', $3, 'in_tree_later', $3) on conflict do nothing`, []any{f.seen.issue, sightSeen, f.hidden.issue}},
		{"follow SEEN's daemon", `insert into legion_event_cursors (project, state_url) values ($1, 'http://legion.invalid') on conflict do nothing`, []any{sightSeen}},
		{"hold a part of what it says of a hidden issue", `insert into legion_event_parts (project, first_seq, last_seq, run, state_id, at, bytes, events)
			values ($1, 1, 2, 'run', 'state', now(), 1, json_build_array(json_build_object('issue', $2::text))::text)`, []any{sightSeen, f.hiddenChild}},
		{"list the live sessions", `insert into route_roster (id, answered, sessions, sent_at, expires_at)
			values (true, true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'title', 'Works on ' || $2::text)), now(), now() + interval '1 minute')
			on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions, sent_at = excluded.sent_at, expires_at = excluded.expires_at`,
			[]any{f.hiddenSession, f.hidden.issue}},
		{"write to HIDDEN's agent of nothing hidden", `insert into messages (author, body, target)
			values (jsonb_build_object('kind', 'session', 'id', $1::text, 'project', $2::text), 'A word of SEEN.', 'session:' || $3::text)`,
			[]any{tourRecipient, sightSeen, f.hiddenSession}},
		{"take a step", `insert into going_run_steps (run_id, step, kind, body, note) values ($1::uuid, 1, 'model', jsonb_build_object('text', $2::text), '')`,
			[]any{run, words.run}},
		{"tell of the step", `insert into going_run_events (run_id, sequence, name, data) values ($1::uuid, 1, 'text', jsonb_build_object('text', $2::text))`,
			[]any{run, words.run}},
		{"mention a hidden child in a block of the note", `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
			values ($1::uuid, 'b1', 'message/' || $1::text || '#b1', 'issue', $2, 'mentions')`, []any{note, f.hiddenChild}},
		{"set an aim", `insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('priority', 'aim-of-an-issue', 'priority', 'project', 'live', now(), '{"kind": "user", "id": "alice"}', 0)`, nil},
		{"let HIDDEN's issue advance it", `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('issue', $1, 'advances', 'priority', 'aim-of-an-issue', now(), '{"kind": "user", "id": "alice"}', 0)`, []any{f.hidden.issue}},
		{"map a repository to HIDDEN", `insert into repo_projects (repo, project, is_default, created_by)
			values ('acme/mapped', $1, false, '{"kind": "user", "id": "alice"}')`, []any{sightHidden}},
	} {
		seedExec(t, tour.database, row.what, row.statement, row.args...)
	}
	requireTaken(t, "answer the note", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+f.seen.issue+"/messages",
		map[string]any{"body": "Thank you.", "in_reply_to": note}, "alice"), http.StatusCreated)
	seedStatusComment(t, tour.database, f.seen.issue, "Dispatch changed the issues below.\n\n- "+f.hidden.issue+" moved from `todo` to `done` (`include_children`)")
	result := f.lookup(`select id::text from check_results where issue_key = $1 order by created_at desc limit 1`, f.hiddenChild)
	requireTaken(t, "retract the hidden issue's result for SEEN's check", dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/results/"+result+"/retract",
		map[string]any{"reason": "It was " + words.reason + "."}, "alice"), http.StatusCreated)
	seedExec(t, tour.database, "give each item a vector", `
		insert into embeddings (kind, id, text_snapshot, content_hash, model, embedding)
		select 'comment_block', 'comment/' || id || '#b9', body, 'h', 'm', array_fill(0.1, array[1536])::vector from comments where body like '%' || $1 || '%'
		union all
		select 'message_block', 'message/' || id || '#b9', body, 'h', 'm', array_fill(0.1, array[1536])::vector from messages where body like '%' || $2 || '%'
		on conflict (kind, id) do nothing`, words.comment, words.answer)
	for _, project := range []string{sightSeen, sightHidden} {
		refreshTermStatsPass(t, tour.database, project)
	}
	fillTextVersions(t, tour.database)
}

// seedHiddenRepositoryRows stores the rows about GitHub repositories, which the server alone writes, for a private project and a
// public one of their own. It answers what names the private one's: its issues, and the number that stands in each row of its
// members alone.
func seedHiddenRepositoryRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	stored, err := storedrowstest.Seed(t.Context(), database.Pool, storedrowstest.ClosedRepositories)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(t.Context(), `select key from issues where project_key = $1 order by key`, storedrowstest.Hidden)
	if err != nil {
		t.Fatal(err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range stored.Subjects {
		switch subject.Kind {
		case storedrowstest.ListsBothLeavesHiddenOut, storedrowstest.FormerHeadOfBoth:
			// An outsider reads this number too: in the rows that do not say what the list left out, and as a former head of
			// the public project's own pull request.
			continue
		}
		if !stored.Reads(storedrowstest.Outsider, subject, false) {
			texts = append(texts, strconv.Itoa(subject.Number))
		}
	}
	return texts
}

// tableReader is who reads the tables: a role, whom it reads as, and what that reader's own SQL may show of a hidden item.
type tableReader struct {
	name, role string
	viewer     store.Viewer
}

// tableExcuse lets one place show something of a hidden item. A place is a table, its column, the path inside a value of JSON,
// and in brackets the kind of the row: `events.payload.reply_body (message.created)`. why names the code that keeps the thing
// out of the answers, or says that it is none; shownBy names the test that shows it. An excuse holds for a key or an id that stands
// there alone, so a title or a typed text in the same place is a find.
type tableExcuse struct {
	why, shownBy string
	// typed says that a person wrote the text there, so an address that they typed is no find, and anything else is.
	typed bool
	// text says that a whole text stands there, which is what why speaks of.
	text bool
}

var bareName = regexp.MustCompile(`^([A-Z][A-Z0-9]*(-[0-9]+)?|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)

func (excuse tableExcuse) holds(at hiddenTablePlace, found string) bool {
	switch {
	case excuse.typed:
		return !strings.Contains(typedHiddenAddress.ReplaceAllString(at.text, ""), found)
	case excuse.text:
		return true
	}
	return bareName.MatchString(at.text)
}

// tableExcuses are the excuses of one role.
type tableExcuses struct {
	places map[string]tableExcuse
	// waiting says what a table still lacks to hide its rows: its excuse goes once the table has row security, or no right.
	waiting map[string]string
	// withoutRows says of each protected table that this world leaves empty why it can hold nothing of a hidden item.
	withoutRows map[string]string
	// refused names, for each view on which the role keeps a right, the tables below it on which the role has none.
	refused map[string]string
}

// hiddenTableFind is one place that shows something of HIDDEN.
type hiddenTableFind struct{ Column, Kind, Text, Value string }

// tableShape is what the catalogue says of a table: whether it has row security, and its columns of bytes and of search words.
type tableShape struct {
	secured        bool
	bytes, vectors []string
}

type hiddenTableWorld struct {
	f            *sightFixture
	database     *store.Store
	words, texts []string
	// stored are the texts of the rows about GitHub repositories, which stand in texts too.
	stored []string
	// kinds is the SQL of table t's row that tells apart rows whose excuses differ.
	kinds map[string]string
}

func newHiddenTableWorld(t *testing.T) hiddenTableWorld {
	t.Helper()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		seedHiddenNamesInSeen(t, tour, f)
		seedHiddenTableWords(t, tour, f)
	})
	awaitBackgroundWrites(t, f.rig.served)
	words := []string{hiddenTableWords.document, hiddenTableWords.question, hiddenTableWords.comment, hiddenTableWords.message, hiddenTableWords.answer,
		hiddenTableWords.run, hiddenTableWords.reason, hiddenTableWords.note}
	texts := slices.Concat(words, []string{sightHidden}, hiddenItemTexts(t, f))
	stored := seedHiddenRepositoryRows(t, tour.database)
	return hiddenTableWorld{f: f, database: tour.database, words: words, texts: append(texts, stored...), stored: stored, kinds: hiddenTableKinds()}
}

// hiddenTableKinds tells an event by its type, what Legion reported by its field, and a text that Dispatch wrote itself, in the row
// that holds it and in each copy.
func hiddenTableKinds() map[string]string {
	kinds := map[string]string{"legion_current": "t.field", "legion_observations": "t.field"}
	for table, id := range map[string]string{
		"events":   "coalesce(t.payload->>'comment_id', t.payload->>'id')",
		"comments": "t.id::text", "comment_blocks": "t.comment_id::text", "comment_block_texts": "t.comment_id::text", "messages": "t.id::text",
		"search_text_versions": "t.id", "user_threads": "t.thread_id::text", "outbox_role_undelivered_notes": "t.message_id::text",
	} {
		otherwise := "null"
		if table == "events" {
			otherwise = "t.type"
		}
		kinds[table] = `case
			when exists (select from public.comments generated where generated.id::text = ` + id + ` and generated.author->>'kind' = 'system'
				and generated.author->>'id' = '` + contracts.DispatchStatusCommentActor + `') then 'status comment'
			when exists (select from public.outbox_role_undelivered_notes kept where kept.message_id::text = ` + id + `) then 'undelivered note' else ` + otherwise + ` end`
	}
	return kinds
}

// tablesOf lists every table, partition and view on which role has a right, as the catalogue knows them.
func (world hiddenTableWorld) tablesOf(t *testing.T, role string) map[string]tableShape {
	t.Helper()
	rows, err := world.database.Pool.Query(t.Context(), `select c.relname, c.relrowsecurity,
			coalesce(array_agg(a.attname::text) filter (where a.atttypid = 'bytea'::regtype), '{}'),
			coalesce(array_agg(a.attname::text) filter (where a.atttypid = 'tsvector'::regtype), '{}')
		from pg_class c left join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm') and has_any_column_privilege($1, c.oid, 'select')
		group by c.relname, c.relrowsecurity`, role)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]tableShape{}
	var name string
	var shape tableShape
	if _, err := pgx.ForEachRow(rows, []any{&name, &shape.secured, &shape.bytes, &shape.vectors}, func() error {
		tables[name] = tableShape{shape.secured, slices.Clone(shape.bytes), slices.Clone(shape.vectors)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return tables
}

// find searches every column of a table as text, its bytes with their readable characters as they are, and says how many rows it
// read. The words of a search column come from a text that is searched itself, where an address stands whole: here an id alone
// would tell nothing of who wrote it, so only the words of HIDDEN's rows count.
func (world hiddenTableWorld) find(t *testing.T, tx pgx.Tx, table string, shape tableShape) (int, []hiddenTableFind) {
	t.Helper()
	row, kind := "to_jsonb(t)", world.kinds[table]
	for _, column := range shape.bytes {
		row += fmt.Sprintf(` || jsonb_build_object('%s', encode(t.%s, 'escape'))`, column, pgx.Identifier{column}.Sanitize())
	}
	if kind == "" {
		kind = "''"
	}
	var held int
	var encoded []byte
	if err := tx.QueryRow(t.Context(), `
		with held as materialized (select `+row+` as held, coalesce(`+kind+`, '') as kind from public.`+pgx.Identifier{table}.Sanitize()+` t)
		select (select count(*) from held), coalesce((
			select jsonb_agg(distinct jsonb_build_object('Column', shown.key, 'Kind', held.kind, 'Text', hidden.text, 'Value', shown.value))
			from held cross join lateral jsonb_each_text(held.held) shown join unnest($1::text[]) hidden (text)
				on case when hidden.text = $2 then shown.value = $2 or position('"' || $2 || '"' in shown.value) > 0 else position(hidden.text in shown.value) > 0 end
		), '[]')`, world.texts, sightHidden).Scan(&held, &encoded); err != nil {
		t.Fatalf("read every column of %s: %v", table, err)
	}
	var found []hiddenTableFind
	if err := json.Unmarshal(encoded, &found); err != nil {
		t.Fatal(err)
	}
	return held, slices.DeleteFunc(found, func(one hiddenTableFind) bool {
		return slices.Contains(shape.vectors, one.Column) && !slices.Contains(world.words, one.Text)
	})
}

// hiddenTablePlace is where in its table a find stands, with the text that stands there.
type hiddenTablePlace struct{ place, text string }

// placesOf follows a find into a value of JSON, to each text or name of a member that holds it.
func (one hiddenTableFind) placesOf(table string) []hiddenTablePlace {
	kind := ""
	if one.Kind != "" {
		kind = " (" + one.Kind + ")"
	}
	var places []hiddenTablePlace
	add := func(path, text string) {
		if text == one.Text || one.Text != sightHidden && strings.Contains(text, one.Text) {
			places = append(places, hiddenTablePlace{table + "." + path + kind, text})
		}
	}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, inner := range value {
				add(path+".{name}", name)
				walk(path+"."+name, inner)
			}
		case []any:
			for _, inner := range value {
				walk(path+"[]", inner)
			}
		case string:
			add(path, value)
		}
	}
	var value any
	if strings.HasPrefix(one.Value, "{") || strings.HasPrefix(one.Value, "[") {
		if json.Unmarshal([]byte(one.Value), &value) == nil {
			walk(one.Column, value)
		}
	}
	if len(places) == 0 {
		add(one.Column, one.Value)
	}
	return places
}

// requireCopies is the control: the server finds each word in a table, and a row in every protected table that role can read. A
// search of an empty table proves nothing, so each empty one says why it can hold nothing of a hidden item. A table without row
// security has none of our rules to prove: it holds nothing of any project (store.RowSecurityNone), or waits for its issue.
func (world hiddenTableWorld) requireCopies(t *testing.T, role string, withoutRows map[string]string) {
	t.Helper()
	tx, err := world.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	copies := map[string][]string{}
	var unstated []string
	tables := world.tablesOf(t, role)
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		held, found := world.find(t, tx, table, tables[table])
		_, stated := withoutRows[table]
		switch {
		case held == 0 && !stated && tables[table].secured:
			unstated = append(unstated, table)
		case held != 0 && stated:
			t.Errorf("%s has rows here now: take it out of the tables without rows", table)
		}
		if slices.Contains(storedrowstest.Relations(), table) &&
			!slices.ContainsFunc(found, func(one hiddenTableFind) bool { return slices.Contains(world.stored, one.Text) }) {
			t.Errorf("no row of %s names what only the members of %s read, so its search shows nothing", table, storedrowstest.Hidden)
		}
		for _, one := range found {
			if slices.Contains(world.words, one.Text) {
				copies[one.Text] = append(copies[one.Text], table+"."+one.Column)
			}
		}
	}
	for _, word := range world.words {
		if len(copies[word]) == 0 {
			t.Errorf("the server finds %q in no table that %s can read, so nothing shows that this search would", word, role)
		}
		t.Logf("%q stands in %s", word, strings.Join(copies[word], " "))
	}
	if len(unstated) != 0 {
		t.Errorf("%d protected tables have no row here, so their search shows nothing. Write a row, or say why the table can hold nothing of a hidden item: %s",
			len(unstated), strings.Join(unstated, " "))
	}
}

// requireRefused holds a view to answer nobody of tx's role, since the role has no right on a table below it.
func requireRefused(t *testing.T, tx pgx.Tx, view, below string) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), tx, func(point pgx.Tx) error {
		_, err := point.Exec(t.Context(), `select from public.`+pgx.Identifier{view}.Sanitize())
		return err
	})
	if !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("a read of %s answers %v, want SQLSTATE 42501 for %s: search it like the others, and take its entry away", view, err, below)
	}
}

// requireNothingShown reads every table that the readers' role can read, as each reader, and finds nothing of HIDDEN but what an
// excuse names. An excuse that no reader needed fails too, so it goes with the gap that it names.
func (world hiddenTableWorld) requireNothingShown(t *testing.T, readers []tableReader, excuses tableExcuses) {
	t.Helper()
	needed, reported := map[string]bool{}, map[string]bool{}
	for _, reader := range readers {
		tx, err := world.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetViewer(t.Context(), tx, reader.viewer); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), "set local role "+pgx.Identifier{reader.role}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		tables := world.tablesOf(t, reader.role)
		for _, table := range slices.Sorted(maps.Keys(tables)) {
			if below, refused := excuses.refused[table]; refused {
				needed[table] = true
				requireRefused(t, tx, table, below)
				continue
			}
			_, found := world.find(t, tx, table, tables[table])
			if _, waits := excuses.waiting[table]; waits && !tables[table].secured {
				needed[table] = needed[table] || len(found) != 0
				continue
			}
			for _, one := range found {
				for _, at := range one.placesOf(table) {
					if at.text == sightHidden && hiddenWriterPlace.MatchString(at.place) {
						continue
					}
					excuse, excused := excuses.places[at.place]
					if excused && excuse.holds(at, one.Text) {
						needed[at.place] = true
						continue
					}
					if key := reader.name + " " + at.place; !reported[key] {
						reported[key] = true
						t.Errorf("%s shows %q of HIDDEN to %s: %.200q", at.place, one.Text, reader.name, at.text)
					}
				}
			}
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, place := range slices.Sorted(maps.Keys(excuses.places)) {
		if !needed[place] {
			t.Errorf("%s shows no reader anything of HIDDEN: write such a row, or take its excuse away (%s)", place, excuses.places[place].why)
		}
	}
	for _, view := range slices.Sorted(maps.Keys(excuses.refused)) {
		if !needed[view] {
			t.Errorf("no reader has a right on %s any more: take its entry away (no right on %s)", view, excuses.refused[view])
		}
	}
	for _, table := range slices.Sorted(maps.Keys(excuses.waiting)) {
		if !needed[table] {
			t.Errorf("%s shows no reader anything of HIDDEN any more: take its excuse away (%s)", table, excuses.waiting[table])
		}
	}
}

const (
	hiddenWalk     = "TestNoAnswerNamesAHiddenProjectsAgent"
	contentProbes  = "TestEveryContentRelationHasItsRequiredPolicy"
	statusComments = "TestStoredStatusChangeCommentsConcealPrivateChildDetails"
	storedRowReads = "TestStoredRepositoryRowsReadAsTheirCasesSay"
)

// hiddenWriterPlace matches the place of the project of who wrote, changed or asked for a row: an agent of HIDDEN did in SEEN.
// Who that was is no hidden item. The answers leave the agent out, project and all, and hiddenWalk searches them for both.
var hiddenWriterPlace = regexp.MustCompile(`\.writer_project( \(|$)|\.(actor|author|authors\[\]|created_by|edited_by|deleted_by|resolved_by|claimed_by|requested_by)\.project( \(|$)`)

// requestExcuses are what a request's own SQL may show of a hidden item.
func (world hiddenTableWorld) requestExcuses(t *testing.T) tableExcuses {
	t.Helper()
	places := map[string]tableExcuse{}
	add := func(excuse tableExcuse, names ...string) {
		for _, place := range names {
			places[place] = excuse
		}
	}
	add(tableExcuse{why: "a person typed the address, and a text stays as it was typed", shownBy: hiddenWalk, typed: true},
		"artifact_versions.markdown", "comment_block_texts.text", "comment_blocks.excerpt", "comments.body", "doc_updates.update",
		"document_block_texts.text", "document_blocks.excerpt", "events.payload.body (comment.created)", "search_text_versions.body")
	add(tableExcuse{why: "Dispatch's own status comment names each issue that it changed: RedactDispatchStatusComment takes the hidden ones out", shownBy: statusComments, text: true},
		"comments.body (status comment)")
	add(tableExcuse{why: "a child's issue names its parent: issueKeyProjection takes a hidden one out", shownBy: hiddenWalk}, "issues.parent_key")
	add(tableExcuse{why: "a child's event stands on its parent's log and takes the child's project: projectChildEventParent empties a hidden issue_key",
		shownBy: "TestGlobalChildEventsConcealPrivateParent"}, "events.issue_key (child.added)")
	add(tableExcuse{why: "an answer's event holds the first words of what it answers: projectEventFields takes a hidden one out",
		shownBy: "TestNoWayOutShowsThePreviewOfAHiddenMessage", text: true}, "events.payload.reply_body (message.created)", "events.payload.reply_body (message.answered)")
	add(tableExcuse{why: "an issue's event names its parent and blockers: redactDispatchIssueEvent takes hidden ones out", shownBy: hiddenWalk},
		"events.payload.parent (issue.updated)", "events.payload.blocked_by[] (issue.updated)", "events.payload.blocked_by[] (issue.created)",
		"events.payload.needs[] (issue.created)", "events.payload.needs[] (issue.updated)", "events.payload.ancestors[] (issue.updated)",
		"events.payload.priority_from (issue.updated)")
	for _, kind := range []string{"artifact.version", "comment.created", "issue.created", "issue.updated"} {
		add(tableExcuse{why: "an event lists what its text names, each with its project: the projection takes the hidden ones out, and WithoutReferenceProjects every project",
			shownBy: hiddenWalk}, "events.payload.references_changed[].project ("+kind+")", "events.payload.references_changed[].id ("+kind+")")
	}
	add(tableExcuse{why: "an event lists what its text names, each with its issue: the projection takes the hidden ones out", shownBy: hiddenWalk},
		"events.payload.references_changed[].issue_key (artifact.version)", "events.payload.references_changed[].issue_key (comment.created)")
	add(tableExcuse{why: "it says for the listener where a check's results were recorded: WithoutReferenceProjects takes it out of every answer, and withoutListenerFields of every frame",
		shownBy: "TestACheckStateNamesNoHiddenResult"}, "events.payload.result_sources[].project (check.state_changed)")
	add(tableExcuse{why: "an answer names the message that it answers: blankPosts writes null for a hidden one", shownBy: hiddenWalk},
		"messages.in_reply_to", "events.payload.in_reply_to (message.created)")
	add(tableExcuse{why: "the reader's own mark on an agent, whose event nobody else reads: no answer gives the column", shownBy: "TestAgentMarkEventsKeepHiddenAndMissingEqualForTheirMaker"},
		"events.target_project_keys[] (user_agent_state.updated)")
	add(tableExcuse{why: "a message of a broadcast names it: hideNamedPosts takes a hidden one out", shownBy: "TestAMessageNamesNoBroadcastThatItsReaderCannotSee"},
		"messages.broadcast_id", "events.payload.broadcast_id (message.created)")
	add(tableExcuse{why: "no answer gives it: the table's rule alone reads it, and asof/shadows_posts.go passes it on to that rule", shownBy: hiddenWalk},
		"messages.recipient_project")
	add(tableExcuse{why: "an issue's link is the address that a person gave it, and stays as it was given", shownBy: storedRowReads, text: true},
		"issue_external_links.url")
	add(tableExcuse{why: "the start of a staging is an event of each member and names the staging by its id alone, and no answer gives a staging with a hidden member", shownBy: "TestMergeBotStagingRouteHidesAStagingOfAnUnseenPullRequest"},
		"merge_window_events.source_id")
	add(tableExcuse{why: "Legion's admission names each issue in line: filterLegionAdmission takes the hidden ones out", shownBy: "TestLegionObservationsNameNothingHidden"},
		"legion_current.value.waiting[] (admission)", "legion_current.value.blocked[].blockedBy[] (admission)",
		"legion_observations.value.waiting[] (admission)", "legion_observations.value.blocked[].blockedBy[] (admission)")
	add(tableExcuse{why: "Legion reports the root of an issue's tree and the ask that it waits on: holdObservationsToSight and the board's holdToSight take a hidden one out",
		shownBy: "TestLegionObservationsNameNothingHidden"},
		"legion_current.value (tree)", "legion_current.value.ask (waiting_on)", "legion_observations.value (tree)", "legion_observations.value.ask (waiting_on)")
	add(tableExcuse{why: "no answer gives it: the intake alone reads the parts of a message", shownBy: hiddenWalk}, "legion_event_parts.events[].issue")
	add(tableExcuse{why: "the listener's list of every live session: the analyzer rosterreads names the files that may read it, and what each leaves out", shownBy: hiddenWalk, text: true},
		"route_roster.sessions[].title")
	add(tableExcuse{why: "a kept search names its hits, and a full member reads each search without a project filter: readSearchRecordItems names a hit to who sees it",
		shownBy: "TestAReaderSeesAListedRecordsWordsAndOnlyTheItemsTheyMaySee"}, "search_records.result_ids[]", "search_opened_hits.item_id")

	waiting := map[string]string{}
	for _, table := range []string{"delivery_rank_issue_revisions", "delivery_rank_project_revisions", "merge_window_dispatch_changes", "refs_grammar_owed", "task_progress_owed"} {
		waiting[table] = "it holds the server's own work, and a request keeps its right on it while one still reads or writes it"
	}
	waiting["pull_request_closes"] = "it holds the server's own work, and no migration takes the right of a request on it"
	withoutRows := map[string]string{}
	for _, table := range []string{"artifact_deletions", "artifact_retirements", "ask_rewrites", "comment_fallback_copies", "component_depends", "component_facts",
		"core_outage_effects", "core_outage_items", "decision_keeps", "design_gate_publications", "design_gates", "doc_checkpoints", "doc_closed_edit_sources",
		"doc_conditional_edit_queue", "doc_guarded_ranges", "doc_pending_authors", "doc_refused_clients", "doc_retired_clients", "doc_snapshots", "embedding_issue_sources",
		"event_write_ids", "file_text", "item_person_mentions", "kept_delivery_expiries", "message_send_request_keys", "outbox_role_copy_expiries", "project_privacy_acks",
		"project_privacy_preparations", "project_role_holder_marks", "push_waits", "reference_excerpt_owed", "search_text_versions_spec", "spec_check_run_reads",
		"user_agent_read", "user_agent_reply_read", "user_agent_state", "user_agent_thread_dismissed", "user_ask_snooze",
		"server_process_excerpts_owed_by_document", "workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports"} {
		withoutRows[table] = "its row names no item but the one that gives it its project, and " + contentProbes + " (store) reads a hidden row of it"
	}
	return tableExcuses{places: places, waiting: waiting, withoutRows: withoutRows, refused: map[string]string{"ci_receipt_uncovered": "ci_lane_covers and ci_receipt_debts"}}
}

// TestNoTableShowsARequestAnythingOfAHiddenItem reads every column of every table, partition and view on which a request has a
// right, as the catalogue lists them, so a table that somebody adds is read without a word here. Whatever stands there of
// HIDDEN's items, their words, ids, keys and titles, no request's own SQL finds it: neither for a full member without the grant,
// nor for a limited member, nor for nobody. A hidden agent is TestNoAnswerNamesAHiddenProjectsAgent's to find.
func TestNoTableShowsARequestAnythingOfAHiddenItem(t *testing.T) {
	t.Parallel()
	world := newHiddenTableWorld(t)
	excuses := world.requestExcuses(t)
	world.requireCopies(t, store.RequestRole, excuses.withoutRows)
	reader := func(name, login string) tableReader {
		t.Helper()
		viewer, err := world.f.rig.served.viewerOf(t.Context(), model.BrowserActor(login))
		if err != nil {
			t.Fatal(err)
		}
		return tableReader{name, store.RequestRole,
			store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open}}
	}
	world.requireNothingShown(t, []tableReader{reader("a full member without the grant", sightOutsider), reader("a limited member", sightRestricted),
		{name: "nobody", role: store.RequestRole}}, excuses)
}
