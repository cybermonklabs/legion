package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const closedToRequests = `(c.relrowsecurity and not ` + servesRequests + `
	and exists (select from pg_catalog.pg_policy rule where rule.polrelid = c.oid and rule.polpermissive
		and to_regrole('dispatch_app')::oid = any(rule.polroles)))`

const withClosedRelations = `with recursive closed as (
	select c.oid from pg_catalog.pg_class c
	where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and ` + closedToRequests + `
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
	if !slices.Contains(closed, "meaning_vectors_default") {
		t.Fatalf("the catalog's closed relations %q lack the default partition of the meaning vectors", closed)
	}
	policed := readNames(t, database.Pool, `select c.relname::text from pg_catalog.pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relrowsecurity`)
	for _, name := range policed {
		table, classed := RowSecurityClasses[name]
		if !classed {
			continue
		}
		if server := table.Class == RowSecurityServer; server != slices.Contains(closed, name) {
			t.Errorf("%s has class %s, and its policies close it to requests = %t", name, table.Class, !server)
		}
	}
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
		{"a new table that keeps the default rights", `create table public.closed_probe (id bigint primary key);
			alter table public.closed_probe enable row level security;
			create policy dispatch_row_security on public.closed_probe to dispatch_app using (false) with check (false)`,
			everyRightOn("closed_probe")},
		{"a partition made with no policy", `create table public.meaning_vectors_probe (like public.meaning_vectors including all);
			alter table public.meaning_vectors attach partition public.meaning_vectors_probe for values in ('PROBE')`,
			append(everyRightOn("meaning_vectors_probe"), "meaning_vectors_probe/policy")},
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
			if got := closedRelationFaults(t, tx); !slices.Equal(got, control.want) {
				t.Errorf("the proof finds %q, want %q", got, control.want)
			}
		})
	}
}
