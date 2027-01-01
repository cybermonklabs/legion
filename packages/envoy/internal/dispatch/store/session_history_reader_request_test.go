//go:build testhooks

package store

import (
	"context"
	"testing"
)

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
	database, _ := openSessionHistoryStore(t)
	setSessionHistory(t, database, "2026-01-02T00:00:00Z")
	for _, row := range []struct{ session, change string }{
		{"marked later", `update agent_sessions set seen_before = true where id = $1`},
		{"found to be older", `update agent_sessions set first_at = '2026-01-01T00:00:00Z' where id = $1`},
	} {
		changeRow(t, database, `insert into agent_sessions (id, person, first_at) values ($1, 'carol', '2026-01-03T00:00:00Z')`, row.session)
		changeRow(t, database, row.change, row.session)
		wantStoredText(t, database, `select parties::text from agent_sessions where id = $1`, row.session, `{}`)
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
	}{
		{
			name: "from the credential of another person than its author", viewer: Viewer{Person: "grace", Open: true},
			author: `{"kind":"user","id":"frank"}`, target: "session:recipient", parties: `{person:frank,person:grace}`,
		},
		{
			name: "in a thread", viewer: Viewer{Person: "grace", Open: true}, answers: root,
			author: `{"kind":"user","id":"grace"}`, target: "session:recipient", parties: `{person:erin,person:frank,person:grace}`,
		},
		{
			name: "that names the same person", viewer: Viewer{Person: "grace"},
			author: `{"kind":"user","id":"grace"}`, target: "person:carol", parties: `{person:carol,person:grace}`,
		},
		{
			name: "from a credential of no person, for a session that its one user placed", viewer: Viewer{Open: true},
			author: `{"kind":"session","id":"writer"}`, target: "session:recipient", parties: `{}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			message := sendMessage(t, request, row.viewer, row.author, row.target, row.answers)
			wantStoredText(t, database, `select coalesce(project_key, 'no project') || ' ' || coalesce(parties::text, 'no parties') from messages where id::text = $1`, message, "no project "+row.parties)
		})
	}
}

func TestAGoingRunKeepsTheReadersOfTheSessionsItListed(t *testing.T) {
	t.Parallel()
	database, _ := openSessionHistoryStore(t)
	for _, row := range []struct {
		session, completeFrom, parties string
	}{
		{session: "listed without a history", parties: `true {}`},
		{session: "listed with a history", completeFrom: "-infinity", parties: `true {person:carol}`},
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
		_, err := request.Exec(ctx, statement)
		wantInsufficientPrivilege(t, statement+" in a request", err)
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
