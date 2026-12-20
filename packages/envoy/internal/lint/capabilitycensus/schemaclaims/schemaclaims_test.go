// Package schemaclaims proves, over the migrated test database, what the capability census's
// one-row stops claim of the schema. An INSERT ... RETURNING of one VALUES row into a table of
// capabilitycensus.OneRowInsertTables returns its row, since no trigger or rule of that table can
// drop it; an INSERT ... ON CONFLICT DO UPDATE into a table of capabilitycensus.OneRowUpsertTables
// also returns the row it updates on a conflict, since no BEFORE UPDATE row trigger or UPDATE rule
// can drop that one. A BEFORE row trigger drops the row by returning null, and a rule by doing
// instead something else, so a migration that adds either fails this package until its stop is
// read again.
package schemaclaims

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/lint/capabilitycensus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// keptRowTrigger is an enabled BEFORE row trigger, on an event a one-row stop's statement runs on
// its table, whose function returns the row it is given on every path, so it drops none: the
// trigger by its table and name, when it fires (triggerFires), the function it executes by its
// qualified name, and the md5 of that function's body (pg_proc.prosrc) as the migrated schema
// holds it, with why it keeps the row. A migration that replaces the function or points the
// trigger at another one changes what the pin names, and fails the check until the new body is
// read.
type keptRowTrigger struct {
	Table, Trigger, Fires, Function, BodyMD5, Reason string
}

var keptRowTriggers = []keptRowTrigger{
	{
		Table: "projects", Trigger: "projects_owner_from_default", Fires: "BEFORE INSERT FOR EACH ROW",
		Function: "public.projects_owner_from_default", BodyMD5: "00829235d0cb60e7c638f88ba41e04f4",
		Reason: "it sets new.owner to coalesce(new.owner, new.default_assignee) and returns new, its one path",
	},
}

func TestNoTriggerOrRuleDropsTheRowOfAOneRowInsert(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	faults, err := oneRowFaults(testwait.Context(t), database.Pool,
		capabilitycensus.OneRowInsertTables(), capabilitycensus.OneRowUpsertTables(), keptRowTriggers)
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range faults {
		t.Error(fault)
	}
}

