package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestTheApplyOrderTestAlignsColumnsByName(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql": pgdumpFixture(t, "column-order-common.sql"),
		"0003_z.up.sql": pgdumpFixture(t, "column-order-z.sql"),
	}
	seen := map[string]int{}
	result := compareApplyOrders(t, t.Context(), craftedSet(base),
		craftedSet(base, map[string]string{"0002_a.up.sql": pgdumpFixture(t, "column-order-a.sql")}),
		seedStatements("insert into t (id) values (1)"), func(ctx context.Context, order string, store *Store) error {
			var columns []string
			if err := store.Pool.QueryRow(ctx, `select array_agg(attname::text order by attnum)
				from pg_attribute where attrelid = 't'::regclass and attnum > 0 and not attisdropped`).Scan(&columns); err != nil {
				return err
			}
			want := []string{"id", "z_text", "a_text"}
			if order == "fresh" {
				want = []string{"id", "a_text", "z_text"}
			}
			if !slices.Equal(columns, want) {
				return fmt.Errorf("%s columns are %q, want %q", order, columns, want)
			}
			var id int
			var a, z string
			if err := store.Pool.QueryRow(ctx, "select id, a_text, z_text from t").Scan(&id, &a, &z); err != nil {
				return err
			}
			if id != 1 || a != "alpha" || z != "zulu" {
				return fmt.Errorf("%s named row is (%d,%q,%q), want (1,alpha,zulu)", order, id, a, z)
			}
			seen[order]++
			return nil
		})
	requirePairs(t, result, [2]string{"0002_a.up.sql", "0003_z.up.sql"})
	if seen["deployed"] != 2 || seen["fresh"] != 1 {
		t.Fatalf("observed clones %v, want two deployed and one fresh", seen)
	}
	if result.difference != "" {
		t.Errorf("equal named definitions and values differ only in column placement: %s", result.difference)
	}
}

func logicalStores(t *testing.T, before, after string) (*Store, *Store) {
	t.Helper()
	one, other := openEmptyTestStore(t), openEmptyTestStore(t)
	logicalExec(t, one, before)
	logicalExec(t, other, after)
	return one, other
}

func logicalExec(t *testing.T, store *Store, sql string) {
	t.Helper()
	if _, err := store.Pool.Exec(t.Context(), sql); err != nil {
		t.Fatalf("execute crafted SQL: %v", err)
	}
}

func logicalText(t *testing.T, store *Store, sql string) string {
	t.Helper()
	var value string
	if err := store.Pool.QueryRow(t.Context(), sql).Scan(&value); err != nil {
		t.Fatalf("observe crafted database: %v", err)
	}
	return value
}

func logicalObservation(t *testing.T, one, other *Store, sql, wantOne, wantOther string) {
	t.Helper()
	if got := logicalText(t, one, sql); got != wantOne {
		t.Fatalf("deployed observation %q, want %q", got, wantOne)
	}
	if got := logicalText(t, other, sql); got != wantOther {
		t.Fatalf("fresh observation %q, want %q", got, wantOther)
	}
}

func logicalEquality(t *testing.T, one, other *Store) {
	t.Helper()
	if difference := applyOrderDifference(t, t.Context(), one, other, nil); difference != "" {
		t.Fatalf("equal databases differ: %s", difference)
	}
}

func logicalDifference(t *testing.T, one, other *Store, schema bool, words ...string) {
	t.Helper()
	difference := applyOrderDifference(t, t.Context(), one, other, nil)
	if difference == "" {
		t.Fatal("the comparison accepted different databases")
	}
	if strings.Contains(difference, "the schemas differ") != schema {
		t.Fatalf("difference is not from the intended schema=%t property: %s", schema, difference)
	}
	for _, word := range words {
		if !strings.Contains(difference, word) {
			t.Errorf("difference lacks %q: %s", word, difference)
		}
	}
}

func keepLogicalFact(t *testing.T, setup, mutation, probe, before, after string, schema bool, words ...string) {
	t.Helper()
	one, other := logicalStores(t, setup, setup)
	logicalEquality(t, one, other)
	logicalExec(t, other, mutation)
	logicalObservation(t, one, other, probe, before, after)
	logicalDifference(t, one, other, schema, words...)
}

func partitionedCommentStores(t *testing.T, partitioned string) (*Store, *Store) {
	t.Helper()
	common := fmt.Sprintf("create table %s (id integer) partition by list (id);", partitioned)
	a := fmt.Sprintf("alter table %s add column a_text text;", partitioned)
	z := fmt.Sprintf("alter table %s add column z_text text;", partitioned)
	finish := fmt.Sprintf(`comment on column %s.a_text is 'alpha';
		comment on column %s.z_text is 'zulu'; create table u (id integer);`, partitioned, partitioned)
	one, other := logicalStores(t, common+z+a+finish, common+a+z+finish)
	definitions := fmt.Sprintf(`select string_agg(a.attname || ':' || format_type(a.atttypid,a.atttypmod) || ':' ||
		coalesce(col_description(a.attrelid,a.attnum),''), ',' order by a.attname) from pg_attribute a
		where a.attrelid = '%s'::regclass and a.attnum > 0 and not a.attisdropped`, partitioned)
	logicalObservation(t, one, other, definitions,
		"a_text:text:alpha,id:integer:,z_text:text:zulu", "a_text:text:alpha,id:integer:,z_text:text:zulu")
	layout := fmt.Sprintf(`select string_agg(attname, ',' order by attnum) from pg_attribute
		where attrelid = '%s'::regclass and attnum > 0 and not attisdropped`, partitioned)
	logicalObservation(t, one, other, layout, "id,z_text,a_text", "id,a_text,z_text")
	for _, store := range []*Store{one, other} {
		dump := schemaDump(t, store.Pool.Config().ConnString())
		state := strings.Index(dump, "SET default_table_access_method = heap;")
		comment := strings.LastIndex(dump, "COMMENT ON COLUMN public."+partitioned+".")
		heap := strings.Index(dump, "CREATE TABLE public.u (")
		if state < 0 || comment < 0 || heap < 0 {
			t.Fatal("dump lacks the column comments or first heap's output state")
		}
		if partitioned == "p" {
			if !(comment < state && state < heap) {
				t.Fatal("partitioned comments do not precede the first heap's output state")
			}
			normalized, err := normalizeApplyOrderSchema(dump)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(normalized, dump[state:]) {
				t.Fatal("normalization moved or changed the first heap's output-state suffix")
			}
		}
		if partitioned == "w" && !(state < heap && heap < comment) {
			t.Fatal("first heap's output state does not precede the partitioned comments")
		}
	}
	return one, other
}

func TestTheApplyOrderTestAlignsPartitionedCommentsAfterFirstHeap(t *testing.T) {
	t.Parallel()
	one, other := partitionedCommentStores(t, "w")
	logicalEquality(t, one, other)
}

func TestTheApplyOrderTestKeepsPartitionedCommentBeforeFirstHeap(t *testing.T) {
	t.Parallel()
	one, other := partitionedCommentStores(t, "p")
	logicalEquality(t, one, other)
	logicalExec(t, other, "comment on column p.a_text is 'changed'")
	logicalObservation(t, one, other, `select col_description('p'::regclass,attnum) from pg_attribute
		where attrelid = 'p'::regclass and attname = 'a_text'`, "alpha", "changed")
	logicalObservation(t, one, other, "select count(*)::text from p", "0", "0")
	logicalDifference(t, one, other, true, "COMMENT ON COLUMN public.p.a_text", "alpha", "changed")
}

func TestTheApplyOrderTestAlignsPartitionedNotNullCommentsBeforeFirstHeap(t *testing.T) {
	t.Parallel()
	const common = "create table p (id integer) partition by list (id);"
	const a = "alter table p add column a_text text constraint a_required not null;"
	const z = "alter table p add column z_text text constraint z_required not null;"
	const finish = `comment on constraint a_required on p is 'alpha required';
		comment on constraint z_required on p is 'zulu required'; create table u (id integer);`
	one, other := logicalStores(t, common+z+a+finish, common+a+z+finish)
	logicalObservation(t, one, other, `select string_agg(a.attname || ':' || c.conname || ':' ||
		obj_description(c.oid,'pg_constraint'), ',' order by a.attname) from pg_constraint c
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
		where c.conrelid = 'p'::regclass and c.contype = 'n'`,
		"a_text:a_required:alpha required,z_text:z_required:zulu required",
		"a_text:a_required:alpha required,z_text:z_required:zulu required")
	logicalObservation(t, one, other, `select string_agg(attname, ',' order by attnum) from pg_attribute
		where attrelid = 'p'::regclass and attnum > 0 and not attisdropped`, "id,z_text,a_text", "id,a_text,z_text")
	for _, store := range []*Store{one, other} {
		dump := schemaDump(t, store.Pool.Config().ConnString())
		comment := strings.LastIndex(dump, "COMMENT ON CONSTRAINT ")
		state := strings.Index(dump, "SET default_table_access_method = heap;")
		if comment < 0 || state < comment {
			t.Fatal("named NOT NULL comments do not precede the first heap's output state")
		}
	}
	logicalEquality(t, one, other)
}

func logicalTableRowTypeStores(t *testing.T, finish string) (*Store, *Store) {
	t.Helper()
	common := pgdumpFixture(t, "column-order-common.sql")
	a, z := pgdumpFixture(t, "column-order-a.sql"), pgdumpFixture(t, "column-order-z.sql")
	const seed = "insert into t (id,a_text,z_text) values (1,'alpha','zulu');"
	one, other := logicalStores(t, common+z+a+seed+finish, common+a+z+seed+finish)
	logicalObservation(t, one, other, "select row(id,a_text,z_text)::text from t", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalObservation(t, one, other, `select string_agg(attname, ',' order by attnum) from pg_attribute
		where attrelid = 't'::regclass and attnum > 0 and not attisdropped`, "id,z_text,a_text", "id,a_text,z_text")
	return one, other
}

func TestTheApplyOrderTestKeepsTableRowTypeNamedValues(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t,
		"create table h (v public.t); insert into h (v) values (row(1,'alpha','zulu')::public.t);")
	logicalObservation(t, one, other, "select v::text from h", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalObservation(t, one, other, "select (v).a_text from h", "zulu", "alpha")
	logicalObservation(t, one, other, "select (v).z_text from h", "alpha", "zulu")
	logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
}

func TestTheApplyOrderTestKeepsTableRowTypeInterfaces(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, consumer string
	}{
		{"column", "create table h (v public.t);"},
		{"array", "create table h (v public.t[]);"},
		{"domain", "create domain wrapped as public.t; create table h (v wrapped);"},
		{"nested", "create domain wrapped as public.t[]; create type nested as (v wrapped); create table h (v nested);"},
		{"range", "create type wrapped as range (subtype = public.t); create table h (v wrapped);"},
		{"function argument", "create function f(v public.t[]) returns integer language sql as 'select 1';"},
		{"function result", "create function f() returns public.t language sql as 'select t from t';"},
		{"view column", "create view v as select t as value from t;"},
		{"typed table", "create type wrapped as (v public.t); create table h of wrapped;"},
	} {
		t.Run(row.name, func(t *testing.T) {
			one, other := logicalTableRowTypeStores(t, row.consumer)
			if strings.Contains(row.consumer, "create table h") {
				logicalObservation(t, one, other, "select count(*)::text from h", "0", "0")
			}
			logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
		})
	}
}

