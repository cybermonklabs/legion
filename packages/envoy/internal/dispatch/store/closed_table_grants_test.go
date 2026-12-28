package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const closedToRequests = `(c.relrowsecurity
	and exists (select from pg_catalog.pg_policy rule where rule.polrelid = c.oid and rule.polpermissive
		and to_regrole('dispatch_app')::oid = any(rule.polroles))
	and not exists (select from pg_catalog.pg_policy rule where rule.polrelid = c.oid and rule.polpermissive
		and to_regrole('dispatch_app')::oid = any(rule.polroles)
		and (pg_get_expr(rule.polqual, rule.polrelid) is distinct from 'false'
			or coalesce(pg_get_expr(rule.polwithcheck, rule.polrelid), 'false') <> 'false')))`

// A partition counts as closed because its table is, so one that lacks the policy is still found.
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

// PostgreSQL refuses for a missing right and for a policy with one SQLSTATE, so only its words tell them apart.
const (
	rightIsMissing   = "permission denied for table "
	policyRefusesRow = "new row violates row-level security policy for table "
)

// serverTableFaults tries each right on the server table name as a request: first as the request is, which lacks the right,
// and then with every right, so that the policy alone stands before the rows. It needs a stored row, and takes each try
// back.
func serverTableFaults(t *testing.T, tx pgx.Tx, name string, viewer relationshipPolicyCase) []string {
	t.Helper()
	relation := pgx.Identifier{"public", name}.Sanitize()
	var row, column string
	if err := tx.QueryRow(t.Context(), `select to_jsonb(t)::text, (select quote_ident(attname) from pg_attribute
		where attrelid = $1::regclass and attnum > 0 and not attisdropped and attidentity <> 'a' order by attnum limit 1) from `+relation+` t limit 1`, relation).Scan(&row, &column); err != nil {
		t.Fatalf("read a stored row of %s: %v", name, err)
	}
	try := func(rights, statement string) (reached int64, answer error) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), rights); err != nil {
				return err
			}
			relationshipSetViewer(t, tx, viewer)
			tag, err := tx.Exec(t.Context(), statement)
			reached, answer = tag.RowsAffected(), err
			return errStampTried
		}); !errors.Is(err, errStampTried) {
			t.Fatal(err)
		}
		return reached, answer
	}
	refused := func(answer error, words string) bool {
		return answer != nil && strings.Contains(answer.Error(), words)
	}
	var faults []string
	for _, use := range []struct{ right, statement string }{
		{"select", `select from ` + relation},
		{"update", `update ` + relation + ` set ` + column + ` = ` + column},
		{"delete", `delete from ` + relation},
		{"insert", `insert into ` + relation + ` overriding system value select * from jsonb_populate_record(null::` + relation + `, ` + QuoteLiteral(row) + `)`},
	} {
		if reached, answer := try("", use.statement); !refused(answer, rightIsMissing+name) {
			faults = append(faults, fmt.Sprintf("%s without the right: %d rows, %v", use.right, reached, answer))
		}
		reached, answer := try(`grant select, insert, update, delete on `+relation+` to dispatch_app`, use.statement)
		held := answer == nil && reached == 0
		if use.right == "insert" {
			held = refused(answer, policyRefusesRow)
		}
		if !held {
			faults = append(faults, fmt.Sprintf("%s under the policy: %d rows, %v", use.right, reached, answer))
		}
	}
	return faults
}

func TestTheServerTableProofFindsARightAndAnOpenPolicy(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, control := range []struct {
		name, change string
		want         []string
	}{
		{"nothing opened", ``, nil},
		{"the rights given back", `grant select, update on public.key_fill_control to dispatch_app`,
			[]string{"select without the right", "update without the right"}},
		{"a policy that shows the rows", `alter policy dispatch_row_security on public.key_fill_control using (true)`,
			[]string{"select under the policy", "update under the policy", "delete under the policy"}},
		{"a policy that takes new rows", `alter policy dispatch_row_security on public.key_fill_control with check (true)`,
			[]string{"insert under the policy"}},
	} {
		t.Run(control.name, func(t *testing.T) {
			tx := relationshipProbeTransaction(t, database)
			graphRelationshipExec(t, tx, control.change)
			faults := serverTableFaults(t, tx, "key_fill_control", relationshipPolicyCase{person: "reader", open: true})
			found := make([]string, len(faults))
			for index, fault := range faults {
				found[index], _, _ = strings.Cut(fault, ":")
			}
			if !slices.Equal(found, control.want) {
				t.Errorf("the proof finds %q, want %q", faults, control.want)
			}
		})
	}
}

