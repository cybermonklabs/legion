package store

import (
	"testing"
)

const sessionHistoryVersion = 20261225193553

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
