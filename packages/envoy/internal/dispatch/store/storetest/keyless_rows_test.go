//go:build testhooks

package storetest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const requestTables = `
	with rules as (
		select p.polrelid, p.polcmd, p.polpermissive, coalesce(pg_get_expr(p.polqual, p.polrelid), '') as using_rule,
			coalesce(pg_get_expr(p.polwithcheck, p.polrelid), pg_get_expr(p.polqual, p.polrelid), '') as check_rule
		from pg_policy p where to_regrole($1) = any(p.polroles)
	)
	select c.relname::text,
		array(select quote_ident(a.attname) from pg_attribute a
			where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attgenerated = '' order by a.attnum),
		array(select quote_ident(a.attname) from pg_attribute a
			where a.attrelid = c.oid and not a.attnotnull and a.attgenerated = '' and exists (
				select from pg_policy p join pg_depend d on d.classid = 'pg_policy'::regclass and d.objid = p.oid
				where p.polrelid = c.oid and d.refclassid = 'pg_class'::regclass and d.refobjid = c.oid and d.refobjsubid = a.attnum)
			order by a.attnum),
		(select quote_ident(a.attname) from pg_attribute a
			where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attgenerated = '' and a.attidentity <> 'a'
			order by a.attnotnull, a.attnum limit 1),
		r.inserts, r.updates, r.deletes, r.everybody, r.read_demands_keys, r.insert_demands_keys
	from pg_class c join lateral (
		select bool_or(polpermissive and polcmd in ('r', '*') and using_rule <> 'false') as reads,
			bool_or(polpermissive and polcmd in ('a', '*') and check_rule <> 'false') as inserts,
			bool_or(polpermissive and polcmd in ('w', '*') and using_rule <> 'false' and check_rule <> 'false') as updates,
			bool_or(polpermissive and polcmd in ('d', '*') and using_rule <> 'false') as deletes,
			bool_or(polpermissive and using_rule = 'true') as everybody,
			bool_or(polcmd in ('r', '*') and using_rule like '%(target_owner_required IS NOT NULL)%') as read_demands_keys,
			bool_or(polcmd = 'a' or polcmd = '*' and check_rule like '%(target_owner_required IS NOT NULL)%') as insert_demands_keys
		from rules where polrelid = c.oid) r on r.reads
	where c.relnamespace = 'public'::regnamespace and not c.relispartition
	order by c.relname`

type requestTable struct {
	Name                               string
	Columns, Keys                      []string
	Updated                            string
	Inserts, Updates, Deletes          bool
	Everybody                          bool
	ReadDemandsKeys, InsertDemandsKeys bool
}

type rowsReached struct{ Read, Updated, Deleted, Inserted int64 }

const onlyReadByRequests = "workflow_step_order"

func (table requestTable) reachedBy(ctx context.Context, tx pgx.Tx, viewer store.Viewer) (rowsReached, error) {
	name, columns := publicTable(table.Name), strings.Join(table.Columns, ", ")
	var reached rowsReached
	for _, command := range []struct {
		allowed   bool
		before    []string
		statement string
		rows      *int64
	}{
		{true, nil, "select from " + name, &reached.Read},
		{table.Updates, nil, "update " + name + " set " + table.Updated + " = " + table.Updated, &reached.Updated},
		{table.Deletes, nil, "delete from " + name, &reached.Deleted},
		{table.Inserts, []string{
			"create table public.keyless_copy as table " + name,
			"grant select on public.keyless_copy to " + store.RequestRole,
			"delete from " + name,
		}, "insert into " + name + " (" + columns + ") overriding system value select " + columns + " from public.keyless_copy", &reached.Inserted},
	} {
		if !command.allowed {
			continue
		}
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return reached, err
		}
		for _, statement := range append(command.before, "set local role "+store.RequestRole) {
			if err == nil {
				_, err = savepoint.Exec(ctx, statement)
			}
		}
		if err == nil {
			err = store.SetViewer(ctx, savepoint, viewer)
		}
		if err == nil {
			tag, refused := savepoint.Exec(ctx, command.statement)
			if !store.ReadSQLState(refused).Is(pgerrcode.InsufficientPrivilege) {
				*command.rows, err = tag.RowsAffected(), refused
			}
		}
		if undone := savepoint.Rollback(ctx); err == nil {
			err = undone
		}
		if err != nil {
			return reached, fmt.Errorf("%s: %w", command.statement, err)
		}
	}
	return reached, nil
}

func (table requestTable) everyRow(held int64) rowsReached {
	every := rowsReached{Read: held}
	if table.Updates {
		every.Updated = held
	}
	if table.Deletes {
		every.Deleted = held
	}
	if table.Inserts {
		every.Inserted = held
	}
	return every
}

