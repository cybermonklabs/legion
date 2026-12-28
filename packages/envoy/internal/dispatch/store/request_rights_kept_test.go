package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// transportMigrations are the migrations of the release that judges each live and queued copy by its receiver. They
// take no step of public.dispatch_role_for_build, so a server of the release before works on under the role it has.
var transportMigrations = []int{20261227090000, 20261227150500, 20261227234000, 20261228043000, 20261228043001}

// requestRights is each right that a request's role has in the public schema, and each policy and row-security switch
// that decides what it reads there.
const requestRights = `
	with roles(role) as (values ('dispatch_app'), ('dispatch_open')),
	relations as (
		select c.oid, c.relname::text as name, c.relkind, c.relrowsecurity, c.relforcerowsecurity
		from pg_catalog.pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'S')
	)
	select format('%s: %s may %s', r.name, roles.role, held.privilege) from roles, relations r,
		unnest(array['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'REFERENCES', 'TRIGGER']) held(privilege)
		where r.relkind <> 'S' and has_table_privilege(roles.role, r.oid, held.privilege)
	union all
	select format('%s.%s: %s may %s', r.name, a.attname, roles.role, held.privilege) from roles, relations r
		join pg_catalog.pg_attribute a on a.attrelid = r.oid and a.attnum > 0 and not a.attisdropped,
		unnest(array['SELECT', 'INSERT', 'UPDATE', 'REFERENCES']) held(privilege)
		where r.relkind <> 'S' and has_column_privilege(roles.role, r.oid, a.attnum, held.privilege)
	union all
	select format('%s: %s may %s', r.name, roles.role, held.privilege) from roles, relations r,
		unnest(array['USAGE', 'SELECT', 'UPDATE']) held(privilege)
		where r.relkind = 'S' and has_sequence_privilege(roles.role, r.oid, held.privilege)
	union all
	select format('%s: %s may EXECUTE', p.oid::regprocedure, roles.role) from roles, pg_catalog.pg_proc p
		where p.pronamespace = 'public'::regnamespace and has_function_privilege(roles.role, p.oid, 'EXECUTE')
	union all
	select format('%s: row security %s, forced %s', r.name, r.relrowsecurity, r.relforcerowsecurity)
		from relations r where r.relkind in ('r', 'p')
	union all
	select format('%s: policy %s %s %s to %s using (%s) check (%s)', r.name, p.polname, p.polcmd, p.polpermissive,
			array(select case member when 0 then 'public' else member::regrole::text end from unnest(p.polroles) member order by 1),
			pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid))
		from relations r join pg_catalog.pg_policy p on p.polrelid = r.oid`

// lostRequestRights names what stood before a change and does not stand after it, and each policy that the change adds
// to a relation that stood before it.
func lostRequestRights(before, after []string) []string {
	stood, stands, relations := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, right := range before {
		stood[right] = true
		if relation, _, found := strings.Cut(right, ": row security "); found {
			relations[relation] = true
		}
	}
	for _, right := range after {
		stands[right] = true
	}
	lost := slices.DeleteFunc(slices.Clone(before), func(right string) bool { return stands[right] })
	for _, right := range after {
		relation, _, policy := strings.Cut(right, ": policy ")
		if policy && relations[relation] && !stood[right] {
			lost = append(lost, "added "+right)
		}
	}
	return lost
}

type rightsStep struct {
	name  string
	apply func(*testing.T)
}

// rightsLostIn applies each step and names what it changes for an earlier server. That server works between the steps
// too, so a right that one step takes and the next gives back is lost.
func rightsLostIn(t *testing.T, database *Store, steps []rightsStep) []string {
	t.Helper()
	var lost []string
	before := readNames(t, database.Pool, requestRights)
	for _, step := range steps {
		step.apply(t)
		after := readNames(t, database.Pool, requestRights)
		for _, right := range lostRequestRights(before, after) {
			lost = append(lost, step.name+": "+right)
		}
		before = after
	}
	return lost
}

func TestTheTransportMigrationsTakeNoRightFromAnEarlierServer(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, transportMigrations[0]))
	for _, version := range transportMigrations {
		through := func(version int) func(*testing.T) {
			return func(t *testing.T) {
				if err := database.migrateThrough(t.Context(), migrationFiles, version); err != nil {
					t.Fatal(err)
				}
			}
		}
		through(migrationBefore(t, version))(t)
		if lost := rightsLostIn(t, database, []rightsStep{{strconv.Itoa(version), through(version)}}); len(lost) != 0 {
			t.Errorf("a migration changes what the server of an earlier release works with: %q", lost)
		}
	}
	change := func(name, statement string) rightsStep {
		return rightsStep{name, func(t *testing.T) { changeRow(t, database, statement) }}
	}
	changeRow(t, database, `create table public.control_open (id bigint primary key)`)
	changeRow(t, database, `grant select on public.control_open to dispatch_app`)
	for _, control := range []struct {
		name  string
		steps []rightsStep
		want  string
	}{
		{"a right taken and given back", []rightsStep{
			change("take", `revoke insert on public.comments from dispatch_app, dispatch_open`),
			change("give", `grant insert on public.comments to dispatch_app, dispatch_open`),
		}, "take: comments: dispatch_app may INSERT"},
		{"a policy added", []rightsStep{change("add", `create policy control on public.comments as restrictive to dispatch_app using (false)`)},
			"add: added comments: policy control "},
		{"a policy changed", []rightsStep{change("alter", `alter policy dispatch_row_security on public.comments using (false)`)},
			"alter: comments: policy dispatch_row_security "},
		{"row security with no policy", []rightsStep{change("enable", `alter table public.control_open enable row level security`)},
			"enable: control_open: row security f, forced f"},
		{"row security forced on the owner", []rightsStep{change("force", `alter table public.control_open force row level security`)},
			"force: control_open: row security t, forced f"},
	} {
		lost := rightsLostIn(t, database, control.steps)
		if !slices.ContainsFunc(lost, func(right string) bool { return strings.HasPrefix(right, control.want) }) {
			t.Errorf("control, %s: the guard finds %q, want %q among them", control.name, lost, control.want)
		}
	}
}
