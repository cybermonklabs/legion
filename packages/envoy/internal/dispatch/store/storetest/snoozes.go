package storetest

import (
	"testing"
	"time"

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

// PutAside writes login's snooze of ask until a time, as the program stores it, without a check of the time.
func PutAside(t testing.TB, database *store.Store, login, ask string, until time.Time) {
	t.Helper()
	stored, err := database.Pool.Exec(t.Context(), `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, snoozed_until)
		select $1, a.id, 'ask', coalesce(i.project_key, d.project_key), a.issue_key,
		       case when a.issue_key is null then a.artifact_id end, $3
		from asks a
		left join issues i on i.key = a.issue_key
		left join artifacts d on d.id = a.artifact_id
		where a.id = $2
		on conflict (login, thread_id) do update set snoozed_until = excluded.snoozed_until`, login, ask, until)
	if err != nil || stored.RowsAffected() != 1 {
		t.Fatalf("storetest: put %s aside for %s: stored %d rows, %v", ask, login, stored.RowsAffected(), err)
	}
}