// TestEachControlFailsTheOneRowInsertCheck runs the check on clones of the migrated schema, each
// changed in a way that can drop the row a one-row INSERT or upsert returns or that leaves a
// pinned trigger unread, or given a claim the database cannot hold. Each must fail with the fault
// it makes, and each that changes the clone must pass on it before its change.
func TestEachControlFailsTheOneRowInsertCheck(t *testing.T) {
	t.Parallel()
	inserts, upserts := capabilitycensus.OneRowInsertTables(), capabilitycensus.OneRowUpsertTables()
	type control struct {
		name             string
		inserts, upserts []string
		kept             []keptRowTrigger
		changes          []string
		want             string
	}
	dropsTheRow := func(event, table string) control {
		return control{
			name: "an unpinned BEFORE " + event + " row trigger on " + table, inserts: inserts, upserts: upserts, kept: keptRowTriggers,
			changes: []string{
				`create function public.schemaclaims_drop_row() returns trigger language plpgsql as $$ begin return null; end $$`,
				`create trigger schemaclaims_drop_row before ` + event + ` on ` + pgx.Identifier{"public", table}.Sanitize() +
					` for each row execute function public.schemaclaims_drop_row()`,
			},
			want: "the trigger schemaclaims_drop_row",
		}
	}
	doesNothing := func(event, table string) control {
		return control{
			name: "an " + event + " rule on " + table, inserts: inserts, upserts: upserts, kept: keptRowTriggers,
			changes: []string{`create rule schemaclaims_do_nothing as on ` + event + ` to ` + pgx.Identifier{"public", table}.Sanitize() + ` do instead nothing`},
			want:    "the rule schemaclaims_do_nothing",
		}
	}
	var controls []control
	for _, table := range inserts {
		controls = append(controls, dropsTheRow("INSERT", table), doesNothing("INSERT", table))
	}
	for _, table := range upserts {
		controls = append(controls, dropsTheRow("UPDATE", table), doesNothing("UPDATE", table))
	}
	for _, pin := range keptRowTriggers {
		timing, level, _ := strings.Cut(pin.Fires, " FOR EACH ")
		controls = append(controls,
			control{
				name: "the function of " + pin.Trigger + " replaced with one that returns null", inserts: inserts, upserts: upserts, kept: keptRowTriggers,
				changes: []string{`create or replace function ` + pin.Function + `() returns trigger language plpgsql as $$ begin return null; end $$`},
				want:    "the trigger " + pin.Trigger,
			},
			control{
				name: pin.Trigger + " pointed at another function", inserts: inserts, upserts: upserts, kept: keptRowTriggers,
				changes: []string{
					`create function public.schemaclaims_keep_row() returns trigger language plpgsql as $$ begin return new; end $$`,
					`drop trigger ` + pgx.Identifier{pin.Trigger}.Sanitize() + ` on ` + pgx.Identifier{"public", pin.Table}.Sanitize(),
					`create trigger ` + pgx.Identifier{pin.Trigger}.Sanitize() + ` ` + timing + ` on ` + pgx.Identifier{"public", pin.Table}.Sanitize() +
						` for each ` + level + ` execute function public.schemaclaims_keep_row()`,
				},
				want: "the trigger " + pin.Trigger,
			},
		)
	}
	controls = append(controls,
		control{
			name: "an INSERT table the database does not hold", inserts: []string{"schemaclaims_no_such_table"},
			want: "the database has no table public.schemaclaims_no_such_table",
		},
		control{
			name: "an upsert table the database does not hold", upserts: []string{"schemaclaims_no_such_table"},
			want: "the database has no table public.schemaclaims_no_such_table",
		},
		control{
			name: "a pin of a trigger the database does not hold",
			kept: []keptRowTrigger{{
				Table: "schemaclaims_no_such_table", Trigger: "schemaclaims_no_such_trigger", Fires: "BEFORE INSERT FOR EACH ROW",
				Function: "public.schemaclaims_no_such_function", Reason: "a pin no trigger matches",
			}},
			want: "keptRowTriggers pins the trigger schemaclaims_no_such_trigger",
		},
	)
	for _, row := range controls {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := testwait.Context(t)
			if len(row.changes) > 0 {
				faults, err := oneRowFaults(ctx, database.Pool, row.inserts, row.upserts, row.kept)
				if err != nil {
					t.Fatal(err)
				}
				if len(faults) > 0 {
					t.Fatalf("the check fails on the clone before its change:\n%s", strings.Join(faults, "\n"))
				}
			}
			for _, change := range row.changes {
				if _, err := database.Pool.Exec(ctx, change); err != nil {
					t.Fatalf("%s: %v", change, err)
				}
			}
			faults, err := oneRowFaults(ctx, database.Pool, row.inserts, row.upserts, row.kept)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, row.want) }) {
				t.Fatalf("no fault names %q; the check answered:\n%s", row.want, strings.Join(faults, "\n"))
			}
			for _, fault := range faults {
				t.Logf("fault: %s", fault)
			}
		})
	}
}

// rowEvent is an event a one-row stop's statement runs on its table, by which a BEFORE row trigger
// (tgtype's bit) or a rule (pg_rewrite.ev_type) of the table can drop the row the statement
// returns, and the claim the stop makes of the table, a format of the table's name.
type rowEvent struct {
	name    string
	trigger int16
	rule    string
	claim   string
}

