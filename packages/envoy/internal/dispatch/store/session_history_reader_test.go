package store

import (
	"flag"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

const sessionHistoryVersion = 20261229080204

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

func TestSessionHistoryIsCompleteFromOneMoment(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	setSessionHistory(t, database, "-infinity")
	for _, row := range []struct{ statement, state string }{
		{`insert into session_history_complete (complete_from) values (now())`, pgerrcode.UniqueViolation},
		{`insert into session_history_complete (singleton, complete_from) values (false, now())`, pgerrcode.CheckViolation},
		{`update session_history_complete set complete_from = null`, pgerrcode.NotNullViolation},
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
