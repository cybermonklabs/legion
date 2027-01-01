package store

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

// ownerRunFaults names what a function run as its owner lacks: the owner's rights, the fixed search_path, without which a
// caller's own table or function can take the place of one that it names, or a closed right to call it.
func ownerRunFaults(t *testing.T, q Queryer, names []string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `select p.proname || ' ' || fault.what from pg_catalog.pg_proc p
		cross join lateral (values
			(not p.prosecdef, 'runs with its caller''s rights'),
			(not coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false), 'has no fixed search_path'),
			(exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) held where held.grantee = 0 and held.privilege_type = 'EXECUTE'), 'can be called by PUBLIC')
		) fault(found, what)
		where p.pronamespace = 'public'::regnamespace and p.proname = any($1::text[]) and fault.found order by 1`, names)
	if err != nil {
		t.Fatal(err)
	}
	faults, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return faults
}

// TestTheListedFunctionsAreSafeToRunAsTheirOwner holds each of ownerRunFunctions to the owner's rights, the fixed
// search_path and no call by PUBLIC. Each control takes one of them away.
func TestTheListedFunctionsAreSafeToRunAsTheirOwner(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, fault := range ownerRunFaults(t, database.Pool, ownerRunFunctions) {
		t.Errorf("after every migration %s: end with security definer, set search_path = pg_catalog, public, pg_temp and revoke all from public", fault)
	}

	for _, control := range []struct{ later, want string }{
		{`alter function public.check_states_owe_project() security invoker`, "check_states_owe_project runs with its caller's rights"},
		{`alter function public.check_states_owe_project() reset search_path`, "check_states_owe_project has no fixed search_path"},
		{`alter function public.check_states_owe_project() set search_path = public`, "check_states_owe_project has no fixed search_path"},
		{`grant execute on function public.check_states_owe_project() to public`, "check_states_owe_project can be called by PUBLIC"},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), control.later); err != nil {
			t.Fatal(err)
		}
		if faults := ownerRunFaults(t, tx, ownerRunFunctions); !slices.Equal(faults, []string{control.want}) {
			t.Errorf("control: after a migration with %q the catalogue shows %q, want %q", control.later, faults, control.want)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAFunctionMadeToRunAsItsOwnerCountsAsLostOnceReplaced: its create function alone said that it runs as its owner, so
// no alter function stands in any file to compare with.
func TestAFunctionMadeToRunAsItsOwnerCountsAsLostOnceReplaced(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	migrations := []pgmigrate.Migration{
		{Name: "1_make", SQL: `create function public.probe_made() returns integer language sql security definer as $$ select 1 $$;
			create function public.probe_made_again() returns integer language sql security definer as $$ select 1 $$;`},
		{Name: "2_replace", SQL: `create or replace function public.probe_made() returns integer language sql as $$ select 2 $$;
			create or replace function public.probe_made_again() returns integer language sql security definer as $$ select 2 $$;`},
	}
	for at, want := range [][]string{nil, {"probe_made"}} {
		execFixture(t, t.Context(), database, migrations[at].Name, migrations[at].SQL)
		given := slices.Collect(maps.Keys(functionsGivenToTheirOwner(migrations[:at+1])))
		if lost := functionsWithTheirCallersRights(t, database.Pool, given); !slices.Equal(lost, want) {
			t.Errorf("after %s %q count as lost, want %q", migrations[at].Name, lost, want)
		}
	}
}
