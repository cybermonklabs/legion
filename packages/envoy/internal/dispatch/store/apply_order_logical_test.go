package store

import (
	"context"
	"fmt"
	"slices"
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