func TestTheApplyOrderTestAcceptsEqualTableRowTypeLayouts(t *testing.T) {
	t.Parallel()
	const setup = `create table t (id integer,a_text text,z_text text);
		insert into t (id,a_text,z_text) values (1,'alpha','zulu');
		create table h (v public.t);
		insert into h (v) values (row(1,'alpha','zulu')::public.t);`
	one, other := logicalStores(t, setup, setup)
	logicalObservation(t, one, other, "select row((v).id,(v).a_text,(v).z_text)::text from h",
		"(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalEquality(t, one, other)
}

func TestTheApplyOrderTestAlignsUnconsumedTableRowTypes(t *testing.T) {
	t.Parallel()
	t.Run("bare table", func(t *testing.T) {
		one, other := logicalTableRowTypeStores(t, "")
		logicalEquality(t, one, other)
	})
	t.Run("unrelated consumed rowtype", func(t *testing.T) {
		one, other := logicalTableRowTypeStores(t, `create table q (id integer,a_text text,z_text text);
			create table h (v public.q);
			insert into h (v) values (row(2,'other alpha','other zulu')::public.q);`)
		logicalObservation(t, one, other, "select row((v).id,(v).a_text,(v).z_text)::text from h",
			`(2,"other alpha","other zulu")`, `(2,"other alpha","other zulu")`)
		logicalEquality(t, one, other)
	})
	t.Run("whole row JSONB", func(t *testing.T) {
		one, other := logicalTableRowTypeStores(t, "create view h as select to_jsonb(t) as value from t;")
		logicalObservation(t, one, other, "select value::text from h",
			`{"id": 1, "a_text": "alpha", "z_text": "zulu"}`, `{"id": 1, "a_text": "alpha", "z_text": "zulu"}`)
		logicalEquality(t, one, other)
	})
	t.Run("whole row change trigger", func(t *testing.T) {
		one, other := logicalTableRowTypeStores(t, `create function fire() returns trigger language plpgsql as 'begin return new; end';
			create trigger h before update on t for each row when (old.* is distinct from new.*) execute function fire();`)
		for _, store := range []*Store{one, other} {
			logicalExec(t, store, "update t set a_text = a_text || '_changed'")
		}
		logicalObservation(t, one, other, "select row(a_text,z_text)::text from t", "(alpha_changed,zulu)", "(alpha_changed,zulu)")
		logicalEquality(t, one, other)
	})
	for _, row := range []struct {
		name, expression, value string
	}{
		{"whole row equality", "one = other", "true"},
		{"whole row inequality", "one <> other", "false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			one, other := logicalTableRowTypeStores(t,
				"create view h as select "+row.expression+" as value from t one cross join t other;")
			logicalObservation(t, one, other, "select value::text from h", row.value, row.value)
			logicalEquality(t, one, other)
		})
	}
}

type tableRowTypeOwner struct {
	name, create, drop string
	references         int
}

func (o tableRowTypeOwner) run(t *testing.T, one, other *Store, compare func(*testing.T)) {
	t.Run(o.name, func(t *testing.T) { o.compare(t, one, other, compare) })
}

func (o tableRowTypeOwner) compare(t *testing.T, one, other *Store, compare func(*testing.T)) {
	t.Helper()
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, o.create)
		defer logicalExec(t, store, o.drop)
	}
	count := strconv.Itoa(o.references)
	logicalObservation(t, one, other, `select count(*)::text from pg_depend where refclassid = 'pg_type'::regclass
		and refobjid in ('public.t'::regtype,'public.t[]'::regtype) and deptype <> 'i'`, count, count)
	compare(t)
}

func TestTheApplyOrderTestAcceptsTableRowTypeIdentities(t *testing.T) {
	t.Parallel()
	for _, owner := range []tableRowTypeOwner{
		{"default", "create table h (kind regtype default 'public.t'::regtype)", "drop table h", 1},
		{"array default", "create table h (kind regtype default 'public.t[]'::regtype)", "drop table h", 1},
		{"check", "alter table u add constraint h check (kind <> 'public.t'::regtype)", "alter table u drop constraint h", 1},
		{"domain default", "create domain h as regtype default 'public.t'::regtype", "drop domain h", 1},
		{"view", "create view h as select 'public.t'::regtype::text as name, v from u where kind = 'public.t'::regtype", "drop view h", 1},
		{"view with numeric lookalikes", "create view h as select 'public.t'::regtype as %[1]s, repeat('x', %[2]s) as w", "drop view h", 1},
		{"index expression", "create index h on u ((kind = 'public.t'::regtype))", "drop index h", 1},
		{"index predicate", "create index h on u (v) where kind = 'public.t'::regtype", "drop index h", 1},
		{"partition key", "create table h (kind regtype) partition by list ((kind = 'public.t'::regtype))", "drop table h", 1},
		{"policy", "create policy h on u using (kind = 'public.t'::regtype)", "drop policy h on u", 1},
		{"trigger condition", "create trigger h before insert on u for each row when (new.kind = 'public.t'::regtype) execute function fire()", "drop trigger h on u", 1},
		{"function default", "create function h(kind regtype default 'public.t'::regtype) returns integer language sql as 'select 1'", "drop function h", 1},
		{"function body", "create function h() returns regtype language sql begin atomic select 'public.t'::regtype; end", "drop function h", 1},
		{"statistics", "create statistics h on (kind = 'public.t'::regtype), v from u", "drop statistics h", 1},
		{"publication filter", "create publication h for table u where (kind = 'public.t'::regtype)", "drop publication h", 1},
	} {
		t.Run(owner.name, func(t *testing.T) {
			t.Parallel()
			one, other := logicalTableRowTypeStores(t, `create table u (kind regtype, v integer);
				create function fire() returns trigger language plpgsql as 'begin return new; end';`)
			if strings.Contains(owner.create, "%[") {
				oid := logicalText(t, one, "select 'public.t'::regtype::oid::text")
				owner.create = fmt.Sprintf(owner.create, pgx.Identifier{oid}.Sanitize(), oid)
			}
			owner.compare(t, one, other, func(t *testing.T) { logicalEquality(t, one, other) })
		})
	}
}

func TestTheApplyOrderTestKeepsTableRowTypeExpressions(t *testing.T) {
	t.Parallel()
	const identity = "'public.t'::regtype"
	const cast = "(row(1,'alpha','zulu')::public.t)::text"
	const mixed = identity + "::text || " + cast
	for _, owner := range []tableRowTypeOwner{
		{"default cast", "create table h (w text default " + cast + ")", "drop table h", 1},
		{"default constant", "create table h (w text default '(1,alpha,zulu)'::public.t::text)", "drop table h", 1},
		{"mixed default", "create table h (w text default " + mixed + ")", "drop table h", 1},
		{"view cast", "create view h as select " + cast + " as w", "drop view h", 1},
		{"mixed view", "create view h as select " + mixed + " as w", "drop view h", 1},
		{"view column definitions", "create view h as select " + identity + " as kind, count(*) as n from json_to_recordset('[]') as x(v public.t)", "drop view h", 1},
		{"mixed check", "alter table u add constraint h check (w <> " + mixed + ")", "alter table u drop constraint h", 1},
		{"mixed policy", "create policy h on u using (w <> " + mixed + ")", "drop policy h on u", 1},
		{"mixed function body", "create function h() returns text language sql begin atomic select " + mixed + "; end", "drop function h", 1},
		{"argument beside identity default", "create function h(v public.t, kind regtype default " + identity + ") returns integer language sql as 'select 1'", "drop function h", 2},
		{"column beside identity default", "create table h (kind regtype default " + identity + ", v public.t)", "drop table h", 2},
		{"column beside identity partition key", "create table h (kind regtype, v public.t) partition by list ((kind = " + identity + "))", "drop table h", 2},
		{"domain beside identity check", "create domain h as public.t check (" + identity + " is not null)", "drop domain h", 2},
	} {
		t.Run(owner.name, func(t *testing.T) {
			t.Parallel()
			one, other := logicalTableRowTypeStores(t, "create table u (w text);")
			owner.compare(t, one, other, func(t *testing.T) {
				logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
			})
		})
	}
	t.Run("whole row text", func(t *testing.T) {
		t.Parallel()
		one, other := logicalTableRowTypeStores(t, "create view h as select t::text as value from t;")
		logicalObservation(t, one, other, "select value from h", "(1,zulu,alpha)", "(1,alpha,zulu)")
		logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
	})
	t.Run("equal layout whole row text", func(t *testing.T) {
		t.Parallel()
		const setup = `create table t (id integer, a_text text, z_text text);
			insert into t (id,a_text,z_text) values (1,'alpha','zulu');
			create view h as select t::text as value from t;`
		one, other := logicalStores(t, setup, setup)
		logicalObservation(t, one, other, "select value from h", "(1,alpha,zulu)", "(1,alpha,zulu)")
		logicalEquality(t, one, other)
	})
	t.Run("JSONB beside ordered text", func(t *testing.T) {
		t.Parallel()
		one, other := logicalTableRowTypeStores(t, "create view h as select to_jsonb(t)::text || t::text as value from t;")
		logicalObservation(t, one, other, "select value from h",
			`{"id": 1, "a_text": "alpha", "z_text": "zulu"}(1,zulu,alpha)`,
			`{"id": 1, "a_text": "alpha", "z_text": "zulu"}(1,alpha,zulu)`)
		logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
	})
	t.Run("whole row equals positional row", func(t *testing.T) {
		t.Parallel()
		one, other := logicalTableRowTypeStores(t, "create view h as select (t = row(1,'alpha','zulu')::t)::text as value from t;")
		logicalObservation(t, one, other, "select value from h", "false", "true")
		logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
	})
	for _, row := range []struct {
		name, prefix, column, value string
	}{
		{"JSON field equality", "", "json", `'{}'::json`},
		{"nested JSON field equality", "create type pt as (x json);", "pt", `row('{}'::json)::pt`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			common := row.prefix + "create table n (id integer);"
			a, z := "alter table n add column a integer;", "alter table n add column z "+row.column+";"
			finish := "insert into n (id,a,z) values (1,1," + row.value + `);
				create function fire() returns trigger language plpgsql as 'begin return new; end';
				create trigger h before update on n for each row
				when (old.* is distinct from new.*) execute function fire();`
			one, other := logicalStores(t, common+a+z+finish, common+z+a+finish)
			for i, store := range []*Store{one, other} {
				tx, err := store.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				_, updateErr := tx.Exec(t.Context(), "update n set a = a + 1")
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				if i == 0 && updateErr != nil {
					t.Fatalf("changed integer before JSON must short-circuit equality: %v", updateErr)
				}
				if i == 1 {
					state, ok := updateErr.(interface{ SQLState() string })
					if !ok || state.SQLState() != "42883" {
						t.Fatalf("JSON before changed integer must lack equality: %v", updateErr)
					}
				}
			}
			logicalLayoutRefusal(t, one, other, "equality", "json")
			same, again := logicalStores(t, common+a+z+finish, common+a+z+finish)
			logicalEquality(t, same, again)
		})
	}
}

