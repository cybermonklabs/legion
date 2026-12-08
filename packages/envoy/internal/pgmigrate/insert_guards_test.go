package pgmigrate

import (
	"context"
	"fmt"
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

// The proof follows installed guards, SQL's three-valued logic and every VALUES row, not names.
// Admitted statements also run against Postgres, where an accidentally firing body raises.
func TestCensusProvesInstalledInsertGuardsForEveryRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedGuardDatabase(t, ctx)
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
			sql := "insert into guarded (kind, target, stamp) values (" + row.values + ") on conflict do nothing"
			entry := censusOf(t, ctx, conn, []string{sql})[0]
			table, ok := tableNamed(entry, "guarded")
			if !ok || !table.Exists || table.Bytes <= 1 {
				t.Fatalf("guarded must be above the one-byte limit: %+v, found %v", table, ok)
			}
			if !row.admit {
				if table.BoundedWrites != 0 || !refusalSays(entry, "installed_guard") {
					t.Fatalf("want a refusal naming installed_guard, got %+v", entry)
				}
				for _, says := range row.says {
					if !refusalSays(entry, says) {
						t.Fatalf("the refusal must identify %q: %+v", says, entry)
					}
				}
				return
			}
			if len(entry.Refusals) != 0 || entry.TableSizeExemption != "" || table.BoundedWrites != 1 ||
				!slices.Equal(table.Triggers, []string{"installed_guard"}) {
				t.Fatalf("want one bounded write beside installed_guard, got %+v, table %+v", entry, table)
			}
			var out strings.Builder
			(&Report{VersionTable: "schema_migrations", TableLimit: 1, Pending: []MigrationCensus{entry}}).Write(&out)
			if !strings.Contains(out.String(), "admitted for bounded writes") || !strings.Contains(out.String(), "installed_guard") {
				t.Fatalf("admission is not consumer-visible:\n%s", out.String())
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatalf("Postgres rejected a proven non-firing insert: %v", err)
			}
		})
	}
}

// Unknown is never SQL NULL. Each refusal names the installed trigger, even where boundedInsert
// rejects the statement before guard evaluation. Reviewed BEFORE bodies remain unsafe unless
// their own guard is non-firing; review of a row bound promises nothing about NEW's values.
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

func TestCensusProvesConstantDefaultsAndNonFiringBeforeInsertTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := installedGuardDatabase(t, ctx)
	for _, row := range []struct {
		name, setup, sql  string
		reviewedStatement bool
		statements        int
	}{
		{"constant omitted default", "", "insert into guarded (target) values ('value')", false, 1},
		{"implicit SQL null default", "alter table guarded alter kind drop default", "insert into guarded (target) values ('ask')", false, 1},
		{"positional values", "", "insert into guarded values ('waits_on_person', 'value')", false, 1},
		{"reordered columns", "", "insert into guarded (target, kind) values ('value', 'waits_on_person'), ('other', 'waits_on_person')", false, 1},
		{"noninsert event", "create trigger other_event after update or delete on guarded for each row execute function guard_body()", "insert into guarded values ('waits_on_person', 'value')", false, 1},
		{"reviewed insert statement trigger", "create trigger reviewed_statement after insert on guarded for each statement execute function guard_statement()", "insert into guarded values ('waits_on_person', 'value')", true, 1},
		{"reviewed update statement trigger", "create trigger reviewed_statement after update on guarded for each statement execute function guard_statement()", "insert into guarded values ('waits_on_person', 'value')", true, 1},
		{"disabled insert trigger", "create trigger disabled_guard after insert on guarded for each row execute function guard_body(); alter table guarded disable trigger disabled_guard", "insert into guarded values ('waits_on_person', 'value')", false, 1},
		{"nonfiring before", "create trigger before_guard before insert on guarded for each row when (new.kind = 'copied_from') execute function guard_rewrite()", "insert into guarded values ('waits_on_person', 'value')", false, 1},
		{"supplied value ignores volatile default", "alter table guarded alter kind set default guard_default()", "insert into guarded values ('waits_on_person', 'value')", false, 1},
		{"different column order then omitted default", "", "insert into guarded (target, kind) values ('value', 'waits_on_person'); insert into guarded (target) values ('value')", false, 2},
		{"omitted default then supplied value", "", "insert into guarded (target) values ('value'); insert into guarded (kind, target) values ('other', 'ask')", false, 2},
		{"shared cast inputs across triggers", "create trigger other_guard after insert on guarded for each row when (new.kind = 'copied_from' and new.target = 'ask') execute function guard_body()", "insert into guarded values ('waits_on_person'::text, 'value'::text), ('other'::text, 'ask'::text)", false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, `drop table if exists guarded cascade;
				create table guarded (kind text default 'waits_on_person', target text);
				insert into guarded values ('seed', 'value');
				create trigger installed_guard after insert on guarded for each row when (new.kind = 'copied_from') execute function guard_body();
				`+row.setup); err != nil {
				t.Fatal(err)
			}
			reviewed := slices.Clone(reviewedTriggers)
			if row.reviewedStatement {
				reviewed = append(reviewed, reviewedTrigger{table: "guarded", trigger: "reviewed_statement", bounded: "it returns null and reads no table"})
			}
			entry := censusReviewing(t, ctx, conn, []string{row.sql}, reviewed)[0]
			table, ok := tableNamed(entry, "guarded")
			if !ok || table.Bytes <= 1 || table.BoundedWrites != row.statements || len(entry.Refusals) != 0 {
				t.Fatalf("want constant/default/event proof to admit the insert, got %+v, table %+v", entry, table)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, row.sql); err != nil {
				t.Fatalf("run the admitted insert: %v", err)
			}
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

	// Verify parsed target extraction directly across all 10x7 combinations, including statement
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
		if got, _ := resolve(t, ``, "guarded", false); got.known || got.reason != writeTargetMissing {
			t.Errorf(`empty search_path unqualified: got %+v, want writeTargetMissing`, got)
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
	for _, row := range []struct {
		name, target string
	}{
		{"view", "guarded_view"},
		{"partitioned table", "guarded_part"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sql := first + "insert into " + row.target + " (id, kind, target) values (3, 'copied_from', 'ask')"
			entry := censusOf(t, ctx, conn, []string{sql})[0]
			table, found := tableNamed(entry, "guarded")
			if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 0 {
				t.Fatalf("non-table target %s must refuse guarded: %+v, table %+v", row.target, entry, table)
			}
			if !refusalSays(entry, "unread", "not a plain table", "statement 2", "installed_guard") {
				t.Fatalf("non-table target %s must refuse as unread non-table at statement 2: %+v", row.target, entry)
			}
		})
	}
}

