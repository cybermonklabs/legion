package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// installedGuardDatabase reuses the bounded-write fixture and installs helper functions, a
// domain, an operator and a collation. Its unread trigger bodies and guard/default functions
// fail if executed; the census must never call them while deciding.
func installedGuardDatabase(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	conn := boundedWritesDatabase(t, ctx)
	if _, err := conn.Exec(ctx, `
		create function guard_body() returns trigger language plpgsql as $$
		begin raise exception 'an unread trigger body ran'; end $$;
		create function guard_function() returns boolean language plpgsql volatile as $$
		begin raise exception 'a guard function ran during the proof'; end $$;
		create function guard_default() returns text language plpgsql volatile as $$
		begin raise exception 'a default ran during the proof'; end $$;
		create function guard_rewrite() returns trigger language plpgsql as $$
		begin new.kind := 'copied_from'; return new; end $$;
		create function guard_statement() returns trigger language plpgsql as $$
		begin return null; end $$;
		create domain guard_domain as text check (value is null or guard_function());
		create function guard_equal(text, text) returns boolean language sql immutable as 'select true';
		create operator public.= (leftarg = text, rightarg = text, function = guard_equal);
		create collation guard_collation (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
	`); err != nil {
		t.Fatalf("install guard proof helpers: %v", err)
	}
	return conn
}

// checkNonFiring holds table, as the census of entry read it, to want, the unreviewed triggers the
// proof showed cannot run, in name order, each with its reason: its nonFiringTriggers, each one of
// its enabled Triggers, and the report, which prints each as its name and then its reason in
// parentheses and no other enabled trigger so, a reviewed one among them. It answers the report.
func checkNonFiring(t *testing.T, entry MigrationCensus, table TableCensus, want ...nonFiringTrigger) string {
	t.Helper()
	if !slices.Equal(table.nonFiringTriggers, want) {
		t.Errorf("%s's non-firing triggers are %+v, want %+v", table.Name, table.nonFiringTriggers, want)
	}
	var out strings.Builder
	(&Report{VersionTable: "schema_migrations", TableLimit: 1, Pending: []MigrationCensus{entry}}).Write(&out)
	report := out.String()
	for _, trigger := range want {
		if !slices.Contains(table.Triggers, trigger.name) {
			t.Errorf("%s is not among %s's enabled triggers %q", trigger.name, table.Name, table.Triggers)
		}
	}
	for _, trigger := range table.Triggers {
		at := slices.IndexFunc(want, func(proved nonFiringTrigger) bool { return proved.name == trigger })
		switch {
		case at >= 0 && !strings.Contains(report, trigger+" ("+want[at].reason+")"):
			t.Errorf("the report does not say %s cannot run %s:\n%s", trigger, want[at].reason, report)
		case at < 0 && strings.Contains(report, trigger+" ("):
			t.Errorf("the report attributes %s, which the proof did not show cannot run:\n%s", trigger, report)
		}
	}
	return report
}

// runAdmitted runs sql, a migration the census admitted, on conn in a transaction it rolls back,
// where an unread body that runs raises (guard_body), so a false proof fails here.
func runAdmitted(t *testing.T, ctx context.Context, conn *pgx.Conn, sql string) {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatalf("Postgres rejected the admitted migration: %v", err)
	}
}