func TestTheApplyOrderTestKeepsJoinedRowInterfaces(t *testing.T) {
	t.Parallel()
	const extra = "create table u (id integer, v integer); insert into u values (1,7);"
	for _, row := range []struct {
		name, setup, probe, before, after string
		comparison                        string
	}{
		{"view", "create view h as select j::text as value from (u join t using (id)) j",
			"select value from h", "(1,7,zulu,alpha)", "(1,7,alpha,zulu)", "ordered"},
		{"parsed function", "create function h() returns text language sql begin atomic select j::text from (u join t using (id)) j; end",
			"select h()", "(1,7,zulu,alpha)", "(1,7,alpha,zulu)", "ordered"},
		{"join equality", "create view h as select (j = s)::text as value from (u join t using (id)) j, (select 1 as id,7 as v,'alpha'::text as a,'zulu'::text as z) s",
			"select value from h", "false", "true", "ordered"},
		{"join JSONB", "create view h as select to_jsonb(j)::text as value from (u join t using (id)) j",
			"select value from h", `{"v": 7, "id": 1, "a_text": "alpha", "z_text": "zulu"}`, `{"v": 7, "id": 1, "a_text": "alpha", "z_text": "zulu"}`, "unsupported"},
		{"unrelated join", "create table n (id integer, k text); insert into n values (1,'fixed'); create view h as select j::text as value from (u join n using (id)) j",
			"select value from h", "(1,7,fixed)", "(1,7,fixed)", "equal"},
		{"named subquery", "create view h as select s::text as value from (select id,a_text,z_text from t) s",
			"select value from h", "(1,alpha,zulu)", "(1,alpha,zulu)", "equal"},
		{"nested aliases", "create table n(k integer); insert into n values(8); create view h as select to_jsonb(j)->>'p' as value from ((n cross join t) x(k,id,p,q) cross join (select 7 as c) y) j",
			"select value from h", "zulu", "alpha", "unsupported"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			one, other := logicalTableRowTypeStores(t, extra)
			logicalEquality(t, one, other)
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, row.setup)
			}
			logicalObservation(t, one, other, row.probe, row.before, row.after)
			switch row.comparison {
			case "ordered":
				logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
			case "unsupported":
				logicalLayoutRefusal(t, one, other, "join JSONB")
			case "equal":
				logicalEquality(t, one, other)
			default:
				t.Fatalf("unknown comparison expectation %q", row.comparison)
			}
			const common = "create table t (id integer,a_text text,z_text text); insert into t (id,a_text,z_text) values (1,'alpha','zulu');"
			same, again := logicalStores(t, common+extra+row.setup, common+extra+row.setup)
			logicalEquality(t, same, again)
		})
	}
	t.Run("view before final column", func(t *testing.T) {
		t.Parallel()
		const common = "create table t(id integer); create table u(v integer); insert into t values(1); insert into u values(7);"
		const a = "alter table t add column a_text text default 'alpha';"
		const z = "alter table t add column z_text text default 'zulu';"
		const view = "create view h as select to_jsonb(j) as value from (u cross join t) j;"
		one, other := logicalStores(t, common+z+view+a, common+a+z+view)
		logicalObservation(t, one, other, "select (value ? 'a_text')::text from h", "false", "true")
		logicalLayoutRefusal(t, one, other, "join JSONB")
		same, again := logicalStores(t, common+a+z+view, common+a+z+view)
		logicalEquality(t, same, again)
		const tableView = "create view h as select to_jsonb(t) as value from t;"
		tableOne, tableOther := logicalStores(t, common+z+tableView+a, common+a+z+tableView)
		logicalObservation(t, tableOne, tableOther, "select (value ? 'a_text')::text from h", "true", "true")
		logicalEquality(t, tableOne, tableOther)
	})
}

func TestTheApplyOrderTestRefusesStoredCatalogReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, expression, before, after string }{
		{"attributes", "select attname::text as value from pg_catalog.pg_attribute where attrelid='public.t'::regclass and attnum=2", "z_text", "a_text"},
		{"information schema", "select column_name::text as value from information_schema.columns where table_schema='public' and table_name='t' and ordinal_position=2", "z_text", "a_text"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			one, other := logicalTableRowTypeStores(t, "")
			logicalEquality(t, one, other)
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, "create view h as "+row.expression)
			}
			logicalObservation(t, one, other, "select value from h", row.before, row.after)
			logicalLayoutRefusal(t, one, other, "system relation")
			const common = "create table t (id integer,a_text text,z_text text); insert into t (id,a_text,z_text) values (1,'alpha','zulu');"
			same, again := logicalStores(t, common+"create view h as "+row.expression, common+"create view h as "+row.expression)
			logicalEquality(t, same, again)
		})
	}
}

func TestTheApplyOrderTestAcceptsANewerUnshippedMigration(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"0001_t.up.sql": "create table t (id integer); create function opaque() returns integer language sql as 'select 2';",
		"0003_z.up.sql": "alter table t add column z text;",
	}
	const added = "alter table t add column a text;"
	old := compareApplyOrders(t, t.Context(), craftedSet(base), craftedSet(base, map[string]string{"0002_a.up.sql": added}), seedStatements("insert into t (id) values (1)"), nil)
	requirePairs(t, old, [2]string{"0002_a.up.sql", "0003_z.up.sql"})
	if !strings.Contains(old.difference, "unsupported") || !strings.Contains(old.difference, "opaque") {
		t.Fatalf("unknown body did not refuse reordered migration: %s", old.difference)
	}
	newer := compareApplyOrders(t, t.Context(), craftedSet(base), craftedSet(base, map[string]string{"0004_a.up.sql": added}), seedStatements("insert into t (id) values (1)"), nil)
	if len(newer.pairs) != 0 || newer.difference != "" {
		t.Fatalf("newer unshipped migration still refuses: pairs=%v difference=%s", newer.pairs, newer.difference)
	}
}

func TestTheApplyOrderTestKeepsExtensionRoutineInterfaces(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, definition, probe, before, after string
	}{
		{"result", "create function h() returns public.t language sql as 'select null::integer, null::text, null::text'",
			"select (h() is null)::text", "true", "true"},
		{"parsed body", "create function h() returns text language sql begin atomic select t::text from t; end",
			"select h()", "(1,zulu,alpha)", "(1,alpha,zulu)"},
		{"default", "create function h(value text default ('(1,alpha,zulu)'::public.t).a_text) returns text language sql as 'select $1'",
			"select h()", "zulu", "alpha"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			one, other := logicalTableRowTypeStores(t, "")
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, "create extension btree_gin; "+row.definition+"; alter extension btree_gin add function h")
			}
			logicalObservation(t, one, other, row.probe, row.before, row.after)
			words := []string{"table-rowtype", "a_text", "z_text"}
			if row.name == "result" {
				words = append(words, "declared ordered routine interface")
			}
			logicalDifference(t, one, other, true, words...)
			const common = "create table t (id integer,a_text text,z_text text); insert into t (id,a_text,z_text) values (1,'alpha','zulu');"
			same, again := logicalStores(t, common+"create extension btree_gin; "+row.definition+"; alter extension btree_gin add function h", common+"create extension btree_gin; "+row.definition+"; alter extension btree_gin add function h")
			logicalEquality(t, same, again)
		})
	}
}

func TestTheApplyOrderTestKeepsAggregateStateTypes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, definition, probe string
	}{
		{"ordinary", `create aggregate h(jsonb) (sfunc=pg_catalog.jsonb_populate_record,
			stype=public.t, finalfunc=pg_catalog.to_jsonb, initcond='(1,alpha,zulu)');`,
			"select h('{}'::jsonb)->>'a_text'"},
		{"moving", `create aggregate h(jsonb) (sfunc=pg_catalog.jsonb_concat, stype=jsonb, initcond='{}',
			msfunc=pg_catalog.jsonb_populate_record, minvfunc=pg_catalog.jsonb_populate_record,
			mstype=public.t, mfinalfunc=pg_catalog.to_jsonb, minitcond='(1,alpha,zulu)');`,
			"select h('{}'::jsonb) over (order by i rows between 1 preceding and current row)->>'a_text' from generate_series(1,3) i order by i desc limit 1"},
	} {
		for _, extension := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/extension=%t", row.name, extension), func(t *testing.T) {
				t.Parallel()
				setup := row.definition
				if extension {
					setup += "create extension btree_gin; alter extension btree_gin add aggregate h(jsonb);"
				}
				one, other := logicalTableRowTypeStores(t, setup)
				logicalObservation(t, one, other, row.probe, "zulu", "alpha")
				logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
				const common = "create table t(id integer,a_text text,z_text text); insert into t(id,a_text,z_text) values(1,'alpha','zulu');"
				same, again := logicalStores(t, common+setup, common+setup)
				logicalEquality(t, same, again)
			})
		}
	}
}

func TestTheApplyOrderTestKeepsExtensionCastInterfaces(t *testing.T) {
	t.Parallel()
	const setup = `create extension btree_gin; create cast (text as public.t) with inout;
		alter extension btree_gin add cast (text as public.t);`
	one, other := logicalTableRowTypeStores(t, setup)
	logicalObservation(t, one, other, "select (('(1,alpha,zulu)'::text)::public.t).a_text", "zulu", "alpha")
	logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
	const common = "create table t(id integer,a_text text,z_text text); insert into t(id,a_text,z_text) values(1,'alpha','zulu');"
	same, again := logicalStores(t, common+setup, common+setup)
	logicalEquality(t, same, again)
}

func TestTheApplyOrderTestKeepsExtensionOperatorInterfaces(t *testing.T) {
	t.Parallel()
	const setup = `create extension btree_gin;
		create function h(public.t,public.t) returns boolean language sql return true;
		create operator public.=== (leftarg=public.t,rightarg=public.t,function=h);
		alter extension btree_gin add operator public.=== (public.t,public.t);`
	one, other := logicalTableRowTypeStores(t, setup)
	logicalObservation(t, one, other, "select (t operator(public.===) t)::text from t", "true", "true")
	logicalDifference(t, one, other, true, "table-rowtype", "declared ordered routine interface", "declared operator interface")
	const common = "create table t(id integer,a_text text,z_text text); insert into t(id,a_text,z_text) values(1,'alpha','zulu');"
	same, again := logicalStores(t, common+setup, common+setup)
	logicalEquality(t, same, again)
}