// guardSnapshotEvent signals either that the census has reached its guard read, before sending
// it, or that it has returned. One channel lets the test fail if the census returns without
// reaching the barrier, rather than waiting for a barrier that will never be reached.
type guardSnapshotEvent struct {
	reached bool
	report  *Report
	err     error
}

type guardSnapshotBarrier struct {
	once    sync.Once
	events  chan guardSnapshotEvent
	release chan struct{}
}

func (b *guardSnapshotBarrier) before(ctx context.Context, sql string) {
	if sql != installedInsertTriggersQuery {
		return
	}
	b.once.Do(func() {
		b.events <- guardSnapshotEvent{reached: true}
		select {
		case <-b.release:
		case <-ctx.Done():
		}
	})
}

// guardSnapshotTx forwards every actual catalog query, pausing only before the first
// installedInsertTriggersQuery. Every transaction Begin returns is wrapped too: classifier.read
// sends that query inside a savepoint, as it does at the head before the raw stored-guard reader.
type guardSnapshotTx struct {
	pgx.Tx
	barrier *guardSnapshotBarrier
}

func (s *guardSnapshotTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := s.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &guardSnapshotTx{Tx: nested, barrier: s.barrier}, nil
}

func (s *guardSnapshotTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s.barrier.before(ctx, sql)
	return s.Tx.Exec(ctx, sql, args...)
}

func (s *guardSnapshotTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.barrier.before(ctx, sql)
	return s.Tx.Query(ctx, sql, args...)
}

func (s *guardSnapshotTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	s.barrier.before(ctx, sql)
	return s.Tx.QueryRow(ctx, sql, args...)
}