func TestARequestHoldsNoRightOnATableItsPolicyCloses(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ensure(t, database, 601)
	if faults := closedRelationFaults(t, database.Pool); len(faults) != 0 {
		t.Errorf("closed tables keep %q: revoke the request role's rights beside the false policy, and give a partition both", faults)
	}

	closed := closedRelations(t, database.Pool)
	if !slices.Contains(closed, "text_trees_v601") {
		t.Fatalf("the catalog's closed relations %q lack the partition a server just made", closed)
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
	ensure(t, database, 602)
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
		{"a right given back", `grant select on public.going_run_grants to dispatch_app`, []string{"going_run_grants/SELECT"}},
		{"a new table that keeps the default rights", `create table public.closed_probe (id bigint primary key);
			alter table public.closed_probe enable row level security;
			create policy dispatch_row_security on public.closed_probe to dispatch_app using (false) with check (false)`,
			everyRightOn("closed_probe")},
		{"a partition made with no policy", `create table public.text_trees_v603 (like public.text_trees including all);
			alter table public.text_trees attach partition public.text_trees_v603 for values from (603) to (604)`,
			append(everyRightOn("text_trees_v603"), "text_trees_v603/policy")},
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

func TestAServersTextTreePartitionTakesThePoliciesOfItsTable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ensure(t, database, 604)
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "text_trees")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		differences, err := contentPolicyDifferences(t.Context(), tx, "text_trees_v604", metadata.Policies)
		for _, difference := range differences {
			t.Error(difference)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheTextTreePartitionsThatStandTakeTheProtectionOfTheirTable(t *testing.T) {
	t.Parallel()
	const (
		version = 20261227064953
		name    = "20261227064953_text_tree_partition_access"
		access  = `select c.relname::text || ' secured=' || c.relrowsecurity || ' rights=' ||
				array(select held::text from unnest(c.relacl) held order by 1)::text || ' policies=' ||
				array(select format('%s %s %s %s using (%s) check (%s) %s', p.polname, p.polcmd, p.polpermissive, p.polroles,
						pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid), obj_description(p.oid, 'pg_policy'))
					from pg_catalog.pg_policy p where p.polrelid = c.oid order by 1)::text
			from pg_catalog.pg_class c
			where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
				and c.relname ~ '^text_trees_(legacy|v60[5-8])$'`
	)
	database := openMigratedTestStore(t, migrationBefore(t, version))
	changeRow(t, database, `create table public.text_trees_v605 (like public.text_trees including all);
		alter table public.text_trees attach partition public.text_trees_v605 for values from (605) to (606)`)
	insertTextTrees(t, database, 605, 2, "stored before the migration")
	changeRow(t, database, `create table public.text_trees_v606 (like public.text_trees including all)`)
	changeRow(t, database, `create table public.text_trees_v607 (like public.text_trees including all);
		alter table public.text_trees attach partition public.text_trees_v607 for values from (607) to (608);
		alter table public.text_trees_v607 enable row level security;
		create policy dispatch_row_security on public.text_trees_v607 to dispatch_app using (false) with check (false);
		create policy dispatch_other_roles on public.text_trees_v607 using (not (select public.dispatch_request_role()));
		comment on policy dispatch_row_security on public.text_trees_v607 is 'kept'`)
	changeRow(t, database, `create table public.text_trees_v608 (like public.text_trees including all);
		alter table public.text_trees attach partition public.text_trees_v608 for values from (608) to (609);
		alter table public.text_trees_v608 enable row level security;
		revoke insert, update, delete on public.text_trees_v608 from dispatch_app`)
	unprotected := append(everyRightOn("text_trees_v605"), "text_trees_v605/policy")
	detached := append(everyRightOn("text_trees_v606"), "text_trees_v606/policy")
	secured := append(everyRightOn("text_trees_v607"), "text_trees_v608/SELECT", "text_trees_v608/policy")
	if got, want := closedRelationFaults(t, database.Pool), slices.Concat(unprotected, secured); !slices.Equal(got, want) {
		t.Fatalf("before the migration the closed tables keep %q, want %q", got, want)
	}
	before := readNames(t, database.Pool, access)

	if err := database.migrate(t.Context(), migrationsThrough(t, version)); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `alter table public.text_trees attach partition public.text_trees_v606 for values from (606) to (607)`)
	ensure(t, database, 609)
	if got := closedRelationFaults(t, database.Pool); len(got) != 0 {
		t.Errorf("after the migration the closed tables keep %q, want nothing", got)
	}
	contentWant(t, database, `select count(*)::text from public.text_trees where version = 605`, "2")

	if err := runDownScript(t, database, name, psqlStops); err != nil {
		t.Fatal(err)
	}
	if after := readNames(t, database.Pool, access); !slices.Equal(after, before) {
		t.Errorf("the rollback leaves the partitions as %q, want %q", after, before)
	}
	if got, want := closedRelationFaults(t, database.Pool), slices.Concat(unprotected, detached, secured); !slices.Equal(got, want) {
		t.Errorf("after the rollback the closed tables keep %q, want %q and the partition made since still closed", got, want)
	}
}
