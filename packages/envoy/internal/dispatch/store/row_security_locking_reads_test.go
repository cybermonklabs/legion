package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type lockingRead struct{ Function, Statement string }

var issueKeyLockingReads = []lockingRead{
	{"events_issue_sessions_inserted", "select new.issue_key, new.actor->>'id', new.created_at from public.issues issue where issue.key = new.issue_key and exists (select from public.events event where event.id = new.id) for key share of issue on conflict (issue_key, session_id) do update set first_at = excluded.first_at where excluded.first_at < public.issue_sessions.first_at"},
	{"recompute_issue_session", "select issue.key, p_session_id, 'infinity'::timestamptz from public.issues issue where issue.key = p_issue_key for key share of issue on conflict (issue_key, session_id) do update set first_at = public.issue_sessions.first_at"},
}

func unsafeLockingReads(t *testing.T, q Queryer) []lockingRead {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select p.proname::text, regexp_replace(m[1], '\s+', ' ', 'g')
		from pg_catalog.pg_proc p
		cross join lateral (select p.prosrc || coalesce(pg_get_function_sqlbody(p.oid), '') as body) f
		cross join lateral regexp_matches(f.body, '(select\s+(?!1\s)[^;]*?\sfor key share[^;]*);', 'gi') m
		where p.pronamespace = 'public'::regnamespace and m[1] !~* 'perform 1'
			and not exists (
				select from regexp_matches(f.body, '(perform\s+1\s+from\s[^;]*);', 'gi') performed
				where right(performed[1], length(m[1])) = m[1])
		order by 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lockingRead])
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(reads, func(read lockingRead) bool { return slices.Contains(issueKeyLockingReads, read) })
}

// TestNoFunctionReadsProtectionInTheStatementThatLocksItsRow: a statement that waits for a row's
// lock can answer from the snapshot it took before the wait, so a function that reads protection
// there can store the keys that the change it waited for replaced. The statements of
// issueKeyLockingReads take only an issue's key from the row they lock, and that never changes.
func TestNoFunctionReadsProtectionInTheStatementThatLocksItsRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if reads := unsafeLockingReads(t, database.Pool); len(reads) > 0 {
		t.Errorf("functions read columns in the statement that locks the row: %q: lock with perform 1, then read in the next statement", reads)
	}

	var recompute string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.recompute_issue_session(text, text)'::regprocedure)`).Scan(&recompute); err != nil {
		t.Fatal(err)
	}
	for _, control := range []struct{ function, definition string }{
		{"dispatch_stamp_search_opened_hit", `create or replace function public.dispatch_stamp_search_opened_hit() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  select r.filter_project_keys, r.filter_projects_truncated, r.maker_key, r.maker_project_key
    into new.filter_project_keys, new.filter_projects_truncated, new.maker_key, new.maker_project_key
    from public.search_records r where r.id = new.search_id for key share;
  if not found then raise foreign_key_violation using message = 'the search record is missing'; end if;
  return new;
end
$$`},
		{"recompute_issue_session", strings.Replace(recompute, "select issue.key,", "select issue.project_key,", 1)},
	} {
		t.Run(control.function, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), control.definition); err != nil {
				t.Fatal(err)
			}
			if reads := unsafeLockingReads(t, tx); !slices.ContainsFunc(reads, func(read lockingRead) bool { return read.Function == control.function }) {
				t.Errorf("the test does not see that %s reads protection as it locks the row: %q", control.function, reads)
			}
		})
	}
}