func TestTheApplyOrderTestRefusesToastPlacementReads(t *testing.T) {
	t.Parallel()
	const setup = `alter table t alter column a_text set storage external;
		alter table t alter column z_text set storage external;
		update t set a_text=repeat('a',1500),z_text=repeat('z',1500);
		create view h as select (pg_column_toast_chunk_id(a_text) is not null)::text as value from t;`
	one, other := logicalTableRowTypeStores(t, "")
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, setup)
	}
	logicalObservation(t, one, other, "select value from h", "false", "true")
	logicalLayoutRefusal(t, one, other, "pg_column_toast_chunk_id")
	const common = "create table t(id integer,a_text text,z_text text); insert into t(id,a_text,z_text) values(1,'alpha','zulu');"
	same, again := logicalStores(t, common+setup, common+setup)
	logicalEquality(t, same, again)
}

func TestTheApplyOrderTestRefusesExtensionTextBodies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, setup, probe, before, after, function string
	}{
		{"uncalled SQL", `create function fx() returns text language sql as $$ select t::text from public.t as t where id=1 $$;
			alter extension btree_gin add function fx();`,
			"select fx()", "(1,zulu,alpha)", "(1,alpha,zulu)", "fx"},
		{"uncalled PLpgSQL", `create function fx() returns text language plpgsql as $$ begin return (select t::text from public.t as t where id=1); end $$;
			alter extension btree_gin add function fx();`,
			"select fx()", "(1,zulu,alpha)", "(1,alpha,zulu)", "fx"},
		{"implicit JSON cast", `create type flag as enum('x');
			create function flag_json(flag) returns json language sql as $$ select to_json(t::text) from public.t as t $$;
			create cast (flag as json) with function flag_json(flag);
			alter extension btree_gin add function flag_json(flag);
			alter extension btree_gin add cast (flag as json);
			create view h as select to_jsonb(s)->>'tag' as value from (select 'x'::flag as tag) s;`,
			"select value from h", "(1,zulu,alpha)", "(1,alpha,zulu)", "flag_json"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			one, other := logicalTableRowTypeStores(t, "create extension btree_gin;")
			logicalEquality(t, one, other)
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, row.setup)
			}
			logicalObservation(t, one, other, row.probe, row.before, row.after)
			logicalLayoutRefusal(t, one, other, row.function, "necessary body has no reviewed effect")
			const common = "create table t(id integer,a_text text,z_text text); insert into t(id,a_text,z_text) values(1,'alpha','zulu'); create extension btree_gin;"
			same, again := logicalStores(t, common+row.setup, common+row.setup)
			logicalEquality(t, same, again)
		})
	}
}

func TestTheApplyOrderTestKeepsAcquiredTableRowTypes(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create table type_source (kind regtype);
		insert into type_source (kind) values ('public.t'::regtype);
		create view type_identity as select 'public.t'::regtype as kind;`)
	for _, row := range []struct {
		name, setup, probe, drop string
	}{
		{
			"ordinary cast",
			`create table h (value json default pg_catalog.row_to_json('(1,alpha,zulu)'::public.t))`,
			`select pg_catalog.row_to_json('(1,alpha,zulu)'::public.t)`,
			"drop table h",
		},
		{
			"record input by type OID",
			`create table h (value json default pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', 'public.t'::regtype, -1)))`,
			`select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', 'public.t'::regtype, -1))`,
			"drop table h",
		},
		{
			"cross view",
			`create view h as select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', kind, -1)) as value from type_identity`,
			"select value from h",
			"drop view h",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			logicalEquality(t, one, other)
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, row.setup)
				defer logicalExec(t, store, row.drop)
			}
			probe := "select row(value->>'a_text',value->>'z_text')::text from (" + row.probe + ") observed(value)"
			logicalObservation(t, one, other, probe, "(zulu,alpha)", "(alpha,zulu)")
			logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
		})
	}
}

func TestTheApplyOrderTestKeepsIndirectAcquiredTableRowTypes(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create table type_source (kind regtype);
		insert into type_source (kind) values ('public.t'::regtype);
		create view type_identity as select 'public.t'::regtype as kind;`)
	for _, row := range []struct {
		name, setup, probe, drop string
	}{
		{
			"source column",
			`create view h as select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', kind, -1)) as value from type_source`,
			"select value from h",
			"drop view h",
		},
		{
			"type name",
			`create view h as select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', pg_catalog.to_regtype('public.t'), -1)) as value`,
			"select value from h",
			"drop view h",
		},
		{
			"array element type name",
			`create view h as select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)',
				(select typelem from pg_catalog.pg_type where oid = pg_catalog.to_regtype('public.t[]')), -1)) as value`,
			"select value from h",
			"drop view h",
		},
		{
			"type identity array",
			`create view h as select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)',
				(array[pg_catalog.to_regtype('public.t')])[1], -1)) as value`,
			"select value from h",
			"drop view h",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			logicalEquality(t, one, other)
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, row.setup)
				defer logicalExec(t, store, row.drop)
			}
			probe := "select row(value->>'a_text',value->>'z_text')::text from (" + row.probe + ") observed(value)"
			logicalObservation(t, one, other, probe, "(zulu,alpha)", "(alpha,zulu)")
			logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
		})
	}
}

func TestTheApplyOrderTestAcceptsAcquiredTypeIdentities(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create table type_source (kind regtype);
		insert into type_source (kind) values ('public.t'::regtype);
		create view type_identity as select 'public.t'::regtype as kind;
		create view h as select kind::text as name from type_identity
			union all select kind::text from type_source
			union all select pg_catalog.to_regtype('public.t')::text
			union all select pg_catalog.to_regtype('public.t[]')::text;`)
	logicalObservation(t, one, other, `select string_agg(name, ',' order by name collate "C") from h`,
		"t,t,t,t[]", "t,t,t,t[]")
	logicalEquality(t, one, other)
}

func logicalLayoutRefusal(t *testing.T, one, other *Store, words ...string) {
	t.Helper()
	difference := applyOrderDifference(t, t.Context(), one, other, nil)
	for _, word := range append([]string{"unsupported", "table-rowtype"}, words...) {
		if !strings.Contains(difference, word) {
			t.Errorf("layout refusal lacks %q: %s", word, difference)
		}
	}
	if strings.Contains(difference, "the rows of") {
		t.Errorf("unsupported layout use was reported as a row difference: %s", difference)
	}
}

func TestTheApplyOrderTestRefusesHiddenTableRowTypeAcquisition(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, "")
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, `create function hidden_value() returns json language sql as $$
			select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', pg_catalog.to_regtype('public.t'), -1))
			$$;
			create view h as select hidden_value() as value;`)
	}
	logicalObservation(t, one, other, "select row(value->>'a_text',value->>'z_text')::text from h",
		"(zulu,alpha)", "(alpha,zulu)")
	logicalLayoutRefusal(t, one, other, "hidden_value")
}

func TestTheApplyOrderTestAcceptsEqualLayoutsWithUnknownCalls(t *testing.T) {
	t.Parallel()
	const setup = `create table t (id integer,a_text text,z_text text);
		insert into t (id,a_text,z_text) values (1,'alpha','zulu');
		create function hidden_value() returns json language sql as $$
			select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', pg_catalog.to_regtype('public.t'), -1))
			$$;
		create view h as select hidden_value() as value;`
	one, other := logicalStores(t, setup, setup)
	logicalObservation(t, one, other, "select row(value->>'a_text',value->>'z_text')::text from h",
		"(alpha,zulu)", "(alpha,zulu)")
	logicalEquality(t, one, other)
}

func TestTheApplyOrderTestKeepsUncalledParsedTableRowTypeAcquisition(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create function uncalled_value() returns json language sql
		begin atomic
			select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', pg_catalog.to_regtype('public.t'), -1));
		end;`)
	logicalObservation(t, one, other, `select count(*)::text from pg_depend
		where refclassid = 'pg_proc'::regclass and refobjid = 'uncalled_value()'::regprocedure`, "0", "0")
	logicalObservation(t, one, other, `select row(value->>'a_text',value->>'z_text')::text
		from (select uncalled_value() as value) observed`, "(zulu,alpha)", "(alpha,zulu)")
	logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
}

func TestTheApplyOrderTestAcceptsHarmlessStoredBodies(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create function unused_one() returns integer language sql as 'select 1';
		create function default_one(kind regtype default 'public.t'::regtype) returns integer language sql as 'select 1';
		create function unused_identity() returns regtype language sql begin atomic select 'public.t'::regtype; end;
		create function harmless_fire() returns trigger language plpgsql as 'begin return new; end';
		create trigger harmless before update on t for each row execute function harmless_fire();`)
	logicalObservation(t, one, other, "select row(unused_one(),default_one(),unused_identity()::text)::text",
		"(1,1,t)", "(1,1,t)")
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, "update t set id = id")
	}
	logicalObservation(t, one, other, "select row(a_text,z_text)::text from t", "(alpha,zulu)", "(alpha,zulu)")
	logicalEquality(t, one, other)
}

func TestTheApplyOrderTestRefusesUnsupportedTriggerBodies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, wantOne, wantOther string
	}{
		{"positional new assignment", `begin new := row(new.id,'first'::text,'second'::text); return new; end`,
			"(second,first)", "(first,second)"},
		{"positional new equals assignment", `begin new = row(new.id,'first'::text,'second'::text); return new; end`,
			"(second,first)", "(first,second)"},
		{"record default", `declare ignored record := pg_catalog.record_in('(1,alpha,zulu)', pg_catalog.to_regtype('public.t'), -1);
			begin return new; end`, "(alpha,zulu)", "(alpha,zulu)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			one, other := logicalTableRowTypeStores(t, "")
			logicalEquality(t, one, other)
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, "create function unsupported_fire() returns trigger language plpgsql as "+
					QuoteLiteral(row.body)+"; create trigger h before update on t for each row execute function unsupported_fire()")
			}
			for i, store := range []*Store{one, other} {
				tx, err := store.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				var got string
				err = tx.QueryRow(t.Context(), "update t set id = id returning row(a_text,z_text)::text").Scan(&got)
				rollback := tx.Rollback(t.Context())
				if err != nil || rollback != nil {
					t.Fatalf("execute and roll back trigger: %v; %v", err, rollback)
				}
				want := row.wantOne
				if i == 1 {
					want = row.wantOther
				}
				if got != want {
					t.Fatalf("trigger named values %q, want %q", got, want)
				}
			}
			logicalObservation(t, one, other, "select row(a_text,z_text)::text from t", "(alpha,zulu)", "(alpha,zulu)")
			logicalLayoutRefusal(t, one, other, "unsupported_fire")
		})
	}
}

func TestTheApplyOrderTestRefusesStaleReviewedDefinitions(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create function public.backlink_ask_of_part(node_id text) returns text
		language sql immutable parallel safe as $$
  select case when $1 like 'ask/%#%' then pg_catalog.split_part(pg_catalog.substr($1, 5), '#', 1) end
$$;
		create view h as select public.backlink_ask_of_part('ask/example#part') as value;`)
	logicalObservation(t, one, other, "select value from h", "example", "example")
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, `create or replace function public.backlink_ask_of_part(node_id text) returns text
			language sql immutable parallel safe as $$
				select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', pg_catalog.to_regtype('public.t'), -1))->>'a_text'
			$$`)
	}
	logicalObservation(t, one, other, "select value from h", "zulu", "alpha")
	logicalLayoutRefusal(t, one, other, "backlink_ask_of_part")
}