// TestAFullMemberReachesARowWithoutKeysOnEveryTableAndALimitedMemberOnNone: a row stored before its table had keys has
// none until the key fill reaches it. While no project is private, a full member reads and writes such a row on each
// table that a request reaches, and a limited member never does. Beside a private project only the policies that demand
// a row's keys are asked, since their rows copy words; the event of a run is such a row only where it names an item.
func TestAFullMemberReachesARowWithoutKeysOnEveryTableAndALimitedMemberOnNone(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t)
	tx, catalog := prepared(t, ctx, conn)

	rows, err := tx.Query(ctx, requestTables, store.RequestRole)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[requestTable])
	if err != nil {
		t.Fatalf("read the tables that a request reads: %v", err)
	}
	onlyRead := slices.IndexFunc(listed, func(table requestTable) bool { return table.Name == onlyReadByRequests })
	if onlyRead < 0 {
		t.Fatalf("the catalog names no policy by which a request reads %s", onlyReadByRequests)
	}
	var writes bool
	if err := tx.QueryRow(ctx, `select has_any_column_privilege($1::name, $2::text, 'insert, update') or has_table_privilege($1::name, $2::text, 'delete')`,
		store.RequestRole, publicTable(onlyReadByRequests)).Scan(&writes); err != nil || writes {
		t.Errorf("%s may write %s: %t (%v), want a table that a request only reads", store.RequestRole, onlyReadByRequests, writes, err)
	}
	listed[onlyRead].Inserts, listed[onlyRead].Updates, listed[onlyRead].Deletes = false, false, false
	var tables []requestTable
	for _, table := range listed {
		held := catalog.protected[table.Name]
		if held.refused != nil || held.held == 0 {
			t.Errorf("the catalog alone makes no row for %s: %v", table.Name, held.refused)
			continue
		}
		if len(table.Keys) > 0 {
			emptied := "update " + publicTable(table.Name) + " set " + strings.Join(table.Keys, " = null, ") + " = null"
			if err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
				_, err := savepoint.Exec(ctx, emptied)
				return err
			}); err != nil {
				t.Errorf("%s holds no row without keys: %v", table.Name, err)
				continue
			}
		}
		tables = append(tables, table)
	}

	var projects []string
	if err := tx.QueryRow(ctx, `select array_agg(key order by key) from public.projects`).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	full := store.Viewer{Person: "full@example.com", Sees: projects, Open: true}
	limited := store.Viewer{Person: "limited@example.com"}
	reached := func(table requestTable, viewer store.Viewer) rowsReached {
		t.Helper()
		got, err := table.reachedBy(ctx, tx, viewer)
		if err != nil {
			t.Fatalf("%s as %s: %v", table.Name, viewer.Person, err)
		}
		return got
	}
	for _, table := range tables {
		want := table.everyRow(catalog.protected[table.Name].held)
		if got := reached(table, full); got != want {
			t.Errorf("%s: a full member reaches %+v of the rows without keys, want %+v", table.Name, got, want)
		}
		if got := reached(table, limited); got != (rowsReached{}) && !table.Everybody {
			t.Errorf("%s: a limited member reaches %+v of the rows without keys, want none", table.Name, got)
		}
	}

	demanding := slices.DeleteFunc(slices.Clone(tables), func(table requestTable) bool {
		return !table.ReadDemandsKeys && !table.InsertDemandsKeys
	})
	if len(demanding) == 0 {
		t.Fatal("no policy demands a row's keys, so the checks below would ask nobody")
	}
	if _, err := tx.Exec(ctx, `update public.going_events set name = 'item'`); err != nil {
		t.Fatal(err)
	}
	for _, table := range demanding {
		if got, want := reached(table, full), table.everyRow(catalog.protected[table.Name].held); got != want {
			t.Errorf("%s: a full member reaches %+v of the rows without keys that copy words, want %+v", table.Name, got, want)
		}
	}
	for _, control := range []struct{ policy, relation, clause, demand string }{
		{store.RowSecurityPolicyName, "going_request_sources", "using", `target_project_keys is not null`},
		{"dispatch_search_opened_hits_insert", "search_opened_hits", "with check", `maker_key = 'person:' || (select public.dispatch_viewer_person())`},
		{store.RowSecurityPolicyName, "going_events", "using", `project_key is not null or owner is not null`},
	} {
		at := slices.IndexFunc(demanding, func(table requestTable) bool { return table.Name == control.relation })
		if at < 0 {
			t.Errorf("control: the catalog names no policy of %s that demands keys", control.relation)
			continue
		}
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := savepoint.Exec(ctx, "alter policy "+control.policy+" on "+publicTable(control.relation)+" "+control.clause+" ("+control.demand+")"); err != nil {
			t.Fatalf("control: %v", err)
		}
		if got, want := reached(demanding[at], full), demanding[at].everyRow(catalog.protected[control.relation].held); got == want {
			t.Errorf("control: under a policy that lets no row without keys through, a full member still reaches all of %s", control.relation)
		}
		if err := savepoint.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := tx.Exec(ctx, `update public.projects set visibility = 'private' where key = $1`, projects[0]); err != nil {
		t.Fatal(err)
	}
	misses := store.Viewer{Person: "misses@example.com", Sees: projects[1:], Open: true}
	for _, table := range demanding {
		got := reached(table, misses)
		if table.ReadDemandsKeys && got.Read != 0 || table.InsertDemandsKeys && got.Inserted != 0 {
			t.Errorf("%s: a full member who misses a private project reaches %+v of the rows without keys, want none", table.Name, got)
		}
	}
}
