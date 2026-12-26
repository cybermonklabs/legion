package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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

func TestTheApplyOrderTestAlignsPartitionedCommentsBeforeFirstHeap(t *testing.T) {
	t.Parallel()
	one, other := partitionedCommentStores(t, "p")
	logicalEquality(t, one, other)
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
}

type tableRowTypeOwner struct {
	name, create, drop string
	references         int
}

func (o tableRowTypeOwner) run(t *testing.T, one, other *Store, compare func(*testing.T)) {
	t.Run(o.name, func(t *testing.T) {
		logicalEquality(t, one, other)
		for _, store := range []*Store{one, other} {
			logicalExec(t, store, o.create)
			defer logicalExec(t, store, o.drop)
		}
		count := strconv.Itoa(o.references)
		logicalObservation(t, one, other, `select count(*)::text from pg_depend where refclassid = 'pg_type'::regclass
			and refobjid in ('public.t'::regtype,'public.t[]'::regtype) and deptype <> 'i'`, count, count)
		compare(t)
	})
}

func TestTheApplyOrderTestAcceptsTableRowTypeIdentities(t *testing.T) {
	t.Parallel()
	one, other := logicalTableRowTypeStores(t, `create table u (kind regtype, v integer);
		create function fire() returns trigger language plpgsql as 'begin return new; end';`)
	oid := logicalText(t, one, "select 'public.t'::regtype::oid::text")
	for _, owner := range []tableRowTypeOwner{
		{"default", "create table h (kind regtype default 'public.t'::regtype)", "drop table h", 1},
		{"array default", "create table h (kind regtype default 'public.t[]'::regtype)", "drop table h", 1},
		{"check", "alter table u add constraint h check (kind <> 'public.t'::regtype)", "alter table u drop constraint h", 1},
		{"domain default", "create domain h as regtype default 'public.t'::regtype", "drop domain h", 1},
		{"view", "create view h as select 'public.t'::regtype::text as name, v from u where kind = 'public.t'::regtype", "drop view h", 1},
		{"view with numeric lookalikes", "create view h as select 'public.t'::regtype as " + pgx.Identifier{oid}.Sanitize() + ", repeat('x', " + oid + ") as w", "drop view h", 1},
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
		owner.run(t, one, other, func(t *testing.T) { logicalEquality(t, one, other) })
	}
}

func TestTheApplyOrderTestKeepsTableRowTypeExpressions(t *testing.T) {
	t.Parallel()
	const identity = "'public.t'::regtype"
	const cast = "(row(1,'alpha','zulu')::public.t)::text"
	const mixed = identity + "::text || " + cast
	one, other := logicalTableRowTypeStores(t, "create table u (w text);")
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
		owner.run(t, one, other, func(t *testing.T) {
			logicalDifference(t, one, other, true, "table-rowtype", "a_text", "z_text")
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
