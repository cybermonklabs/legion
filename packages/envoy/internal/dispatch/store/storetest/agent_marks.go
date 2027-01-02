package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AgentMarksApart names each person and session, as "login session", whose row of user_agents differs from the rows of
// user_agent_read, user_agent_state and user_agent_pin.
func AgentMarksApart(t testing.TB, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select login || ' ' || session_id from user_agents held
		full join (
			select * from user_agent_read
			full join user_agent_state using (login, session_id)
			full join user_agent_pin using (login, session_id)
		) older using (login, session_id)
		where (held.read_through, held.cleared_before, held.pinned_at)
			is distinct from (older.read_through, older.cleared_before, older.pinned_at)
		order by 1`)
	if err != nil {
		t.Fatalf("storetest: compare the marks on agents: %v", err)
	}
	apart, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("storetest: compare the marks on agents: %v", err)
	}
	return apart
}