// The proof follows installed guards, SQL's three-valued logic and every VALUES row, not names,
// and reads a guard's column by its physical attnum. Admitted statements also run against
// Postgres, where an accidentally firing body raises. The subtests share one database and run one
// after another, each over a table it makes again.
func TestCensusProvesInstalledInsertGuardsForEveryRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedGuardDatabase(t, ctx)
	// judge takes the census of sql, one migration of an insert into guarded, whose one enabled
	// trigger is installed_guard, and holds it to admit: an admission whose report says
	// installed_guard cannot run by guard, and which Postgres then runs without the trigger's body
	// raising; or a refusal that names installed_guard and each of says.
	judge := func(t *testing.T, sql string, admit bool, says []string) {
		t.Helper()
		entry := censusOf(t, ctx, conn, []string{sql})[0]
		table, ok := tableNamed(entry, "guarded")
		if !ok || !table.Exists || table.Bytes <= 1 {
			t.Fatalf("guarded must be above the one-byte limit: %+v, found %v", table, ok)
		}
		if !admit {
			if table.BoundedWrites != 0 || !refusalSays(entry, "installed_guard") {
				t.Fatalf("want a refusal naming installed_guard, got %+v", entry)
			}
			for _, identifies := range says {
				if !refusalSays(entry, identifies) {
					t.Fatalf("the refusal must identify %q: %+v", identifies, entry)
				}
			}
			return
		}
		if len(entry.Refusals) != 0 || entry.TableSizeExemption != "" || table.BoundedWrites != 1 ||
			!slices.Equal(table.Triggers, []string{"installed_guard"}) {
			t.Fatalf("want one bounded write beside installed_guard, got %+v, table %+v", entry, table)
		}
		if report := checkNonFiring(t, entry, table, nonFiringTrigger{name: "installed_guard", reason: nonFiringByGuard}); !strings.Contains(report, "admitted for bounded writes") {
			t.Fatalf("admission is not consumer-visible:\n%s", report)
		}
		runAdmitted(t, ctx, conn, sql)
	}

	// The enabled-trigger inventory: a table and trigger names of the fixture's own hold an enabled
	// trigger of each class the proof tells apart (row and statement, BEFORE and AFTER, INSERT and
	// other events, reviewed and unread bodies) beside a disabled one, and each VALUES row is safe,
	// one by SQL NULL and one by FALSE. The catalog's enabled entries must be exactly the entries the
	// rows exercise, each of its class, and the census must consider every one and say how each
	// unread row trigger cannot run.
	t.Run("catalog-inventory", func(t *testing.T) {
		if _, err := conn.Exec(ctx, `drop table if exists inventoried cascade;
			create table inventoried (kind text, target text);
			insert into inventoried values ('seed', 'value');
			create trigger a_before_guard before insert on inventoried for each row when (new.target = 'ask') execute function guard_body();
			create trigger b_after_guard after insert or update on inventoried for each row when (new.kind is null) execute function guard_body();
			create trigger c_after_update after update on inventoried for each row execute function guard_body();
			create trigger d_before_delete before delete on inventoried for each row execute function guard_body();
			create trigger e_reviewed_statement after insert on inventoried for each statement execute function guard_statement();
			create trigger f_reviewed_row after insert on inventoried for each row execute function guard_statement();
			create trigger g_disabled after insert on inventoried for each row execute function guard_body();
			alter table inventoried disable trigger g_disabled`); err != nil {
			t.Fatal(err)
		}
		exercised := []struct {
			name     string
			mask     int32
			reviewed bool
			// nonFiring is how the proof shows the trigger cannot run; "" for a reviewed one.
			nonFiring string
		}{
			{"a_before_guard", 1 | 2 | 4, false, nonFiringByGuard},
			{"b_after_guard", 1 | 4 | 16, false, nonFiringByGuard},
			{"c_after_update", 1 | 16, false, nonFiringByEvent},
			{"d_before_delete", 1 | 2 | 8, false, nonFiringByEvent},
			{"e_reviewed_statement", 4, true, ""},
			{"f_reviewed_row", 1 | 4, true, ""},
		}
		var names []string
		var masks []int32
		if err := conn.QueryRow(ctx, `select array_agg(tgname::text order by tgname), array_agg(tgtype::int order by tgname)
			from pg_trigger where tgrelid = 'inventoried'::regclass and not tgisinternal and tgenabled <> 'D'`).Scan(&names, &masks); err != nil {
			t.Fatal(err)
		}
		if len(names) != len(exercised) || len(masks) != len(exercised) {
			t.Fatalf("the catalog's enabled triggers %q (masks %v) are not the %d the rows exercise", names, masks, len(exercised))
		}
		classOf := func(holds bool, class, other string) string {
			if holds {
				return class
			}
			return other
		}
		covered := map[string]bool{}
		reviewed := slices.Clone(reviewedTriggers)
		var want []nonFiringTrigger
		for i, trigger := range exercised {
			if names[i] != trigger.name || masks[i] != trigger.mask {
				t.Fatalf("the catalog's enabled trigger %d is %s of mask %d, where the rows exercise %s of mask %d", i+1, names[i], masks[i], trigger.name, trigger.mask)
			}
			for _, class := range []string{classOf(trigger.mask&1 != 0, "row", "statement"), classOf(trigger.mask&2 != 0, "before", "after"),
				classOf(trigger.mask&4 != 0, "insert", "non-insert"), classOf(trigger.reviewed, "reviewed", "unread")} {
				covered[class] = true
			}
			if trigger.reviewed {
				reviewed = append(reviewed, reviewedTrigger{table: "inventoried", trigger: trigger.name, bounded: "it returns null and reads no table"})
			} else {
				want = append(want, nonFiringTrigger{name: trigger.name, reason: trigger.nonFiring})
			}
		}
		if len(covered) != 8 {
			t.Fatalf("the enabled triggers cover only the classes %v of row, statement, before, after, insert, non-insert, reviewed and unread", covered)
		}
		const sql = "insert into inventoried (kind, target) values ('waits_on_person', null), ('other', 'value')"
		entry := censusReviewing(t, ctx, conn, []string{sql}, reviewed)[0]
		table, ok := tableNamed(entry, "inventoried")
		if !ok || table.Bytes <= 1 || len(entry.Refusals) != 0 || table.BoundedWrites != 1 || !slices.Equal(table.Triggers, names) {
			t.Fatalf("want one bounded write considering every enabled trigger %q, got %+v, table %+v", names, entry, table)
		}
		checkNonFiring(t, entry, table, want...)
		runAdmitted(t, ctx, conn, sql)
	})

	for _, row := range []struct {
		name, guard, values string
		admit               bool
		says                []string
	}{
		{"equal false", "new.kind = 'copied_from'", "'waits_on_person', 'value', now()", true, nil},
		{"equal true", "new.kind = 'copied_from'", "'copied_from', 'ask', now()", false, nil},
		{"unequal false", "new.kind <> 'waits_on_person'", "'waits_on_person', 'value', now()", true, nil},
		{"unequal true", "new.kind <> 'copied_from'", "'waits_on_person', 'value', now()", false, nil},
		{"equal SQL null", "new.kind = 'copied_from'", "null, 'value', now()", true, nil},
		{"unequal SQL null", "new.kind <> 'copied_from'", "null, 'value', now()", true, nil},
		{"in false", "new.kind in ('copied_from', 'other')", "'waits_on_person', 'value', now()", true, nil},
		{"in true", "new.kind in ('copied_from', 'other')", "'copied_from', 'value', now()", false, nil},
		{"in SQL null", "new.kind in ('copied_from', null)", "'waits_on_person', 'value', now()", true, nil},
		{"in true despite null", "new.kind in (null, 'copied_from')", "'copied_from', 'value', now()", false, nil},
		{"not in false", "new.kind not in ('copied_from', 'other')", "'copied_from', 'value', now()", true, nil},
		{"not in true", "new.kind not in ('copied_from', 'other')", "'waits_on_person', 'value', now()", false, nil},
		{"not in SQL null", "not (new.kind in ('copied_from', null))", "'waits_on_person', 'value', now()", true, nil},
		{"not in false despite null", "new.kind not in (null, 'copied_from')", "'copied_from', 'value', now()", true, nil},
		{"is null false", "new.kind is null", "'waits_on_person', 'value', now()", true, nil},
		{"is null true", "new.kind is null", "null, 'value', now()", false, nil},
		{"is not null false", "new.kind is not null", "null, 'value', now()", true, nil},
		{"is not null true", "new.kind is not null", "'waits_on_person', 'value', now()", false, nil},
		{"and false", "new.kind = 'copied_from' and new.target = 'ask'", "'waits_on_person', 'ask', now()", true, nil},
		{"and true", "new.kind = 'copied_from' and new.target = 'ask'", "'copied_from', 'ask', now()", false, nil},
		{"and null false", "new.kind = 'copied_from' and new.target = 'ask'", "null, 'value', now()", true, nil},
		{"and null true", "new.kind = 'copied_from' and new.target = 'ask'", "null, 'ask', now()", true, nil},
		{"or false", "new.kind = 'copied_from' or new.target = 'ask'", "'waits_on_person', 'value', now()", true, nil},
		{"or true", "new.kind = 'copied_from' or new.target = 'ask'", "'waits_on_person', 'ask', now()", false, nil},
		{"or null false", "new.kind = 'copied_from' or new.target = 'ask'", "null, 'value', now()", true, nil},
		{"or null true", "new.kind = 'copied_from' or new.target = 'ask'", "null, 'ask', now()", false, nil},
		{"not false", "not (new.kind = 'waits_on_person')", "'waits_on_person', 'value', now()", true, nil},
		{"not true", "not (new.kind = 'copied_from')", "'waits_on_person', 'value', now()", false, nil},
		{"not null", "not (new.kind = 'copied_from')", "null, 'value', now()", true, nil},
		{"identity text cast", "new.kind = 'copied_from'", "'waits_on_person'::pg_catalog.text, 'value', current_timestamp", true, nil},
		{"every row false", "new.kind = 'copied_from'", "'waits_on_person', 'value', now()), ('other', 'ask', now()", true, nil},
		{"one firing row", "new.kind = 'copied_from'", "'waits_on_person', 'value', now()), ('copied_from', 'ask', now()", false, []string{"VALUES row 2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, `drop table if exists guarded cascade;
				create table guarded (kind text, target text, stamp timestamptz);
				insert into guarded values ('seed', 'value', now());
				create trigger installed_guard after insert on guarded for each row when (`+row.guard+`) execute function guard_body()`); err != nil {
				t.Fatal(err)
			}
			judge(t, "insert into guarded (kind, target, stamp) values ("+row.values+") on conflict do nothing", row.admit, row.says)
		})
	}

	// A guard's VAR names its column by physical attnum, which neither the insert's column list nor
	// the positions of the table's active columns give. One table holds its columns in another
	// physical order than the insert names them; the other has a dropped column before the guard
	// column kind, so kind's attnum is 3 and its active position 2, beside decoy at attnum 4. Each
	// safe and firing candidate gives kind and its neighbour opposing values, so reading the wrong
	// column turns the verdict.
	for _, row := range []struct {
		name, table, sql string
		admit            bool
	}{
		{"physical column order safe", "create table guarded (stamp timestamptz, target text, kind text); insert into guarded (kind, target) values ('seed', 'value')",
			"insert into guarded (kind, target) values ('waits_on_person', 'copied_from')", true},
		{"physical column order firing", "create table guarded (stamp timestamptz, target text, kind text); insert into guarded (kind, target) values ('seed', 'value')",
			"insert into guarded (kind, target) values ('copied_from', 'waits_on_person')", false},
		{"dropped column gap safe", "create table guarded (id int, obsolete text, kind text, decoy text); alter table guarded drop column obsolete; insert into guarded values (1, 'seed', 'seed')",
			"insert into guarded values (2, 'waits_on_person', 'copied_from')", true},
		{"dropped column gap firing", "create table guarded (id int, obsolete text, kind text, decoy text); alter table guarded drop column obsolete; insert into guarded values (1, 'seed', 'seed')",
			"insert into guarded values (3, 'copied_from', 'waits_on_person')", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, "drop table if exists guarded cascade; "+row.table+`;
				create trigger installed_guard after insert on guarded for each row when (new.kind = 'copied_from') execute function guard_body()`); err != nil {
				t.Fatal(err)
			}
			var says []string
			if !row.admit {
				says = []string{"VALUES row 1"}
			}
			judge(t, row.sql, row.admit, says)
		})
	}

	// A real census of one table beside a reviewed trigger, an unread trigger of no INSERT event and
	// an unread INSERT trigger whose guard is FALSE or NULL for every row: the report says the two
	// unread ones cannot run, the first by event and the second by guard, and never names the
	// reviewed one so, while all three stay among the enabled triggers it prints.
	t.Run("report-separates-reviewed-and-nonfiring", func(t *testing.T) {
		if _, err := conn.Exec(ctx, `drop table if exists separated cascade;
			create table separated (kind text, target text);
			insert into separated values ('seed', 'value');
			create trigger separated_reviewed after insert on separated for each row execute function guard_statement();
			create trigger separated_unread_event after update or delete on separated for each row execute function guard_body();
			create trigger separated_unread_guard after insert on separated for each row when (new.kind = 'copied_from') execute function guard_body()`); err != nil {
			t.Fatal(err)
		}
		reviewed := append(slices.Clone(reviewedTriggers), reviewedTrigger{table: "separated", trigger: "separated_reviewed", bounded: "it returns null and reads no table"})
		const sql = "insert into separated (kind, target) values ('waits_on_person', 'value'), (null, 'ask')"
		entry := censusReviewing(t, ctx, conn, []string{sql}, reviewed)[0]
		table, ok := tableNamed(entry, "separated")
		if !ok || table.Bytes <= 1 || len(entry.Refusals) != 0 || table.BoundedWrites != 1 ||
			!slices.Equal(table.Triggers, []string{"separated_reviewed", "separated_unread_event", "separated_unread_guard"}) {
			t.Fatalf("want one bounded write beside all three enabled triggers, got %+v, table %+v", entry, table)
		}
		checkNonFiring(t, entry, table,
			nonFiringTrigger{name: "separated_unread_event", reason: nonFiringByEvent},
			nonFiringTrigger{name: "separated_unread_guard", reason: nonFiringByGuard})
		runAdmitted(t, ctx, conn, sql)
	})
}

// Unknown is never SQL NULL. Each refusal names the installed trigger, even where boundedInsert
// rejects the statement before guard evaluation. A reviewed BEFORE body whose entry claims no
// preservation of NEW remains unsafe unless its own guard is non-firing; review of a row bound
// promises nothing about NEW's values.
func TestCensusRefusesUncertainInstalledInsertGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedGuardDatabase(t, ctx)
	const insert = "insert into guarded (kind, target, stamp) values ('waits_on_person', 'value', now())"
	for _, row := range []struct {
		name, setup, sql, trigger string
		reviewBefore              bool
		says                      []string
	}{
		{"a copied_from ask tuple", "", "insert into guarded (kind, target, stamp) values ('copied_from', 'ask', now())", "installed_guard", false, nil},
		{"copied_from with target before kind", "", "insert into guarded (target, kind, stamp) values ('ask', 'copied_from', now())", "installed_guard", false, nil},
		{"a nonliteral unrelated value", "", "insert into guarded (kind, target, stamp) values ('waits_on_person', 'value', clock_timestamp() + interval '1s')", "installed_guard", false, nil},
		{"update", "", "update guarded set target = 'value' where id = 1", "installed_guard", false, nil},
		{"on conflict do update", "", insert + " on conflict (id) do update set target = 'value'", "installed_guard", false, nil},
		{"before row rewrites kind", "create trigger before_rewrite before insert on guarded for each row execute function guard_rewrite()", insert, "before_rewrite", false, nil},
		{"reviewed before row rewrites kind", "create trigger before_rewrite before insert on guarded for each row execute function guard_rewrite()", insert, "before_rewrite", true, nil},
		{"before row name sorts last", "create trigger zz_rewrite before insert on guarded for each row execute function guard_rewrite()", insert, "zz_rewrite", false, nil},
		{"function in false branch", "create or replace trigger installed_guard after insert on guarded for each row when (new.kind = 'copied_from' and guard_function()) execute function guard_body()", insert, "installed_guard", false, nil},
		{"function in true branch", "create or replace trigger installed_guard after insert on guarded for each row when (new.kind <> 'copied_from' or guard_function()) execute function guard_body()", insert, "installed_guard", false, nil},
		{"volatile omitted default", "alter table guarded alter kind set default guard_default()", "insert into guarded (target, stamp) values ('value', now())", "installed_guard", false, nil},
		{"stable omitted default", "alter table guarded alter kind set default current_user", "insert into guarded (target, stamp) values ('value', now())", "installed_guard", false, nil},
		{"unknown under false conjunction", "alter table guarded alter target set default guard_default()", "insert into guarded (kind, stamp) values ('waits_on_person', now())", "installed_guard", false, nil},
		{"explicit default", "", "insert into guarded (kind, target, stamp) values (default, 'value', now())", "installed_guard", false, nil},
		{"function-bearing supplied guard input", "", "insert into guarded (kind, target, stamp) values (current_user, 'value', now())", "installed_guard", false, nil},
		{"cast of a guard column", "create or replace trigger installed_guard after insert on guarded for each row when (new.kind::varchar(1) = 'c') execute function guard_body()", insert, "installed_guard", false, nil},
		{"a second firing statement", "", insert + "; insert into guarded (kind, target, stamp) values ('copied_from', 'ask', now())", "installed_guard", false, nil},
		{"safe insert beside update", "", insert + "; update guarded set target = 'value' where id = 1", "installed_guard", false, []string{"statement 2", "update"}},
		{"safe insert beside delete", "", insert + "; delete from guarded where id = 1", "installed_guard", false, []string{"statement 2", "delete"}},
		{"insert select", "", "insert into guarded (kind, target, stamp) select 'waits_on_person', 'value', now()", "installed_guard", false, nil},
		{"unsupported comparison", "create or replace trigger installed_guard after insert on guarded for each row when (new.kind > 'copied_from') execute function guard_body()", insert, "installed_guard", false, nil},
		{"replacement guard fires for formerly safe input", "create or replace trigger installed_guard after insert on guarded for each row when (new.kind = 'waits_on_person') execute function guard_body()", insert, "installed_guard", false, nil},
		{"unknown unguarded trigger", "create trigger unknown_guard after insert on guarded for each row execute function guard_body()", insert, "unknown_guard", false, nil},
		{"statement trigger", "create trigger statement_guard after insert on guarded for each statement execute function guard_body()", insert, "statement_guard", false, nil},
		{"noninsert statement trigger", "create trigger statement_guard after update on guarded for each statement execute function guard_body()", insert, "statement_guard", false, nil},
		{"generated input", "alter table guarded add computed text generated always as (kind) stored; create or replace trigger installed_guard after insert on guarded for each row when (new.computed = 'copied_from') execute function guard_body()", insert, "installed_guard", false, nil},
		{"domain input", "alter table guarded add domain_input guard_domain; create or replace trigger installed_guard after insert on guarded for each row when (new.domain_input = 'copied_from') execute function guard_body()", insert, "installed_guard", false, nil},
		{"custom operator", "create or replace trigger installed_guard after insert on guarded for each row when (new.kind operator(public.=) 'copied_from') execute function guard_body()", insert, "installed_guard", false, nil},
		{"nondeterministic collation", "alter table guarded add folded text collate guard_collation; create or replace trigger installed_guard after insert on guarded for each row when (new.folded = 'COPIED_FROM') execute function guard_body()", "insert into guarded (kind, target, folded) values ('waits_on_person', 'value', 'copied_from')", "installed_guard", false, nil},
		{"kind nondeterministic collation", "drop trigger installed_guard on guarded; alter table guarded alter kind type text collate guard_collation; create trigger installed_guard after insert on guarded for each row when (new.kind = 'copied_from' and new.target = 'ask') execute function guard_body()", "insert into guarded (kind, target) values ('COPIED_FROM', 'ask')", "installed_guard", false, nil},
		{"explicit collation", `create or replace trigger installed_guard after insert on guarded for each row when (new.kind collate "C" = 'copied_from') execute function guard_body()`, insert, "installed_guard", false, nil},
		{"cast with a modifier", "", "insert into guarded (kind, target, stamp) values ('waits_on_person'::varchar(1), 'value', now())", "installed_guard", false, nil},
		{"cast truncates to firing value", "", "insert into guarded (kind, target, stamp) values ('copied_fromX'::varchar(11), 'ask', now())", "installed_guard", false, nil},
		{"volatile default after explicit input", "alter table guarded alter kind set default guard_default()", insert + "; insert into guarded (target, stamp) values ('value', now())", "installed_guard", false, []string{"statement 2"}},
		{"cached text type still checks modifiers", "", "insert into guarded (kind, target, stamp) values ('waits_on_person'::text, 'value', now()), ('copied_from'::text(11), 'ask', now())", "installed_guard", false, nil},
		{"earlier firing row precedes later unsupported guard", "create trigger zz_guard after insert on guarded for each row when (guard_function()) execute function guard_body()", "insert into guarded (kind, target, stamp) values ('copied_from', 'ask', now())", "installed_guard", false, []string{"VALUES row 1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, `drop table if exists guarded cascade;
				create table guarded (id int primary key default 2, kind text default 'waits_on_person', target text, stamp timestamptz);
				insert into guarded values (1, 'seed', 'value', now());
				create trigger installed_guard after insert on guarded for each row
					when (new.kind = 'copied_from' and new.target = 'ask') execute function guard_body();
				`+row.setup); err != nil {
				t.Fatalf("install %s: %v", row.name, err)
			}
			reviewed := slices.Clone(reviewedTriggers)
			if row.reviewBefore {
				reviewed = append(reviewed, reviewedTrigger{table: "guarded", trigger: "before_rewrite", bounded: "it changes only NEW"})
			}
			entry := censusReviewing(t, ctx, conn, []string{row.sql}, reviewed)[0]
			table, ok := tableNamed(entry, "guarded")
			if !ok || table.Bytes <= 1 || table.BoundedWrites != 0 || !refusalSays(entry, row.trigger) {
				t.Fatalf("want refusal naming %s above the size limit, got %+v, table %+v", row.trigger, entry, table)
			}
			for _, says := range row.says {
				if !refusalSays(entry, says) {
					t.Fatalf("the refusal must identify %q: %+v", says, entry)
				}
			}
			var out strings.Builder
			(&Report{VersionTable: "schema_migrations", TableLimit: 1, Pending: []MigrationCensus{entry}}).Write(&out)
			if !strings.Contains(out.String(), "REFUSED") || !strings.Contains(out.String(), row.trigger) {
				t.Fatalf("refusal does not name its trigger to consumers:\n%s", out.String())
			}
		})
	}
}

// An omitted guard column reads its stored constant default or SQL NULL, and a trigger of another
// event, a disabled one, a reviewed statement trigger and a non-firing BEFORE ROW trigger leave the
// proof standing; each admission's enabled triggers are exactly the reviewed ones and the ones the
// proof says cannot run. A reviewed BEFORE ROW trigger that runs stands beside the proof only
// where its entry claims that its body preserves NEW (preservesNew), and the report never says it
// cannot run: its review admits it. The same entry without that claim, a bounded-body review
// alone, refuses naming the trigger, since its unguarded body runs for every row.
func TestCensusProvesConstantDefaultsAndNonFiringBeforeInsertTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedGuardDatabase(t, ctx)
	if _, err := conn.Exec(ctx, `create function guard_preserve() returns trigger language plpgsql as $$
		begin return new; end $$`); err != nil {
		t.Fatal(err)
	}
	const preserve = "create trigger before_preserve before insert on guarded for each row execute function guard_preserve()"
	guarded := nonFiringTrigger{name: "installed_guard", reason: nonFiringByGuard}
	reviewedStatement := reviewedTrigger{table: "guarded", trigger: "reviewed_statement", bounded: "it returns null and reads no table"}
	for _, row := range []struct {
		name, setup, sql string
		reviewed         []reviewedTrigger
		statements       int
		nonFiring        []nonFiringTrigger
		// refuses is the trigger a refusal names, "" where the census admits.
		refuses string
	}{
		{name: "constant omitted default", sql: "insert into guarded (target) values ('value')", statements: 1, nonFiring: []nonFiringTrigger{guarded}},
		{name: "implicit SQL null default", setup: "alter table guarded alter kind drop default", sql: "insert into guarded (target) values ('ask')", statements: 1, nonFiring: []nonFiringTrigger{guarded}},
		{name: "positional values", sql: "insert into guarded values ('waits_on_person', 'value')", statements: 1, nonFiring: []nonFiringTrigger{guarded}},
		{name: "reordered columns", sql: "insert into guarded (target, kind) values ('value', 'waits_on_person'), ('other', 'waits_on_person')", statements: 1, nonFiring: []nonFiringTrigger{guarded}},
		{name: "noninsert event", setup: "create trigger other_event after update or delete on guarded for each row execute function guard_body()", sql: "insert into guarded values ('waits_on_person', 'value')",
			statements: 1, nonFiring: []nonFiringTrigger{guarded, {name: "other_event", reason: nonFiringByEvent}}},
		{name: "reviewed insert statement trigger", setup: "create trigger reviewed_statement after insert on guarded for each statement execute function guard_statement()", sql: "insert into guarded values ('waits_on_person', 'value')",
			reviewed: []reviewedTrigger{reviewedStatement}, statements: 1, nonFiring: []nonFiringTrigger{guarded}},
		{name: "reviewed update statement trigger", setup: "create trigger reviewed_statement after update on guarded for each statement execute function guard_statement()", sql: "insert into guarded values ('waits_on_person', 'value')",
			reviewed: []reviewedTrigger{reviewedStatement}, statements: 1, nonFiring: []nonFiringTrigger{guarded}},
		{name: "disabled insert trigger", setup: "create trigger disabled_guard after insert on guarded for each row execute function guard_body(); alter table guarded disable trigger disabled_guard", sql: "insert into guarded values ('waits_on_person', 'value')",
			statements: 1, nonFiring: []nonFiringTrigger{guarded}},
		{name: "nonfiring before", setup: "create trigger before_guard before insert on guarded for each row when (new.kind = 'copied_from') execute function guard_rewrite()", sql: "insert into guarded values ('waits_on_person', 'value')",
			statements: 1, nonFiring: []nonFiringTrigger{{name: "before_guard", reason: nonFiringByGuard}, guarded}},
		{name: "reviewed before that preserves new", setup: preserve, sql: "insert into guarded values ('waits_on_person', 'value')",
			reviewed: []reviewedTrigger{{table: "guarded", trigger: "before_preserve", bounded: "it returns NEW as it found it and reads no table", preservesNew: true}}, statements: 1, nonFiring: []nonFiringTrigger{guarded}},
		{name: "reviewed before with no preservation claim", setup: preserve, sql: "insert into guarded values ('waits_on_person', 'value')",
			reviewed: []reviewedTrigger{{table: "guarded", trigger: "before_preserve", bounded: "it returns NEW as it found it and reads no table"}}, refuses: "before_preserve"},
		{name: "supplied value ignores volatile default", setup: "alter table guarded alter kind set default guard_default()", sql: "insert into guarded values ('waits_on_person', 'value')", statements: 1, nonFiring: []nonFiringTrigger{guarded}},
		{name: "different column order then omitted default", sql: "insert into guarded (target, kind) values ('value', 'waits_on_person'); insert into guarded (target) values ('value')", statements: 2, nonFiring: []nonFiringTrigger{guarded}},
		{name: "omitted default then supplied value", sql: "insert into guarded (target) values ('value'); insert into guarded (kind, target) values ('other', 'ask')", statements: 2, nonFiring: []nonFiringTrigger{guarded}},
		{name: "shared cast inputs across triggers", setup: "create trigger other_guard after insert on guarded for each row when (new.kind = 'copied_from' and new.target = 'ask') execute function guard_body()",
			sql: "insert into guarded values ('waits_on_person'::text, 'value'::text), ('other'::text, 'ask'::text)", statements: 1, nonFiring: []nonFiringTrigger{guarded, {name: "other_guard", reason: nonFiringByGuard}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, `drop table if exists guarded cascade;
				create table guarded (kind text default 'waits_on_person', target text);
				insert into guarded values ('seed', 'value');
				create trigger installed_guard after insert on guarded for each row when (new.kind = 'copied_from') execute function guard_body();
				`+row.setup); err != nil {
				t.Fatal(err)
			}
			entry := censusReviewing(t, ctx, conn, []string{row.sql}, append(slices.Clone(reviewedTriggers), row.reviewed...))[0]
			table, ok := tableNamed(entry, "guarded")
			if row.refuses != "" {
				if !ok || table.Bytes <= 1 || table.BoundedWrites != 0 || !refusalSays(entry, row.refuses) {
					t.Fatalf("want a refusal naming %s above the size limit, got %+v, table %+v", row.refuses, entry, table)
				}
				return
			}
			if !ok || table.Bytes <= 1 || table.BoundedWrites != row.statements || len(entry.Refusals) != 0 {
				t.Fatalf("want constant/default/event proof to admit the insert, got %+v, table %+v", entry, table)
			}
			for _, reviewed := range row.reviewed {
				if !slices.Contains(table.Triggers, reviewed.trigger) {
					t.Errorf("the reviewed trigger %s is not among the enabled triggers %q", reviewed.trigger, table.Triggers)
				}
			}
			if len(table.Triggers) != len(row.reviewed)+len(row.nonFiring) {
				t.Errorf("the enabled triggers %q are not exactly the reviewed %+v and the non-firing %+v", table.Triggers, row.reviewed, row.nonFiring)
			}
			checkNonFiring(t, entry, table, row.nonFiring...)
			runAdmitted(t, ctx, conn, row.sql)
		})
	}
}

// A custom operator can print as an unqualified "=" when its schema precedes pg_catalog.
// Its stored operator oid, not that spelling, must prevent a false non-firing proof.
func TestCensusRefusesAnInstalledGuardWhoseOperatorOnlyLooksBuiltin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := installedGuardDatabase(t, ctx)
	if _, err := base.Exec(ctx, `create table guarded (kind text);
		insert into guarded values ('seed');
		create trigger installed_guard after insert on guarded for each row
		when (new.kind operator(public.=) 'copied_from') execute function guard_body()`); err != nil {
		t.Fatal(err)
	}
	conn := underSearchPath(t, ctx, base, "public, pg_catalog")
	var definition string
	if err := conn.QueryRow(ctx, `select pg_get_triggerdef(oid) from pg_trigger
		where tgrelid = 'guarded'::regclass and tgname = 'installed_guard'`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(definition), "operator(") {
		t.Fatalf("the control must hide the custom operator's qualification: %s", definition)
	}
	entry := censusOf(t, ctx, conn, []string{"insert into guarded values ('waits_on_person')"})[0]
	table, ok := tableNamed(entry, "guarded")
	if !ok || table.Bytes <= 1 || table.BoundedWrites != 0 || !refusalSays(entry, "installed_guard") {
		t.Fatalf("a custom operator returning TRUE must not be mistaken for text equality: %+v, table %+v", entry, table)
	}
}

func TestCensusRefusesInstalledGuardProofAcrossTableRouting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedGuardDatabase(t, ctx)
	for _, row := range []struct {
		name, setup, table string
	}{
		{"inheritance", `create table guarded (kind text);
			create table guarded_leaf () inherits (guarded);
			insert into guarded values ('seed')`, "guarded"},
		{"partition leaf", `create table guarded (kind text) partition by list (kind);
			create table guarded_leaf partition of guarded default;
			insert into guarded values ('seed')`, "guarded_leaf"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, `drop table if exists guarded_leaf; drop table if exists guarded cascade; `+row.setup+`;
				create trigger installed_guard after insert on `+row.table+` for each row
				when (new.kind = 'copied_from') execute function guard_body()`); err != nil {
				t.Fatal(err)
			}
			entry := censusOf(t, ctx, conn, []string{"insert into " + row.table + " values ('waits_on_person')"})[0]
			table, ok := tableNamed(entry, row.table)
			if !ok || table.Bytes <= 1 || table.BoundedWrites != 0 || !refusalSays(entry, "installed_guard") {
				t.Fatalf("routing must not waive unread triggers: %+v, table %+v", entry, table)
			}
		})
	}
}

// guardCodeTx observes real server errors before readInSavepoint can turn them into a refusal.
// It forwards queries and results unchanged, including every nested savepoint and deferred row
// error. The fixture's P0001 and 0A000 traps are execution witnesses, not refusal-text checks.
type guardCodeTx struct {
	pgx.Tx
	t *testing.T
}

func (s *guardCodeTx) observe(err error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "P0001" || pgErr.Code == "0A000") {
		s.t.Errorf("census executed user code (SQLSTATE %s): %s", pgErr.Code, pgErr.Message)
	}
}

func (s *guardCodeTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := s.Tx.Begin(ctx)
	s.observe(err)
	if err != nil {
		return nil, err
	}
	return &guardCodeTx{Tx: nested, t: s.t}, nil
}

func (s *guardCodeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := s.Tx.Exec(ctx, sql, args...)
	s.observe(err)
	return tag, err
}

func (s *guardCodeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := s.Tx.Query(ctx, sql, args...)
	s.observe(err)
	if err != nil {
		return rows, err
	}
	return &guardCodeRows{Rows: rows, witness: s}, nil
}

func (s *guardCodeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return guardCodeRow{Row: s.Tx.QueryRow(ctx, sql, args...), witness: s}
}

type guardCodeRow struct {
	pgx.Row
	witness *guardCodeTx
}

func (r guardCodeRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	r.witness.observe(err)
	return err
}

type guardCodeRows struct {
	pgx.Rows
	witness *guardCodeTx
}

func (r *guardCodeRows) Err() error {
	err := r.Rows.Err()
	r.witness.observe(err)
	return err
}

func (r *guardCodeRows) Next() bool {
	next := r.Rows.Next()
	if !next {
		r.witness.observe(r.Rows.Err())
	}
	return next
}

func (r *guardCodeRows) Close() {
	r.Rows.Close()
	r.witness.observe(r.Rows.Err())
}

func (r *guardCodeRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	r.witness.observe(err)
	return err
}

func (r *guardCodeRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	r.witness.observe(err)
	return values, err
}

// User-controlled code in a guard, a column default, a domain check, a custom operator, or a base
// type's output function must never execute when the census reads guard metadata. The census reads
// raw stored node text (pg_trigger.tgqual, pg_attrdef.adbin) without deparsing or evaluating any
// expression. Each non-superuser case isolates its unsupported guard or omitted default. A
// superuser login (required in CI) also installs a base type whose output function is trigger_out,
// which raises SQLSTATE 0A000 when a deparser prints a constant of it. The forwarding transaction
// observes actual trap errors even if production swallows them and refuses the proof.
func TestCensusReadsGuardMetadataWithoutExecutingUserCode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedGuardDatabase(t, ctx)

	if _, err := conn.Exec(ctx, `
		create function guard_when_probe(text) returns boolean language plpgsql immutable as $$
		begin raise exception 'user guard function ran' using errcode = 'P0001'; end $$;
		create function guard_default_probe() returns text language plpgsql immutable as $$
		begin raise exception 'user default function ran' using errcode = 'P0001'; end $$;
		create function guard_domain_probe(text) returns boolean language plpgsql immutable strict as $$
		begin raise exception 'user domain check ran' using errcode = 'P0001'; end $$;
		create domain guard_raising_domain as text check (guard_domain_probe(value));
		create type guard_custom_enum as enum ('copied_from', 'waits_on_person');
		create function guard_enum_eq(guard_custom_enum, guard_custom_enum) returns boolean language plpgsql immutable as $$
		begin raise exception 'user operator ran' using errcode = 'P0001'; end $$;
		create operator public.= (leftarg = guard_custom_enum, rightarg = guard_custom_enum, function = guard_enum_eq);
	`); err != nil {
		t.Fatalf("install non-superuser user-code fixture: %v", err)
	}

	// Positive controls: each fixture function raises P0001 when PostgreSQL actually executes it.
	for _, probe := range []struct{ name, sql string }{
		{"guard function", "select guard_when_probe('x')"},
		{"default function", "select guard_default_probe()"},
		{"domain check", "select 'x'::guard_raising_domain"},
		{"custom enum operator", "select 'copied_from'::guard_custom_enum operator(public.=) 'copied_from'::guard_custom_enum"},
	} {
		var pgErr *pgconn.PgError
		if err := conn.QueryRow(ctx, probe.sql).Scan(new(any)); !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
			t.Fatalf("control %s must raise P0001 when evaluated: got %v", probe.name, err)
		}
	}

	check := func(t *testing.T, sql, trigger string) {
		t.Helper()
		report, err := Census(ctx, conn,
			[]Migration{{Version: 2, Name: "0002_user_code.up.sql", SQL: sql}},
			"schema_migrations", CensusOptions{TableLimit: 1, readThrough: func(tx pgx.Tx) pgx.Tx {
				return &guardCodeTx{Tx: tx, t: t}
			}})
		if err != nil {
			t.Fatalf("census: %v", err)
		}
		if len(report.Pending) != 1 {
			t.Fatalf("pending migrations = %d, want 1", len(report.Pending))
		}
		entry := report.Pending[0]
		table, ok := tableNamed(entry, "guarded")
		if !ok || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 ||
			!refusalSays(entry, "trigger "+trigger+" ") {
			t.Fatalf("want a causal refusal for %s above the size limit without executing user code, got %+v, table %+v", trigger, entry, table)
		}
	}
	for _, row := range []struct {
		name, columns, guard, sql, trigger string
	}{
		{"guard function", "kind text, target text", "guard_when_probe(new.kind)",
			"insert into guarded (kind, target) values ('waits_on_person', 'value')", "fn_guard"},
		{"domain check", "kind text, target text, dom guard_raising_domain", "new.dom is not null",
			"insert into guarded (kind, target, dom) values ('waits_on_person', 'value', 'x')", "domain_guard"},
		{"custom enum operator", "kind text, target text, en guard_custom_enum", "new.en operator(public.=) 'copied_from'::guard_custom_enum",
			"insert into guarded (kind, target, en) values ('waits_on_person', 'value', 'waits_on_person')", "enum_guard"},
		{"omitted guard column with raising default function", "kind text default guard_default_probe(), target text", "new.kind = 'copied_from'",
			"insert into guarded (target) values ('value')", "installed_guard"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, "drop table if exists guarded; create table guarded ("+row.columns+"); "+
				"insert into guarded (kind, target) values ('seed', 'value'); "+
				"create trigger "+row.trigger+" after insert on guarded for each row when ("+row.guard+") execute function guard_body()"); err != nil {
				t.Fatalf("install isolated user-code case: %v", err)
			}
			check(t, row.sql, row.trigger)
		})
	}

	var superuser bool
	if err := conn.QueryRow(ctx, "select rolsuper from pg_roles where rolname = session_user").Scan(&superuser); err != nil {
		t.Fatalf("check superuser privilege: %v", err)
	}
	if !superuser {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("CI test database login must be superuser to verify base-type output-function safety")
		}
		t.Log("non-superuser login: base-type output-function sub-check runs under superuser (CI or local superuser Postgres)")
		return
	}

	if _, err := conn.Exec(ctx, `
		create type guard_shown;
		create function guard_shown_in(cstring) returns guard_shown language internal immutable strict as 'textin';
		create function guard_shown_out(guard_shown) returns cstring language internal immutable strict as 'trigger_out';
		create type guard_shown (input = guard_shown_in, output = guard_shown_out, like = text);
		create function guard_shown_equal(guard_shown, guard_shown) returns boolean language sql immutable as 'select false';
		create operator public.= (leftarg = guard_shown, rightarg = guard_shown, function = guard_shown_equal);
	`); err != nil {
		t.Fatalf("install base type whose output function raises: %v", err)
	}
	if _, err := conn.Exec(ctx, `drop table guarded;
		create table guarded (kind text default ('x'::guard_shown)::text, shown guard_shown);
		insert into guarded (kind) values ('seed');
		create trigger shown_guard after insert on guarded for each row
			when (new.shown = 'x'::guard_shown) execute function guard_body()`); err != nil {
		t.Fatalf("install base-type execution controls: %v", err)
	}
	const featureNotSupported = "0A000"
	for _, control := range []string{
		"select pg_get_triggerdef(oid) from pg_trigger where tgrelid = 'guarded'::regclass and tgname = 'shown_guard'",
		"select pg_get_expr(d.adbin, d.adrelid) from pg_attrdef d join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum where d.adrelid = 'guarded'::regclass and a.attname = 'kind'",
	} {
		var printed string
		var pgErr *pgconn.PgError
		if err := conn.QueryRow(ctx, control).Scan(&printed); !errors.As(err, &pgErr) || pgErr.Code != featureNotSupported {
			t.Fatalf("the control's deparse must call the type's output function, which raises SQLSTATE %s: printed %q, error %v", featureNotSupported, printed, err)
		}
	}
	for _, row := range []struct {
		name, columns, guard, sql, trigger string
	}{
		{"base type constant in guard", "kind text, target text, shown guard_shown", "new.shown = 'x'::guard_shown",
			"insert into guarded (kind, target) values ('waits_on_person', 'value')", "shown_guard"},
		{"base type constant in omitted default", "kind text default ('x'::guard_shown)::text, target text", "new.kind = 'copied_from'",
			"insert into guarded (target) values ('value')", "installed_shown_guard"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, "drop table guarded; create table guarded ("+row.columns+"); "+
				"insert into guarded (kind, target) values ('seed', 'value'); "+
				"create trigger "+row.trigger+" after insert on guarded for each row when ("+row.guard+") execute function guard_body()"); err != nil {
				t.Fatalf("install isolated base-type case: %v", err)
			}
			check(t, row.sql, row.trigger)
		})
	}
}

// Every case starts with an ordinary INSERT so guarded is already being judged. The alternate
// spellings exercise write selection within that judgment, not global text-based table discovery.
func installedWriteTargetDatabase(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	conn := installedGuardDatabase(t, ctx)
	if _, err := conn.Exec(ctx, `
		create table guarded (id integer primary key, kind text, target text);
		insert into guarded values (1, 'seed', 'value');
		create trigger installed_guard after insert on guarded for each row
			when (new.kind = 'copied_from' and new.target = 'ask') execute function guard_body();
		create schema other;
		create table other.guarded (like guarded including all);
		create table "Guarded" (like guarded including all);
		create table "public.guarded" (like guarded including all);
		insert into other.guarded values (1, 'seed', 'value');
		insert into "Guarded" values (1, 'seed', 'value');
		insert into "public.guarded" values (1, 'seed', 'value');
	`); err != nil {
		t.Fatalf("install parsed write-target fixture: %v", err)
	}
	return conn
}

func TestCensusChecksEveryParsedWriteToAnAlreadyJudgedTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedWriteTargetDatabase(t, ctx)
	const first = "insert into guarded (id, kind, target) values (2, 'waits_on_person', 'value'); "
	for _, row := range []struct {
		name, sql string
		bounded   int
	}{
		{"spaced qualification fires", "insert into public . guarded values (3, 'copied_from', 'ask')", 0},
		{"quoted qualification fires", `insert into public."guarded" values (3, 'copied_from', 'ask')`, 0},
		{"qualified alias fires", `insert into public."guarded" as g values (3, 'copied_from', 'ask')`, 0},
		{"spaced qualification is safe", "insert into public . guarded values (3, 'waits_on_person', 'value')", 2},
		{"commented qualification fires", "insert into public /* the schema */ . -- the dot\n\"guarded\" values (3, 'copied_from', 'ask')", 0},
		{"commented qualification is safe", "insert into public /* the schema */ . -- the dot\n\"guarded\" values (3, 'waits_on_person', 'value')", 2},
		{"quoted qualification is safe", `insert into public."guarded" values (3, 'waits_on_person', 'value')`, 2},
		{"fully quoted alias is safe", `insert into "public" . "guarded" as g values (3, 'other', 'value')`, 2},
		{"spaced update", "update public . guarded as g set target = 'value' where g.id = 1", 0},
		{"quoted delete", `delete from public."guarded" where id = 1`, 0},
		{"spaced data-modifying CTE", "with changed as (insert into public . guarded values (3, 'copied_from', 'ask') returning *) select 1", 0},
		{"quoted data-modifying CTE", `with changed as (insert into public."guarded" values (3, 'copied_from', 'ask') returning *) select 1`, 0},
		{"CTE beside another insert target", `with changed as (insert into public."guarded" values (3, 'copied_from', 'ask') returning *) insert into other.guarded select * from changed`, 0},
		{"unresolved write target", "insert into public . missing_guard_target values (3, 'copied_from', 'ask')", 0},
		{"structural touch still refuses", "lock table guarded in share row exclusive mode", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			sql := first + row.sql
			entry := censusOf(t, ctx, conn, []string{sql})[0]
			table, found := tableNamed(entry, "guarded")
			if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != row.bounded {
				t.Fatalf("want guarded judged for %d bounded writes, got %+v, table %+v", row.bounded, entry, table)
			}
			if row.bounded == 0 {
				if !refusalSays(entry, "installed_guard", "statement 2") {
					t.Fatalf("the second statement must refuse guarded and name its installed trigger: %+v", entry)
				}
				return
			}
			if len(entry.Refusals) != 0 || !slices.Equal(table.Triggers, []string{"installed_guard"}) {
				t.Fatalf("safe alternate spellings must retain both bounded writes and the enabled trigger: %+v, table %+v", entry, table)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatalf("execute the admitted alternate spelling: %v", err)
			}
		})
	}
}

func TestCensusKeepsDistinctParsedWriteTargetsSeparate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedWriteTargetDatabase(t, ctx)
	for _, target := range []string{`"Guarded"`, `other.guarded`, `other . guarded`, `other."guarded" as guarded`, `"public.guarded"`} {
		t.Run(target, func(t *testing.T) {
			sql := "insert into guarded values (2, 'waits_on_person', 'value'); insert into " + target + " values (3, 'copied_from', 'ask')"
			entry := censusOf(t, ctx, conn, []string{sql})[0]
			table, found := tableNamed(entry, "guarded")
			if !found || table.Bytes <= 1 || table.BoundedWrites != 1 || len(entry.Refusals) != 0 ||
				!slices.Equal(table.Triggers, []string{"installed_guard"}) {
				t.Fatalf("a distinct quoted/schema target must not be judged as guarded's second write: %+v, table %+v", entry, table)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatalf("execute writes to the distinct targets: %v", err)
			}
		})
	}
}

func TestCensusResolvesQualifiedAndSearchPathWriteTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := installedWriteTargetDatabase(t, ctx)
	if _, err := base.Exec(ctx, `create trigger installed_guard after insert on other.guarded for each row
		when (new.kind = 'copied_from' and new.target = 'ask') execute function guard_body()`); err != nil {
		t.Fatal(err)
	}
	conn := underSearchPath(t, ctx, base, "other, public")
	const sql = "insert into other.guarded values (2, 'waits_on_person', 'value'); insert into guarded as g values (3, 'other', 'ask')"
	entry := censusOf(t, ctx, conn, []string{sql})[0]
	table, found := tableNamed(entry, "other.guarded")
	if !found || table.Bytes <= 1 || table.BoundedWrites != 2 || len(entry.Refusals) != 0 ||
		!slices.Equal(table.Triggers, []string{"installed_guard"}) {
		t.Fatalf("qualified and search_path names of one relation must share the complete proof: %+v, table %+v", entry, table)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatalf("execute the admitted search_path-resolved writes: %v", err)
	}
}

// A DELETE-only migration does not open the bounded-writes gate and keeps its existing general
// size-only refusal; beside an INSERT or UPDATE, DELETE still joins touching and refuses there.
func TestCensusKeepsSizeOnlyRefusalForDeleteOnlyMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedWriteTargetDatabase(t, ctx)
	entry := censusOf(t, ctx, conn, []string{"delete from guarded where id = 1"})[0]
	table, found := tableNamed(entry, "guarded")
	if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 {
		t.Fatalf("delete-only migration must be refused on size: %+v, table %+v", entry, table)
	}
	if !refusalSays(entry, "guarded is ", aboveTheLimit) || refusalSays(entry, boundedWritesRule) || refusalSays(entry, "installed_guard") {
		t.Fatalf("delete-only migration must keep the general size-only refusal: %+v", entry)
	}
}

// Every table-writing and invalidating DDL/lock statement kind must be selected from its parsed
// target across equivalent spellings and three-part names, distinct quoted wrong-case names must
// not suppress a firing write to guarded elsewhere in the migration, and earlier pending
// non-exempt migrations with alternate spellings must invalidate changedBy by resolved OID.
func TestCensusSelectsEveryWriteSpellingFromItsParseTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedWriteTargetDatabase(t, ctx)

	var dbName string
	var guardedOID, distinctOID uint32
	if err := conn.QueryRow(ctx,
		`select current_database(), 'public.guarded'::regclass::oid, 'public."Guarded"'::regclass::oid`,
	).Scan(&dbName, &guardedOID, &distinctOID); err != nil {
		t.Fatalf("read fixture identifiers: %v", err)
	}
	threePart := dbName + ".public.guarded"

	const safeFirst = "insert into guarded (id, kind, target) values (2, 'waits_on_person', 'value'); "
	const firingThird = "; insert into guarded (id, kind, target) values (4, 'copied_from', 'ask')"

	type spellingRow struct {
		name, target string
		distinct     bool
		threePart    bool
	}
	spellings := []spellingRow{
		{name: "bare", target: `guarded`},
		{name: "spaced", target: `public . guarded`},
		{name: "quoted table", target: `public."guarded"`},
		{name: "quoted schema and table", target: `"public"."guarded"`},
		{name: "upper schema", target: `PUBLIC.guarded`},
		{name: "commented dot", target: "public /* the schema */ . -- the dot\n\"guarded\""},
		{name: "distinct case", target: `"Guarded"`, distinct: true},
		{name: "three-part", target: threePart, threePart: true},
	}

	type kindRow struct {
		name   string
		sql    string
		voided bool
		direct bool
		says   string
	}
	kinds := []kindRow{
		{name: "INSERT", sql: "insert into %s (id, kind, target) values (3, 'copied_from', 'ask')", direct: true},
		{name: "UPDATE", sql: "update %s set target = 'ask' where id = 1", direct: true},
		{name: "DELETE", sql: "delete from %s where id = 1", direct: true, says: "delete is not one"},
		{name: "ALTER TABLE", sql: "alter table %s alter column kind set default 'x'", says: "alter table is not one"},
		{name: "COPY FROM", sql: "copy %s (id, kind, target) from stdin", voided: true, direct: true},
		{name: "CREATE TRIGGER", sql: "create trigger extra_guard after insert on %s for each row execute function guard_body()", says: "create trigger is not one"},
		{name: "TRUNCATE", sql: "truncate %s", voided: true, direct: true},
		{name: "LOCK TABLE", sql: "lock table %s in share row exclusive mode", says: "lock table is not one"},
		{name: "DROP TABLE", sql: "drop table %s", says: "a drop is not one"},
		{name: "table RENAME", sql: "alter table %s rename to guarded_renamed", voided: true},
	}

	// Verify parsed target extraction directly across all 10x8 combinations, including statement
	// kinds that the keep-on list voids before boundedWrites iterates statements.
	t.Run("readWriteTargets inventory", func(t *testing.T) {
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, kind := range kinds {
			for _, sp := range spellings {
				stmtSQL := fmt.Sprintf(kind.sql, sp.target)
				stmts, parsed := parseStatements(stmtSQL)
				if !parsed || len(stmts) != 1 {
					t.Fatalf("%s/%s did not parse as one statement: %q", kind.name, sp.name, stmtSQL)
				}
				w := &writeReading{c: &classifier{ctx: ctx, census: tx, catalog: tx}, statements: stmts}
				if err := w.readWriteTargets(); err != nil {
					t.Fatalf("%s/%s readWriteTargets: %v", kind.name, sp.name, err)
				}
				got := w.writeTargets[0]
				switch {
				case sp.threePart:
					if !got.unread || got.reason != writeTargetUnsupported {
						t.Errorf("%s/%s: got %+v, want unread with writeTargetUnsupported", kind.name, sp.name, got)
					}
				case sp.distinct:
					if got.unread || !slices.Equal(got.oids, []uint32{distinctOID}) {
						t.Errorf("%s/%s: got %+v, want distinct OID %d", kind.name, sp.name, got, distinctOID)
					}
				default:
					if got.unread || !slices.Equal(got.oids, []uint32{guardedOID}) {
						t.Errorf("%s/%s: got %+v, want guarded OID %d", kind.name, sp.name, got, guardedOID)
					}
				}
			}
		}
	})

	for _, kind := range kinds {
		for _, sp := range spellings {
			t.Run(kind.name+"/"+sp.name, func(t *testing.T) {
				second := fmt.Sprintf(kind.sql, sp.target)
				if sp.distinct {
					sql := safeFirst + second + firingThird
					entry := censusOf(t, ctx, conn, []string{sql})[0]
					table, found := tableNamed(entry, "guarded")
					if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 || len(entry.Refusals) == 0 {
						t.Fatalf("distinct %q must not suppress firing write to guarded: %+v, table %+v", sp.target, entry, table)
					}
					if kind.voided {
						if !refusalSays(entry, "off the list of statements that keep the catalog reads on") {
							t.Fatalf("expected voided refusal for %s: %+v", kind.name, entry)
						}
						return
					}
					if !refusalSays(entry, "installed_guard") {
						t.Fatalf("expected installed_guard refusal when distinct target precedes firing write: %+v", entry)
					}
					if kind.direct && !refusalSays(entry, "statement 3") {
						t.Fatalf("direct distinct target must skip statement 2 and refuse firing statement 3: %+v", entry)
					}
					return
				}

				sql := safeFirst + second
				entry := censusOf(t, ctx, conn, []string{sql})[0]
				table, found := tableNamed(entry, "guarded")
				if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 || len(entry.Refusals) == 0 {
					t.Fatalf("must refuse %s/%s paired after safe insert: %+v, table %+v", kind.name, sp.name, entry, table)
				}
				if kind.voided {
					if !refusalSays(entry, "off the list of statements that keep the catalog reads on") {
						t.Fatalf("expected keep-on refusal for %s/%s: %+v", kind.name, sp.name, entry)
					}
					return
				}
				if !refusalSays(entry, "installed_guard", "statement 2") {
					t.Fatalf("%s/%s must refuse naming statement 2 and installed_guard: %+v", kind.name, sp.name, entry)
				}
				if sp.threePart {
					if !refusalSays(entry, "unread", "not a supported relation name") {
						t.Fatalf("%s/%s must refuse three-part name as unread: %+v", kind.name, sp.name, entry)
					}
				} else if kind.says != "" && !refusalSays(entry, kind.says) {
					t.Fatalf("%s/%s must name %q: %+v", kind.name, sp.name, kind.says, entry)
				}
			})
		}
	}

	t.Run("column RENAME spaced qualification", func(t *testing.T) {
		sql := safeFirst + "alter table public . guarded rename column target to target_renamed"
		entry := censusOf(t, ctx, conn, []string{sql})[0]
		table, found := tableNamed(entry, "guarded")
		if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 ||
			!refusalSays(entry, "installed_guard", "statement 2", "a rename is not one") {
			t.Fatalf("spaced column rename must refuse at statement 2: %+v, table %+v", entry, table)
		}
	})

	for _, row := range []struct {
		name, earlier string
		admit         bool
	}{
		{
			name:    "earlier pending alter table with spaced schema",
			earlier: "alter table public . guarded alter column kind set default 'x'",
			admit:   false,
		},
		{
			name:    "earlier pending unbounded update with spaced schema",
			earlier: "update public . guarded set target = 'x'",
			admit:   false,
		},
		{
			name:    "earlier pending three-part alter table",
			earlier: "alter table " + threePart + " alter column kind set default 'x'",
			admit:   false,
		},
		{
			name:    "earlier pending create and insert of new table does not block guarded",
			earlier: "create table newly_created_target (id int primary key); insert into newly_created_target values (1)",
			admit:   true,
		},
	} {
		t.Run("changedBy/"+row.name, func(t *testing.T) {
			pending := censusOf(t, ctx, conn, []string{
				row.earlier,
				"insert into guarded (id, kind, target) values (2, 'waits_on_person', 'value')",
			})
			entry := pending[1]
			table, found := tableNamed(entry, "guarded")
			if !found || !table.Exists || table.Bytes <= 1 {
				t.Fatalf("guarded must be judged above limit: %+v, table %+v", entry, table)
			}
			if row.admit {
				if len(entry.Refusals) != 0 || table.BoundedWrites != 1 {
					t.Fatalf("expected guarded admitted after unrelated new-table migration: %+v, table %+v", entry, table)
				}
				return
			}
			const says = "the earlier pending migration 0002_row.up.sql touches guarded with more than bounded writes"
			if table.BoundedWrites != 0 || !refusalSays(entry, "guarded is ", aboveTheLimit, boundedWritesRule, says) {
				t.Fatalf("later safe insert must refuse naming earlier pending migration: %+v, table %+v", entry, table)
			}
		})
	}
}

func TestWriteSearchPathParsingAndOrdering(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, setting string
		want          []string
		ok            bool
	}{
		{"default user and public", `"$user", public`, []string{"$user", "public"}, true},
		{"empty", "", []string{}, true},
		{"whitespace only", "   \t  ", []string{}, true},
		{"quoted mixed case and escaped quote", `"MixedCase", "a""b", public`, []string{"MixedCase", `a"b`, "public"}, true},
		{"unquoted keywords", "select, user, public", []string{"select", "user", "public"}, true},
		{"mixed case keywords", `SELECT, "SELECT", public`, []string{"select", "SELECT", "public"}, true},
		{"pg_temp and pg_catalog explicit", "other, pg_catalog, pg_temp, public", []string{"other", "pg_catalog", "pg_temp", "public"}, true},
		{"string literal refused", "'public'", nil, false},
		{"trailing comma refused", "public,", nil, false},
		{"leading comma refused", ",public", nil, false},
		{"semicolon refused", "public; select 1", nil, false},
		{"qualified name refused", "a.b", nil, false},
		{"number refused", "123", nil, false},
		{"empty quoted ident refused", `""`, nil, false},
		{"comment only refused", "/* comment */", nil, false},
		{"invalid utf8 refused", string([]byte{0xff}), nil, false},
	} {
		t.Run("parse/"+row.name, func(t *testing.T) {
			got, ok := writeSearchPath(row.setting)
			if ok != row.ok || !slices.Equal(got, row.want) {
				t.Fatalf("writeSearchPath(%q) = (%q, %v), want (%q, %v)", row.setting, got, ok, row.want, row.ok)
			}
		})
	}

	t.Run("catalog resolution", func(t *testing.T) {
		ctx := context.Background()
		conn := fixtureDatabase(t, ctx, "pgmigrate_search_path", "search_path target tests", `
			create schema other;
			create schema "MixedCase";
			create schema "select";
			create table public.guarded (id int);
			create table other.guarded (id int);
			create table other.pg_class (id int);
			create table "MixedCase".guarded (id int);
			create table "select".guarded (id int);
		`)
		var publicOID, otherOID, otherPgClassOID, pgCatalogPgClassOID, mixedOID, selectOID uint32
		if err := conn.QueryRow(ctx, `select
			'public.guarded'::regclass::oid,
			'other.guarded'::regclass::oid,
			'other.pg_class'::regclass::oid,
			'pg_catalog.pg_class'::regclass::oid,
			'"MixedCase".guarded'::regclass::oid,
			'"select".guarded'::regclass::oid`).Scan(
			&publicOID, &otherOID, &otherPgClassOID, &pgCatalogPgClassOID, &mixedOID, &selectOID,
		); err != nil {
			t.Fatalf("read search_path fixture OIDs: %v", err)
		}

		resolve := func(t *testing.T, searchPath, targetSQL string, withTemp bool) (writeRelationReading, uint32) {
			t.Helper()
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var tempOID uint32
			if withTemp {
				if _, err := tx.Exec(ctx, `create temp table guarded (id int) on commit drop`); err != nil {
					t.Fatalf("create temp table: %v", err)
				}
				if err := tx.QueryRow(ctx, `select 'pg_temp.guarded'::regclass::oid`).Scan(&tempOID); err != nil {
					t.Fatalf("read temp table OID: %v", err)
				}
			}
			if _, err := tx.Exec(ctx, "select set_config('search_path', $1, true)", searchPath); err != nil {
				t.Fatalf("set local search_path %q: %v", searchPath, err)
			}
			stmts, parsed := parseStatements("insert into " + targetSQL + " values (1)")
			if !parsed || len(stmts) != 1 {
				t.Fatalf("parse target %q", targetSQL)
			}
			w := &writeReading{c: &classifier{ctx: ctx, census: tx, catalog: tx}}
			reading, err := w.writeRelationOID(stmts[0].tree.GetInsertStmt().GetRelation())
			if err != nil {
				t.Fatalf("writeRelationOID(%q) under %q: %v", targetSQL, searchPath, err)
			}
			return reading, tempOID
		}

		if got, _ := resolve(t, `"$user", public`, "guarded", false); !got.known || got.oid != publicOID {
			t.Errorf(`"$user", public: got %+v, want public OID %d`, got, publicOID)
		}
		if got, _ := resolve(t, `"MixedCase", public`, "guarded", false); !got.known || got.oid != mixedOID {
			t.Errorf(`quoted schema: got %+v, want MixedCase OID %d`, got, mixedOID)
		}
		if got, _ := resolve(t, `select, public`, "guarded", false); !got.known || got.oid != selectOID {
			t.Errorf(`keyword schema: got %+v, want select OID %d`, got, selectOID)
		}
		if got, _ := resolve(t, ``, "guarded", false); got.known || got.reason != writeTargetAbsent {
			t.Errorf(`empty search_path unqualified: got %+v, want writeTargetAbsent`, got)
		}
		if got, _ := resolve(t, ``, "public.guarded", false); !got.known || got.oid != publicOID {
			t.Errorf(`empty search_path qualified: got %+v, want public OID %d`, got, publicOID)
		}
		if got, _ := resolve(t, `other, public`, "pg_class", false); !got.known || got.oid != pgCatalogPgClassOID {
			t.Errorf(`implicit pg_catalog precedes explicit path: got %+v, want pg_catalog.pg_class OID %d`, got, pgCatalogPgClassOID)
		}
		if got, _ := resolve(t, `other, pg_catalog, public`, "pg_class", false); !got.known || got.oid != otherPgClassOID {
			t.Errorf(`explicit pg_catalog follows earlier schema: got %+v, want other.pg_class OID %d`, got, otherPgClassOID)
		}
		if got, tempOID := resolve(t, `public`, "guarded", true); !got.known || got.oid != tempOID {
			t.Errorf(`implicit pg_temp precedes public: got %+v, want temp OID %d`, got, tempOID)
		}
		if got, _ := resolve(t, `public, pg_temp`, "guarded", true); !got.known || got.oid != publicOID {
			t.Errorf(`explicit pg_temp after public: got %+v, want public OID %d`, got, publicOID)
		}
		if got, tempOID := resolve(t, `public`, "pg_temp.guarded", true); !got.known || got.oid != tempOID {
			t.Errorf(`qualified pg_temp.guarded: got %+v, want temp OID %d`, got, tempOID)
		}
		if got, _ := resolve(t, `other, public`, "guarded", false); !got.known || got.oid != otherOID {
			t.Errorf(`other precedes public: got %+v, want other OID %d`, got, otherOID)
		}

		// Invalid search_path text must refuse as writeTargetPathUnread.
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		stmts, _ := parseStatements("insert into guarded values (1)")
		w := &writeReading{
			c:         &classifier{ctx: ctx, census: tx, catalog: tx},
			writePath: &writeTargetPath{setting: "'public'", known: true},
		}
		if got, err := w.writeRelationOID(stmts[0].tree.GetInsertStmt().GetRelation()); err != nil || got.known || got.reason != writeTargetPathUnread {
			t.Errorf("invalid search_path: got (%+v, %v), want writeTargetPathUnread", got, err)
		}
	})
}

// A write beside a safe insert into guarded whose target is not an ordinary table of the census's
// snapshot refuses guarded as unread at its statement, naming the installed trigger: an insert
// into and an update of a view, which runs the view's rules or writes the table under it; an
// insert into a partitioned table, which hands its rows on to a partition; an insert into a table
// no migration creates; and an insert into a table an earlier pending migration creates, which the
// snapshot, taken before any pending migration applies, does not hold.
func TestCensusRefusesNonTableWriteTargetsAsUnread(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedWriteTargetDatabase(t, ctx)
	if _, err := conn.Exec(ctx, `
		create view guarded_view as select id, kind, target from guarded;
		create table guarded_part (id integer, kind text, target text) partition by list (kind);
		create table guarded_part_a partition of guarded_part for values in ('copied_from', 'waits_on_person');
	`); err != nil {
		t.Fatalf("install non-table targets: %v", err)
	}
	const first = "insert into guarded (id, kind, target) values (2, 'waits_on_person', 'value'); "
	const notTable, missing = "not a plain table", "missing from the snapshot"
	for _, row := range []struct {
		name, earlier, write, reason string
	}{
		{"view", "", "insert into guarded_view (id, kind, target) values (3, 'copied_from', 'ask')", notTable},
		{"update of a view", "", "update guarded_view set kind = 'copied_from', target = 'ask' where id = 1", notTable},
		{"partitioned table", "", "insert into guarded_part (id, kind, target) values (3, 'copied_from', 'ask')", notTable},
		{"table no migration creates", "", "insert into guarded_absent (id) values (3)", missing},
		{"table an earlier pending migration creates", "create table guarded_new (id integer)", "insert into guarded_new (id) values (3)", missing},
	} {
		t.Run(row.name, func(t *testing.T) {
			var migrations []string
			if row.earlier != "" {
				migrations = append(migrations, row.earlier)
			}
			pending := censusOf(t, ctx, conn, append(migrations, first+row.write))
			entry := pending[len(pending)-1]
			table, found := tableNamed(entry, "guarded")
			if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 {
				t.Fatalf("a write of a non-table target must refuse guarded: %+v, table %+v", entry, table)
			}
			if !refusalSays(entry, "unread", row.reason, "statement 2", "installed_guard") {
				t.Fatalf("a write of a non-table target must refuse as unread at statement 2, saying %q: %+v", row.reason, entry)
			}
		})
	}
}

// An ineligible snapshot kind must never hide an identity disagreement. The unchanged snapshot
// barrier consumes real invalidations after a second connection creates or renames a view.
// Mixed-target statements put a matching non-table before and after the disagreeing occurrence
// in the parsed walk, so neither aggregation order may clear the globally unread verdict.
func TestCensusRefusesNonTableIdentityDisagreements(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	conn := reboundTargetDatabase(t, ctx)
	if _, err := conn.Exec(ctx, "create table other_notes (id integer)"); err != nil {
		t.Fatal(err)
	}
	var probeOID uint32
	if err := conn.QueryRow(ctx, "select 'invalidation_probe'::regclass::oid").Scan(&probeOID); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		name, ddl, cause string
		existed          bool
	}{
		{"different nonzero OIDs", "alter view rebound_view rename to moved_view; create view rebound_view as select id from other_notes", "different relation OIDs", true},
		{"snapshot only", "alter view rebound_view rename to moved_view", "missing from the snapshot or the live lookup", true},
		{"live only", "create view rebound_view as select id from other_notes", "missing from the snapshot or the live lookup", false},
	} {
		for _, shape := range []struct{ name, sql string }{
			{"single target", "insert into public.rebound_view (id) values (3)"},
			{"matching non-table before disagreement", "with changed as (insert into public.rebound_view (id) values (3) returning id) insert into stable_view (id) select id from changed"},
			{"matching non-table after disagreement", "with changed as (insert into stable_view (id) values (3) returning id) insert into public.rebound_view (id) select id from changed"},
		} {
			t.Run(change.name+"/"+shape.name, func(t *testing.T) {
				if _, err := conn.Exec(ctx, `drop view if exists rebound_view, moved_view, stable_view;
					create view stable_view as select id from other_notes`); err != nil {
					t.Fatal(err)
				}
				if change.existed {
					if _, err := conn.Exec(ctx, "create view rebound_view as select id from other_notes"); err != nil {
						t.Fatal(err)
					}
				}
				var beforeOID uint32
				if err := conn.QueryRow(ctx, "select coalesce(to_regclass('rebound_view')::oid, 0::oid)").Scan(&beforeOID); err != nil {
					t.Fatal(err)
				}
				candidate := "insert into other_plain (id, kind, target) values (2, 'safe', 'value'); " + shape.sql
				barrier := &writeTargetSnapshotBarrier{
					wantName: `"public"."rebound_view"`, probeOID: probeOID,
					events: make(chan writeTargetSnapshotEvent, 2), release: make(chan struct{}),
				}
				var releaseOnce sync.Once
				release := func() { releaseOnce.Do(func() { close(barrier.release) }) }
				finished := false
				t.Cleanup(func() {
					release()
					if !finished {
						testwait.Receive(t, "the released non-table census to return", barrier.events)
					}
				})
				go func() {
					report, err := Census(ctx, conn,
						[]Migration{{Version: 2, Name: "0002_non_table_identity.up.sql", SQL: candidate}},
						"schema_migrations", CensusOptions{TableLimit: 1, readThrough: func(tx pgx.Tx) pgx.Tx {
							return &writeTargetSnapshotTx{Tx: tx, barrier: barrier}
						}})
					barrier.events <- writeTargetSnapshotEvent{report: report, err: err}
				}()
				event := testwait.Receive(t, "the census to pause before resolving the non-table", barrier.events)
				if !event.reached {
					finished = true
					t.Fatalf("the census missed its target barrier: report %+v, error %v", event.report, event.err)
				}
				other := connect(t, ctx, conn.Config().ConnString())
				if _, err := other.Exec(ctx, change.ddl); err != nil {
					t.Fatalf("change the live view identity: %v", err)
				}
				var liveOID uint32
				if err := other.QueryRow(ctx, "select coalesce(to_regclass('rebound_view')::oid, 0::oid)").Scan(&liveOID); err != nil {
					t.Fatal(err)
				}
				if beforeOID == liveOID || (beforeOID != 0) != change.existed {
					t.Fatalf("the control must change existence or OID: before %d, live %d, existed %v", beforeOID, liveOID, change.existed)
				}
				release()
				event = testwait.Receive(t, "the paused non-table census to return", barrier.events)
				finished = true
				if barrier.probeErr != nil || barrier.observedLiveOID != liveOID || barrier.hits.Load() != 1 {
					t.Fatalf("the paused backend must observe the changed live identity: got %d, want %d, hits %d, error %v",
						barrier.observedLiveOID, liveOID, barrier.hits.Load(), barrier.probeErr)
				}
				if event.reached || event.err != nil || event.report == nil || len(event.report.Pending) != 1 {
					t.Fatalf("the paused census must return one pending migration: %+v", event)
				}
				entry := event.report.Pending[0]
				table, found := tableNamed(entry, "other_plain")
				if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 ||
					!refusalSays(entry, "unread", change.cause) {
					t.Fatalf("a non-table must not hide a disagreeing target: %+v, table %+v", entry, table)
				}
				fresh := censusOf(t, ctx, conn, []string{candidate})[0]
				table, found = tableNamed(fresh, "other_plain")
				if !found || table.BoundedWrites != 1 || len(fresh.Refusals) != 0 {
					t.Fatalf("a fresh census must admit the ordinary table beside agreed unrelated targets: %+v", fresh)
				}
			})
		}
	}
}
