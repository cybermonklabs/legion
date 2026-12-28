package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// hiddenTableWords are the words of HIDDEN's rows, one for each kind, that stand nowhere else. Each ends in x, which keeps it
// whole as a search word. The answer is written by SEEN's agent, and quotes HIDDEN's agent.
var hiddenTableWords = struct{ document, question, comment, message, answer, run string }{
	"quokkadox", "numbatrix", "wombatomix", "bilbyrox", "potoromix", "dunnartex",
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
	asked, answered, request, run := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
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
		{"take a step", `insert into going_run_steps (run_id, step, kind, body, note) values ($1::uuid, 1, 'model', jsonb_build_object('text', $2::text), '')`,
			[]any{run, words.run}},
		{"tell of the step", `insert into going_run_events (run_id, sequence, name, data) values ($1::uuid, 1, 'text', jsonb_build_object('text', $2::text))`,
			[]any{run, words.run}},
	} {
		seedExec(t, tour.database, row.what, row.statement, row.args...)
	}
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

// hiddenTableFind is one column of one table that shows a reader something of HIDDEN.
type hiddenTableFind struct{ Table, Column, Text string }

// readTableRows is what a table shows as a row. It leaves out of events what the event of a result says of another project:
//   - It applies to the types result.recorded and result.retracted, and to their members issue and reason alone.
//   - A result is told on the issue of its check, and can be recorded on an issue of a hidden project.
//   - The API takes issue out of the answer (ProjectableDispatchEvent, contracts/dispatch_issue_event.go).
//   - TestResultEventsConcealThePrivateRecordingIssue in results_visibility_test.go holds that.
func readTableRows(table string) string {
	if table == "events" {
		return `case when t.type in ('result.recorded', 'result.retracted')
			then to_jsonb(t) || jsonb_build_object('payload', t.payload - 'issue' - 'reason') else to_jsonb(t) end`
	}
	return "to_jsonb(t)"
}

// bareIDsOfOtherItems are the columns whose row is rightly visible and names a hidden item by its bare id, which tells nothing
// and opens nothing. Each says why no answer gives the id to a reader who may not see the item.
var bareIDsOfOtherItems = map[string]string{
	"asks.handed_back_reply_id":          "no answer gives it: WaitingOnExpression (inbox/inboxsql/asks.go) alone compares it",
	"answer_agreements.answer_event_id":  "readMyAgreements (api/answer_agreements.go) gives it to the person who sent it alone, and joins the question",
	"messages.recipient_project":         "no answer gives it: the policy alone reads it, and asof/shadows_posts.go passes it on to that policy",
	"messages.writer_project":            "no answer gives it: the policy alone reads it, and asof/shadows_posts.go passes it on to that policy",
}

// tablesWithoutRows are the tables that this world leaves empty, each with the reason why it can hold nothing of a hidden item.
var tablesWithoutRows = map[string]string{}

// TestNoTableShowsAnOutsiderAnythingOfAHiddenItem reads every column of every table, partition and view on which a request has
// a right, as the catalogue lists them, so a table that somebody adds is read without a word here. It looks for the words, the
// ids, the keys and the titles of HIDDEN's items. The control is the server, which finds each word in a table, and which finds
// a row in every table that is not in tablesWithoutRows: a search of an empty table proves nothing.
func TestNoTableShowsAnOutsiderAnythingOfAHiddenItem(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		seedHiddenAgentInSeen(t, tour, f)
		seedHiddenTableWords(t, tour, f)
	})
	awaitBackgroundWrites(t, f.rig.served)
	words := []string{hiddenTableWords.document, hiddenTableWords.question, hiddenTableWords.comment, hiddenTableWords.message, hiddenTableWords.answer,
		hiddenTableWords.run}
	texts := slices.Concat(words, hiddenItemTexts(t, f))

	rows, err := tour.database.Pool.Query(t.Context(), `select c.relname from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm') and has_any_column_privilege($1, c.oid, 'select')
		order by 1`, store.RequestRole)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	find := func(tx pgx.Tx, table string) (int, []hiddenTableFind) {
		t.Helper()
		var held int
		var encoded []byte
		if err := tx.QueryRow(t.Context(), fmt.Sprintf(`
			with held as materialized (select %s as held from public.%s t)
			select (select count(*) from held), coalesce((
				select jsonb_agg(distinct jsonb_build_object('Column', shown.key, 'Text', hidden.text))
				from held cross join lateral jsonb_each_text(held.held) shown join unnest($1::text[]) hidden (text) on position(hidden.text in shown.value) > 0
			), '[]')`, readTableRows(table), pgx.Identifier{table}.Sanitize()), texts).Scan(&held, &encoded); err != nil {
			t.Fatalf("read every column of %s: %v", table, err)
		}
		var found []hiddenTableFind
		if err := json.Unmarshal(encoded, &found); err != nil {
			t.Fatal(err)
		}
		return held, found
	}
	as := func(role string, viewer store.Viewer, read func(tx pgx.Tx)) {
		t.Helper()
		tx, err := tour.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if role != "" {
			if err := store.SetViewer(t.Context(), tx, viewer); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), "set local role "+role); err != nil {
				t.Fatal(err)
			}
		}
		read(tx)
	}

	copies, empty := map[string][]string{}, map[string]bool{}
	as("", store.Viewer{}, func(tx pgx.Tx) {
		for _, table := range tables {
			held, found := find(tx, table)
			empty[table] = held == 0
			for _, one := range found {
				if slices.Contains(words, one.Text) {
					copies[one.Text] = append(copies[one.Text], table+"."+one.Column)
				}
			}
		}
	})
	for _, word := range words {
		if len(copies[word]) == 0 {
			t.Errorf("the server finds %q in no table, so nothing shows that this search would", word)
		}
		t.Logf("%q stands in %s", word, strings.Join(copies[word], " "))
	}
	var unstated []string
	for _, table := range tables {
		_, stated := tablesWithoutRows[table]
		switch {
		case empty[table] && !stated:
			unstated = append(unstated, table)
		case !empty[table] && stated:
			t.Errorf("%s has rows here now: take it out of tablesWithoutRows", table)
		}
	}
	if len(unstated) != 0 {
		t.Errorf("%d tables have no row here, so their search shows nothing. Write a row, or say in tablesWithoutRows why it can hold nothing of a hidden item: %s",
			len(unstated), strings.Join(unstated, " "))
	}

	viewers := map[string]store.Viewer{"nobody": {}}
	for name, login := range map[string]string{"a full member outside": sightOutsider, "a limited member": sightRestricted} {
		viewer, err := f.rig.served.viewerOf(t.Context(), model.BrowserActor(login))
		if err != nil {
			t.Fatal(err)
		}
		viewers[name] = store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open}
	}
	needed := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(viewers)) {
		as(store.RequestRole, viewers[name], func(tx pgx.Tx) {
			for _, table := range tables {
				_, found := find(tx, table)
				for _, one := range found {
					column := table + "." + one.Column
					if _, stated := bareIDsOfOtherItems[column]; stated && !slices.Contains(words, one.Text) {
						needed[column] = true
						continue
					}
					t.Errorf("%s shows %s %q of HIDDEN", column, name, one.Text)
				}
			}
		})
	}
	for _, column := range slices.Sorted(maps.Keys(bareIDsOfOtherItems)) {
		if !needed[column] {
			t.Errorf("%s shows nothing of HIDDEN here: write such a row, or take it out of bareIDsOfOtherItems (%s)", column, bareIDsOfOtherItems[column])
		}
	}
}
