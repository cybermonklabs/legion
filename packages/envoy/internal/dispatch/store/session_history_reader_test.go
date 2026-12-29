package store

import (
	"context"
	"flag"
	"strings"
	"testing"
)

const sessionHistoryVersion = 20261225193553

const (
	sessionReaderPerson = "public.dispatch_session_reader_person(text, timestamptz, boolean)"
	recipientKeys       = "public.dispatch_recipient_keys(text, boolean)"
	sessionStamp        = "public.agent_sessions_row_security_stamp()"
)

type functionEdit struct{ function, mechanism, instead string }

var sessionHistoryControls = map[string]functionEdit{
	"gate": {sessionReaderPerson, `from public.session_history_complete`,
		`from (values ('-infinity'::timestamptz)) always (complete_from)`},
	"time":            {sessionReaderPerson, `first_at >= complete_from`, `true`},
	"boundary":        {sessionReaderPerson, `first_at >= complete_from`, `first_at > complete_from`},
	"seen-before":     {sessionReaderPerson, `not seen_before`, `true`},
	"recipient":       {recipientKeys, `public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before)`, `held.person`},
	"session-parties": {sessionStamp, `public.dispatch_session_reader_person(t.person, t.first_at, t.seen_before)`, `t.person`},
}

var sessionHistoryControl = flag.String("session-history-control", "",
	"take one mechanism out of the session history gate, so that the tests that need it fail")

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
	turnRowSecurityOnForTest(t, database)
	beginKeyFills(t, database)
	request, err := OpenRequestPool(t.Context(), database.Pool)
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

func setSessionHistory(t *testing.T, database *Store, completeFrom string) {
	t.Helper()
	changeRow(t, database, `delete from session_history_complete`)
	if completeFrom != "" {
		changeRow(t, database, `insert into session_history_complete (complete_from) values ($1::timestamptz)`, completeFrom)
	}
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

type rowReader struct {
	person string
	full   bool
	reads  bool
}

func wantRowReaders(t *testing.T, request *Pool, table, id string, readers ...rowReader) {
	t.Helper()
	for _, reader := range readers {
		var role string
		var reads bool
		if err := request.QueryRow(WithViewer(t.Context(), Viewer{Person: reader.person, Open: reader.full}),
			`select current_user::text, exists (select from public.`+table+` where id::text = $1)`, id).Scan(&role, &reads); err != nil {
			t.Fatalf("read %s of %s as %s: %v", id, table, reader.person, err)
		}
		if role != RequestRole || reads != reader.reads {
			t.Errorf("%s (full member %t) reads %s of %s as %s: %t, want %s, %t", reader.person, reader.full, id, table, role, reads, RequestRole, reader.reads)
		}
	}
}

func sendMessage(t *testing.T, q Queryer, viewer Viewer, author, target string, inReplyTo any) string {
	t.Helper()
	var id string
	if err := q.QueryRow(WithViewer(t.Context(), viewer), `insert into messages (author, target, body, in_reply_to)
		values ($1::jsonb, $2, 'Is this still running?', $3::uuid) returning id::text`, author, target, inReplyTo).Scan(&id); err != nil {
		t.Fatalf("send a message by %s to %s: %v", author, target, err)
	}
	return id
}

func TestASessionsPersonIsAStoredReaderOnlyOnceItsHistoryIsComplete(t *testing.T) {
	t.Parallel()
	database, request := openSessionHistoryStore(t)
	for _, row := range []struct {
		name         string
		completeFrom string
		firstAt      string
		person       any
		seenBefore   bool
		reads        bool
	}{
		{name: "no moment is recorded, as in production", firstAt: "2026-01-02T00:00:00Z", person: "carol"},
		{name: "made just before that moment", completeFrom: "2026-01-02T00:00:00Z", firstAt: "2026-01-01T23:59:59.999999Z", person: "carol"},
		{name: "made at that moment", completeFrom: "2026-01-02T00:00:00Z", firstAt: "2026-01-02T00:00:00Z", person: "carol", reads: true},
		{name: "made after that moment", completeFrom: "2026-01-02T00:00:00Z", firstAt: "2026-01-03T00:00:00Z", person: "carol", reads: true},
		{name: "older than its row", completeFrom: "2026-01-02T00:00:00Z", firstAt: "2026-01-03T00:00:00Z", person: "carol", seenBefore: true},
		{name: "used by no one person", completeFrom: "2026-01-02T00:00:00Z", firstAt: "2026-01-03T00:00:00Z"},
	} {
		t.Run(row.name, func(t *testing.T) {
			setSessionHistory(t, database, row.completeFrom)
			changeRow(t, database, `insert into agent_sessions (id, person, first_at, seen_before) values ($1, $2, $3::timestamptz, $4)`,
				row.name, row.person, row.firstAt, row.seenBefore)
			message := sendMessage(t, request, Viewer{Person: "frank", Open: true}, `{"kind":"user","id":"frank"}`, "session:"+row.name, nil)

			sessionParties, messageParties := `{}`, `{person:frank}`
			if row.reads {
				sessionParties, messageParties = `{person:carol}`, `{person:carol,person:frank}`
			}
			wantStoredText(t, database, `select parties::text from agent_sessions where id = $1`, row.name, sessionParties)
			wantStoredText(t, database, `select parties::text from messages where id::text = $1`, message, messageParties)
			wantRowReaders(t, request, "agent_sessions", row.name,
				rowReader{person: "carol", reads: row.reads}, rowReader{person: "erin"}, rowReader{person: "dave", full: true, reads: true})
			wantRowReaders(t, request, "messages", message,
				rowReader{person: "frank", reads: true}, rowReader{person: "carol", reads: row.reads}, rowReader{person: "erin"}, rowReader{person: "dave", full: true, reads: true})
		})
	}
}

func TestASessionGivesAMessageItsProjectOnlyWhereABrokerOrItsOneUserPlacedIt(t *testing.T) {
	t.Parallel()
	database, request := openSessionHistoryStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('PLACED', 'Placed', 'carol')`)
	const sendersOwn = `{"project_key":null,"owner":"person:frank","parties":["person:frank"],"recipient_project":null,"recipient_person":null}`
	for _, row := range []struct {
		name, completeFrom   string
		seenBefore, byBroker bool
		want                 string
	}{
		{name: "its person's token, no history", want: sendersOwn},
		{name: "its person's token, used before its row", completeFrom: "-infinity", seenBefore: true, want: sendersOwn},
		{name: "its person's token, a whole history", completeFrom: "-infinity",
			want: `{"project_key":"PLACED","owner":null,"parties":null,"recipient_project":"PLACED","recipient_person":"carol"}`},
		{name: "a broker's token, no history", byBroker: true,
			want: `{"project_key":"PLACED","owner":null,"parties":null,"recipient_project":"PLACED","recipient_person":null}`},
		{name: "a broker's token, a whole history", completeFrom: "-infinity", byBroker: true,
			want: `{"project_key":"PLACED","owner":null,"parties":null,"recipient_project":"PLACED","recipient_person":"carol"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			setSessionHistory(t, database, row.completeFrom)
			changeRow(t, database, `insert into agent_sessions (id, person, project_key, placed_by_broker, seen_before) values ($1, 'carol', 'PLACED', $2, $3)`,
				row.name, row.byBroker, row.seenBefore)
			message := sendMessage(t, request, Viewer{Person: "frank", Open: true, Sees: []string{"PLACED"}}, `{"kind":"user","id":"frank"}`, "session:"+row.name, nil)
			requireRecipientMessage(t, database, message, row.want)
		})
	}
}