func TestTheApplyOrderTestRefusesStaleReviewedCallees(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create function search_text(body text) returns text
		language sql immutable parallel safe strict as $$
  select regexp_replace(body, '((?:[A-Za-z0-9.-]+_){16})', '\1 ', 'g')
$$;
		create function search_document_text(markdown text) returns text
		language sql immutable parallel safe strict as $$
  select search_text(regexp_replace(markdown, '(?s):::ask\{.*?:::', '', 'g'))
$$;
		create view h as select search_document_text('alpha') as value;`)
	logicalObservation(t, one, other, "select value from h", "alpha", "alpha")
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, `create or replace function search_text(body text) returns text
			language sql immutable parallel safe strict as $$
				select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', pg_catalog.to_regtype('public.t'), -1))->>'a_text'
			$$`)
	}
	logicalObservation(t, one, other, "select value as current from h", "zulu", "alpha")
	logicalLayoutRefusal(t, one, other, "public.search_document_text", "binding routine candidate public.search_text")
}

func TestTheApplyOrderTestRefusesRelevantColumnRebinding(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create table document_blocks (node_id text, type text);
		insert into document_blocks (node_id,type) values ('node','alpha');
		create function public.block_ref_listed(to_types text[], to_id text) returns boolean
		language sql stable as $$
  select $1 is null or not exists (select 1 from document_blocks t where t.node_id = $2 and not (t.type = any($1)))
$$;
		create view h as select public.block_ref_listed(array['alpha'], 'node') as value;`)
	logicalObservation(t, one, other, "select value::text from h", "true", "true")
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, "alter table document_blocks add column unrelated integer")
	}
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, `alter table document_blocks rename column type to previous_type;
			create function public.type(public.document_blocks) returns text language sql as $$
				select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', pg_catalog.to_regtype('public.t'), -1))->>'a_text'
			$$`)
	}
	logicalObservation(t, one, other, "select value::text from h", "false", "true")
	logicalObservation(t, one, other, "select public.type(document_blocks) from document_blocks", "zulu", "alpha")
	logicalLayoutRefusal(t, one, other, "block_ref_listed", "public.document_blocks.type is missing")
}

func TestTheApplyOrderTestKeepsCreatedOperatorEffects(t *testing.T) {
	t.Parallel()
	const common = "create table n (id integer);"
	const number = "alter table n add column a integer;"
	const text = "alter table n add column z text;"
	const finish = `create operator public.=== (leftarg = text, rightarg = text, function = pg_catalog.pg_input_is_valid);
		create view h as select '(1,2,x)'::text operator(public.===) 'public.n'::text as value;`
	one, other := logicalStores(t, common+text+number+finish, common+number+text+finish)
	logicalObservation(t, one, other, "select value::text from h", "false", "true")
	logicalDifference(t, one, other, true, "table-rowtype", "a", "z")
}

func TestTheApplyOrderTestKeepsImplicitCompositeIO(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create view h as
		select ((pg_catalog.json_populate_record(null::public.t, '{"id":1,"a_text":"alpha","z_text":"zulu"}'))::text) as value;`)
	logicalObservation(t, one, other, "select value from h", "(1,zulu,alpha)", "(1,alpha,zulu)")
	logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
}

func TestTheApplyOrderTestKeepsSQLTextLayoutAcquisition(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create view h as select
		pg_catalog.query_to_xml($query$select ('(1,alpha,zulu)'::public.t).a_text as named$query$, true, false, '') as value;`)
	logicalObservation(t, one, other, `select (xpath('/table/row/named/text()',value))[1]::text from h`,
		"zulu", "alpha")
	logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
}

func TestTheApplyOrderTestKeepsTypeNameInputEffects(t *testing.T) {
	t.Parallel()
	const common = "create table n (id integer);"
	const number = "alter table n add column a integer;"
	const text = "alter table n add column z text;"
	const finish = `create view h as select pg_catalog.pg_input_is_valid('(1,2,x)', 'public.n') as value;`
	one, other := logicalStores(t, common+text+number+finish, common+number+text+finish)
	logicalObservation(t, one, other, "select value::text from h", "false", "true")
	logicalDifference(t, one, other, true, "table-rowtype", "a", "z")
}