// CREATE OR REPLACE TRIGGER keeps the trigger's oid. The census must nevertheless read the guard
// of its own repeatable-read snapshot, not the replacement's, even when the name, events, timing,
// level, function and enablement are unchanged. The barrier is before installedInsertTriggersQuery,
// the first statement that supplies the guard, after the earlier catalog reads established the
// census's snapshot. It is the same barrier at the head that read deparsed trigger definitions.
func TestCensusReadsTheGuardFromItsOwnSnapshotWhenTheTriggerIsReplaced(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, original, replacement string
		pausedAdmits                bool
	}{
		{"forward", "waits_on_person", "copied_from", false},
		{"reverse", "copied_from", "waits_on_person", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			conn := installedGuardDatabase(t, ctx)
			if _, err := conn.Exec(ctx, `create table guarded (kind text, target text);
				insert into guarded values ('seed', 'value');
				create trigger installed_guard after insert on guarded for each row
				when (new.kind = '`+row.original+`') execute function guard_body()`); err != nil {
				t.Fatal(err)
			}
			check := func(stage string, entry MigrationCensus, admit bool) {
				t.Helper()
				t.Logf("%s: refusals %q; tables %+v", stage, entry.Refusals, entry.Tables)
				table, found := tableNamed(entry, "guarded")
				if !found || !table.Exists || table.Bytes <= 1 || entry.TableSizeExemption != "" || entry.ConcurrentIndex {
					t.Fatalf("%s must judge guarded above the one-byte limit by bounded writes: %+v", stage, entry)
				}
				if admit {
					if len(entry.Refusals) != 0 || table.BoundedWrites != 1 ||
						!slices.Equal(table.Triggers, []string{"installed_guard"}) {
						t.Fatalf("%s must admit one bounded write beside installed_guard: %+v", stage, entry)
					}
				} else if table.BoundedWrites != 0 || !refusalSays(entry, "installed_guard") {
					t.Fatalf("%s must refuse naming installed_guard: %+v", stage, entry)
				}
			}
			// First prove the original clause is supported: it is false for this candidate,
			// identical to the race's candidate except for kind.
			check("original false control", censusOf(t, ctx, conn,
				[]string{"insert into guarded (kind, target) values ('other', 'value')"})[0], true)

			type witness struct {
				oid, function uint32
				mask          int32
				enabled, qual string
			}
			readWitness := func(connection *pgx.Conn) witness {
				t.Helper()
				var held witness
				if err := connection.QueryRow(ctx, `select oid, tgtype::int, tgfoid, tgenabled::text, tgqual::text
					from pg_trigger where tgrelid = 'guarded'::regclass and tgname = 'installed_guard'`).
					Scan(&held.oid, &held.mask, &held.function, &held.enabled, &held.qual); err != nil {
					t.Fatalf("read the installed trigger witness: %v", err)
				}
				return held
			}
			before := readWitness(conn)
			if before.mask != 5 || before.enabled != "O" || before.qual == "" {
				t.Fatalf("the control must be an enabled, guarded AFTER ROW INSERT trigger: %+v", before)
			}
			const candidate = "insert into guarded (kind, target) values ('waits_on_person', 'value')"
			barrier := &guardSnapshotBarrier{events: make(chan guardSnapshotEvent, 2), release: make(chan struct{})}
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(barrier.release) }) }
			finished := false
			t.Cleanup(func() {
				release()
				if !finished {
					testwait.Receive(t, "the released census to return before its connection closes", barrier.events)
				}
			})
			go func() {
				report, err := (Locking{}).Census(ctx, conn,
					[]Migration{{Version: 2, Name: "0002_guard_snapshot.up.sql", SQL: candidate}},
					"schema_migrations", CensusOptions{TableLimit: 1, readThrough: func(tx pgx.Tx) pgx.Tx {
						return &guardSnapshotTx{Tx: tx, barrier: barrier}
					}})
				barrier.events <- guardSnapshotEvent{report: report, err: err}
			}()
			event := testwait.Receive(t, "the census to pause before its first installed-trigger guard read", barrier.events)
			if !event.reached {
				finished = true
				t.Fatalf("the census returned without reaching the guard-read barrier: report %+v, error %v", event.report, event.err)
			}

			other := connect(t, ctx, conn.Config().ConnString())
			replacement, err := other.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = replacement.Rollback(context.Background()) }()
			if _, err := replacement.Exec(ctx, `create or replace trigger installed_guard after insert on guarded for each row
				when (new.kind = '`+row.replacement+`') execute function guard_body()`); err != nil {
				t.Fatalf("replace the trigger while the census waits before its guard read: %v", err)
			}
			if err := replacement.Commit(ctx); err != nil {
				t.Fatalf("commit the trigger replacement: %v", err)
			}
			after := readWitness(other)
			t.Logf("guard witnesses before=%+v after=%+v", before, after)
			if before.oid != after.oid || before.mask != after.mask || before.function != after.function ||
				before.enabled != after.enabled || before.qual == after.qual || after.qual == "" {
				t.Fatalf("replacement must change only the guard, preserving oid, tgtype, tgfoid and tgenabled: before=%+v after=%+v", before, after)
			}
			release()
			event = testwait.Receive(t, "the census paused at the guard-read barrier to return", barrier.events)
			finished = true
			if event.reached || event.err != nil || event.report == nil || len(event.report.Pending) != 1 {
				t.Fatalf("the paused census did not return one pending migration: %+v", event)
			}
			check("paused census", event.report.Pending[0], row.pausedAdmits)
			check("fresh census", censusOf(t, ctx, conn, []string{candidate})[0], !row.pausedAdmits)
		})
	}
}
