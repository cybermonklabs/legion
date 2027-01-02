//go:build testhooks

package store

import (
	"flag"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	sessionReaderPerson = "public.dispatch_session_reader_person(text, timestamptz, boolean)"
	recipientKeys       = "public.dispatch_recipient_keys(text, boolean)"
	sessionStamp        = "public.agent_sessions_row_security_stamp()"
)

type functionEdit struct{ function, mechanism, instead string }

var sessionHistoryControls = map[string]functionEdit{
	"seen-before":     {sessionReaderPerson, `not seen_before`, `true`},
	"recipient":       {recipientKeys, `public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before)`, `held.person`},
	"session-parties": {sessionStamp, `public.dispatch_session_reader_person(t.person, t.first_at, t.seen_before)`, `t.person`},
}

var sessionHistoryControl = flag.String("session-history-control", "",
	"take one mechanism out of what makes a session's person its reader, so that the tests that need it fail")

func openSessionHistoryStore(t *testing.T) (*Store, *Pool) {
	t.Helper()
	database := openTestStore(t)
	if *sessionHistoryControl != "" {
		edit, known := sessionHistoryControls[*sessionHistoryControl]
		if !known {
			t.Fatalf("-session-history-control=%s names no mechanism", *sessionHistoryControl)
		}
		editStoredFunction(t, database, "-session-history-control="+*sessionHistoryControl, edit)
	}
	beginKeyFills(t, database)
	request, err := openRequestPoolAtItsShare(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	return database, request
}

func editStoredFunction(t *testing.T, database *Store, control string, edit functionEdit) {
	t.Helper()
	var definition string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::text::regprocedure)`, edit.function).Scan(&definition); err != nil {
		t.Fatalf("read %s: %v", edit.function, err)
	}
	if !strings.Contains(definition, edit.mechanism) {
		t.Fatalf("%s: %s does not hold the text it takes out: %s", control, edit.function, edit.mechanism)
	}
	changeRow(t, database, strings.ReplaceAll(definition, edit.mechanism, edit.instead))
}

func wantStoredText(t *testing.T, database *Store, statement, id, want string) {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(t.Context(), statement, id).Scan(&held); err != nil {
		t.Fatalf("%s of %s: %v", statement, id, err)
	}
	if held != want {
		t.Errorf("%s of %s answers %s, want %s", statement, id, held, want)
	}
}

func sendPost(t *testing.T, q Queryer, viewer Viewer, author, session string, answers any) string {
	t.Helper()
	var id string
	if err := q.QueryRow(WithViewer(t.Context(), viewer), `insert into comments (author, direct_session_id, body, answers, reply_to)
		values ($1::jsonb, $2, 'Is this still running?', $3::uuid, $3::uuid) returning id::text`, author, session, answers).Scan(&id); err != nil {
		t.Fatalf("send a post by %s to %s: %v", author, session, err)
	}
	return id
}

// TestASessionsPersonIsAStoredReaderUnlessItWasUsedBeforeItsRow: the person sees no project, as a limited person can.
func TestASessionsPersonIsAStoredReaderUnlessItWasUsedBeforeItsRow(t *testing.T) {
	t.Parallel()
	database, request := openSessionHistoryStore(t)
	for _, row := range []struct {
		name       string
		person     any
		seenBefore bool
		reads      int
	}{
		{name: "used by one person", person: "carol", reads: 1},
		{name: "older than its row", person: "carol", seenBefore: true},
		{name: "used by no one person"},
	} {
		t.Run(row.name, func(t *testing.T) {
			changeRow(t, database, `insert into agent_sessions (id, person, seen_before) values ($1, $2, $3)`, row.name, row.person, row.seenBefore)
			post := sendPost(t, request, Viewer{Person: "frank", Open: true}, `{"kind":"user","id":"frank"}`, row.name, nil)

			sessionParties, postParties := `{}`, `{person:frank}`
			if row.reads > 0 {
				sessionParties, postParties = `{person:carol}`, `{person:carol,person:frank}`
			}
			wantStoredText(t, database, `select parties::text from agent_sessions where id = $1`, row.name, sessionParties)
			wantStoredText(t, database, `select parties::text from comments where id::text = $1`, post, postParties)
			if got := eventSessionRequestCount(t, database, Viewer{Person: "carol"}, `select count(*) from agent_sessions where id = $1`, row.name); got != row.reads {
				t.Errorf("carol reads %d rows of the session, want %d", got, row.reads)
			}
		})
	}
}

func TestASessionGivesAPostItsProjectOnlyWhereABrokerOrItsOneUserPlacedIt(t *testing.T) {
	t.Parallel()
	database, request := openSessionHistoryStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('PLACED', 'Placed', 'carol')`)
	const sendersOwn = `{"project_key":null,"owner":"person:frank","parties":["person:frank"],"recipient_project":null,"recipient_person":null}`
	for _, row := range []struct {
		name                 string
		seenBefore, byBroker bool
		want                 string
	}{
		{name: "its person's token, used before its row", seenBefore: true, want: sendersOwn},
		{name: "its person's token",
			want: `{"project_key":"PLACED","owner":null,"parties":null,"recipient_project":"PLACED","recipient_person":"carol"}`},
		{name: "a broker's token, used before its row", seenBefore: true, byBroker: true,
			want: `{"project_key":"PLACED","owner":null,"parties":null,"recipient_project":"PLACED","recipient_person":null}`},
		{name: "a broker's token", byBroker: true,
			want: `{"project_key":"PLACED","owner":null,"parties":null,"recipient_project":"PLACED","recipient_person":"carol"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			changeRow(t, database, `insert into agent_sessions (id, person, project_key, placed_by_broker, seen_before) values ($1, 'carol', 'PLACED', $2, $3)`,
				row.name, row.byBroker, row.seenBefore)
			post := sendPost(t, request, Viewer{Person: "frank", Open: true, Sees: []string{"PLACED"}}, `{"kind":"user","id":"frank"}`, row.name, nil)
			requireRecipientPost(t, database, post, row.want)
		})
	}
}

func TestALaterMarkTakesTheSessionsPersonOut(t *testing.T) {
	t.Parallel()
	database, _ := openSessionHistoryStore(t)
	changeRow(t, database, `insert into agent_sessions (id, person) values ('marked later', 'carol')`)
	changeRow(t, database, `update agent_sessions set seen_before = true where id = 'marked later'`)
	wantStoredText(t, database, `select parties::text from agent_sessions where id = $1`, "marked later", `{}`)
}

func TestAPostKeepsItsOtherReadersWithoutTheSessionsPerson(t *testing.T) {
	t.Parallel()
	database, request := openSessionHistoryStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('PLACED', 'Placed', 'carol')`)
	changeRow(t, database, `insert into agent_sessions (id, person, project_key, placed_by_broker, seen_before)
		values ('recipient', 'carol', null, null, true), ('writer', 'carol', 'PLACED', false, true)`)
	root := sendPost(t, request, Viewer{Person: "erin", Open: true}, `{"kind":"user","id":"frank"}`, "recipient", nil)
	for _, row := range []struct {
		name    string
		viewer  Viewer
		author  string
		answers any
		parties string
	}{
		{
			name: "from the credential of another person than its author", viewer: Viewer{Person: "grace", Open: true},
			author: `{"kind":"user","id":"frank"}`, parties: `{person:frank,person:grace}`,
		},
		{
			name: "in a thread", viewer: Viewer{Person: "grace", Open: true}, answers: root,
			author: `{"kind":"user","id":"grace"}`, parties: `{person:erin,person:frank,person:grace}`,
		},
		{
			name: "from a credential of no person, for a session that its one user placed", viewer: Viewer{Open: true},
			author: `{"kind":"session","id":"writer"}`, parties: `{}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := sendPost(t, request, row.viewer, row.author, "recipient", row.answers)
			wantStoredText(t, database, `select coalesce(project_key, 'no project') || ' ' || coalesce(parties::text, 'no parties') from comments where id::text = $1`, post, "no project "+row.parties)
		})
	}
}

func TestAGoingRunKeepsTheReadersOfTheSessionsItListed(t *testing.T) {
	t.Parallel()
	database, _ := openSessionHistoryStore(t)
	for _, row := range []struct {
		session    string
		seenBefore bool
		parties    string
	}{
		{session: "used before its row", seenBefore: true, parties: `true {}`},
		{session: "used by one person", parties: `true {person:carol}`},
	} {
		t.Run(row.session, func(t *testing.T) {
			changeRow(t, database, `insert into agent_sessions (id, person, seen_before) values ($1, 'carol', $2)`, row.session, row.seenBefore)
			var run string
			facts.Row(t, database.Pool, &run, `
				insert into going_runs (id, author_login, words, copied_project_keys, copied_owner_required, copied_parties)
				select gen_random_uuid(), 'carol', 'Which agents are running?', held.target_project_keys, held.owner is not null, held.parties
				from agent_sessions held where held.id = $1 returning id::text`, row.session)
			changeRow(t, database, `update agent_sessions set person = null where id = $1`, row.session)
			wantStoredText(t, database, `select target_owner_required::text || ' ' || target_parties::text from going_runs where id::text = $1`, run, row.parties)
		})
	}
}

func requireRecipientPost(t *testing.T, database *Store, id, want string) {
	t.Helper()
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1::uuid`, id), want)
}

func eventSessionRequestCount(t *testing.T, database *Store, viewer Viewer, query string, args ...any) int {
	t.Helper()
	var role string
	var count int
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(t.Context(), tx, viewer); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select current_user::text, (`+query+`)`, args...).Scan(&role, &count)
	})
	if err != nil || role != RequestRole {
		t.Fatalf("read as request role: role=%q error=%v, want %s", role, err, RequestRole)
	}
	return count
}