var (
	insertEvent = rowEvent{name: "INSERT", trigger: triggerInsert, rule: "3",
		claim: "one-row INSERT table public.%s: an INSERT ... RETURNING of one VALUES row returns its row only where no BEFORE INSERT row trigger or INSERT rule of the table can drop it"}
	// An INSERT ... ON CONFLICT DO UPDATE that meets a conflict runs the table's BEFORE UPDATE row
	// triggers on the row it updates, and one that returns null leaves RETURNING no row.
	upsertEvent = rowEvent{name: "UPDATE", trigger: triggerUpdate, rule: "2",
		claim: "one-row upsert table public.%s: an INSERT ... ON CONFLICT DO UPDATE ... RETURNING returns the row it updates on a conflict only where no BEFORE UPDATE row trigger or UPDATE rule of the table can drop it"}
)

// oneRowFaults is each way a table can drop the row a one-row stop's statement returns, as the
// database q reads holds it: for a table of inserts, on INSERT, and for a table of upserts, on
// UPDATE, a table it does not hold, an enabled BEFORE row trigger on that event that no pin of
// kept names as it is, and a rule on that event. It also names each pin of kept that matches no
// such trigger, which would outlive what it was read for.
func oneRowFaults(ctx context.Context, q store.Queryer, inserts, upserts []string, kept []keptRowTrigger) ([]string, error) {
	var faults []string
	matched := make([]bool, len(kept))
	for _, claimed := range []struct {
		event  rowEvent
		tables []string
	}{{insertEvent, inserts}, {upsertEvent, upserts}} {
		event := claimed.event
		for _, table := range claimed.tables {
			claim := fmt.Sprintf(event.claim, table)
			var held bool
			if err := q.QueryRow(ctx, `
				select exists (
					select 1 from pg_class t join pg_namespace n on n.oid = t.relnamespace
					where n.nspname = 'public' and t.relname = $1 and t.relkind in ('r', 'p')
				)
			`, table).Scan(&held); err != nil {
				return nil, fmt.Errorf("read whether public.%s is a table: %w", table, err)
			}
			if !held {
				faults = append(faults, fmt.Sprintf("%s, and the database has no table public.%s", claim, table))
				continue
			}
			triggers, err := beforeRowTriggers(ctx, q, table, event)
			if err != nil {
				return nil, err
			}
			for _, trigger := range triggers {
				index := slices.IndexFunc(kept, func(pin keptRowTrigger) bool { return pin.Table == table && pin.Trigger == trigger.name })
				if index < 0 {
					faults = append(faults, fmt.Sprintf("%s, and the database has the trigger %s, which no pin of keptRowTriggers names: %s", claim, trigger.name, trigger.definition))
					continue
				}
				matched[index] = true
				pin := kept[index]
				if trigger.fires != pin.Fires || trigger.function != pin.Function || trigger.bodyMD5 != pin.BodyMD5 {
					faults = append(faults, fmt.Sprintf("%s, and the database has the trigger %s %s executing %s, whose body's md5 is %s, where keptRowTriggers pins %s executing %s with md5 %s: "+
						"read the function again, and pin it only where it returns the row on every path: %s",
						claim, trigger.name, trigger.fires, trigger.function, trigger.bodyMD5, pin.Fires, pin.Function, pin.BodyMD5, trigger.definition))
				}
			}
			rules, err := eventRules(ctx, q, table, event)
			if err != nil {
				return nil, err
			}
			for _, rule := range rules {
				faults = append(faults, fmt.Sprintf("%s, and the database has the rule %s: %s", claim, rule.name, rule.definition))
			}
		}
	}
	for index, pin := range kept {
		if !matched[index] {
			faults = append(faults, fmt.Sprintf("keptRowTriggers pins the trigger %s of public.%s, which is neither an enabled BEFORE INSERT row trigger of a one-row INSERT table "+
				"nor an enabled BEFORE UPDATE row trigger of a one-row upsert table the database holds: remove the pin", pin.Trigger, pin.Table))
		}
	}
	return faults, nil
}

type heldTrigger struct {
	name, fires, function, bodyMD5, definition string
}

