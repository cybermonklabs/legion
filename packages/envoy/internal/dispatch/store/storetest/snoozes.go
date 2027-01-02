package storetest

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SnoozesApart names each person and question whose snooze differs between user_threads and user_ask_snooze.
func SnoozesApart(t testing.TB, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select format('%s on %s: %s in user_ask_snooze, %s in user_threads',
		              coalesce(old.login, new.login), coalesce(old.ask_id, new.thread_id),
		              coalesce(old.snoozed_until::text, 'none'), coalesce(new.snoozed_until::text, 'none'))
		from user_ask_snooze old
		full join (select login, thread_id, snoozed_until from user_threads where snoozed_until is not null) new
		  on (new.login, new.thread_id) = (old.login, old.ask_id)
		where new.snoozed_until is distinct from old.snoozed_until
		order by 1`)
	if err != nil {
		t.Fatalf("storetest: compare the snoozes: %v", err)
	}
	apart, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("storetest: compare the snoozes: %v", err)
	}
	return apart
}
