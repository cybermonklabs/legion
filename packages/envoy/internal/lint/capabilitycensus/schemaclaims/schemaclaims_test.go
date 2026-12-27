package schemaclaims

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/lint/capabilitycensus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

func readCensus(t testing.TB) capabilitycensus.Census {
	t.Helper()
	census, err := capabilitycensus.Read(filepath.Join(testcheckout.RepositoryRoot(t), "packages/envoy/internal/dispatch/api"))
	if err != nil {
		t.Fatalf("read census tables: %v", err)
	}
	return census
}

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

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
	census := readCensus(t)
	inserts, upserts := census.OneRowInsertTables(), census.OneRowUpsertTables()
	if len(inserts) == 0 || len(upserts) == 0 {
		t.Fatalf("census one-row tables are empty (inserts %d, upserts %d)", len(inserts), len(upserts))
	}
	database := storetest.Open(t)
	faults, err := oneRowFaults(testwait.Context(t), database.Pool, inserts, upserts, keptRowTriggers)
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range faults {
		t.Error(fault)
	}
}

func TestEachControlFailsTheOneRowInsertCheck(t *testing.T) {
	t.Parallel()
	census := readCensus(t)
	inserts, upserts := census.OneRowInsertTables(), census.OneRowUpsertTables()
	if len(inserts) == 0 || len(upserts) == 0 {
		t.Fatalf("census one-row tables are empty (inserts %d, upserts %d)", len(inserts), len(upserts))
	}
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

type rowEvent struct {
	name    string
	trigger int16
	rule    string
	claim   string
}

var (
	insertEvent = rowEvent{name: "INSERT", trigger: triggerInsert, rule: "3",
		claim: "one-row INSERT table public.%s: an INSERT ... RETURNING of one VALUES row returns its row only where no BEFORE INSERT row trigger or INSERT rule of the table can drop it"}
	upsertEvent = rowEvent{name: "UPDATE", trigger: triggerUpdate, rule: "2",
		claim: "one-row upsert table public.%s: an INSERT ... ON CONFLICT DO UPDATE ... RETURNING returns the row it updates on a conflict only where no BEFORE UPDATE row trigger or UPDATE rule of the table can drop it"}
)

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

const (
	triggerRow      int16 = 1 << 0
	triggerBefore   int16 = 1 << 1
	triggerInsert   int16 = 1 << 2
	triggerDelete   int16 = 1 << 3
	triggerUpdate   int16 = 1 << 4
	triggerTruncate int16 = 1 << 5
	triggerInstead  int16 = 1 << 6
)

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