func TestTheApplyOrderTestRefusesBuiltinShadowCandidates(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create function search_text(body text) returns text
		language sql immutable parallel safe strict as $$
  select regexp_replace(body, '((?:[A-Za-z0-9.-]+_){16})', '\1 ', 'g')
$$;
		create view h as select search_text(a_text) as value from t;`)
	logicalObservation(t, one, other, "select value from h", "alpha", "alpha")
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, `create function public.regexp_replace(text,text,text,character) returns text
			language sql immutable as $$
				select pg_catalog.row_to_json(pg_catalog.record_in('(1,alpha,zulu)', pg_catalog.to_regtype('public.t'), -1))->>'a_text'
			$$`)
	}
	logicalObservation(t, one, other, "select value as current from h", "alpha", "alpha")
	logicalLayoutRefusal(t, one, other, "public.search_text", "binding routine candidate public.regexp_replace")
}

func namedInputRowStores(t *testing.T) (*Store, *Store) {
	t.Helper()
	const common = `create table pull_request_heads (repo text,number integer,event_at timestamptz);
		create table merge_bot_pull_request_claims (repo text,number integer,head_sha text,updated_at timestamptz,body_issue_key text);
		create table issue_external_links (issue_key text,url text);
		create table issues (key text,project_key text,parent_key text,repo text);
		create table projects (key text,default_repo text);`
	const head = "alter table pull_request_heads add column head_sha text;"
	const url = "alter table pull_request_heads add column url text;"
	const seed = `insert into pull_request_heads (repo,number,event_at,head_sha,url) values
		('example/repo',1,'2026-01-01T00:00:00Z','head-one','https://example.test/one'),
		('example/repo',2,'2026-01-02T00:00:00Z','head-two','https://example.test/two');
		insert into issue_external_links (issue_key,url) values ('LINK-1','https://example.test/one');
		insert into projects (key,default_repo) values ('KEY','example/repo');
		insert into issues (key,project_key,parent_key,repo) values ('KEY-2','KEY',null,'example/repo');
		insert into merge_bot_pull_request_claims (repo,number,head_sha,updated_at,body_issue_key)
			values ('example/repo',2,'head-two','2026-01-02T00:00:00Z','KEY-2');`
	one, other := logicalStores(t, common+url+head+seed, common+head+url+seed)
	for _, fixture := range []struct{ file, prefix string }{
		{"20261206090012_check_states.up.sql", "create function check_states_issue_repo("},
		{"20261221220000_merge_bot_pull_request_claims.up.sql", "create function merge_bot_linked_issue("},
		{"20261222135800_merge_bot_claim_held.up.sql", "create or replace function merge_bot_claimed_issue("},
	} {
		text, err := migrationFiles.ReadFile("migrations/" + fixture.file)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, statement := range pgmigrate.Statements(string(text)) {
			if strings.HasPrefix(statement, fixture.prefix) {
				logicalExec(t, one, statement)
				logicalExec(t, other, statement)
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("migration %s lacks %s", fixture.file, fixture.prefix)
		}
	}
	logicalObservation(t, one, other, `select string_agg(attname,',' order by attnum) from pg_attribute
		where attrelid='pull_request_heads'::regclass and attnum>0 and not attisdropped`,
		"repo,number,event_at,url,head_sha", "repo,number,event_at,head_sha,url")
	return one, other
}

func TestTheApplyOrderTestAcceptsReviewedNamedInputRows(t *testing.T) {
	t.Parallel()
	one, other := namedInputRowStores(t)
	logicalObservation(t, one, other, `select string_agg(merge_bot_claimed_issue(h),',' order by h.number)
		from pull_request_heads h`, "LINK-1,KEY-2", "LINK-1,KEY-2")
	logicalEquality(t, one, other)
}

func TestTheApplyOrderTestRefusesChangedNamedInputBody(t *testing.T) {
	t.Parallel()
	one, other := namedInputRowStores(t)
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, `create or replace function merge_bot_claimed_issue(p_head pull_request_heads,
			p_updated_at timestamptz default null) returns text language sql stable as 'select p_head::text'`)
	}
	before := logicalText(t, one, "select merge_bot_claimed_issue(h) from pull_request_heads h where number=1")
	after := logicalText(t, other, "select merge_bot_claimed_issue(h) from pull_request_heads h where number=1")
	if before == after {
		t.Fatal("whole-row text did not observe the reordered read fields")
	}
	logicalLayoutRefusal(t, one, other, "public.merge_bot_claimed_issue", "reviewed definition or execution metadata is stale", "declared ordered routine interface")
}

func TestTheApplyOrderTestKeepsPositionalMarkedInputRows(t *testing.T) {
	t.Parallel()
	one, other := namedInputRowStores(t)
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, `create view positional_input as select merge_bot_claimed_issue(
			row('example/repo',1,'2026-01-01T00:00:00Z'::timestamptz,'head-one','https://example.test/one')
			::public.pull_request_heads) as issue_key`)
	}
	logicalObservation(t, one, other, "select (issue_key is null)::text from positional_input", "true", "false")
	logicalObservation(t, one, other, "select (issue_key is not distinct from 'LINK-1')::text from positional_input", "false", "true")
	logicalDifference(t, one, other, true, "table-rowtype", "head_sha", "url", "explicit ordered composite type")
}

func TestTheApplyOrderTestRefusesReboundNamedInputField(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, change string }{
		{"renamed", "alter table pull_request_heads rename column url to previous_url"},
		{"retyped", "alter table pull_request_heads alter column url type varchar(200)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			one, other := namedInputRowStores(t)
			logicalEquality(t, one, other)
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, row.change)
			}
			logicalLayoutRefusal(t, one, other, "public.merge_bot_claimed_issue(public.pull_request_heads,pg_catalog.timestamptz): binding public.pull_request_heads.url", "declared ordered routine interface")
		})
	}
}

func TestTheApplyOrderTestKeepsOtherMarkedRowInterfaces(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, definition, reason string }{
		{"output", `create function row_output() returns public.pull_request_heads language sql
			return row('example/repo',1,'2026-01-01T00:00:00Z'::timestamptz,'head-one','https://example.test/one')::public.pull_request_heads`, "declared ordered routine interface"},
		{"INOUT", `create function row_inout(INOUT h public.pull_request_heads) language sql return h`, "declared ordered routine interface"},
		{"TABLE", `create function row_table() returns table(h public.pull_request_heads,n integer) language sql
			return row(row('example/repo',1,'2026-01-01T00:00:00Z'::timestamptz,'head-one','https://example.test/one')::public.pull_request_heads,1)`, "declared ordered routine interface"},
		{"array", "create table row_array(h public.pull_request_heads[])", "declared composite column"},
		{"domain", "create domain head_domain as public.pull_request_heads; create table row_domain(h head_domain)", "declared composite domain/range base"},
		{"cast", "create cast (public.pull_request_heads as varchar) with inout", "declared cast interface"},
		{"state", `create aggregate row_state(jsonb) (sfunc=pg_catalog.jsonb_populate_record,
			stype=public.pull_request_heads,finalfunc=pg_catalog.to_jsonb)`, "declared ordered routine interface"},
		{"stored row", "create view row_view as select h from pull_request_heads h", "explicit ordered composite type"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			one, other := namedInputRowStores(t)
			logicalEquality(t, one, other)
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, row.definition)
			}
			logicalDifference(t, one, other, true, "table-rowtype", row.reason)
		})
	}
}

func TestTheApplyOrderTestLimitsNamedRowInputSlots(t *testing.T) {
	t.Parallel()
	one, _ := namedInputRowStores(t)
	logicalExec(t, one, "create domain head_domain as public.pull_request_heads")
	tables, err := applyLayoutTables(t.Context(), one.Pool)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := applyLayoutRead(t.Context(), one.Pool, tables)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.assess(map[string]bool{applyLayoutName("public", "pull_request_heads"): true}); err != nil {
		t.Fatal(err)
	}
	var id uint32
	for candidate := range catalog.routines {
		if catalog.signature(candidate) == "public.merge_bot_claimed_issue(public.pull_request_heads,pg_catalog.timestamptz)" {
			id = candidate
			break
		}
	}
	if id == 0 {
		t.Fatal("named-row fixture function is missing")
	}
	original := catalog.routines[id]
	review := applyLayoutReviews[catalog.signature(id)]
	if !catalog.namedRowInput(id, review, 0) {
		t.Fatalf("current pure-IN row slot refused: %v", catalog.reviewUses(id, review))
	}
	inputs := applyLayoutIDs(original["proargtypes"])
	var array, domain uint32
	for typeID, kind := range catalog.types {
		if applyLayoutOID(kind, "typelem") == inputs[0] {
			array = typeID
		}
		if catalog.typeName(typeID) == "public.head_domain" {
			domain = typeID
		}
	}
	if array == 0 || domain == 0 {
		t.Fatal("fixture array or domain type is missing")
	}
	oid := func(value uint32) json.Number { return json.Number(strconv.FormatUint(uint64(value), 10)) }
	for _, row := range []struct {
		name, key string
		value     any
		absent    bool
	}{
		{"INOUT", "proargmodes", []any{"b", "i"}, false},
		{"OUT", "proargmodes", []any{"i", "o"}, false},
		{"TABLE", "proargmodes", []any{"i", "t"}, false},
		{"variadic", "proargmodes", []any{"v", "i"}, false},
		{"all arguments", "proallargtypes", []any{oid(inputs[0]), oid(inputs[1])}, false},
		{"unknown argument modes", "proargmodes", nil, true},
		{"unknown all arguments", "proallargtypes", nil, true},
		{"aggregate", "prokind", "a", false},
		{"array", "proargtypes", []any{oid(array), oid(inputs[1])}, false},
		{"domain", "proargtypes", []any{oid(domain), oid(inputs[1])}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			candidate := applyLayoutObject{}
			for key, value := range original {
				candidate[key] = value
			}
			if row.absent {
				delete(candidate, row.key)
			} else {
				candidate[row.key] = row.value
			}
			catalog.routines[id] = candidate
			delete(catalog.metadataHashes, id)
			current := review
			current.metadata = catalog.routineMetadata(candidate)
			if uses := catalog.reviewUses(id, current); len(uses) != 0 {
				t.Fatalf("control review is not current: %v", uses)
			}
			if catalog.namedRowInput(id, current, 0) {
				t.Fatal("non-plain-IN or wrapped row slot was admitted with a current review")
			}
			catalog.routines[id] = original
			delete(catalog.metadataHashes, id)
		})
	}
}

func TestTheApplyOrderTestRefusesDefinitionReadingMetadataChanges(t *testing.T) {
	t.Parallel()
	seed := openEmptyTestStore(t)
	definitions, err := migrationFiles.ReadFile("migrations/20261130131127_attribution_reading.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	logicalExec(t, seed, `create table pull_request_texts (repo text, head_ref text, title text, body text, commit_messages text[],
		title_keys text[], cited_issues text[], branch_keys text[], commit_keys text[],
		body_trailer_keys text[], commit_trailer_keys text[], reading text);`)
	logicalExec(t, seed, string(definitions))
	template := seed.Pool.Config().ConnConfig.Database
	seed.Pool.Close()
	one := openTemplateCopy(t, adminDatabaseURL(t), template)
	other := openTemplateCopy(t, adminDatabaseURL(t), template)
	common := pgdumpFixture(t, "column-order-common.sql")
	a, z := pgdumpFixture(t, "column-order-a.sql"), pgdumpFixture(t, "column-order-z.sql")
	logicalExec(t, one, common+z+a)
	logicalExec(t, other, common+a+z)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, "create view h as select public.attribution_reading() as value")
	}
	before := logicalText(t, one, "select value from h")
	logicalObservation(t, one, other, "select value from h", before, before)
	logicalEquality(t, one, other)
	for _, store := range []*Store{one, other} {
		logicalExec(t, store, "alter function public.attribution_keys(text,text,text,text,text[]) strict")
	}
	after := logicalText(t, one, "select value as current from h")
	if before == after {
		t.Fatal("definition reader did not observe changed strictness")
	}
	logicalObservation(t, one, other, "select value as current from h", after, after)
	logicalLayoutRefusal(t, one, other, "attribution_reading", "attribution_keys")
}

func TestTheApplyOrderTestRefusesUnknownStoredConstructs(t *testing.T) {
	t.Parallel()
	const setup = `create table u (w text); insert into u values ('{}');
		create view h as select (w is json)::text as value from u;`
	one, other := logicalTableRowTypeStores(t, setup)
	logicalObservation(t, one, other, "select value from h", "true", "true")
	logicalLayoutRefusal(t, one, other, "stored-node family JSONISPREDICATE is unsupported")
	const common = "create table t(id integer,a_text text,z_text text); insert into t(id,a_text,z_text) values(1,'alpha','zulu');"
	same, again := logicalStores(t, common+setup, common+setup)
	logicalEquality(t, same, again)
}

func TestTheApplyOrderTestAcceptsCreatedScalarOperations(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create operator public.=== (
			leftarg = oid, rightarg = oid, function = pg_catalog.oideq);
		create aggregate scalar_sum(integer) (sfunc = pg_catalog.int4pl, stype = integer, initcond = '0');
		create view h as select 'public.t'::regtype::oid operator(public.===) 'public.t'::regtype::oid as identity,
			scalar_sum(value) over () as total from (values (1),(2)) source(value);`)
	logicalObservation(t, one, other, "select string_agg(row(identity,total)::text, ',' order by total) from h",
		"(t,3),(t,3)", "(t,3),(t,3)")
	logicalEquality(t, one, other)
}

func TestTheApplyOrderTestRefusesNecessaryUnreviewedCallbacks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, setup, expression, value, callback string
	}{
		{"text search", "create text search template layout_words (init = pg_catalog.dsimple_init, lexize = pg_catalog.dsimple_lexize)",
			"to_tsvector('pg_catalog.simple'::regconfig, 'alpha')::text", "'alpha':1", "text search template"},
		{"conversion", "create conversion layout_encoding for 'UTF8' to 'LATIN1' from pg_catalog.utf8_to_iso8859_1",
			"encode(convert_to('alpha','UTF8'),'hex')", "616c706861", "conversion"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			one, other := logicalTableRowTypeStores(t, row.setup)
			logicalEquality(t, one, other)
			for _, store := range []*Store{one, other} {
				logicalExec(t, store, "create view h as select "+row.expression+" as value")
			}
			logicalObservation(t, one, other, "select value from h", row.value, row.value)
			logicalLayoutRefusal(t, one, other, row.callback)
		})
	}
}

func TestTheApplyOrderTestKeepsLogicalDifferencesMissingColumn(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value text); insert into t values (1,null)",
		"alter table t drop column value", `select count(*)::text from pg_attribute where attrelid = 't'::regclass and attname = 'value' and not attisdropped`,
		"1", "0", true, "value text")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesRenamedColumn(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value text); insert into t values (1,'alpha')",
		"alter table t rename column value to renamed", `select string_agg(attname, ',' order by attname) from pg_attribute where attrelid = 't'::regclass and attnum > 0 and not attisdropped`,
		"id,value", "id,renamed", true, "value text", "renamed text")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesType(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value text); insert into t values (1,'alpha')",
		"alter table t alter column value type varchar(12)", `select format_type(atttypid,atttypmod) from pg_attribute where attrelid = 't'::regclass and attname = 'value'`,
		"text", "character varying(12)", true, "value text", "value character varying(12)")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesDefault(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value text default 'alpha'); insert into t values (1,'stored')",
		"alter table t alter column value set default 'zulu'", `select pg_get_expr(adbin,adrelid) from pg_attrdef where adrelid = 't'::regclass`,
		"'alpha'::text", "'zulu'::text", true, "DEFAULT 'alpha'", "DEFAULT 'zulu'")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesNullability(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value text); insert into t values (1,'alpha')",
		"alter table t alter column value set not null", `select attnotnull::text from pg_attribute where attrelid = 't'::regclass and attname = 'value'`,
		"false", "true", true, "value text", "NOT NULL")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesCollation(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, `create table t (id integer, value text collate "C"); insert into t values (1,'alpha')`,
		`alter table t alter column value type text collate "POSIX"`, `select c.collname from pg_attribute a join pg_collation c on c.oid = a.attcollation where a.attrelid = 't'::regclass and a.attname = 'value'`,
		"C", "POSIX", true, `COLLATE pg_catalog."C"`, `COLLATE pg_catalog."POSIX"`)
}

