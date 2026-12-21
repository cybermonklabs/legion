package schemaclaims

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/lint/capabilitycensus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestNoSchemaDeletesARowOfATableTheStopsLeanOn holds the migrated schema to each table Stops says
// which statements may delete the rows of (capabilitycensus.DeletedTables): no foreign key of the
// table deletes its row with the row it references, and no trigger function or rule deletes or
// truncates its rows, so a row goes only by a statement of the module, which the census reads.
func TestNoSchemaDeletesARowOfATableTheStopsLeanOn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	faults, err := schemaDeleteFaults(testwait.Context(t), database.Pool, capabilitycensus.DeletedTables())
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range faults {
		t.Error(fault)
	}
}

// TestEachControlFailsTheSchemaDeleteCheck runs the check on clones of the migrated schema given a
// foreign key that cascades a delete into asks, a trigger whose function deletes from it, and a
// rule that does: each must pass on its clone before its change and fail after it with the fault
// it makes.
func TestEachControlFailsTheSchemaDeleteCheck(t *testing.T) {
	t.Parallel()
	tables := capabilitycensus.DeletedTables()
	if !slices.Contains(tables, "asks") {
		t.Fatalf("no stop says which statements may delete the rows of asks, the table each control deletes from; the stops name %v", tables)
	}
	for _, row := range []struct {
		name    string
		changes []string
		want    string
	}{
		{
			name: "a foreign key of asks that cascades a delete",
			changes: []string{
				`create table public.schemaclaims_parent (id integer primary key)`,
				`alter table public.asks add column schemaclaims_parent integer references public.schemaclaims_parent (id) on delete cascade`,
			},
			want: "deletes a row of asks with the row of schemaclaims_parent it references",
		},
		{
			name: "a trigger whose function deletes from asks",
			changes: []string{
				`create table public.schemaclaims_other (id integer)`,
				`create function public.schemaclaims_drop() returns trigger language plpgsql as $$ begin delete from public.asks; return null; end $$`,
				`create trigger schemaclaims_drop after insert on public.schemaclaims_other for each row execute function public.schemaclaims_drop()`,
			},
			want: "the trigger schemaclaims_drop on schemaclaims_other runs public.schemaclaims_drop, which deletes rows of asks",
		},
		{
			name: "a rule that deletes from asks",
			changes: []string{
				`create table public.schemaclaims_other (id integer)`,
				`create rule schemaclaims_drop as on insert to public.schemaclaims_other do also delete from public.asks`,
			},
			want: "the rule schemaclaims_drop on schemaclaims_other deletes rows of asks",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := testwait.Context(t)
			faults, err := schemaDeleteFaults(ctx, database.Pool, tables)
			if err != nil {
				t.Fatal(err)
			}
			if len(faults) > 0 {
				t.Fatalf("the check fails on the clone before its change:\n%s", strings.Join(faults, "\n"))
			}
			for _, change := range row.changes {
				if _, err := database.Pool.Exec(ctx, change); err != nil {
					t.Fatalf("%s: %v", change, err)
				}
			}
			faults, err = schemaDeleteFaults(ctx, database.Pool, tables)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, row.want) }) {
				t.Fatalf("no fault names %q; the check answered:\n%s", row.want, strings.Join(faults, "\n"))
			}
		})
	}
}

// cascadeRead reads each foreign key of public.<$1> that deletes its row with the row it
// references (pg_constraint.confdeltype 'c'), by its name and the table it references.
const cascadeRead = `
	select c.conname, r.relname
	from pg_constraint c
	join pg_class t on t.oid = c.conrelid
	join pg_namespace n on n.oid = t.relnamespace
	join pg_class r on r.oid = c.confrelid
	where c.contype = 'f' and c.confdeltype = 'c' and n.nspname = 'public' and t.relname = $1
	order by c.conname`

// triggerRead reads each trigger of a table of schema public that is no constraint's own, with its
// table, its function and that function's source.
const triggerRead = `
	select tg.tgname, tc.relname, pn.nspname || '.' || p.proname, p.prosrc
	from pg_trigger tg
	join pg_class tc on tc.oid = tg.tgrelid
	join pg_namespace tn on tn.oid = tc.relnamespace
	join pg_proc p on p.oid = tg.tgfoid
	join pg_namespace pn on pn.oid = p.pronamespace
	where not tg.tgisinternal and tn.nspname = 'public'
	order by tc.relname, tg.tgname`

// ruleRead reads each rule of a table of schema public with its definition.
const ruleRead = `select rulename, tablename, definition from pg_rules where schemaname = 'public' order by tablename, rulename`

// deletes is a pattern of SQL that deletes or truncates rows of table: a delete from it, or a
// truncate whose list holds it, bare, under schema public, quoted or not.
func deletes(table string) *regexp.Regexp {
	name := regexp.QuoteMeta(table)
	return regexp.MustCompile(`(?i)\b(?:delete\s+from\s+(?:only\s+)?|truncate\s+(?:table\s+)?(?:only\s+)?(?:[\w."]+\s*(?:\*\s*)?,\s*)*)` +
		`(?:"?public"?\s*\.\s*)?(?:"` + name + `"|` + name + `\b)`)
}

// schemaDeleteFaults is each way the database q reads deletes a row of a table of tables itself:
// a foreign key of the table that cascades the delete of the row it references, and a trigger
// function or a rule whose SQL deletes or truncates its rows.
func schemaDeleteFaults(ctx context.Context, q store.Queryer, tables []string) ([]string, error) {
	var faults []string
	claim := func(table string) string {
		return "a stop leans on no statement but the module's deleting a row of " + table + " (capabilitycensus.DeletedTables)"
	}
	for _, table := range tables {
		rows, err := q.Query(ctx, cascadeRead, table)
		if err != nil {
			return nil, fmt.Errorf("read the cascading foreign keys of %s: %w", table, err)
		}
		for rows.Next() {
			var name, referenced string
			if err := rows.Scan(&name, &referenced); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read a cascading foreign key of %s: %w", table, err)
			}
			faults = append(faults, fmt.Sprintf("%s, and its foreign key %s deletes a row of %s with the row of %s it references: make its delete "+
				"action NO ACTION or RESTRICT, or read the stops again", claim(table), name, table, referenced))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the cascading foreign keys of %s: %w", table, err)
		}
	}
	type definition struct{ what, sql string }
	var definitions []definition
	rows, err := q.Query(ctx, triggerRead)
	if err != nil {
		return nil, fmt.Errorf("read the triggers: %w", err)
	}
	for rows.Next() {
		var trigger, on, function, source string
		if err := rows.Scan(&trigger, &on, &function, &source); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read a trigger: %w", err)
		}
		definitions = append(definitions, definition{what: "the trigger " + trigger + " on " + on + " runs " + function + ", which", sql: source})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the triggers: %w", err)
	}
	rows, err = q.Query(ctx, ruleRead)
	if err != nil {
		return nil, fmt.Errorf("read the rules: %w", err)
	}
	for rows.Next() {
		var rule, on, sql string
		if err := rows.Scan(&rule, &on, &sql); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read a rule: %w", err)
		}
		definitions = append(definitions, definition{what: "the rule " + rule + " on " + on, sql: sql})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rules: %w", err)
	}
	for _, table := range tables {
		pattern := deletes(table)
		for _, each := range definitions {
			if pattern.MatchString(each.sql) {
				faults = append(faults, fmt.Sprintf("%s, and %s deletes rows of %s: take the delete out, or read the stops again", claim(table), each.what, table))
			}
		}
	}
	return faults, nil
}