// beforeRowTriggers reads the enabled BEFORE row triggers on event of public.table that the user
// made, not those Postgres makes for its own constraints (tgisinternal). A disabled trigger fires
// on no write; any other tgenabled fires on some.
func beforeRowTriggers(ctx context.Context, q store.Queryer, table string, event rowEvent) ([]heldTrigger, error) {
	rows, err := q.Query(ctx, `
		select tg.tgname::text, tg.tgtype, format('%s.%s', pn.nspname, p.proname), md5(p.prosrc), pg_get_triggerdef(tg.oid)
		from pg_trigger tg
		join pg_class t on t.oid = tg.tgrelid
		join pg_namespace n on n.oid = t.relnamespace
		join pg_proc p on p.oid = tg.tgfoid
		join pg_namespace pn on pn.oid = p.pronamespace
		where n.nspname = 'public' and t.relname = $1
		  and not tg.tgisinternal and tg.tgenabled <> 'D'
		  and tg.tgtype & $2 = $2
		order by tg.tgname
	`, table, triggerRow|triggerBefore|event.trigger)
	if err != nil {
		return nil, fmt.Errorf("read the BEFORE %s row triggers of public.%s: %w", event.name, table, err)
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (heldTrigger, error) {
		var trigger heldTrigger
		var tgtype int16
		err := row.Scan(&trigger.name, &tgtype, &trigger.function, &trigger.bodyMD5, &trigger.definition)
		trigger.fires = triggerFires(tgtype)
		return trigger, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the BEFORE %s row triggers of public.%s: %w", event.name, table, err)
	}
	return triggers, nil
}

// The bits of pg_trigger.tgtype (PostgreSQL's catalog/pg_trigger.h, TRIGGER_TYPE_*). A trigger
// with neither timing bit fires after.
const (
	triggerRow      int16 = 1 << 0
	triggerBefore   int16 = 1 << 1
	triggerInsert   int16 = 1 << 2
	triggerDelete   int16 = 1 << 3
	triggerUpdate   int16 = 1 << 4
	triggerTruncate int16 = 1 << 5
	triggerInstead  int16 = 1 << 6
)

// triggerFires is when a trigger of type tgtype fires, in the words of CREATE TRIGGER.
func triggerFires(tgtype int16) string {
	timing := "AFTER"
	switch {
	case tgtype&triggerBefore != 0:
		timing = "BEFORE"
	case tgtype&triggerInstead != 0:
		timing = "INSTEAD OF"
	}
	var events []string
	for _, event := range []struct {
		bit  int16
		name string
	}{{triggerInsert, "INSERT"}, {triggerDelete, "DELETE"}, {triggerUpdate, "UPDATE"}, {triggerTruncate, "TRUNCATE"}} {
		if tgtype&event.bit != 0 {
			events = append(events, event.name)
		}
	}
	level := "STATEMENT"
	if tgtype&triggerRow != 0 {
		level = "ROW"
	}
	return timing + " " + strings.Join(events, " OR ") + " FOR EACH " + level
}

type heldRule struct {
	name, definition string
}

// eventRules reads the rules on event of public.table, each of which can rewrite the write into
// something that returns no row. A view's _RETURN rule is a SELECT rule, never one of them.
func eventRules(ctx context.Context, q store.Queryer, table string, event rowEvent) ([]heldRule, error) {
	rows, err := q.Query(ctx, `
		select r.rulename::text, pg_get_ruledef(r.oid)
		from pg_rewrite r
		join pg_class t on t.oid = r.ev_class
		join pg_namespace n on n.oid = t.relnamespace
		where n.nspname = 'public' and t.relname = $1 and r.ev_type::text = $2 and r.rulename <> '_RETURN'
		order by r.rulename
	`, table, event.rule)
	if err != nil {
		return nil, fmt.Errorf("read the %s rules of public.%s: %w", event.name, table, err)
	}
	rules, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (heldRule, error) {
		var rule heldRule
		err := row.Scan(&rule.name, &rule.definition)
		return rule, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the %s rules of public.%s: %w", event.name, table, err)
	}
	return rules, nil
}