func TestTheApplyOrderTestKeepsLogicalDifferencesCheck(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value integer, constraint positive check(value > 0)); insert into t values (1,3)",
		"alter table t drop constraint positive; alter table t add constraint positive check(value > 1)", `select pg_get_constraintdef(oid) from pg_constraint where conrelid = 't'::regclass and conname = 'positive'`,
		"CHECK ((value > 0))", "CHECK ((value > 1))", true, "value > 0", "value > 1")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesGeneratedExpression(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value integer generated always as (id + 1) stored); insert into t (id) values (1)",
		"alter table t alter column value set expression as (id * 2)", `select pg_get_expr(adbin,adrelid) from pg_attrdef where adrelid = 't'::regclass`,
		"(id + 1)", "(id * 2)", true, "id + 1", "id * 2")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesValue(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value text); insert into t values (1,'alpha')",
		"update t set value = 'zulu'", "select value from t", "alpha", "zulu", false, "t", "alpha", "zulu")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesNullValue(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value text); insert into t values (1,'alpha')",
		"update t set value = null", "select (value is null)::text from t", "false", "true", false, "t", "alpha")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesMissingRow(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value text); insert into t values (1,'alpha')",
		"delete from t", "select count(*)::text from t", "1", "0", false, "t", "no row")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesDuplicateRow(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value text); insert into t values (1,'alpha')",
		"insert into t select * from t", "select count(*)::text from t", "1", "2", false, "t", "no row")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesSwappedNamedValues(t *testing.T) {
	t.Parallel()
	common := pgdumpFixture(t, "column-order-common.sql")
	a, z := pgdumpFixture(t, "column-order-a.sql"), pgdumpFixture(t, "column-order-z.sql")
	one, other := logicalStores(t, common+z+a+"insert into t (id,a_text,z_text) values (1,'zulu','alpha')",
		common+a+z+"insert into t (id,a_text,z_text) values (1,'alpha','zulu')")
	logicalObservation(t, one, other, "select t.*::text from t", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalObservation(t, one, other, "select row(id,a_text,z_text)::text from t", "(1,zulu,alpha)", "(1,alpha,zulu)")
	logicalDifference(t, one, other, false, "t", "alpha", "zulu")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesExchangedRows(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer primary key, value text); insert into t values (1,'alpha'),(2,'zulu')",
		"update t set value = case id when 1 then 'zulu' else 'alpha' end", "select string_agg(id::text || ':' || value, ',' order by id) from t",
		"1:alpha,2:zulu", "1:zulu,2:alpha", false, "t", "alpha", "zulu")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesJSONNull(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer, value jsonb); insert into t values (1,null)",
		"update t set value = 'null'::jsonb", "select (value is null)::text from t", "true", "false", false, "t", "null")
}

func TestTheApplyOrderTestKeepsSemanticOrderPrimaryKey(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (a integer, z integer, primary key(a,z)); insert into t values (1,2)",
		"alter table t drop constraint t_pkey; alter table t add primary key(z,a)",
		`select a.attname from pg_index i join pg_attribute a on a.attrelid = i.indrelid and a.attnum = i.indkey[0] where i.indrelid = 't'::regclass and i.indisprimary`,
		"a", "z", true, "PRIMARY KEY (a, z)", "PRIMARY KEY (z, a)")
}

func TestTheApplyOrderTestKeepsSemanticOrderIndex(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (a integer, z integer); create index t_idx on t(a,z); insert into t values (1,2)",
		"drop index t_idx; create index t_idx on t(z,a)", "select pg_get_indexdef('t_idx'::regclass,1,true)",
		"a", "z", true, "btree (a, z)", "btree (z, a)")
}

func TestTheApplyOrderTestKeepsSemanticOrderCompositeAttributes(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create type pair as (a integer,z integer)", "drop type pair; create type pair as (z integer,a integer)",
		"select (row(1,2)::pair).a::text", "1", "2", true, "a integer", "z integer")
}

func TestTheApplyOrderTestKeepsSemanticOrderFunctionArguments(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create function f(a integer,z integer) returns integer language sql as 'select a - z'",
		"drop function f(integer,integer); create function f(z integer,a integer) returns integer language sql as 'select a - z'",
		"select f(1,2)::text", "-1", "1", true, "f(a integer, z integer)", "f(z integer, a integer)")
}

func TestTheApplyOrderTestKeepsSemanticOrderViewOutputs(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (a integer,z integer); create table u (a integer,z integer); insert into t values (1,2); insert into u values (3,4); create view v as select t.a,u.z from t cross join u",
		"drop view v; create view v as select u.z,t.a from t cross join u", "select v.*::text from v", "(1,4)", "(4,1)", true, "t.a", "u.z")
}

func TestTheApplyOrderTestKeepsSemanticOrderStoredArray(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create table t (id integer,value integer[]); insert into t values (1,array[1,2])",
		"update t set value = array[2,1]", "select value[1]::text from t", "1", "2", false, "t", "{1,2}", "{2,1}")
}

func TestTheApplyOrderTestKeepsSemanticOrderStoredComposite(t *testing.T) {
	t.Parallel()
	keepLogicalFact(t, "create type pair as (a integer,z integer); create table t (id integer,value pair); insert into t values (1,row(1,2)::pair)",
		"update t set value = row(2,1)::pair", "select (value).a::text from t", "1", "2", false, "t", "1,2", "2,1")
}

func TestTheApplyOrderTestKeepsExactComparisons(t *testing.T) {
	t.Parallel()
	common := pgdumpFixture(t, "column-order-common.sql")
	a, z := pgdumpFixture(t, "column-order-a.sql"), pgdumpFixture(t, "column-order-z.sql")
	one, other := logicalStores(t, common+z+a+"insert into t (id) values (1)", common+a+z+"insert into t (id) values (1)")
	logicalEquality(t, one, other)
	difference := schemaDiff(schemaDump(t, one.Pool.Config().ConnString()), schemaDump(t, other.Pool.Config().ConnString()))
	for _, column := range []string{"a_text text DEFAULT 'alpha'::text NOT NULL", "z_text text DEFAULT 'zulu'::text NOT NULL"} {
		if !strings.Contains(difference, column) {
			t.Fatalf("exact schema comparison lacks %q: %s", column, difference)
		}
	}
	for _, order := range []struct {
		name, sql string
		fails     bool
	}{{"reordered", a + z, true}, {"restored", z + a, false}} {
		t.Run(order.name, func(t *testing.T) {
			set := craftedSet(map[string]string{
				"0001_t.up.sql":      common,
				"0002_z.up.sql":      z,
				"0003_a.up.sql":      a,
				"0004_temp.up.sql":   "alter table t add column temporary integer;",
				"0004_temp.down.sql": "alter table t drop column temporary, drop column a_text, drop column z_text;\n" + order.sql,
			})
			ran, failures := checkCraftedDownFiles(t, t.Context(), set, 1)
			if !slices.Equal(ran, []string{"0004_temp.down.sql"}) {
				t.Fatalf("down files ran %q, want only 0004_temp.down.sql", ran)
			}
			if !order.fails {
				if len(failures) != 0 {
					t.Fatalf("exact restoration fails: %v", failures)
				}
				return
			}
			if len(failures) != 1 {
				t.Fatalf("reordered restoration has %d failures: %v", len(failures), failures)
			}
			for _, word := range []string{"0004_temp.down.sql", "does not restore the schema", "a_text text DEFAULT 'alpha'::text NOT NULL", "z_text text DEFAULT 'zulu'::text NOT NULL"} {
				if !strings.Contains(failures[0].Error(), word) {
					t.Errorf("restoration failure lacks %q: %v", word, failures[0])
				}
			}
		})
	}
}