func TestALaterMarkOrAnEarlierTimeTakesTheSessionsPersonOut(t *testing.T) {
	t.Parallel()
	database, request := openSessionHistoryStore(t)
	setSessionHistory(t, database, "2026-01-02T00:00:00Z")
	for _, row := range []struct{ session, change string }{
		{"marked later", `update agent_sessions set seen_before = true where id = $1`},
		{"found to be older", `update agent_sessions set first_at = '2026-01-01T00:00:00Z' where id = $1`},
	} {
		changeRow(t, database, `insert into agent_sessions (id, person, first_at) values ($1, 'carol', '2026-01-03T00:00:00Z')`, row.session)
		wantRowReaders(t, request, "agent_sessions", row.session, rowReader{person: "carol", reads: true})
		changeRow(t, database, row.change, row.session)
		wantStoredText(t, database, `select parties::text from agent_sessions where id = $1`, row.session, `{}`)
		wantRowReaders(t, request, "agent_sessions", row.session, rowReader{person: "carol"}, rowReader{person: "dave", full: true, reads: true})
	}
}

func TestAMessageKeepsItsOtherReadersWithoutTheSessionsPerson(t *testing.T) {
	t.Parallel()
	database, request := openSessionHistoryStore(t)
	setSessionHistory(t, database, "")
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('PLACED', 'Placed', 'carol')`)
	changeRow(t, database, `insert into agent_sessions (id, person, project_key, placed_by_broker) values ('recipient', 'carol', null, null), ('writer', 'carol', 'PLACED', false)`)
	root := sendMessage(t, request, Viewer{Person: "frank"}, `{"kind":"user","id":"frank"}`, "person:erin", nil)
	for _, row := range []struct {
		name    string
		viewer  Viewer
		author  string
		target  string
		answers any
		parties string
		readers []rowReader
	}{
		{
			name: "from the credential of another person than its author", viewer: Viewer{Person: "grace", Open: true},
			author: `{"kind":"user","id":"frank"}`, target: "session:recipient", parties: `{person:frank,person:grace}`,
			readers: []rowReader{{person: "frank", reads: true}, {person: "grace", reads: true}, {person: "carol"}, {person: "dave", full: true, reads: true}},
		},
		{
			name: "in a thread", viewer: Viewer{Person: "grace", Open: true}, answers: root,
			author: `{"kind":"user","id":"grace"}`, target: "session:recipient", parties: `{person:erin,person:frank,person:grace}`,
			readers: []rowReader{{person: "erin", reads: true}, {person: "frank", reads: true}, {person: "grace", reads: true}, {person: "carol"}},
		},
		{
			name: "that names the same person", viewer: Viewer{Person: "grace"},
			author: `{"kind":"user","id":"grace"}`, target: "person:carol", parties: `{person:carol,person:grace}`,
			readers: []rowReader{{person: "carol", reads: true}, {person: "grace", reads: true}, {person: "frank"}},
		},
		{
			name: "from a credential of no person, for a session that its one user placed", viewer: Viewer{Open: true},
			author: `{"kind":"session","id":"writer"}`, target: "session:recipient", parties: `{}`,
			readers: []rowReader{{person: "carol"}, {person: "frank"}, {person: "dave", full: true, reads: true}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			message := sendMessage(t, request, row.viewer, row.author, row.target, row.answers)
			wantStoredText(t, database, `select coalesce(project_key, 'no project') || ' ' || coalesce(parties::text, 'no parties') from messages where id::text = $1`, message, "no project "+row.parties)
			wantRowReaders(t, request, "messages", message, row.readers...)
		})
	}
}

func TestAGoingRunKeepsTheReadersOfTheSessionsItListed(t *testing.T) {
	t.Parallel()
	database, request := openSessionHistoryStore(t)
	for _, row := range []struct {
		session, completeFrom, parties string
		reads                          bool
	}{
		{session: "listed without a history", parties: `true {}`},
		{session: "listed with a history", completeFrom: "-infinity", parties: `true {person:carol}`, reads: true},
	} {
		t.Run(row.session, func(t *testing.T) {
			setSessionHistory(t, database, row.completeFrom)
			changeRow(t, database, `insert into agent_sessions (id, person) values ($1, 'carol')`, row.session)
			var run string
			if err := database.Pool.QueryRow(t.Context(), `
				insert into going_runs (id, author_login, words, copied_project_keys, copied_owner_required, copied_parties)
				select gen_random_uuid(), 'carol', 'Which agents are running?', held.target_project_keys, held.owner is not null, held.parties
				from agent_sessions held where held.id = $1 returning id::text`, row.session).Scan(&run); err != nil {
				t.Fatalf("store a run that listed the session: %v", err)
			}
			changeRow(t, database, `update agent_sessions set person = null where id = $1`, row.session)
			wantStoredText(t, database, `select target_owner_required::text || ' ' || target_parties::text from going_runs where id::text = $1`, run, row.parties)
			wantRowReaders(t, request, "going_runs", run,
				rowReader{person: "carol", reads: row.reads}, rowReader{person: "erin"}, rowReader{person: "dave", full: true, reads: true})
		})
	}
}

func TestNoRequestReadsOrChangesWhenSessionHistoryIsComplete(t *testing.T) {
	t.Parallel()
	database, request := openSessionHistoryStore(t)
	setSessionHistory(t, database, "-infinity")
	ctx := WithViewer(t.Context(), Viewer{Person: "dave", Open: true})
	for _, statement := range []string{
		`select complete_from from public.session_history_complete`,
		`insert into public.session_history_complete (complete_from) values (now())`,
		`update public.session_history_complete set complete_from = now()`,
		`delete from public.session_history_complete`,
		`select public.dispatch_session_reader_person('carol', now(), false)`,
	} {
		if _, err := request.Exec(ctx, statement); !ReadSQLState(err).Is("42501") {
			t.Errorf("%s in a request: %v, want SQLSTATE 42501", statement, err)
		}
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var owner, granted int
	if err := tx.QueryRow(t.Context(), `select count(*) from public.session_history_complete`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `grant select on public.session_history_complete to dispatch_app; set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `select count(*) from public.session_history_complete`).Scan(&granted); err != nil {
		t.Fatal(err)
	}
	if owner != 1 || granted != 0 {
		t.Errorf("the owner reads %d rows, and a request role with a grant %d; want 1, 0", owner, granted)
	}
}

func TestSessionHistoryIsCompleteFromOneMoment(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	setSessionHistory(t, database, "-infinity")
	for _, row := range []struct{ statement, state string }{
		{`insert into session_history_complete (complete_from) values (now())`, "23505"},
		{`insert into session_history_complete (singleton, complete_from) values (false, now())`, "23514"},
		{`update session_history_complete set complete_from = null`, "23502"},
	} {
		if _, err := database.Pool.Exec(t.Context(), row.statement); !ReadSQLState(err).Is(row.state) {
			t.Errorf("%s: %v, want SQLSTATE %s", row.statement, err, row.state)
		}
	}
}

func TestTheMigrationsLeaveSessionHistoryIncomplete(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, sessionHistoryVersion-1)
	changeRow(t, database, `insert into agent_sessions (id, person) values ('held', 'carol')`)
	migrateAbove(t, database, sessionHistoryVersion-1, latestVersion)
	wantStoredText(t, database, `select (select count(*) from session_history_complete)::text || ' ' ||
		coalesce(public.dispatch_session_reader_person(person, first_at, false), 'nobody') from agent_sessions where id = $1`, "held", "0 nobody")
}
