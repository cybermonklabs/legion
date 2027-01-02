//go:build testhooks

package store

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const closedToRequests = `(c.relrowsecurity and not ` + policyServesRequests + `
	and exists (select from pg_catalog.pg_policy rule where rule.polrelid = c.oid and rule.polpermissive
		and to_regrole('dispatch_app')::oid = any(rule.polroles))
	or not has_any_column_privilege('dispatch_app', c.oid, 'select, insert, update') and not has_table_privilege('dispatch_app', c.oid, 'delete'))`

const withClosedRelations = `with recursive closed as (
	select c.oid from pg_catalog.pg_class c
	where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v') and ` + closedToRequests + `
	union
	select below.inhrelid from closed join pg_catalog.pg_inherits below on below.inhparent = closed.oid
)`

func closedRelations(t *testing.T, q Queryer) []string {
	t.Helper()
	return readNames(t, q, withClosedRelations+`
		select c.relname::text from closed join pg_catalog.pg_class c on c.oid = closed.oid`)
}

func closedRelationFaults(t *testing.T, q Queryer) []string {
	t.Helper()
	return readNames(t, q, withClosedRelations+`
		select c.relname::text || '/' || fault.name
		from closed join pg_catalog.pg_class c on c.oid = closed.oid
		cross join lateral (
			select 'policy' where not `+closedToRequests+`
			union all
			select held.privilege from unnest(array['SELECT', 'INSERT', 'UPDATE', 'DELETE']) held(privilege)
			where has_table_privilege('dispatch_app', c.oid, held.privilege)
		) fault(name)`)
}

func readNames(t *testing.T, q Queryer, statement string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), statement)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

func requireClosedToRequest(t *testing.T, tx pgx.Tx, table string) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), "select from "+pgx.Identifier{"public", table}.Sanitize())
		return err
	})
	if !refusedByPolicy(err) {
		t.Errorf("a request's read of %s returned %v, want it refused with SQLSTATE 42501", table, err)
	}
}

func everyRightOn(table string) []string {
	return []string{table + "/DELETE", table + "/INSERT", table + "/SELECT", table + "/UPDATE"}
}

func TestARequestHoldsNoRightOnATableItsPolicyCloses(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if faults := closedRelationFaults(t, database.Pool); len(faults) != 0 {
		t.Errorf("closed tables keep %q: revoke the request role's rights beside the false policy, and give a partition both", faults)
	}

	closed := closedRelations(t, database.Pool)
	if len(closed) == 0 {
		t.Fatal("the catalog names no closed table, so the classes are compared with nothing")
	}
	if faults := closedClassFaults(t, database.Pool); len(faults) != 0 {
		t.Errorf("the classes and the catalog close different tables: %q", faults)
	}
}

func closedClassFaults(t *testing.T, q Queryer) []string {
	t.Helper()
	closed := closedRelations(t, q)
	judged := append(slices.Collect(maps.Keys(rowSecurityClosed)), closed...)
	judged = append(judged, readNames(t, q, `select c.relname::text from pg_catalog.pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relrowsecurity`)...)
	slices.Sort(judged)
	var faults []string
	for _, name := range slices.Compact(judged) {
		table, classed := RowSecurityClasses[name]
		if want := table.Class == RowSecurityServer || table.Closed != ""; classed && want != slices.Contains(closed, name) {
			faults = append(faults, fmt.Sprintf("%s: class %s, closed by its class %t", name, table.Class, want))
		}
	}
	return faults
}