func columnPropertyStores(t *testing.T) (*Store, *Store) {
	t.Helper()
	common := pgdumpFixture(t, "column-order-common.sql")
	a, z := pgdumpFixture(t, "column-order-a.sql"), pgdumpFixture(t, "column-order-z.sql")
	const properties = `insert into t (id) values (1);
		comment on column t.a_text is 'alpha comment';
		comment on column t.z_text is 'zulu comment';
		grant select (a_text) on t to public;
		grant update (z_text) on t to public;`
	one, other := logicalStores(t, common+z+a+properties, common+a+z+properties)
	logicalObservation(t, one, other, "select row(id,a_text,z_text)::text from t", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalObservation(t, one, other, `select string_agg(attname, ',' order by attnum) from pg_attribute
		where attrelid = 't'::regclass and attnum > 0 and not attisdropped`, "id,z_text,a_text", "id,a_text,z_text")
	return one, other
}

func TestTheApplyOrderTestAlignsColumnPropertiesByName(t *testing.T) {
	t.Parallel()
	one, other := columnPropertyStores(t)
	logicalObservation(t, one, other, `select string_agg(a.attname || ':' || pg_get_expr(d.adbin,d.adrelid) || ':' ||
		col_description(a.attrelid,a.attnum) || ':' || x.privilege_type || ':' || x.is_grantable::text, ',' order by a.attname, x.privilege_type)
		from pg_attribute a join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		cross join lateral aclexplode(a.attacl) x
		where a.attrelid = 't'::regclass and a.attname in ('a_text','z_text') and x.grantee = 0`,
		"a_text:'alpha'::text:alpha comment:SELECT:false,z_text:'zulu'::text:zulu comment:UPDATE:false",
		"a_text:'alpha'::text:alpha comment:SELECT:false,z_text:'zulu'::text:zulu comment:UPDATE:false")
	if schemaDump(t, one.Pool.Config().ConnString()) == schemaDump(t, other.Pool.Config().ConnString()) {
		t.Fatal("opposite physical columns produced equal raw dumps")
	}
	logicalEquality(t, one, other)
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnComment(t *testing.T) {
	t.Parallel()
	one, other := columnPropertyStores(t)
	logicalEquality(t, one, other)
	logicalExec(t, other, "comment on column t.a_text is 'zulu comment'; comment on column t.z_text is 'alpha comment'")
	logicalObservation(t, one, other, "select col_description('t'::regclass,attnum) from pg_attribute where attrelid = 't'::regclass and attname = 'a_text'",
		"alpha comment", "zulu comment")
	logicalObservation(t, one, other, "select row(id,a_text,z_text)::text from t", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalDifference(t, one, other, true, "COMMENT ON COLUMN public.t.", "alpha comment", "zulu comment")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnDefault(t *testing.T) {
	t.Parallel()
	one, other := columnPropertyStores(t)
	logicalEquality(t, one, other)
	logicalExec(t, other, "alter table t alter column a_text set default 'zulu', alter column z_text set default 'alpha'")
	logicalObservation(t, one, other, `select pg_get_expr(d.adbin,d.adrelid) from pg_attrdef d join pg_attribute a
		on a.attrelid = d.adrelid and a.attnum = d.adnum where a.attrelid = 't'::regclass and a.attname = 'a_text'`, "'alpha'::text", "'zulu'::text")
	logicalObservation(t, one, other, "select row(id,a_text,z_text)::text from t", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalDifference(t, one, other, true, "a_text text DEFAULT", "alpha", "zulu")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnPrivileges(t *testing.T) {
	t.Parallel()
	one, other := columnPropertyStores(t)
	logicalEquality(t, one, other)
	logicalExec(t, other, `revoke select(a_text), update(z_text) on t from public;
		grant update(a_text), select(z_text) on t to public`)
	logicalObservation(t, one, other, `select string_agg(x.privilege_type, ',' order by x.privilege_type)
		from pg_attribute a cross join lateral aclexplode(a.attacl) x
		where a.attrelid = 't'::regclass and a.attname = 'a_text' and x.grantee = 0`, "SELECT", "UPDATE")
	logicalObservation(t, one, other, "select row(id,a_text,z_text)::text from t", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalDifference(t, one, other, true, "a_text", "z_text", "GRANT")
}

func TestTheApplyOrderTestAlignsColumnPropertiesByNameSeparateDefaults(t *testing.T) {
	t.Parallel()
	const common = "create table t (id integer primary key);"
	const a = "alter table t add column a_serial serial;"
	const z = "alter table t add column z_serial serial;"
	const seed = "insert into t (id,a_serial,z_serial) values (1,11,29);"
	one, other := logicalStores(t, common+z+a+seed, common+a+z+seed)
	logicalObservation(t, one, other, "select row(id,a_serial,z_serial)::text from t", "(1,11,29)", "(1,11,29)")
	logicalObservation(t, one, other, `select string_agg(a.attname || ':' || pg_get_expr(d.adbin,d.adrelid), ',' order by a.attname)
		from pg_attrdef d join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum where d.adrelid = 't'::regclass`,
		"a_serial:nextval('t_a_serial_seq'::regclass),z_serial:nextval('t_z_serial_seq'::regclass)",
		"a_serial:nextval('t_a_serial_seq'::regclass),z_serial:nextval('t_z_serial_seq'::regclass)")
	for _, store := range []*Store{one, other} {
		dump := schemaDump(t, store.Pool.Config().ConnString())
		if strings.Count(dump, "Type: DEFAULT;") != 2 {
			t.Fatal("owned serial sequences did not produce two separate DEFAULT entries")
		}
	}
	logicalEquality(t, one, other)
	logicalExec(t, other, "alter table t alter column a_serial set default nextval('t_z_serial_seq'::regclass)")
	logicalObservation(t, one, other, "select row(id,a_serial,z_serial)::text from t", "(1,11,29)", "(1,11,29)")
	logicalDifference(t, one, other, true, "ALTER COLUMN a_serial SET DEFAULT", "t_a_serial_seq", "t_z_serial_seq")
}

func columnPostludeStores(t *testing.T) (*Store, *Store) {
	t.Helper()
	common := pgdumpFixture(t, "column-order-common.sql")
	a, z := pgdumpFixture(t, "column-order-a.sql"), pgdumpFixture(t, "column-order-z.sql")
	const finish = `insert into t (id) values (1);
		alter table t alter column a_text set statistics 17;
		alter table t alter column a_text set storage external;
		alter table t alter column a_text set compression pglz;
		alter table t alter column a_text set (n_distinct = 0.25);
		alter table t alter column z_text set statistics 29;
		alter table t alter column z_text set storage main;
		alter table t alter column z_text set compression lz4;
		alter table t alter column z_text set (n_distinct = 0.5);`
	return logicalStores(t, common+z+a+finish, common+a+z+finish)
}

func TestTheApplyOrderTestAlignsColumnPropertiesByNamePostludes(t *testing.T) {
	t.Parallel()
	one, other := columnPostludeStores(t)
	logicalObservation(t, one, other, `select string_agg(attname || ':' || attstattarget::text || ':' || attstorage::text || ':' ||
		attcompression::text || ':' || (select option_value from pg_options_to_table(attoptions) where option_name = 'n_distinct'),
		',' order by attname) from pg_attribute where attrelid = 't'::regclass and attname in ('a_text','z_text')`,
		"a_text:17:e:p:0.25,z_text:29:m:l:0.5",
		"a_text:17:e:p:0.25,z_text:29:m:l:0.5")
	logicalObservation(t, one, other, "select row(id,a_text,z_text)::text from t", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalEquality(t, one, other)
}

func keepColumnPostlude(t *testing.T, mutation, probe, before, after string, words ...string) {
	t.Helper()
	one, other := columnPostludeStores(t)
	logicalEquality(t, one, other)
	logicalExec(t, other, mutation)
	logicalObservation(t, one, other, probe, before, after)
	logicalObservation(t, one, other, "select row(id,a_text,z_text)::text from t", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalDifference(t, one, other, true, words...)
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnStatistics(t *testing.T) {
	t.Parallel()
	keepColumnPostlude(t, "alter table t alter column a_text set statistics 29; alter table t alter column z_text set statistics 17",
		"select attstattarget::text from pg_attribute where attrelid = 't'::regclass and attname = 'a_text'", "17", "29", "SET STATISTICS")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnStorage(t *testing.T) {
	t.Parallel()
	keepColumnPostlude(t, "alter table t alter column a_text set storage main; alter table t alter column z_text set storage external",
		"select attstorage::text from pg_attribute where attrelid = 't'::regclass and attname = 'a_text'", "e", "m", "SET STORAGE")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnCompression(t *testing.T) {
	t.Parallel()
	keepColumnPostlude(t, "alter table t alter column a_text set compression lz4; alter table t alter column z_text set compression pglz",
		"select attcompression::text from pg_attribute where attrelid = 't'::regclass and attname = 'a_text'", "p", "l", "COMPRESSION")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnOptions(t *testing.T) {
	t.Parallel()
	keepColumnPostlude(t, "alter table t alter column a_text set (n_distinct = 0.5); alter table t alter column z_text set (n_distinct = 0.25)",
		"select option_value from pg_attribute cross join lateral pg_options_to_table(attoptions) where attrelid = 't'::regclass and attname = 'a_text' and option_name = 'n_distinct'", "0.25", "0.5", "n_distinct")
}

func TestTheApplyOrderTestAlignsColumnPropertiesByNameNotNullComments(t *testing.T) {
	t.Parallel()
	const common = "create table t (id integer primary key);"
	const a = "alter table t add column a_text text default 'alpha' constraint a_required not null;"
	const z = "alter table t add column z_text text default 'zulu' constraint z_required not null;"
	const finish = `insert into t (id) values (1);
		comment on constraint a_required on t is 'alpha required';
		comment on constraint z_required on t is 'zulu required';`
	one, other := logicalStores(t, common+z+a+finish, common+a+z+finish)
	logicalObservation(t, one, other, `select string_agg(a.attname || ':' || c.conname || ':' || obj_description(c.oid,'pg_constraint'), ',' order by a.attname)
		from pg_constraint c join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
		where c.conrelid = 't'::regclass and c.contype = 'n' and a.attname in ('a_text','z_text')`,
		"a_text:a_required:alpha required,z_text:z_required:zulu required",
		"a_text:a_required:alpha required,z_text:z_required:zulu required")
	logicalEquality(t, one, other)
	logicalExec(t, other, "comment on constraint a_required on t is 'zulu required'; comment on constraint z_required on t is 'alpha required'")
	logicalObservation(t, one, other, "select row(id,a_text,z_text)::text from t", "(1,alpha,zulu)", "(1,alpha,zulu)")
	logicalDifference(t, one, other, true, "COMMENT ON CONSTRAINT", "alpha required", "zulu required")
}

func logicalRole(t *testing.T, stores ...*Store) string {
	t.Helper()
	role := "logical_acl_" + randomDatabaseSuffix(t)
	ctx := t.Context()
	if _, err := stores[0].Pool.Exec(ctx, "create role "+pgx.Identifier{role}.Sanitize()+" nologin"); err != nil {
		t.Fatalf("create role %s: %v", role, err)
	}
	admin := adminDatabaseURL(t)
	t.Cleanup(func() {
		for _, store := range stores {
			store.Pool.Close()
			adminExec(t, admin, "drop database if exists "+pgx.Identifier{store.Pool.Config().ConnConfig.Database}.Sanitize()+" with (force)")
		}
		adminExec(t, admin, "drop role if exists "+pgx.Identifier{role}.Sanitize())
	})
	return role
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnGrantee(t *testing.T) {
	t.Parallel()
	one, other := columnPropertyStores(t)
	first, second := logicalRole(t, one, other), logicalRole(t, one, other)
	grant := "grant select (a_text) on t to " + pgx.Identifier{first}.Sanitize()
	logicalExec(t, one, grant)
	logicalExec(t, other, grant)
	logicalEquality(t, one, other)
	logicalExec(t, other, "revoke select (a_text) on t from "+pgx.Identifier{first}.Sanitize()+"; grant select (a_text) on t to "+pgx.Identifier{second}.Sanitize())
	logicalObservation(t, one, other, `select string_agg(r.rolname, ',' order by r.rolname) from pg_attribute a
		cross join lateral aclexplode(a.attacl) x join pg_roles r on r.oid = x.grantee
		where a.attrelid = 't'::regclass and a.attname = 'a_text'`, first, second)
	logicalDifference(t, one, other, true, first, second)
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnGrantOption(t *testing.T) {
	t.Parallel()
	one, other := columnPropertyStores(t)
	grantee := logicalRole(t, one, other)
	grant := "grant select (a_text) on t to " + pgx.Identifier{grantee}.Sanitize() + " with grant option"
	logicalExec(t, one, grant)
	logicalExec(t, other, grant)
	logicalEquality(t, one, other)
	logicalExec(t, other, "revoke grant option for select (a_text) on t from "+pgx.Identifier{grantee}.Sanitize())
	logicalObservation(t, one, other, `select x.is_grantable::text from pg_attribute a
		cross join lateral aclexplode(a.attacl) x join pg_roles r on r.oid = x.grantee
		where a.attrelid = 't'::regclass and a.attname = 'a_text' and r.rolname = '`+grantee+`'`, "true", "false")
	logicalDifference(t, one, other, true, "WITH GRANT OPTION")
}

func TestTheApplyOrderTestKeepsLogicalDifferencesColumnGrantor(t *testing.T) {
	t.Parallel()
	one, other := columnPropertyStores(t)
	grantor, delegate := logicalRole(t, one, other), logicalRole(t, one, other)
	setup := fmt.Sprintf(`grant select (a_text) on t to %s with grant option;
		set session authorization %s;
		grant select (a_text) on t to %s;
		reset session authorization;`, pgx.Identifier{grantor}.Sanitize(), pgx.Identifier{grantor}.Sanitize(), pgx.Identifier{delegate}.Sanitize())
	logicalExec(t, one, setup)
	logicalExec(t, other, setup)
	logicalEquality(t, one, other)
	logicalExec(t, other, fmt.Sprintf(`set session authorization %s;
		revoke select (a_text) on t from %s;
		reset session authorization;
		grant select (a_text) on t to %s;`, pgx.Identifier{grantor}.Sanitize(), pgx.Identifier{delegate}.Sanitize(), pgx.Identifier{delegate}.Sanitize()))
	logicalObservation(t, one, other, fmt.Sprintf(`select (g.rolname = '%s')::text from pg_attribute a
		cross join lateral aclexplode(a.attacl) x join pg_roles r on r.oid = x.grantee join pg_roles g on g.oid = x.grantor
		where a.attrelid = 't'::regclass and a.attname = 'a_text' and r.rolname = '%s'`, grantor, delegate), "true", "false")
	logicalDifference(t, one, other, true, "SESSION AUTHORIZATION", grantor)
}