func TestARequestsReadOfEveryClosedTableIsRefused(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	closed := closedRelations(t, database.Pool)
	if len(closed) == 0 {
		t.Fatal("the catalog names no closed table, so no read is tried")
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(t.Context(), tx, Viewer{Person: "carol", Open: true}); err != nil {
			return err
		}
		for _, name := range closed {
			requireClosedToRequest(t, tx, name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheClosedTableProofFindsEachWayOneOpens(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, control := range []struct {
		name, change string
		want         []string
	}{
		{"a right given back", `grant select on public.text_tree_rebuild to dispatch_app`, []string{"text_tree_rebuild/SELECT"}},
		{"a right given back on a table that its class closes", `grant update (repo) on public.merge_bot_stagings to dispatch_app`,
			[]string{"merge_bot_stagings: class owned, closed by its class true"}},
		{"a new table that keeps the default rights", `create table public.closed_probe (id bigint primary key);
			alter table public.closed_probe enable row level security;
			create policy dispatch_row_security on public.closed_probe to dispatch_app using (false) with check (false)`,
			everyRightOn("closed_probe")},
		{"a partition made with no policy", `create table public.closed_whole (project_key text) partition by list (project_key);
			alter table public.closed_whole enable row level security;
			create policy dispatch_row_security on public.closed_whole to dispatch_app using (false) with check (false);
			revoke all on public.closed_whole from dispatch_app;
			create table public.closed_part partition of public.closed_whole for values in ('PROBE')`,
			append(everyRightOn("closed_part"), "closed_part/policy")},
	} {
		t.Run(control.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), control.change); err != nil {
				t.Fatal(err)
			}
			if got := append(closedRelationFaults(t, tx), closedClassFaults(t, tx)...); !slices.Equal(got, control.want) {
				t.Errorf("the proof finds %q, want %q", got, control.want)
			}
		})
	}
}

// closedNamesOfTriggers names each closed table, and each function that no request may call, whose name stands in a function
// that a write of a request runs with the request's own rights: a trigger's, or one that such a function calls. The write
// would fail there. A function that runs as its owner ends the walk, and so does a trigger on a table that no request writes.
const closedNamesOfTriggers = withClosedRelations + `, words as materialized (
	select distinct p.oid, word[1] as word from pg_catalog.pg_proc p
	cross join lateral regexp_matches(coalesce(pg_get_function_sqlbody(p.oid), p.prosrc), '\w+', 'g') word
	where p.pronamespace = 'public'::regnamespace and p.prokind = 'f' and not p.prosecdef
), run as (
	select g.tgfoid as oid from pg_catalog.pg_trigger g join pg_catalog.pg_proc p on p.oid = g.tgfoid
	where not g.tgisinternal and not p.prosecdef and g.tgtype & 28 <> 0
		and (has_any_column_privilege('dispatch_app', g.tgrelid, 'insert, update') or has_table_privilege('dispatch_app', g.tgrelid, 'delete'))
	union
	select called.oid from run join words using (oid) join pg_catalog.pg_proc called on called.proname = words.word
	where called.pronamespace = 'public'::regnamespace and not called.prosecdef
)
select run.oid::regproc::text || ' names ' || c.relname from run join words using (oid)
	join pg_catalog.pg_class c on c.relname = words.word join closed on closed.oid = c.oid
union
select run.oid::regproc::text || ' names ' || called.proname from run join words using (oid)
	join pg_catalog.pg_proc called on called.proname = words.word and called.oid <> run.oid
	where called.pronamespace = 'public'::regnamespace and called.prorettype <> 'trigger'::regtype
		and not has_function_privilege('dispatch_app', called.oid, 'execute')
order by 1`

func TestNoWriteOfARequestFiresATriggerThatReachesAClosedTableOrFunction(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if faults := readNames(t, database.Pool, closedNamesOfTriggers); len(faults) != 0 {
		t.Errorf("a request's write would fail in %q: run the trigger's function as its owner, or keep what it names open", faults)
	}

	const probe = `create table public.closed_probe (id bigint);
		alter table public.closed_probe enable row level security;
		create policy dispatch_row_security on public.closed_probe to dispatch_app using (false) with check (false);
		revoke all on public.closed_probe from dispatch_app;
		create function public.closed_probe_note() returns void language sql as 'insert into public.closed_probe values (1)';
		create function public.closed_probe_fire() returns trigger language plpgsql as 'begin perform public.closed_probe_note(); return null; end';
		create trigger closed_probe_fire after insert on public.comments for each row execute function public.closed_probe_fire()`
	for _, control := range []struct {
		name, change string
		want         []string
	}{
		{"a function that a trigger calls", "", []string{"closed_probe_note names closed_probe"}},
		{"a function that no request may call", `; revoke all on function public.closed_probe_note() from public`,
			[]string{"closed_probe_fire names closed_probe_note", "closed_probe_note names closed_probe"}},
		{"the trigger's function runs as its owner", `; alter function public.closed_probe_fire() security definer`, nil},
		{"no request writes the trigger's table", `; revoke insert, update, delete on public.comments from dispatch_app`, nil},
	} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), probe+control.change); err != nil {
				return err
			}
			if got := readNames(t, tx, closedNamesOfTriggers); !slices.Equal(got, control.want) {
				t.Errorf("control, %s: the walk finds %q, want %q", control.name, got, control.want)
			}
			return errRolledBack
		}); !errors.Is(err, errRolledBack) {
			t.Fatal(err)
		}
	}
}
