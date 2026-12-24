package pgmigrate

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
)

// dispatchMigrations is each .up.sql of Dispatch's set, the files the store embeds, by file name.
func dispatchMigrations(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("../dispatch/store/migrations/*.up.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("list Dispatch's migrations: %v (%d files)", err, len(files))
	}
	texts := map[string]string{}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		texts[filepath.Base(file)] = string(text)
	}
	return texts
}

// sortedNames is the keys of texts in order.
func sortedNames(texts map[string]string) []string {
	var names []string
	for name := range texts {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// shortSQL is sql for a failure's message: whole where short, else its first line.
func shortSQL(sql string) string {
	if len(sql) <= 160 {
		return sql
	}
	return firstLine(sql) + " …"
}

// readsAsLibpgQueryDoes requires ReadStatements and libpgQueryStatements to read sql alike, and
// returns what they read.
func readsAsLibpgQueryDoes(t *testing.T, sql string) []Statement {
	t.Helper()
	walk, err := libpgQueryRead(sql)
	if err != nil {
		t.Fatalf("libpg_query's walk of %q: %v", shortSQL(sql), err)
	}
	got, err := ReadStatements(sql)
	if err != nil {
		t.Fatalf("ReadStatements(%q): %v", shortSQL(sql), err)
	}
	if err := sameReadings(got, walk.statements, walk.sqlBodies, true); err != nil {
		t.Fatalf("%q: %v", shortSQL(sql), err)
	}
	return got
}

// requireStatements requires got to be want, the reader's words and the refusals
// (comparableReading) left out.
func requireStatements(t *testing.T, sql string, got, want []Statement) {
	t.Helper()
	if err := sameReadings(got, want, nil, false); err != nil {
		t.Fatalf("%q: against the row's statements: %v", shortSQL(sql), err)
	}
}

// callsOf is the names sql calls (ReadStatementsAndCalls).
func callsOf(t *testing.T, sql string) []RelationName {
	t.Helper()
	_, calls, err := ReadStatementsAndCalls(sql)
	if err != nil {
		t.Fatalf("ReadStatementsAndCalls(%q): %v", sql, err)
	}
	return calls
}

// calledNames is the last name of each name sql calls (callsOf), or its placeholder.
func calledNames(t *testing.T, sql string) []string {
	t.Helper()
	calls := callsOf(t, sql)
	var names []string
	for _, call := range calls {
		name := call.Name
		if call.Placeholder != "" {
			name = call.Placeholder
		}
		names = append(names, name)
	}
	return names
}

func TestReadStatementsReadsEachMigrationAsLibpgQueryDoes(t *testing.T) {
	t.Parallel()
	texts := dispatchMigrations(t)
	t.Run("libpg_query's walk reads each migration", func(t *testing.T) {
		t.Parallel()
		for _, name := range sortedNames(texts) {
			if _, err := libpgQueryStatements(texts[name]); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	for _, name := range sortedNames(texts) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			readsAsLibpgQueryDoes(t, texts[name])
		})
	}
}

func TestReadStatementsReadsEachGuardFormAsLibpgQueryDoes(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 70)
	tbl := RelationName{Name: "t"}
	safe := func(column string) TableStatement {
		return TableStatement{Kind: TableSafeAlter, Table: tbl, Column: column}
	}
	added := func(column AddedColumn) AddColumn { return AddColumn{Table: tbl, Column: column} }
	indexed := func(st TableStatement, index RelationName) TableStatement {
		st.Index = index
		return st
	}
	x := RelationName{Name: "x"}
	rows := []struct {
		sql  string
		want []Statement
	}{
		{"create table t (c int)", []Statement{CreateTable{Table: tbl}}},
		{"create temp table t (c int)", []Statement{CreateTable{Table: tbl, Temporary: true}}},
		{"create table pg_temp.t (c int)", []Statement{CreateTable{Table: RelationName{Schema: "pg_temp", Name: "t"}, Temporary: true}}},
		{"create table p (c int) partition by list (c)", []Statement{CreateTable{Table: RelationName{Name: "p"}, Partitioned: true}}},
		{"create table t as select 1", []Statement{CreateTable{Table: tbl}}},
		{"create index x on t (c)", []Statement{IndexBuildStatement{Table: tbl, Index: RelationName{Name: "x"}}}},
		{"create unique index on only s.t (c)", []Statement{IndexBuildStatement{Table: RelationName{Schema: "s", Name: "t"}, Unique: true, Only: true}}},
		{`create index "X" on "S"."T" (c)`, []Statement{IndexBuildStatement{Table: RelationName{Schema: "S", Name: "T"}, Index: RelationName{Name: "X"}}}},
		{"create index " + long + " on t (c)", []Statement{IndexBuildStatement{Table: tbl, Index: RelationName{Name: long[:63]}}}},
		{"alter table if exists only t add constraint u unique (c)", []Statement{AddIndexConstraint{Table: tbl, Kind: ConstraintUnique, Name: "u"}}},
		{"alter table t add primary key (c)", []Statement{AddIndexConstraint{Table: tbl, Kind: ConstraintPrimaryKey}}},
		{"alter table t add exclude using gist (c with &&)", []Statement{AddIndexConstraint{Table: tbl, Kind: ConstraintExclusion}}},
		{"alter table t add constraint u unique using index x", []Statement{indexed(safe(""), x)}},
		{"alter table t add constraint k primary key using index x deferrable", []Statement{indexed(safe(""), x)}},
		{`alter table t add unique using index "X"`, []Statement{indexed(safe(""), RelationName{Name: "X"})}},
		{"alter table t replica identity using index x", []Statement{indexed(safe(""), x)}},
		{"alter table t replica identity full", []Statement{safe("")}},
		{"alter table t add column c int unique", []Statement{added(AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, Unique: true})}},
		{"alter table t add column if not exists c int primary key", []Statement{added(AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, PrimaryKey: true})}},
		{"alter table t add column c int references u", []Statement{added(AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true})}},
		{"reindex table t", []Statement{ReindexTable{Table: tbl}}},
		{"reindex (verbose) index x", []Statement{ReindexIndex{Index: RelationName{Name: "x"}}}},
		{"alter function ib_f() rename to ib_g", []Statement{RenameFunction{Function: RelationName{Name: "ib_f"}, To: RelationName{Name: "ib_g"}}}},
		{"alter procedure ib_p() set schema s", []Statement{RenameFunction{Function: RelationName{Name: "ib_p"}, To: RelationName{Schema: "s", Name: "ib_p"}}}},
		{"alter routine ib_f(int) rename to ib_h", []Statement{RenameFunction{Function: RelationName{Name: "ib_f"}, To: RelationName{Name: "ib_h"}}}},
		{"alter schema ib rename to ib2", []Statement{RenameSchema{Schema: "ib", To: "ib2"}}},
		{"alter domain d_positive add constraint c check (value > 1)", []Statement{AlterDomain{Domain: RelationName{Name: "d_positive"}}}},
		{"create operator public.=== (leftarg = integer, rightarg = integer, function = public.ib_eq)", []Statement{NoTable{}}},
		{"alter operator public.=== (integer, integer) set (restrict = eqsel)", []Statement{NoTable{}}},
		{"alter operator public.=== (integer, integer) set schema s", []Statement{NoTable{}}},
		{"create operator class ib_ops for type integer using btree as operator 1 <, function 1 btint4cmp(integer, integer)", []Statement{NoTable{}}},
		{"create operator family ib_fam using btree", []Statement{NoTable{}}},
		{"alter operator family ib_fam using btree add function 1 (integer, integer) btint4cmp(integer, integer)", []Statement{NoTable{}}},
		{"alter operator family ib_fam using btree set schema s", []Statement{NoTable{}}},
		{"create cast (integer as ib_c) with function ib_to_c(integer)", []Statement{NoTable{}}},
		{"create aggregate ib_sum(integer) (sfunc = int4pl, stype = integer)", []Statement{NoTable{}}},
		{"create type ib_base (input = ib_in, output = ib_out)", []Statement{NoTable{}}},
		{"create type ib_range as range (subtype = float8, subtype_diff = float8mi)", []Statement{NoTable{}}},
		{"create type ib_range as range (subtype = int4)", []Statement{CreateType{Type: RelationName{Name: "ib_range"}}}},
		{"reindex table concurrently t", []Statement{ReindexTable{Table: tbl}}},
		{"reindex (concurrently false) table t", []Statement{ReindexTable{Table: tbl}}},
		{"reindex (verbose, concurrently off) index x", []Statement{ReindexIndex{Index: RelationName{Name: "x"}}}},
		{"reindex schema s", []Statement{Unclassified{}}},
		{"cluster", []Statement{Unclassified{}}},
		{"vacuum full t", []Statement{Unclassified{}}},
		{"alter table t add constraint t_u unique (c) using index tablespace pg_default", []Statement{AddIndexConstraint{Table: tbl, Kind: ConstraintUnique, Name: "t_u"}}},
		{"alter table t add primary key (c) using index tablespace pg_default", []Statement{AddIndexConstraint{Table: tbl, Kind: ConstraintPrimaryKey}}},
		{"alter table t add column u int unique using index tablespace pg_default", []Statement{added(AddedColumn{Name: "u", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, Unique: true})}},
		{"cluster t using x", []Statement{ClusterTable{Table: tbl, Index: x}}},
		{"cluster verbose t using x", []Statement{ClusterTable{Table: tbl, Index: x}}},
		{"cluster (verbose) t using x", []Statement{ClusterTable{Table: tbl, Index: x}}},
		{"cluster x on t", []Statement{ClusterTable{Table: tbl, Index: x}}},
		{"cluster verbose x on public.t", []Statement{ClusterTable{Table: tbl, Index: x}}},
		{"cluster t", []Statement{ClusterTable{Table: tbl}}},
		{"alter table t alter column c type bigint", []Statement{AlterColumnType{Table: tbl, Column: "c", Type: "int8", TypeSchema: "pg_catalog"}}},
		{`alter table t alter c set data type text collate "C"`, []Statement{AlterColumnType{Table: tbl, Column: "c", Type: "text", Collate: "C"}}},
		{"alter table t alter column v type varchar(20)", []Statement{AlterColumnType{Table: tbl, Column: "v", Type: "varchar", TypeSchema: "pg_catalog", TypeModifiers: []string{"20"}}}},
		{"alter table t alter column c type bigint using c::bigint", []Statement{AlterColumnType{Table: tbl, Column: "c", Type: "int8", TypeSchema: "pg_catalog", Using: true}}},
		{"alter table t alter column g set expression as (a * 2)", []Statement{TableRewrite{Table: tbl, Kind: RewriteSetExpression}}},
		{"alter table t set logged", []Statement{TableRewrite{Table: tbl, Kind: RewriteSetLogged}}},
		{"alter table t set unlogged", []Statement{TableRewrite{Table: tbl, Kind: RewriteSetLogged}}},
		{"alter table t set access method heap", []Statement{TableRewrite{Table: tbl, Kind: RewriteSetAccessMethod}}},
		{"alter table t add column c serial", []Statement{added(AddedColumn{Name: "c", Type: "serial"})}},
		{"alter table t add column c smallserial", []Statement{added(AddedColumn{Name: "c", Type: "smallserial"})}},
		{"alter table t add column c bigserial", []Statement{added(AddedColumn{Name: "c", Type: "bigserial"})}},
		{"alter table t add column c serial2", []Statement{added(AddedColumn{Name: "c", Type: "serial2"})}},
		{"alter table t add column c serial4", []Statement{added(AddedColumn{Name: "c", Type: "serial4"})}},
		{"alter table t add column c serial8", []Statement{added(AddedColumn{Name: "c", Type: "serial8"})}},
		{"alter table t add column c d_positive", []Statement{added(AddedColumn{Name: "c", Type: "d_positive"})}},
		{"alter table t add column c int4", []Statement{added(AddedColumn{Name: "c", Type: "int4"})}},
		{"alter table t add column c text", []Statement{added(AddedColumn{Name: "c", Type: "text"})}},
		{"alter table t add column c pg_catalog.text", []Statement{added(AddedColumn{Name: "c", Type: "text", TypeSchema: "pg_catalog", Catalog: true})}},
		{"alter table t add column c public.text", []Statement{added(AddedColumn{Name: "c", Type: "text", TypeSchema: "public"})}},
		{"alter table t add column c timestamp with time zone", []Statement{added(AddedColumn{Name: "c", Type: "timestamptz", TypeSchema: "pg_catalog", Catalog: true})}},
		{`alter table t add column c double precision default "PI"()`, []Statement{added(AddedColumn{Name: "c", Type: "float8", TypeSchema: "pg_catalog", Catalog: true, DefaultCalls: []RelationName{{Name: "PI"}}})}},
		{"alter table t add column c double precision default s.pi() + public.f() + pg_catalog.pi()", []Statement{added(AddedColumn{Name: "c", Type: "float8", TypeSchema: "pg_catalog", Catalog: true,
			DefaultCalls: []RelationName{{Schema: "s", Name: "pi"}, {Name: "f"}, {Schema: "pg_catalog", Name: "pi"}}})}},
		{"alter table t add column c information_schema.cardinal_number", []Statement{added(AddedColumn{Name: "c", Type: "cardinal_number", TypeSchema: "information_schema"})}},
		{"alter table t add column c pg_catalog.int4", []Statement{added(AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true})}},
		{"alter table t add column c character varying(20)[]", []Statement{added(AddedColumn{Name: "c", Type: "varchar", TypeSchema: "pg_catalog", TypeArrayDimensions: 1, TypeModifiers: []string{"20"}, Catalog: true})}},
		{"alter table t add column c int generated always as (a + 1) stored", []Statement{added(AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, StoredGenerated: true})}},
		{"alter table t add column c int generated by default as identity", []Statement{added(AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, Identity: true})}},
		{"alter table t add column c uuid default gen_random_uuid()", []Statement{added(AddedColumn{Name: "c", Type: "uuid", DefaultCalls: []RelationName{{Name: "gen_random_uuid"}}})}},
		{"alter table t add column c timestamptz default now()", []Statement{added(AddedColumn{Name: "c", Type: "timestamptz", DefaultCalls: []RelationName{{Name: "now"}}})}},
		{"alter table t add column c int default 0", []Statement{added(AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true})}},
		{"alter table t add check (c > 0)", []Statement{safe("")}},
		{"create trigger g before insert on t for each row execute function f()", []Statement{TableStatement{Kind: TableCreateTrigger, Table: tbl}}},
		{"create trigger g before insert on t for each row execute procedure f()", []Statement{TableStatement{Kind: TableCreateTrigger, Table: tbl}}},
		{"alter table t enable always trigger g", []Statement{safe("")}},
		{"alter table t alter column c add generated by default as identity", []Statement{safe("c")}},
		{"alter table t set (fillfactor = 90)", []Statement{safe("")}},
		{"alter table t rename to u", []Statement{RenameRelation{Relation: tbl, To: RelationName{Name: "u"}}}},
		{"alter table t rename column c to d", []Statement{RenameColumn{Table: tbl, From: "c", To: "d"}}},
		{"alter table t drop constraint k", []Statement{DropConstraint{Table: tbl, Name: "k"}}},
		{"alter table p attach partition c for values in (1)", []Statement{AttachPartition{Table: RelationName{Name: "p"}, Partition: RelationName{Name: "c"}}}},
		{"alter table p detach partition c", []Statement{TableStatement{Kind: TableSafeAlter, Table: RelationName{Name: "p"}, Detached: RelationName{Name: "c"}}}},
		{"alter table p detach partition s.c finalize", []Statement{TableStatement{Kind: TableSafeAlter, Table: RelationName{Name: "p"}, Detached: RelationName{Schema: "s", Name: "c"}}}},
		{"alter table t rename constraint k to k2", []Statement{TableStatement{Kind: TableRename, Table: tbl}}},
		{"alter table t no inherit u", []Statement{UnclassifiedAlter{Table: tbl}}},
		{"alter table t inherit u", []Statement{UnclassifiedAlter{Table: tbl, Inherits: RelationName{Name: "u"}}}},
		{"alter table t inherit s.u", []Statement{UnclassifiedAlter{Table: tbl, Inherits: RelationName{Schema: "s", Name: "u"}}}},
		{"alter table t drop column if exists c", []Statement{TableStatement{Kind: TableSafeAlter, Table: tbl, Column: "c", DropsColumn: true}}},
		{"alter table t set tablespace pg_default", []Statement{UnclassifiedAlter{Table: tbl}}},
		{"alter table t add column a int, alter column b type text", []Statement{added(AddedColumn{Name: "a", Type: "int4", TypeSchema: "pg_catalog", Catalog: true}), AlterColumnType{Table: tbl, Column: "b", Type: "text"}}},
		{"select 'create index x on t (c)' -- alter table t set logged\n", []Statement{DML{}}},
		{"/* reindex table t; cluster t using x */ select $$ alter table t set logged $$", []Statement{DML{}}},
		{"set local enable_partition_pruning = off", []Statement{NoTable{}}},
		{"reset track_counts", []Statement{NoTable{}}},
		{`set "search_path" = s`, []Statement{NoTable{}}},
		{"set local myext.pruning = off", []Statement{NoTable{}}},
		{"alter user r reset track_counts", []Statement{NoTable{role: true}}},
		{"alter database d reset all", []Statement{NoTable{}}},
		{"alter routine ib_f() reset track_counts", []Statement{AlterFunction{Function: RelationName{Name: "ib_f"}}}},
		{"alter procedure ib_p() reset all", []Statement{AlterFunction{Function: RelationName{Name: "ib_p"}}}},
		{"select set_config('lock_timeout', '1s', true)", []Statement{DML{}}},
		{"select pg_catalog.set_config('track_counts', 'off', true)", []Statement{DML{}, NoTable{Head: "set_config"}}},
		{"select set_config(E'search_path', 's', true)", []Statement{DML{}, NoTable{Head: "set_config"}}},
		{"select set_config($q$lock_timeout$q$, '1s', true)", []Statement{DML{}, NoTable{Head: "set_config"}}},
		{"select set_config('lock_'\n'timeout', '1s', true)", []Statement{DML{}, NoTable{Head: "set_config"}}},
		{"create materialized view m as select 1", []Statement{Unclassified{}}},
		{"set schema 'public'", []Statement{NoTable{}}},
		{"set session statement_timeout = '1s'", []Statement{NoTable{}}},
		{"set session authorization default", []Statement{NoTable{}}},
		{"set time zone 'UTC'", []Statement{NoTable{}}},
		{"alter role r in database d set search_path from current", []Statement{NoTable{role: true}}},
		{"do $$\n#variable_conflict use_variable\nbegin perform 1; end $$", []Statement{DML{}}},
		{"create function ib_f() returns void language plpgsql as $f$\n#variable_conflict use_column\ndeclare x int; begin x := 1; end $f$",
			[]Statement{CreateFunction{Name: RelationName{Name: "ib_f"}, Language: "plpgsql", Body: "\n#variable_conflict use_column\ndeclare x int; begin x := 1; end "}}},
		{"do $$\n#print_strict_params on\nbegin perform 1; end $$", []Statement{DML{}}},
		{"create operator family ib_fam using btree", []Statement{NoTable{}}},
		{"alter operator family ib_fam using btree rename to ib_fam2", []Statement{NoTable{}}},
		{"alter operator public.=== (integer, integer) owner to current_user", []Statement{NoTable{}}},
		{"create view s.v as select 1", []Statement{NoTable{}}},
		{"create temp sequence q", []Statement{NoTable{}}},
		{"alter sequence s.q restart", []Statement{NoTable{}}},
		{"alter view s.v owner to current_user", []Statement{NoTable{}}},
		{"create schema authorization r", []Statement{NoTable{}}},
		{"create schema if not exists public", []Statement{NoTable{}}},
	}
	for _, row := range rows {
		t.Run(row.sql, func(t *testing.T) {
			t.Parallel()
			requireStatements(t, row.sql, readsAsLibpgQueryDoes(t, row.sql), row.want)
		})
	}
}

// A type's decoded name, its written schema, its array dimensions and its modifiers are read apart,
// as libpg_query's tree holds them, so a quoted name holding [] or a modifier's parentheses stays
// one name and a type change's written schema is kept.
func TestReadStatementsKeepsTypeNamesApartFromTypeSyntax(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		typ, schema, name string
		dimensions        int
		modifiers         []string
	}{
		{typ: `"int4[]"`, name: "int4[]"},
		{typ: `"text(20)"`, name: "text(20)"},
		{typ: "s.text", schema: "s", name: "text"},
		{typ: "public.text", schema: "public", name: "text"},
		{typ: "pg_catalog.text", schema: "pg_catalog", name: "text"},
		{typ: "integer[][]", schema: "pg_catalog", name: "int4", dimensions: 2},
		{typ: "numeric(10, 2) array[3]", schema: "pg_catalog", name: "numeric", dimensions: 1, modifiers: []string{"10", "2"}},
		{typ: `"s"."text(20)"(4)[]`, schema: "s", name: "text(20)", dimensions: 1, modifiers: []string{"4"}},
	} {
		for _, command := range []string{"add column c ", "alter column c type "} {
			t.Run(command+row.typ, func(t *testing.T) {
				t.Parallel()
				sql := "alter table t " + command + row.typ
				statements := readsAsLibpgQueryDoes(t, sql)
				if len(statements) != 1 {
					t.Fatalf("read %d statements, want one", len(statements))
				}
				var schema, name string
				var dimensions int
				var modifiers []string
				switch st := statements[0].(type) {
				case AddColumn:
					schema, name = st.Column.TypeSchema, st.Column.Type
					dimensions, modifiers = st.Column.TypeArrayDimensions, st.Column.TypeModifiers
				case AlterColumnType:
					schema, name = st.TypeSchema, st.Type
					dimensions, modifiers = st.TypeArrayDimensions, st.TypeModifiers
				default:
					t.Fatalf("read %#v, want an added column or a type change", st)
				}
				if schema != row.schema || name != row.name || dimensions != row.dimensions || !slices.Equal(modifiers, row.modifiers) {
					t.Fatalf("read type %q.%q, %d dimensions, modifiers %q; want %q.%q, %d dimensions, modifiers %q",
						schema, name, dimensions, modifiers, row.schema, row.name, row.dimensions, row.modifiers)
				}
			})
		}
	}
}

// An overload's Args writes each part of a parameter type's name bare where it is a plain
// lower-case identifier, a keyword included, and otherwise in double quotes with each " doubled, as
// quote_ident writes an identifier, so a quoted name holding a dot, a quote, [], %type or a comma
// reads apart from the type syntax it looks like, every spelling of one type reads alike, and
// libpg_query's tree reads the same.
func TestReadStatementsKeepsAnOverloadsArgsApartFromTypeSyntax(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ parameters, args string }{
		{"integer[]", "int4[]"},
		{"int array", "int4[]"},
		{"pg_catalog.int4[]", "int4[]"},
		{`"int4[]"`, `"int4[]"`},
		{`public."int4[]"`, `"int4[]"`},
		{`"int4[]"[]`, `"int4[]"[]`},
		{`s."int4[]"`, `s."int4[]"`},
		{"s.b", "s.b"},
		{`"s"."b"`, "s.b"},
		{`"s.b"`, `"s.b"`},
		{`"x"".y"`, `"x"".y"`},
		{`"x""".y`, `"x""".y`},
		{"t.c%type", "t.c%type"},
		{`"t.c%type"`, `"t.c%type"`},
		{"int, text", "int4, text"},
		{`"int4, text"`, `"int4, text"`},
		{"Mixed", "mixed"},
		{`"Mixed"`, `"Mixed"`},
		{"char", "bpchar"},
		{`"char"`, "char"},
	} {
		t.Run(row.parameters, func(t *testing.T) {
			t.Parallel()
			sql := "create function ib_f(" + row.parameters + ") returns void language sql as $$ select 1 $$"
			f, ok := readsAsLibpgQueryDoes(t, sql)[0].(CreateFunction)
			if !ok || f.Args != row.args {
				t.Fatalf("%q reads Args %q, want %q", sql, f.Args, row.args)
			}
		})
	}
}

// A table of public may bear a pg_catalog type's name, and its row type then bears it too, while an
// unqualified name reaches pg_catalog's type of that name first: public.int4 is a type apart from
// integer. An overload's Args keeps public where the last name is a pg_catalog type's, and leaves it
// out elsewhere, where the unqualified name reaches public's type, and libpg_query's tree reads the
// same.
func TestReadStatementsKeepsAPublicTypeApartFromPgCatalogsOfItsName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ parameters, args string }{
		{"integer", "int4"},
		{"int4", "int4"},
		{"pg_catalog.int4", "int4"},
		{"public.int4", "public.int4"},
		{`"public"."int4"`, "public.int4"},
		{"public.int4[]", "public.int4[]"},
		{"public._int4", "public._int4"},
		{"public.text, text", "public.text, text"},
		{"public.ib_rowt", "ib_rowt"},
		{"ib_rowt", "ib_rowt"},
		{`public."Int4"`, `"Int4"`},
	} {
		t.Run(row.parameters, func(t *testing.T) {
			t.Parallel()
			sql := "create function ib_f(" + row.parameters + ") returns void language sql as $$ select 1 $$"
			f, ok := readsAsLibpgQueryDoes(t, sql)[0].(CreateFunction)
			if !ok || f.Args != row.args {
				t.Fatalf("%q reads Args %q, want %q", sql, f.Args, row.args)
			}
		})
	}
}

// PostgreSQL's writing of each overload (pg_get_functiondef), which the guard reads for a function
// a recorded migration defines, reads as the Args of the text that defined it: for types of
// pg_catalog, a domain whose name needs quoting, an array of it, a domain of another schema, the
// types a quoted name looks like, and the row type of a table of public named int4, each overload's
// Args its own.
func TestTheCatalogsWritingOfEachOverloadReadsAsItsTextsArgs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, `create schema ib_s;
		create domain "int4[]" as integer;
		create domain ib_s."int4[]" as integer;
		create domain "ib_s.b" as integer;
		create domain ib_s.b as integer;
		create domain "x"".y" as integer;
		create domain "Mixed" as integer;
		create domain "int4, text" as integer;
		create table int4 (a integer)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ parameters, args string }{
		{"integer[]", "int4[]"},
		{`"int4[]"`, `"int4[]"`},
		{`"int4[]"[]`, `"int4[]"[]`},
		{`ib_s."int4[]"`, `ib_s."int4[]"`},
		{`"ib_s.b"`, `"ib_s.b"`},
		{"ib_s.b", "ib_s.b"},
		{`"x"".y"`, `"x"".y"`},
		{`"Mixed"`, `"Mixed"`},
		{"int, text", "int4, text"},
		{`"int4, text"`, `"int4, text"`},
		{"character varying, timestamp with time zone, double precision", "varchar, timestamptz, float8"},
		{"public.int4", "public.int4"},
		{"public.int4[]", "public.int4[]"},
		{"integer, public.int4", "int4, public.int4"},
	} {
		text := "create function ib_f(" + row.parameters + ") returns void language sql as $$ select 1 $$"
		if _, err := conn.Exec(ctx, text); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		var written string
		if err := conn.QueryRow(ctx, "select pg_get_functiondef(to_regprocedure($1::text))", "ib_f("+row.parameters+")").Scan(&written); err != nil {
			t.Fatalf("PostgreSQL's writing of ib_f(%s): %v", row.parameters, err)
		}
		for _, sql := range []string{text, written} {
			statements, err := ReadStatements(sql)
			if err != nil {
				t.Fatalf("ReadStatements(%q): %v", sql, err)
			}
			if f, ok := statements[0].(CreateFunction); !ok || f.Args != row.args {
				t.Errorf("%q reads Args %q, want %q", sql, f.Args, row.args)
			}
		}
	}
}

func TestReadStatementsReadsBodies(t *testing.T) {
	t.Parallel()
	tbl := RelationName{Name: "t"}
	build := IndexBuildStatement{Table: tbl, Index: RelationName{Name: "x"}}
	dynamic := []Statement{DynamicSQL{}}
	inDo := func(body string) string { return "do $$ " + body + " $$" }
	function := func(body string) string {
		return "create function f() returns setof int language plpgsql as $f$ " + body + " $f$"
	}
	f := func(body string) CreateFunction {
		return CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: " " + body + " "}
	}
	nested := "begin do $i$ begin create index x on t (c); end $i$; end"
	trigger := "begin if tg_op = 'INSERT' then new.n := case when new.a is null then coalesce(new.b, 0) else 1 end; elsif true then null; end if; return new; end"
	const check = "alter table t add constraint k check (version < %s) not valid"
	checked := []Statement{TableStatement{Kind: TableSafeAlter, Table: tbl}}
	attached := []Statement{AttachPartition{Table: RelationName{Name: "p"}, Partition: RelationName{Name: "c"}}}
	integerBody := "declare h integer; begin execute format('" + check + "', h); end"
	rows := []struct {
		sql  string
		want []Statement
		// readerOnly marks a row whose literal the reader refuses to decode on purpose (an E'…'
		// holding a backslash, a U&'…'), which libpg_query decodes, whose reading needs the scopes
		// of PL/pgSQL's blocks, which libpg_query's tree does not hold, whose template's
		// placeholder stands where a constraint goes, which libpg_query's parser refuses, or whose
		// body or execute string holds a backslash right before a quote in a plain string, which
		// libpg_query reads with standard strings alone.
		readerOnly bool
	}{
		{sql: inDo("begin execute format('%s', 'create index x on big (c)'); end"), want: dynamic},
		{sql: inDo("begin execute format('create %s index x on big (c)', 'unique'); end"), want: dynamic},
		{sql: inDo("begin execute format('reindex %s big', 'table'); end"), want: dynamic},
		{sql: inDo("begin execute format('alter table big add column u uuid default %s', 'gen_random_uuid()'); end"), want: dynamic},
		{sql: inDo("begin execute format('select %s()', 'ib_f'); end"), want: dynamic},
		{sql: inDo("begin execute format('select %s', 'ib_f()'); end"), want: dynamic},
		{sql: inDo("begin execute format('perform %s', 'ib_f()'); end"), want: dynamic},
		{sql: inDo("declare r record; begin for r in execute format('select %s', 'ib_f()') loop end loop; end"), want: dynamic},
		{sql: inDo("declare a text; b int; begin for a, b in execute 'select ib_f(), 1' loop end loop; end"), want: dynamic},
		{sql: function("declare c refcursor; begin open c for execute format('select %s', 'ib_f()'); end"), want: []Statement{f("declare c refcursor; begin open c for execute format('select %s', 'ib_f()'); end"), DynamicSQL{}}},
		{sql: function("declare c refcursor; begin open c scroll for execute format('select %s', 'ib_f()'); end"), want: []Statement{f("declare c refcursor; begin open c scroll for execute format('select %s', 'ib_f()'); end"), DynamicSQL{}}},
		{sql: function("declare c refcursor; begin open c no scroll for execute format('select %s', 'ib_f()'); end"), want: []Statement{f("declare c refcursor; begin open c no scroll for execute format('select %s', 'ib_f()'); end"), DynamicSQL{}}},
		{sql: function("begin return query execute format('select %s', 'ib_f()'); end"), want: []Statement{f("begin return query execute format('select %s', 'ib_f()'); end"), DynamicSQL{}}},
		{sql: inDo("begin perform format('select %s', 'ib_f()'); end"), want: []Statement{DML{}}},
		{sql: inDo("begin execute format('create index x on %1$I (c)', 'big'); end"), want: dynamic},
		{sql: inDo("begin execute format('alter table big attach partition %I for values in (1)', 'big1'); end"), want: dynamic},
		{sql: inDo("begin execute format('alter table big rename to %I', 'big2'); end"), want: dynamic},
		{sql: inDo("begin execute format('do %L', 'begin create index x on big (c); end'); end"), want: dynamic},
		{sql: "do language plpythonu 'pass'", want: dynamic},
		{sql: inDo("begin execute format('alter role %I in database %I set statement_timeout = %L', 'r', 'd', '30s'); end"), want: []Statement{NoTable{role: true}}},
		{sql: inDo("begin if true then alter table t alter column c type bigint; end if; end"), want: []Statement{AlterColumnType{Table: tbl, Column: "c", Type: "int8", TypeSchema: "pg_catalog"}}},
		{sql: inDo("begin reindex table t; end"), want: []Statement{ReindexTable{Table: tbl}}},
		{sql: "create function f() returns void language plpgsql as $f$ begin create index x on t (c); end $f$", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: " begin create index x on t (c); end "}, build}},
		{sql: "create function f() returns void language plpgsql as 'begin create index x on t (c); end'", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: "begin create index x on t (c); end"}, build}},
		{sql: "create function f() returns void language sql as $f$create index x on t (c)$f$", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "sql", Body: "create index x on t (c)"}, build}},
		{sql: "create function f() returns int language sql begin atomic select 1; end", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "sql", Body: "select 1;"}, DML{}}},
		{sql: inDo("begin execute 'create index x on t (c)'; end"), want: dynamic},
		{sql: "create function f() returns void language plpgsql as $f$ begin execute format('reindex table %I', 't'); end $f$", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: " begin execute format('reindex table %I', 't'); end "},
			ReindexTable{Table: RelationName{Placeholder: "%I"}}}},
		{sql: inDo("begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end"), want: []Statement{NoTable{role: true}}},
		{sql: function("begin return query execute 'select 1'; end"), want: []Statement{f("begin return query execute 'select 1'; end"), DynamicSQL{}}},
		{sql: inDo("declare q text := 'create index x on t (c)'; begin execute q; end"), want: dynamic},
		{sql: inDo("begin execute 'create index ' || 'x on t (c)'; end"), want: dynamic},
		{sql: "create trigger g before insert on t for each row execute function f()", want: []Statement{TableStatement{Kind: TableCreateTrigger, Table: tbl}}},
		{sql: function("begin perform cluster from t; end"), want: []Statement{f("begin perform cluster from t; end"), DML{}}},
		{sql: inDo(nested), want: []Statement{build}},
		{sql: function(nested), want: []Statement{f(nested), build}},
		{sql: "create function f() returns trigger language plpgsql as $f$ " + trigger + " $f$", want: []Statement{f(trigger)}},
		{sql: inDo(`begin execute E'\x63reate index x on t (c)'; end`), want: dynamic, readerOnly: true},
		{sql: inDo(`begin execute format(E'\x63reate index x on %I (c)', 't'); end`), want: dynamic, readerOnly: true},
		{sql: inDo("begin execute U&'create index x on t (c)'; end"), want: dynamic, readerOnly: true},
		{sql: inDo("begin execute 'create index x on t (c) where c <> ''a'''; end"), want: dynamic},
		{sql: "do 'begin create index x on t (c); end'", want: []Statement{build}},
		{sql: "do E'begin create index x on t (c); end'", want: []Statement{build}},
		{sql: "do language 'plpgsql' $$ begin create index x on t (c); end $$", want: []Statement{build}},
		{sql: "do 'begin execute ''create index x on t (c)''; end'", want: dynamic},
		{sql: `do E'begin \x63reate index x on t (c); end'`, want: dynamic, readerOnly: true},
		{sql: "do U&'begin create index x on t (c); end'", want: dynamic, readerOnly: true},
		{sql: inDo(integerBody), want: checked},
		{sql: function(integerBody), want: append([]Statement{f(integerBody)}, checked...)},
		{sql: inDo("declare h integer; begin execute format('alter table p attach partition c for values from (minvalue) to (%s)', h); end"), want: attached},
		{sql: inDo("declare c constant bigint := 1; begin execute format('" + check + "', c); end"), want: checked},
		{sql: inDo(`declare h integer; begin execute format('` + check + `', "h"); end`), want: checked},
		{sql: inDo("declare h bigint not null := 0; begin execute format('select 1 +\t%s', h); end"), want: []Statement{DML{}}},
		{sql: inDo("declare h int8 not null := 0; begin execute format('select 1 +\t%s', h); end"), want: dynamic},
		{sql: inDo("declare h int4 := 0; begin execute format('" + check + "', h); end"), want: dynamic},
		{sql: inDo("declare h int2; begin execute format('" + check + "', h); end"), want: dynamic},
		{sql: inDo("declare h integer; begin execute format('alter table %I add constraint k check (version < %s) not valid', 't', h); end"), want: []Statement{
			TableStatement{Kind: TableSafeAlter, Table: RelationName{Placeholder: "%I"}}}},
		{sql: inDo("declare h text; begin execute format('" + check + "', h); end"), want: dynamic},
		{sql: inDo("declare h int[]; begin execute format('" + check + "', h); end"), want: dynamic},
		{sql: inDo("begin execute format('" + check + "', h); end"), want: dynamic},
		{sql: inDo("declare h integer; begin execute format('" + check + "', h + 1); end"), want: dynamic},
		{sql: inDo("declare h integer; begin execute format('alter table t add constraint k check (version < -%s) not valid', h); end"), want: dynamic},
		{sql: inDo("declare h integer; begin execute format('alter table t add constraint k check (version < x%s) not valid', h); end"), want: dynamic},
		{sql: inDo("declare h integer; begin execute format('" + check + "'); end"), want: dynamic},
		{sql: inDo("declare h integer; begin execute format('alter table %I add constraint k check (version < %s) not valid', h); end"), want: dynamic},
		{sql: inDo("declare h integer; begin execute format('alter table %I add constraint k check (version < %s) not valid', h, 't'); end"), want: dynamic},
		{sql: inDo("declare h integer; t text; begin execute format('alter table p attach partition c for values from (%s) to (%s)', h, t); end"), want: dynamic},
		{sql: inDo(`declare h integer; begin execute format('create index "x (%s)" on t (c)', h); end`), want: dynamic},
		{sql: inDo("declare h integer; c cursor for select 1; begin for h in c loop execute format('" + check + "', h); end loop; end"), want: dynamic},
		{sql: inDo("declare h integer; begin for h in 1..2 loop execute format('" + check + "', h); end loop; end"), want: dynamic},
		{sql: inDo("begin null; exception when others then execute format('" + check + "', sqlstate); end"), want: dynamic},
		{sql: inDo("declare h integer; begin declare h text; begin execute format('" + check + "', h); end; end"), want: dynamic, readerOnly: true},
		{sql: inDo("declare h text; begin declare h integer; begin execute format('" + check + "', h); end; end"), want: checked, readerOnly: true},
		{sql: inDo("begin declare h integer; begin null; end; execute format('" + check + "', h); end"), want: dynamic, readerOnly: true},
		{sql: inDo("begin execute format('alter table t add constraint k %s', 'unique (c)'); end"), want: []Statement{PlaceholderConstraint{Table: tbl, Name: "k", Placeholder: "%s"}}, readerOnly: true},
		{sql: inDo("begin execute format('alter table t add constraint k %I', 'x'); end"), want: []Statement{PlaceholderConstraint{Table: tbl, Name: "k", Placeholder: "%I"}}, readerOnly: true},
		{sql: inDo("begin execute format('alter table t add constraint k %L not valid', 'x'); end"), want: []Statement{PlaceholderConstraint{Table: tbl, Name: "k", Placeholder: "%L"}}, readerOnly: true},
		{sql: inDo("declare d text := 'check (c > 0)'; begin execute format('alter table %I add constraint %I %s', 't', 'k', d); end"),
			want: []Statement{PlaceholderConstraint{Table: RelationName{Placeholder: "%I"}, Name: "%I", Placeholder: "%s"}}, readerOnly: true},
		{sql: function("begin execute format('alter table t add constraint k %s', 'unique (c)'); end"), want: []Statement{
			f("begin execute format('alter table t add constraint k %s', 'unique (c)'); end"), PlaceholderConstraint{Table: tbl, Name: "k", Placeholder: "%s"}}, readerOnly: true},
		{sql: inDo("begin execute format('alter table t add constraint k check (%s)', 'c > 0'); end"), want: dynamic},
		{sql: inDo("begin execute format('alter table t add %s', 'constraint k unique (c)'); end"), want: dynamic},
		{sql: inDo("begin execute format('alter table t add constraint k %s, add column z int', 'unique (c)'); end"), want: dynamic},
		{sql: inDo("begin if not exists (select from pg_roles where rolname = 'ib_reader') then create role ib_reader nologin; end if; end"), want: []Statement{NoTable{role: true}}},
		{sql: inDo("begin lock table t in share mode; create policy p on t using (true); grant select on t to public; revoke select on t from public; alter default privileges grant select on tables to public; alter function ib_f() security definer; end"),
			want: []Statement{TableStatement{Kind: TableLock, Table: tbl}, TableStatement{Kind: TablePolicy, Table: tbl}, TableStatement{Kind: TableGrant, Table: tbl},
				TableStatement{Kind: TableRevoke, Table: tbl}, NoTable{}, AlterFunction{Function: RelationName{Name: "ib_f"}}}},
		{sql: inDo("declare v text := '), add constraint j unique (c) --'; begin execute format('alter table t add constraint k check (c = '' %L '')', v); end"), want: dynamic},
		{sql: "do 'declare v text := ''), add constraint j unique (c) --''; begin execute format(''alter table t add constraint k check (c = '''' %L '''')'', v); end'", want: dynamic},
		{sql: inDo("begin execute format('create index x on t (c) -- %I', 'y'); end"), want: dynamic},
		{sql: inDo(`begin execute format('create index "x %I" on t (c)', 'y'); end`), want: dynamic},
		{sql: inDo("begin execute format('select $q$ %L $q$', 'y'); end"), want: dynamic},
		{sql: inDo("declare v text := 'x'; begin raise notice '%', format('select %s from %I where c = ''%L''', v, 't', v); end"), want: nil},
		{sql: inDo("declare v text; begin v := format('%s %L', 'a', 'b'); perform format('select ''%s''', v); end"), want: []Statement{DML{}}},
		{sql: inDo(`declare v text := 'a\b'; begin execute format('alter table t add constraint k check (c = %L''\'' ), add constraint j unique (c) --'')', v); end`), want: dynamic},
		{sql: inDo("begin execute format('select %I''x''', 'e'); end"), want: dynamic},
		{sql: inDo("begin execute format('select ''x''%L', 'e'); end"), want: dynamic},
		{sql: inDo("declare h integer; v text; begin execute format('alter table t add constraint k check (n = -%s), add constraint m check (c = %L) not valid', h, v); end"), want: dynamic},
		{sql: inDo("declare h integer; v text; begin execute format('alter table t add constraint k check (n = %s), add constraint m check (c = %L) not valid', h, v); end"), want: []Statement{
			TableStatement{Kind: TableSafeAlter, Table: tbl}, TableStatement{Kind: TableSafeAlter, Table: tbl}}},
		{sql: inDo("declare v text := '1'; begin execute format('alter table t add constraint k check (c = %s)', v); end"), want: dynamic},
		{sql: inDo("begin execute format('alter table %I add constraint k check (c in (%L,%L))', 't', 'a', 'b'); end"), want: []Statement{
			TableStatement{Kind: TableSafeAlter, Table: RelationName{Placeholder: "%I"}}}},
		{sql: inDo("declare v text := 'true), add constraint j unique (c'; begin execute format('alter table t add constraint k check (%-s)', v); end"), want: dynamic},
		{sql: inDo("begin execute format('select %*s', 3, 'x'); end"), want: dynamic},
		{sql: inDo("begin execute format('select %L \\ 1', 'x'); end"), want: dynamic},
		{sql: inDo("begin execute format('create index x on %I (c) /* a */', 't'); end"), want: dynamic},
		{sql: inDo("begin execute format('select $q$x$q$, %L', 'y'); end"), want: dynamic},
		{sql: inDo("begin execute format('select ''a'', %L', 'b'); end"), want: dynamic},
		{sql: inDo(`begin execute format('create index "x" on %I (c)', 't'); end`), want: dynamic},
		{sql: inDo("begin execute format('select %I()', 'f'); end"), want: dynamic},
		{sql: inDo("begin execute format('select %L, %L', 'a', 'b'); end"), want: []Statement{DML{}}},
		{sql: inDo("begin execute format('insert into %I.%I (a) values (1)', 's', 't'); end"), want: []Statement{DML{Writes: []RelationName{{Placeholder: "%I"}}}}},
		{sql: inDo(`begin perform E'a\'b', substring('v12' from '(\\d+)'); end`), want: []Statement{DML{}}},
		{sql: "set local standard_conforming_strings = off;\n" + inDo(`begin perform 'a\'' ; alter table t add constraint j unique (c); --'; end`),
			want: []Statement{NoTable{}, DynamicSQL{}}, readerOnly: true},
		{sql: function(`begin perform 'a\'' ; alter table t add constraint j unique (c); --'; end`),
			want: []Statement{f(`begin perform 'a\'' ; alter table t add constraint j unique (c); --'; end`), DynamicSQL{}}, readerOnly: true},
		{sql: inDo(`begin perform set_config('standard_conforming_strings', 'off', true); execute $e$select 'a\'' ; alter table t add constraint j unique (c); --'$e$; end`),
			want: []Statement{DML{}, DynamicSQL{}, NoTable{Head: "set_config"}}, readerOnly: true},
	}
	for _, row := range rows {
		t.Run(row.sql, func(t *testing.T) {
			t.Parallel()
			var got []Statement
			if row.readerOnly {
				var err error
				if got, err = ReadStatements(row.sql); err != nil {
					t.Fatal(err)
				}
			} else {
				got = readsAsLibpgQueryDoes(t, row.sql)
			}
			requireStatements(t, row.sql, got, row.want)
		})
	}
}

func TestReadStatementsKeepsAnUnknownNameApartFromAnAbsentOne(t *testing.T) {
	t.Parallel()
	placeholder := readsAsLibpgQueryDoes(t, "do $$ begin execute format('create index %I on t (c)', 'x'); end $$")
	absent := readsAsLibpgQueryDoes(t, "create index on t (c)")
	if len(placeholder) != 1 || len(absent) != 1 {
		t.Fatalf("read %#v and %#v, want one statement each", placeholder, absent)
	}
	unknown := placeholder[0].(IndexBuildStatement).Index
	unnamed := absent[0].(IndexBuildStatement).Index
	if unknown != (RelationName{Placeholder: "%I"}) {
		t.Fatalf("the template's index reads %#v, want only its placeholder", unknown)
	}
	if unnamed != (RelationName{}) {
		t.Fatalf("the unnamed index reads %#v, want the zero RelationName", unnamed)
	}
	if unknown.Same(unnamed) || unnamed.Same(unknown) || unknown.Same(unknown) || unnamed.Same(unnamed) {
		t.Fatal("an unknown or absent index name is Same as another, or as itself")
	}
	if !(RelationName{Name: "t"}).Same(RelationName{Name: "t"}) {
		t.Fatal("t is not Same as t")
	}
}

func TestReadStatementsReadsASetSchemaAsARename(t *testing.T) {
	t.Parallel()
	sql := "alter table things set schema archive"
	requireStatements(t, sql, readsAsLibpgQueryDoes(t, sql), []Statement{
		RenameRelation{Relation: RelationName{Name: "things"}, To: RelationName{Schema: "archive", Name: "things"}},
	})
}

func TestEveryLandedStatementIsClassified(t *testing.T) {
	t.Parallel()
	texts := dispatchMigrations(t)
	unclassified := func(t *testing.T, texts map[string]string) []string {
		var entries []string
		for _, name := range sortedNames(texts) {
			statements, err := ReadStatements(texts[name])
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, st := range statements {
				if u, ok := st.(Unclassified); ok {
					entries = append(entries, name+": "+u.Head)
				}
			}
		}
		return entries
	}
	t.Run("the embedded set", func(t *testing.T) {
		t.Parallel()
		if entries := unclassified(t, texts); len(entries) != 0 {
			t.Fatalf("statements the reader does not know, each to be classified with its libpg_query row:\n%s", strings.Join(entries, "\n"))
		}
	})
	t.Run("the embedded set and a refresh of a materialized view", func(t *testing.T) {
		t.Parallel()
		withRefresh := map[string]string{"99999999999999_refresh.up.sql": "refresh materialized view m;"}
		for name, text := range texts {
			withRefresh[name] = text
		}
		entries := unclassified(t, withRefresh)
		if len(entries) != 1 || !strings.HasPrefix(entries[0], "99999999999999_refresh.up.sql: ") {
			t.Fatalf("entries %q, want one naming 99999999999999_refresh.up.sql", entries)
		}
	})
	t.Run("no landed body holds a backslash right before a quote in a plain string", func(t *testing.T) {
		t.Parallel()
		bodies := 0
		var held []string
		scan := func(name, body string) {
			bodies++
			if backslashBeforeQuote(body) {
				held = append(held, name)
			}
		}
		for _, name := range sortedNames(texts) {
			statements, err := ReadStatements(texts[name])
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, st := range statements {
				if f, ok := st.(CreateFunction); ok {
					scan(name, f.Body)
				}
			}
			for _, text := range Statements(texts[name]) {
				tokens, err := significantTokens(text)
				if err != nil || wordAt(text, tokens, 0) != "do" {
					continue
				}
				for _, token := range tokens {
					if body, ok := literalValue(text, token); ok {
						scan(name, body)
						break
					}
				}
			}
		}
		t.Logf("scanned %d landed function and do bodies, %d of which hold a backslash right before a quote in a plain string", bodies, len(held))
		if bodies == 0 || len(held) != 0 {
			t.Fatalf("these migrations' bodies hold a backslash right before a quote in a plain string: %q", held)
		}
		for body, want := range map[string]bool{
			`perform 'a\'' ; select 1; --'`: true, `perform 'a\'`: true, `perform N'a\'' , 1; --'`: true,
			`perform '(\\d+)'`: false, `perform E'a\'b'`: false, `perform $q$a\'$q$`: false, `perform 'a\b'`: false,
		} {
			if got := backslashBeforeQuote(body); got != want {
				t.Errorf("backslashBeforeQuote(%q) = %v, want %v", body, got, want)
			}
		}
	})
	tbl := RelationName{Name: "t"}
	comp := RelationName{Name: "ib_comp"}
	v := RelationName{Name: "v"}
	inFunction := func(declare, body string) string {
		return "create function f() returns setof int language plpgsql as $f$ declare " + declare + " begin " + body + " end $f$"
	}
	rows := []struct {
		sql  string
		want []Statement
	}{
		{"refresh materialized view m", []Statement{Unclassified{}}},
		{"copy t from stdin", []Statement{Unclassified{}}},
		{"truncate t", []Statement{Truncate{Table: tbl}}},
		{"create or replace trigger g after insert on t for each row execute function f()", []Statement{TableStatement{Kind: TableCreateTrigger, Table: tbl}}},
		{"alter trigger g on t rename to g2", []Statement{TableStatement{Kind: TableRename, Table: tbl}}},
		{"alter extension vector update to '0.8.7'", []Statement{NoTable{}}},
		{"alter type ib_comp alter attribute a type bigint cascade", []Statement{AlterTypeAttribute{Type: comp}}},
		{"alter type ib_comp add attribute b int", []Statement{AlterTypeAttribute{Type: comp}}},
		{"alter type ib_comp drop attribute b", []Statement{AlterTypeAttribute{Type: comp}}},
		{"alter type ib_comp rename attribute a to a2", []Statement{AlterTypeAttribute{Type: comp}}},
		{"alter domain d rename to d2", []Statement{RenameType{From: RelationName{Name: "d"}, To: RelationName{Name: "d2"}}}},
		{"alter type ib_comp rename to ib_comp2", []Statement{RenameType{From: comp, To: RelationName{Name: "ib_comp2"}}}},
		{"alter type ib_comp set schema archive", []Statement{RenameType{From: comp, To: RelationName{Schema: "archive", Name: "ib_comp"}}}},
		{"alter view v rename column a to b", []Statement{RenameColumn{Table: v, From: "a", To: "b"}}},
		{"alter materialized view v rename a to b", []Statement{RenameColumn{Table: v, From: "a", To: "b"}}},
		{"alter index x rename to y", []Statement{RenameRelation{Relation: RelationName{Name: "x"}, To: RelationName{Name: "y"}}}},
		{"alter view v rename to w", []Statement{RenameRelation{Relation: v, To: RelationName{Name: "w"}}}},
		{"alter foreign table f set schema s", []Statement{RenameRelation{Relation: RelationName{Name: "f"}, To: RelationName{Schema: "s", Name: "f"}}}},
		{"alter sequence q rename to q2", []Statement{RenameRelation{Relation: RelationName{Name: "q"}, To: RelationName{Name: "q2"}}}},
		{"alter table t drop constraint if exists k", []Statement{DropConstraint{Table: tbl, Name: "k"}}},
		{"do $$ begin execute format('alter table t rename column %I to b', 'a'); end $$", []Statement{DynamicSQL{}}},
		{"do $$ begin execute format('alter domain %I rename to d2', 'd'); end $$", []Statement{DynamicSQL{}}},
		{"do $$ begin execute format('alter index x rename to %I', 'y'); end $$", []Statement{DynamicSQL{}}},
		{"call ib_p()", []Statement{DML{}}},
		{"alter index x set tablespace pg_default", []Statement{AlterIndexOther{Index: RelationName{Name: "x"}}}},
		{"alter index x set (fastupdate = off)", []Statement{TableStatement{Kind: TableAlterIndexSet, Table: RelationName{Name: "x"}}}},
		{"lock table t in share mode", []Statement{TableStatement{Kind: TableLock, Table: tbl}}},
		{"set local lock_timeout = '1s'", []Statement{NoTable{}}},
		{"create extension if not exists btree_gin", []Statement{NoTable{}}},
		{"lock table a, s.b in share mode", []Statement{
			TableStatement{Kind: TableLock, Table: RelationName{Name: "a"}},
			TableStatement{Kind: TableLock, Table: RelationName{Schema: "s", Name: "b"}}}},
		{"grant select on a, b to public", []Statement{
			TableStatement{Kind: TableGrant, Table: RelationName{Name: "a"}}, TableStatement{Kind: TableGrant, Table: RelationName{Name: "b"}}}},
		{"analyze a, b (c)", []Statement{
			TableStatement{Kind: TableAnalyze, Table: RelationName{Name: "a"}}, TableStatement{Kind: TableAnalyze, Table: RelationName{Name: "b"}}}},
		{"truncate a, only b", []Statement{Truncate{Table: RelationName{Name: "a"}}, Truncate{Table: RelationName{Name: "b"}}}},
		{"drop table if exists a, public.b cascade", []Statement{NoTable{DropKind: DropTable, Dropped: []RelationName{{Name: "a"}, {Name: "b"}}}}},
		{"drop type d", []Statement{NoTable{DropKind: DropType, Dropped: []RelationName{{Name: "d"}}}}},
		{"drop function if exists ib_f(int), s.ib_g()", []Statement{NoTable{DropKind: DropFunction, Dropped: []RelationName{{Name: "ib_f"}, {Schema: "s", Name: "ib_g"}}}}},
		{"drop view v", []Statement{NoTable{DropKind: DropView, Dropped: []RelationName{{Name: "v"}}}}},
		{"drop rule r on t", []Statement{NoTable{DropKind: DropOther}}},
		{"create role ib_reader nologin", []Statement{NoTable{role: true}}},
		{"create user ib_login", []Statement{NoTable{role: true}}},
		{"create user mapping for current_user server s", []Statement{Unclassified{}}},
		{"alter default privileges in schema public grant select on tables to ib_reader", []Statement{NoTable{}}},
		{"alter default privileges revoke all on tables from ib_reader", []Statement{NoTable{}}},
		{"create policy p on public.t for all to ib_reader using (true) with check (true)", []Statement{TableStatement{Kind: TablePolicy, Table: tbl}}},
		{"grant select (c, d) on t to ib_reader", []Statement{TableStatement{Kind: TableGrant, Table: tbl}}},
		{"revoke all on all tables in schema public from ib_reader", []Statement{TableStatement{Kind: TableRevoke}}},
		{"grant usage on schema public to ib_reader", []Statement{TableStatement{Kind: TableGrant}}},
		{"grant ib_reader to ib_login with inherit true, set false", []Statement{NoTable{role: true}}},
		{"alter function ib_f(text) security definer", []Statement{AlterFunction{Function: RelationName{Name: "ib_f"}}}},
		{"alter function public.ib_f() set search_path = public, pg_temp", []Statement{AlterFunction{Function: RelationName{Name: "ib_f"}}}},
	}
	for _, row := range rows {
		t.Run(row.sql, func(t *testing.T) {
			t.Parallel()
			requireStatements(t, row.sql, readsAsLibpgQueryDoes(t, row.sql), row.want)
		})
	}
	t.Run("call ib_p() calls ib_p", func(t *testing.T) {
		t.Parallel()
		if names := calledNames(t, "call ib_p()"); !slices.Contains(names, "ib_p") {
			t.Fatalf("the calls = %q, want ib_p among them", names)
		}
	})
	bodies := []struct {
		name          string
		declare, body string
		want          []Statement
	}{
		{"return query's static query", "", "return query select 1;", []Statement{DML{}}},
		{"open … for's static query", "c refcursor;", "open c for select 1;", []Statement{DML{}}},
		{"a for loop's static query", "r record;", "for r in select 1 loop end loop;", []Statement{DML{}}},
		{"return next, fetch and close", "c refcursor; x int;", "return next 1; fetch c into x; close c;", nil},
		{"the PL/pgSQL statements of the no-statement row, and perform", "x int; n int;",
			"x := 1; x = nextval('s'); if x = 1 then null; elsif x = 2 then null; else null; end if; raise notice 'x %', x; get diagnostics n = row_count; perform 1; return;",
			[]Statement{DML{}}},
	}
	for _, row := range bodies {
		t.Run("in a function body: "+row.name, func(t *testing.T) {
			t.Parallel()
			sql := inFunction(row.declare, row.body)
			got := readsAsLibpgQueryDoes(t, sql)
			if _, ok := got[0].(CreateFunction); !ok {
				t.Fatalf("%q reads %#v first, want its CreateFunction", sql, got)
			}
			requireStatements(t, sql, got[1:], row.want)
		})
	}
	t.Run("a trigger body's assignment to new and its return new", func(t *testing.T) {
		t.Parallel()
		sql := "create function f() returns trigger language plpgsql as $f$ begin new.version = nextval('s'); return new; end $f$"
		got := readsAsLibpgQueryDoes(t, sql)
		requireStatements(t, sql, got[1:], nil)
	})
}

func TestReadStatementsReadsACreateFunctionAndTheNamesItsCallersCall(t *testing.T) {
	t.Parallel()
	t.Run("a create function", func(t *testing.T) {
		t.Parallel()
		sql := "create or replace function ib_f() returns void language plpgsql as $f$ begin create index ib_x on t (c); end $f$"
		got := readsAsLibpgQueryDoes(t, sql)
		want := CreateFunction{Name: RelationName{Name: "ib_f"}, Language: "plpgsql", Body: " begin create index ib_x on t (c); end "}
		if !reflect.DeepEqual(got[0], want) {
			t.Fatalf("%q reads %#v first, want %#v", sql, got[0], want)
		}
		sql = "create procedure ib_p() language sql as $p$ select 1 $p$"
		got = readsAsLibpgQueryDoes(t, sql)
		if f, ok := got[0].(CreateFunction); !ok || f.Name != (RelationName{Name: "ib_p"}) {
			t.Fatalf("%q reads %#v first, want the CreateFunction of ib_p", sql, got[0])
		}
	})
	for sql, name := range map[string]string{
		"do $$ begin perform public.ib_f(); end $$": "ib_f",
		"select ib_f()": "ib_f",
		"do $$ declare x int; begin x := ib_f(); end $$":             "ib_f",
		"do $$ begin if ib_f() then null; end if; end $$":            "ib_f",
		"do $$ begin execute format('select ib_f(%L)', 'x'); end $$": "ib_f",
		"call ib_p()": "ib_p",
		`select "and"(1), pg_catalog.coalesce(3)`: "and",
		"select s.or(2)": "or",
		"do $$ begin perform 1 where true and (1 in (1)); end $$":           "",
		"select case when (true) then 1 end, 2 = any (array[2])":            "",
		"do $$ begin execute format('select * from %I ()', 'ib_g'); end $$": "%I",
	} {
		t.Run("calls of "+sql, func(t *testing.T) {
			t.Parallel()
			names := calledNames(t, sql)
			for _, reserved := range []string{"and", "or", "in", "any", "when", "array", "case"} {
				if reserved != name && slices.Contains(names, reserved) {
					t.Errorf("the calls of %q = %q, holding the reserved word %s", sql, names, reserved)
				}
			}
			if name != "" && !slices.Contains(names, name) {
				t.Errorf("the calls of %q = %q, want %s among them", sql, names, name)
			}
		})
	}
	t.Run("a qualified call keeps its schema and a quoted reserved word is a call", func(t *testing.T) {
		t.Parallel()
		calls := callsOf(t, `select "and"(1), s.or(2)`)
		for _, want := range []RelationName{{Name: "and"}, {Schema: "s", Name: "or"}} {
			if !slices.Contains(calls, want) {
				t.Errorf("the calls = %#v, want %#v among them", calls, want)
			}
		}
	})
	for _, sql := range []string{
		"do $$ begin execute format('insert into %I (a) values (1)', 't'); end $$",
		"do $$ begin execute format('create table if not exists %I (a int)', 't'); end $$",
		"do $$ begin execute format('create index x on only %I (c)', 'p'); end $$",
		"do $$ begin execute format('insert into %I.%I (a) values (1)', 'public', 't'); end $$",
	} {
		t.Run("no placeholder call in "+sql, func(t *testing.T) {
			t.Parallel()
			for _, call := range calledNames(t, sql) {
				if strings.HasPrefix(call, "%") {
					t.Fatalf("the calls of %q hold a placeholder call", sql)
				}
			}
		})
	}
	t.Run("FollowCalls refuses a placeholder call", func(t *testing.T) {
		t.Parallel()
		calls := callsOf(t, "do $$ begin execute format('select * from %I ()', 'ib_g'); end $$")
		if _, err := FollowCalls(calls, func(RelationName) []CreateFunction { return nil }); err == nil {
			t.Fatal("FollowCalls of a placeholder call answered no error")
		}
	})
	for _, sql := range []string{
		"create or replace function ib_k(int) returns void language plpgsql as $$ begin perform 1; end $$",
		"drop function if exists ib_k(int)",
		"alter function ib_k(int) owner to current_user",
		"comment on function ib_k(int) is 'x'",
		"grant execute on function ib_k(int) to public",
	} {
		t.Run("no ib_k call in "+sql, func(t *testing.T) {
			t.Parallel()
			if names := calledNames(t, sql); slices.Contains(names, "ib_k") {
				t.Fatalf("the calls of %q = %q, holding the function it defines or names", sql, names)
			}
		})
	}
	t.Run("each call libpg_query finds in a migration of the set", func(t *testing.T) {
		t.Parallel()
		texts := dispatchMigrations(t)
		for _, name := range sortedNames(texts) {
			walk, err := libpgQueryRead(texts[name])
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			names := calledNames(t, texts[name])
			for _, call := range walk.calls {
				called := call.Name
				if call.Placeholder != "" {
					called = call.Placeholder
				}
				if !slices.Contains(names, called) {
					t.Errorf("%s: libpg_query finds a call of %s, which the reader's calls leave out", name, call)
				}
			}
		}
	})
}

// TestReadStatementsReservedWordsAreTheServersReservedKeywords holds the words the reader's calls leave
// out to the words PostgreSQL reserves, read from the test server.
func TestReadStatementsReservedWordsAreTheServersReservedKeywords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	rows, err := conn.Query(ctx, "select word from pg_get_keywords() where catcode = 'R' order by word")
	if err != nil {
		t.Fatal(err)
	}
	var server []string
	for rows.Next() {
		var word string
		if err := rows.Scan(&word); err != nil {
			t.Fatal(err)
		}
		server = append(server, word)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var reader []string
	for word := range reservedKeywords {
		reader = append(reader, word)
	}
	slices.Sort(reader)
	if !slices.Equal(reader, server) {
		t.Fatalf("the reader's reserved words %q, the server's %q", reader, server)
	}
}

func TestFollowCallsReadsEachDefinedBodyOnce(t *testing.T) {
	t.Parallel()
	definition := func(t *testing.T, sql string) CreateFunction {
		t.Helper()
		statements, err := ReadStatements(sql)
		if err != nil {
			t.Fatal(err)
		}
		f, ok := statements[0].(CreateFunction)
		if !ok {
			t.Fatalf("%q reads %#v first, want a CreateFunction", sql, statements)
		}
		return f
	}
	// defines is the define of a set of definitions, matched by name as FollowCalls says.
	defines := func(definitions ...CreateFunction) func(RelationName) []CreateFunction {
		return func(call RelationName) []CreateFunction {
			var found []CreateFunction
			for _, f := range definitions {
				if f.Name.Name == call.Name && (call.Schema == "" || f.Name.Schema == "" || f.Name.Schema == call.Schema) {
					found = append(found, f)
				}
			}
			return found
		}
	}
	t.Run("args", func(t *testing.T) {
		t.Parallel()
		f := definition(t, "create function ib_f(a int, b text default 'x') returns void language plpgsql as $$ begin null; end $$")
		if f.Args != "int4, text" {
			t.Fatalf("Args = %q, want int4, text", f.Args)
		}
	})
	t.Run("ReadFunctionBody", func(t *testing.T) {
		t.Parallel()
		plpgsql := CreateFunction{Name: RelationName{Name: "ib_f"}, Language: "plpgsql", Body: "begin create index x on t (c); end"}
		sql := CreateFunction{Name: RelationName{Name: "ib_g"}, Language: "sql", Body: "create index y on t (c)"}
		for f, index := range map[*CreateFunction]string{&plpgsql: "x", &sql: "y"} {
			statements, _, err := ReadFunctionBody(*f)
			if err != nil {
				t.Fatal(err)
			}
			want := []Statement{IndexBuildStatement{Table: RelationName{Name: "t"}, Index: RelationName{Name: index}}}
			requireStatements(t, f.Body, statements, want)
		}
		statements, _, err := ReadFunctionBody(CreateFunction{Name: RelationName{Name: "ib_p"}, Language: "plpython3u", Body: "pass"})
		if err != nil {
			t.Fatal(err)
		}
		requireStatements(t, "plpython3u", statements, []Statement{DynamicSQL{}})
	})
	t.Run("each overload, each statement with its function", func(t *testing.T) {
		t.Parallel()
		define := defines(
			definition(t, "create function ib_f(int) returns void language plpgsql as $$ begin create index x on t (c); end $$"),
			definition(t, "create function ib_f(text) returns void language sql as $$ create index y on t (c) $$"),
		)
		followed, err := FollowCalls([]RelationName{{Name: "ib_f"}}, define)
		if err != nil {
			t.Fatal(err)
		}
		want := []FollowedStatement{
			{Function: RelationName{Name: "ib_f"}, Statement: IndexBuildStatement{Table: RelationName{Name: "t"}, Index: RelationName{Name: "x"}, Definition: "(c)", Names: []string{"c"}}},
			{Function: RelationName{Name: "ib_f"}, Statement: IndexBuildStatement{Table: RelationName{Name: "t"}, Index: RelationName{Name: "y"}, Definition: "(c)", Names: []string{"c"}}},
		}
		if !reflect.DeepEqual(followed, want) {
			t.Fatalf("FollowCalls = %#v, want %#v", followed, want)
		}
	})
	t.Run("each overload of the types a quoted name looks like", func(t *testing.T) {
		t.Parallel()
		define := defines(
			definition(t, "create function ib_f(integer[]) returns void language plpgsql as $$ begin create index x on t (c); end $$"),
			definition(t, `create function ib_f("int4[]") returns void language sql as $$ create index y on t (c) $$`),
		)
		followed, err := FollowCalls([]RelationName{{Name: "ib_f"}}, define)
		if err != nil {
			t.Fatal(err)
		}
		want := []FollowedStatement{
			{Function: RelationName{Name: "ib_f"}, Statement: IndexBuildStatement{Table: RelationName{Name: "t"}, Index: RelationName{Name: "x"}, Definition: "(c)", Names: []string{"c"}}},
			{Function: RelationName{Name: "ib_f"}, Statement: IndexBuildStatement{Table: RelationName{Name: "t"}, Index: RelationName{Name: "y"}, Definition: "(c)", Names: []string{"c"}}},
		}
		if !reflect.DeepEqual(followed, want) {
			t.Fatalf("FollowCalls = %#v, want %#v", followed, want)
		}
	})
	t.Run("each definition of one Args that copies a column's type", func(t *testing.T) {
		t.Parallel()
		define := defines(
			definition(t, "create function ib_f(t.c%type) returns void language plpgsql as $$ begin create index x on t (c); end $$"),
			definition(t, "create function ib_f(t.c%type) returns void language sql as $$ create index y on t (c) $$"),
		)
		followed, err := FollowCalls([]RelationName{{Name: "ib_f"}}, define)
		if err != nil {
			t.Fatal(err)
		}
		want := []FollowedStatement{
			{Function: RelationName{Name: "ib_f"}, Statement: IndexBuildStatement{Table: RelationName{Name: "t"}, Index: RelationName{Name: "x"}, Definition: "(c)", Names: []string{"c"}}},
			{Function: RelationName{Name: "ib_f"}, Statement: IndexBuildStatement{Table: RelationName{Name: "t"}, Index: RelationName{Name: "y"}, Definition: "(c)", Names: []string{"c"}}},
		}
		if !reflect.DeepEqual(followed, want) {
			t.Fatalf("FollowCalls = %#v, want %#v", followed, want)
		}
	})
	t.Run("a qualified call of an unqualified definition", func(t *testing.T) {
		t.Parallel()
		calls := callsOf(t, "select public.ib_f()")
		followed, err := FollowCalls(calls, defines(definition(t, "create function ib_f() returns void language plpgsql as $$ begin create index x on t (c); end $$")))
		if err != nil {
			t.Fatal(err)
		}
		if len(followed) != 1 {
			t.Fatalf("FollowCalls of public.ib_f = %#v, want the build of ib_f's body", followed)
		}
	})
	t.Run("a cycle reads each body once", func(t *testing.T) {
		t.Parallel()
		define := defines(
			definition(t, "create function ib_a() returns void language plpgsql as $$ begin perform ib_b(); end $$"),
			definition(t, "create function ib_b() returns void language plpgsql as $$ begin perform ib_a(); end $$"),
		)
		followed, err := FollowCalls([]RelationName{{Name: "ib_a"}}, define)
		if err != nil {
			t.Fatal(err)
		}
		var functions []string
		for _, f := range followed {
			functions = append(functions, f.Function.Name)
		}
		if !slices.Equal(functions, []string{"ib_a", "ib_b"}) {
			t.Fatalf("FollowCalls read the bodies of %q, want ib_a and ib_b once each", functions)
		}
	})
	t.Run("a name define does not find", func(t *testing.T) {
		t.Parallel()
		followed, err := FollowCalls([]RelationName{{Name: "ib_nowhere"}}, defines())
		if err != nil || len(followed) != 0 {
			t.Fatalf("FollowCalls = %#v, %v, want nothing read", followed, err)
		}
	})
	t.Run("a placeholder call", func(t *testing.T) {
		t.Parallel()
		calls := callsOf(t, "do $$ begin execute format('select %I ()', 'ib_f'); end $$")
		if !slices.Contains(calls, RelationName{Placeholder: "%I"}) {
			t.Fatalf("the calls = %#v, want the placeholder call", calls)
		}
		if _, err := FollowCalls(calls, defines()); err == nil {
			t.Fatal("FollowCalls of a placeholder call answered no error")
		}
	})
}

// One FunctionBodies shared by the follow of every migration of Dispatch's set follows each as a
// FollowCalls of its own does, so the guard, which follows a whole run through one, judges what it
// judged reading each body afresh. Every function the set defines is defined for every follow, so
// the bodies that many migrations call are read again from the shared readings.
func TestFollowCallsThroughOneFunctionBodiesFollowsAsEachFollowAlone(t *testing.T) {
	t.Parallel()
	texts := dispatchMigrations(t)
	names := sortedNames(texts)
	set := make([]Migration, len(names))
	for i, name := range names {
		set[i] = Migration{Version: i + 1, Name: name, SQL: texts[name]}
	}
	define := DefinedBelow(set, len(set)+1)
	var bodies FunctionBodies
	followed := 0
	for _, m := range set {
		_, calls, err := ReadStatementsAndCalls(m.SQL)
		if err != nil {
			t.Fatalf("%s: %v", m.Name, err)
		}
		alone, aloneErr := FollowCalls(calls, define)
		through, throughErr := bodies.FollowCalls(calls, define)
		if !reflect.DeepEqual(through, alone) || fmt.Sprint(throughErr) != fmt.Sprint(aloneErr) {
			t.Errorf("%s: through one FunctionBodies %d statements, %v; alone %d, %v", m.Name, len(through), throughErr, len(alone), aloneErr)
		}
		followed += len(through)
	}
	if followed == 0 {
		t.Fatal("no migration of the set calls a function the set defines, so the test followed nothing")
	}
}

func TestDefinedBelowGivesTheLastDefinitionOfEachArgsBelowAVersion(t *testing.T) {
	t.Parallel()
	set := []Migration{
		{Version: 10, Name: "0010_a.up.sql", SQL: `
			create function ib_f(int) returns int language sql as $$ select 10 $$;
			create schema ib_s;
			create function ib_s.ib_g() returns int language sql as $$ select 10 $$;`},
		{Version: 20, Name: "0020_b.up.sql", SQL: `
			create or replace function ib_f(integer) returns int language sql as $$ select 20 $$;
			create function ib_f(text) returns int language sql as $$ select 21 $$;`},
		{Version: 30, Name: "0030_c.up.sql", SQL: `
			create or replace function ib_f(int) returns int language sql as $$ select 30 $$;`},
	}
	define := DefinedBelow(set, 30)
	var bodies []string
	for _, f := range define(RelationName{Name: "ib_f"}) {
		bodies = append(bodies, f.Args+":"+strings.TrimSpace(f.Body))
	}
	slices.Sort(bodies)
	if want := []string{"int4:select 20", "text:select 21"}; !slices.Equal(bodies, want) {
		t.Fatalf("DefinedBelow(set, 30) gives %q for ib_f, want %q", bodies, want)
	}
	if g := define(RelationName{Name: "ib_g"}); len(g) != 1 || g[0].Name != (RelationName{Schema: "ib_s", Name: "ib_g"}) {
		t.Fatalf("DefinedBelow(set, 30) gives %#v for ib_g, want ib_s.ib_g", g)
	}
	if none := define(RelationName{Name: "ib_nowhere"}); len(none) != 0 {
		t.Fatalf("DefinedBelow(set, 30) gives %#v for a name no migration defines", none)
	}
}

// A quoted name can look like other type syntax: its decoded parts, joined, read as another type's.
// DefinedBelow keeps the overload of each such type beside the other's, and FollowCalls reads both
// bodies, while a definition under another spelling of the same type replaces the one before it.
func TestDefinedBelowKeepsTheOverloadOfEachTypeAQuotedNameLooksLike(t *testing.T) {
	t.Parallel()
	both := []string{"select 10", "select 20"}
	for _, row := range []struct {
		first, second string
		bodies        []string
	}{
		{"integer[]", `"int4[]"`, both},
		{"s.b", `"s.b"`, both},
		{`"x"".y"`, `"x""".y`, both},
		{"t.c%type", `"t.c%type"`, both},
		{"int, text", `"int4, text"`, both},
		{"integer[]", "int array", []string{"select 20"}},
		{`"int4[]"`, `public."int4[]"`, []string{"select 20"}},
	} {
		t.Run(row.first+" then "+row.second, func(t *testing.T) {
			t.Parallel()
			set := []Migration{
				{Version: 10, Name: "0010_a.up.sql", SQL: "create or replace function ib_f(" + row.first + ") returns int language sql as $$ select 10 $$"},
				{Version: 20, Name: "0020_b.up.sql", SQL: "create or replace function ib_f(" + row.second + ") returns int language sql as $$ select 20 $$"},
			}
			define := DefinedBelow(set, 30)
			var bodies []string
			for _, f := range define(RelationName{Name: "ib_f"}) {
				bodies = append(bodies, strings.TrimSpace(f.Body))
			}
			if !slices.Equal(bodies, row.bodies) {
				t.Fatalf("DefinedBelow gives the bodies %q for ib_f, want %q", bodies, row.bodies)
			}
			followed, err := FollowCalls([]RelationName{{Name: "ib_f"}}, define)
			if err != nil || len(followed) != len(row.bodies) {
				t.Fatalf("FollowCalls reads %d statements (%v), want one of each body of %q", len(followed), err, row.bodies)
			}
		})
	}
}

// public.int4, the row type of a table of public named int4, is a type apart from integer, which an
// unqualified int4 reaches first; and a parameter that copies a column's type (%type) names the
// type the column has when its definition runs, so two definitions of one such Args, around a
// change of that type, define two overloads. DefinedBelow keeps each such overload beside the
// other's, and FollowCalls reads both bodies, while a definition under another spelling of the same
// type replaces the one before it.
func TestDefinedBelowKeepsTheOverloadOfAPublicTypeUnderAPgCatalogNameAndOfEachTypeCopy(t *testing.T) {
	t.Parallel()
	both := []string{"select 10", "select 20"}
	for _, row := range []struct {
		first, second string
		bodies        []string
	}{
		{"integer", "public.int4", both},
		{"public.int4", "int4", both},
		{"ib_k.n%type", "ib_k.n%type", both},
		{"integer", "public.ib_rowt", both},
		{"ib_k.n%type", "ib_k.m%type", both},
		{"public.int4", `"public"."int4"`, []string{"select 20"}},
		{"public.ib_rowt", "ib_rowt", []string{"select 20"}},
		{"pg_catalog.int4", "integer", []string{"select 20"}},
	} {
		t.Run(row.first+" then "+row.second, func(t *testing.T) {
			t.Parallel()
			set := []Migration{
				{Version: 10, Name: "0010_a.up.sql", SQL: "create or replace function ib_f(" + row.first + ") returns int language sql as $$ select 10 $$"},
				{Version: 20, Name: "0020_b.up.sql", SQL: "create or replace function ib_f(" + row.second + ") returns int language sql as $$ select 20 $$"},
			}
			define := DefinedBelow(set, 30)
			var bodies []string
			for _, f := range define(RelationName{Name: "ib_f"}) {
				bodies = append(bodies, strings.TrimSpace(f.Body))
			}
			if !slices.Equal(bodies, row.bodies) {
				t.Fatalf("DefinedBelow gives the bodies %q for ib_f, want %q", bodies, row.bodies)
			}
			followed, err := FollowCalls([]RelationName{{Name: "ib_f"}}, define)
			if err != nil || len(followed) != len(row.bodies) {
				t.Fatalf("FollowCalls reads %d statements (%v), want one of each body of %q", len(followed), err, row.bodies)
			}
		})
	}
}

func TestReadStatementsKeepsABeginAtomicBodyWhole(t *testing.T) {
	t.Parallel()
	captured, err := os.ReadFile("testdata/functiondef_begin_atomic.sql")
	if err != nil {
		t.Fatal(err)
	}
	for name, sql := range map[string]string{
		"as written":                         "create function ib_a() returns int language sql begin atomic select 1; select ib_g(); end",
		"as pg_get_functiondef writes it":    string(captured),
		"with a case in its first statement": "create function ib_a() returns int language sql begin atomic select case when true then 1 else 2 end; select ib_g(); end",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			statements := readsAsLibpgQueryDoes(t, sql)
			if len(statements) != 3 || !reflect.DeepEqual(statements[1:], []Statement{DML{}, DML{}}) {
				t.Fatalf("%q reads %#v, want its CreateFunction, then its body's two selects", sql, statements)
			}
			f, ok := statements[0].(CreateFunction)
			if !ok || f.Language != "sql" || strings.Count(f.Body, ";") != 2 || !strings.Contains(strings.ToLower(f.Body), "ib_g()") {
				t.Fatalf("%q reads %#v, want a CreateFunction whose Body holds both statements", sql, statements[0])
			}
			if names := calledNames(t, sql); !slices.Contains(names, "ib_g") {
				t.Fatalf("the calls of %q = %q, want ib_g among them", sql, names)
			}
		})
	}
}

func TestReadStatementsReadsEachMarkedMigrationAsTheRunnerDoes(t *testing.T) {
	t.Parallel()
	texts := dispatchMigrations(t)
	read := 0
	for _, name := range sortedNames(texts) {
		text := texts[name]
		if !nonTransactionalHeader(text) {
			continue
		}
		read++
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, err := scanConcurrentIndex(text)
			if err != nil {
				t.Fatal(err)
			}
			statements, err := ReadStatements(text)
			if err != nil {
				t.Fatal(err)
			}
			if len(statements) != 1 {
				t.Fatalf("ReadStatements reads %#v, want one statement", statements)
			}
			if runner.Drop {
				if _, ok := statements[0].(IndexDropStatement); !ok {
					t.Fatalf("ReadStatements reads %#v, the runner's scanner a drop", statements[0])
				}
				return
			}
			schema := runner.Build.Relation.Schemaname
			if schema == "public" {
				schema = ""
			}
			want := IndexBuildStatement{
				Table:      RelationName{Schema: schema, Name: runner.Build.Relation.Relname},
				Index:      RelationName{Name: runner.Build.Idxname},
				Unique:     runner.Build.Unique,
				Concurrent: true,
			}
			got, ok := statements[0].(IndexBuildStatement)
			// The runner's scanner keeps no only, which the runner does not read, nor the text after
			// the table.
			got.Only, got.Definition, got.Names = false, "", nil
			if !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("ReadStatements reads %#v, the runner's scanner %#v", statements[0], want)
			}
		})
	}
	if read == 0 {
		t.Fatal("no migration of Dispatch's set is marked")
	}
}

func TestStatementKindsNamesEveryStatementType(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "statements.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "isStatement" || fn.Recv == nil {
			continue
		}
		if ident, ok := fn.Recv.List[0].Type.(*ast.Ident); ok {
			declared = append(declared, ident.Name)
		}
	}
	var kinds []string
	for _, st := range StatementKinds() {
		kinds = append(kinds, reflect.TypeOf(st).Name())
	}
	slices.Sort(declared)
	slices.Sort(kinds)
	if len(declared) == 0 || !slices.Equal(declared, kinds) {
		t.Fatalf("StatementKinds() holds %q, statements.go declares isStatement on %q", kinds, declared)
	}
}

// A name written U&"…", with or without its uescape, reads as the name PostgreSQL's parser decodes,
// wherever the reader takes a name, as libpg_query's reading has it: its escapes decoded, a doubled
// escape character and a doubled quote one, a surrogate pair joined, no case folded, cut to 63
// bytes. A U&"…" name the parser refuses is the reader's error, as libpg_query's, which ReadPieces
// gives to its own piece alone, and so is one whose escape character the reader does not decode.
func TestReadStatementsDecodesAUnicodeEscapeNameAsPostgreSQLDoes(t *testing.T) {
	t.Parallel()
	tbl := RelationName{Name: "t"}
	name := func(n string) RelationName { return RelationName{Name: n} }
	renamed := func(n string) []Statement { return []Statement{RenameRelation{Relation: tbl, To: name(n)}} }
	for _, row := range []struct {
		sql  string
		want []Statement
	}{
		{`alter domain U&"d_any" add constraint d_any_pos check (value > 0)`, []Statement{AlterDomain{Domain: name("d_any")}}},
		{`alter domain public.U&"d_any" add constraint d_any_pos check (value > 0)`, []Statement{AlterDomain{Domain: name("d_any")}}},
		{`drop index U&"p1_k"`, []Statement{IndexDropStatement{Indexes: []RelationName{name("p1_k")}}}},
		{`drop table U&"p"`, []Statement{NoTable{DropKind: DropTable, Dropped: []RelationName{name("p")}}}},
		{`alter table things rename to U&"p"`, []Statement{RenameRelation{Relation: name("things"), To: name("p")}}},
		{`create index x on U&"\0074" (c)`, []Statement{IndexBuildStatement{Table: tbl, Index: name("x")}}},
		{`create index x on U&"!0074" UESCAPE '!' (c)`, []Statement{IndexBuildStatement{Table: tbl, Index: name("x")}}},
		{`create index x on U&"\+000074" (c)`, []Statement{IndexBuildStatement{Table: tbl, Index: name("x")}}},
		{`alter table U&"T" add column c int`, []Statement{AddColumn{Table: name("T"), Column: AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true}}}},
		{`alter table t rename to U&"a\\b""c"`, renamed(`a\b"c`)},
		{`alter table t rename to U&"\D83D\DE00"`, renamed("\U0001F600")},
		{`alter table t rename to U&"` + strings.Repeat(`\0061`, 70) + `"`, renamed(strings.Repeat("a", 63))},
		{`alter table t rename to U&"d!!e" uescape '!'`, renamed("d!e")},
		{"do $$ begin alter domain U&\"d_any\" add constraint d_any_pos check (value > 0); end $$", []Statement{AlterDomain{Domain: name("d_any")}}},
		{`select U&"set_config"('search_path', 'x', true)`, []Statement{DML{}, NoTable{Head: "set_config"}}},
	} {
		t.Run(row.sql, func(t *testing.T) {
			t.Parallel()
			requireStatements(t, row.sql, readsAsLibpgQueryDoes(t, row.sql), row.want)
		})
	}
	t.Run("a dollar-quoted escape character after a comment, which libpg_query's parser refuses and PostgreSQL 18 reads", func(t *testing.T) {
		t.Parallel()
		const sql = `alter table t rename to U&"d\0065" /* c */ uescape $$!$$`
		got, err := ReadStatements(sql)
		if err != nil {
			t.Fatal(err)
		}
		requireStatements(t, sql, got, renamed(`d\0065`))
	})
	for _, sql := range []string{
		`create index x on U&"\00zz" (c)`,
		`create index x on U&"\0000" (c)`,
		`create index x on U&"\+110000" (c)`,
		`create index x on U&"\DE00" (c)`,
		`create index x on U&"\D83Dx" (c)`,
		`create index x on U&"\D83D" (c)`,
		`create index x on U&"a" uescape '+' (c)`,
		`create index x on U&"a" uescape 'b' (c)`,
		`create index x on U&"a" uescape '!!' (c)`,
		`create index x on U&"a" uescape ' ' (c)`,
		`create index x on U&"a" uescape U&'!' (c)`,
		`create index x on U&"a" uescape`,
	} {
		t.Run("refused: "+sql, func(t *testing.T) {
			t.Parallel()
			if _, err := libpgQueryRead(sql); err == nil {
				t.Errorf("libpg_query reads %q", sql)
			}
			if statements, err := ReadStatements(sql); err == nil {
				t.Errorf("ReadStatements(%q) = %#v, want the parser's refusal", sql, statements)
			}
			reading, err := ReadPieces("select 1;\n" + sql)
			if err != nil || len(reading.Pieces) != 2 || reading.Pieces[0].Err != nil || reading.Pieces[1].Err == nil {
				t.Errorf("ReadPieces of %q after a select = %+v, %v; want the refusal in its own piece", sql, reading.Pieces, err)
			}
		})
	}
	t.Run("an escape character the reader does not decode", func(t *testing.T) {
		t.Parallel()
		const sql = `create index x on U&"a" uescape E'\\' (c)`
		if _, err := ReadStatements(sql); err == nil {
			t.Errorf("ReadStatements(%q) read it", sql)
		}
	})
}

// PostgreSQL 18 computes a virtual generated column when it reads a row, so it builds no index
// and rewrites nothing, and generated always as (…) with neither word is one: the reader reads it
// whole and apart from a stored one. libpg_query's grammar is PostgreSQL 17's, which takes only
// stored, so these rows hold the reader alone.
func TestReadStatementsReadsAVirtualGeneratedColumnApartFromAStoredOne(t *testing.T) {
	t.Parallel()
	virtual := AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true}
	for _, row := range []struct {
		sql  string
		want AddedColumn
	}{
		{"alter table t add column c int generated always as (a + 1) stored", AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, StoredGenerated: true}},
		{"alter table t add column c int generated always as (a + 1) virtual", virtual},
		{"alter table t add column c int generated always as (a + 1)", virtual},
		{"alter table t add column c int generated always as (a + 1) not null", virtual},
		{"alter table t add column c int generated always as identity", AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, Identity: true}},
	} {
		t.Run(row.sql, func(t *testing.T) {
			t.Parallel()
			statements, err := ReadStatements(row.sql)
			if err != nil || len(statements) != 1 {
				t.Fatalf("ReadStatements(%q) = %#v, %v; want one statement", row.sql, statements, err)
			}
			added, ok := statements[0].(AddColumn)
			if !ok || !reflect.DeepEqual(added.Column, row.want) || ReadInPart(added) != "" {
				t.Fatalf("%q reads %#v; want the column %#v, read whole", row.sql, statements[0], row.want)
			}
		})
	}
}

// IsSerialType names each serial type as AddedColumn.Type reads it, whatever its spelling, and no
// other type.
func TestIsSerialTypeNamesEachSerialTypeAsAddedColumnReadsIt(t *testing.T) {
	t.Parallel()
	for typ, serial := range map[string]bool{
		"serial": true, "SERIAL": true, "bigserial": true, "smallserial": true, "serial2": true, "serial4": true,
		"serial8": true, "pg_catalog.serial8": true, `"serial"`: true,
		"int": false, "int4": false, "bigint": false, "serial[]": false, "d_serial": false, "text": false,
	} {
		sql := "alter table t add column c " + typ
		statements, err := ReadStatements(sql)
		if err != nil || len(statements) != 1 {
			t.Fatalf("ReadStatements(%q) = %#v, %v; want one statement", sql, statements, err)
		}
		if column := statements[0].(AddColumn).Column; (column.TypeArrayDimensions == 0 && IsSerialType(column.Type)) != serial {
			t.Errorf("%q reads the type %q with %d dimensions; want serial %t", sql, column.Type, column.TypeArrayDimensions, serial)
		}
	}
}

// IndexBuildStatement's Definition is the build's text after its table as written, and its Names
// each name part of that text as the reader reads a name's part, keywords included.
func TestReadStatementsKeepsAnIndexBuildsDefinitionAndItsNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql, definition string
		names           []string
	}{
		{"create index x on t using gin (lower(c) jsonb_path_ops) include (d) where e > 0",
			"using gin (lower(c) jsonb_path_ops) include (d) where e > 0",
			[]string{"using", "gin", "lower", "c", "jsonb_path_ops", "include", "d", "where", "e"}},
		{`create unique index concurrently if not exists "X" on only s.t ("C", U&"\0064") with (fillfactor = 90) tablespace pg_default`,
			`("C", U&"\0064") with (fillfactor = 90) tablespace pg_default`,
			[]string{"C", "d", "with", "fillfactor", "tablespace", "pg_default"}},
		{"create index x on t (c) -- a comment\n", "(c)", []string{"c"}},
		{"create index x on t", "", nil},
	} {
		t.Run(row.sql, func(t *testing.T) {
			t.Parallel()
			statements, err := ReadStatements(row.sql)
			if err != nil || len(statements) != 1 {
				t.Fatalf("ReadStatements(%q) = %#v, %v; want one statement", row.sql, statements, err)
			}
			build, ok := statements[0].(IndexBuildStatement)
			if !ok || build.Definition != row.definition || !slices.Equal(build.Names, row.names) {
				t.Fatalf("%q reads %#v; want the definition %q and the names %q", row.sql, statements[0], row.definition, row.names)
			}
		})
	}
}

// A literal continued across a newline joins its parts past exactly the space and comments
// PostgreSQL's lexer takes between them, so a quote inside a comment there ends nothing, in a do
// body, a function's body and an execute's format template alike. libpg_query's lexer refuses such
// a comment, so the test server reads each literal: PostgreSQL 18 joins the parts.
func TestReadStatementsJoinsAContinuedLiteralAsPostgreSQLDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	tbl := RelationName{Name: "t"}
	unique := AddColumn{Table: tbl, Column: AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, Unique: true}}
	for _, comment := range []string{"-- it's\n", "-- 'quoted'\n"} {
		for _, row := range []struct {
			literal, value string
			sql            func(literal string) string
			want           []Statement
		}{
			{"'begin perform 1;'\n" + comment + "' alter table t add column c int unique; end'", "begin perform 1; alter table t add column c int unique; end",
				func(l string) string { return "do " + l }, []Statement{DML{}, unique}},
			{"'begin perform 1;'\n" + comment + "' create index x on t (c); end'", "begin perform 1; create index x on t (c); end",
				func(l string) string { return "create function f() returns void language plpgsql as " + l }, []Statement{
					CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: "begin perform 1; create index x on t (c); end"},
					DML{}, IndexBuildStatement{Table: tbl, Index: RelationName{Name: "x"}}}},
			{"'insert into t'\n" + comment + "' values (1)'", "insert into t values (1)",
				func(l string) string { return "do $$ begin execute format(" + l + "); end $$" }, []Statement{DML{Writes: []RelationName{tbl}}}},
		} {
			sql := row.sql(row.literal)
			t.Run(sql, func(t *testing.T) {
				var value string
				if err := conn.QueryRow(ctx, "select "+row.literal).Scan(&value); err != nil || value != row.value {
					t.Fatalf("the server reads %q as %q, %v; the row says %q", row.literal, value, err, row.value)
				}
				got, err := ReadStatements(sql)
				if err != nil {
					t.Fatal(err)
				}
				requireStatements(t, sql, got, row.want)
			})
		}
	}
}

// An insert's on conflict that PostgreSQL runs reads into DML.Conflicts wherever it stands: after a
// recursive with item's search clause, one whose by list or sequence column is named set among
// them, or cycle clause, in a select … into's or a create table … as's
// data-modifying with, whose DML comes before the CreateTable, and in a SQL-standard begin atomic
// body, as libpg_query reads them.
func TestReadStatementsReadsEachOnConflictPostgreSQLRuns(t *testing.T) {
	t.Parallel()
	name := func(n string) RelationName { return RelationName{Name: n} }
	onT := DML{Writes: []RelationName{name("t")}, Conflicts: []Conflict{{Table: name("t"), Target: "(k)"}}}
	for _, row := range []struct {
		sql  string
		want []Statement
	}{
		{"with recursive r(n) as (select 1 union all select n + 1 from r where n < 3) search depth first by n set ord insert into t select n from r on conflict (k) do nothing", []Statement{onT}},
		{"with recursive r(set) as (select 1 union all select set + 1 from r where set < 2) search depth first by set set ord insert into t select set from r on conflict (k) do nothing", []Statement{onT}},
		{"with recursive r(set, n) as (select 1, 1 union all select set + 1, n + 1 from r where set < 2) search breadth first by set, n set ord insert into t select set from r on conflict (k) do nothing", []Statement{onT}},
		{`with recursive r(n) as (select 1 union all select n + 1 from r where n < 3) search depth first by n set "set" insert into t select n from r on conflict (k) do nothing`, []Statement{onT}},
		{"with recursive r(n) as (select 1 union all select n + 1 from r where n < 3) cycle n set looped using path insert into t select n from r on conflict (k) do nothing", []Statement{onT}},
		{"with d as (insert into t values (1) on conflict (k) do nothing returning k) select k into t2 from d", []Statement{onT, CreateTable{Table: name("t2")}}},
		{"create table t2 as with d as (insert into t values (1) on conflict (k) do nothing returning k) select k from d", []Statement{onT, CreateTable{Table: name("t2")}}},
		{"create function f() returns void language sql begin atomic insert into t values (1) on conflict (k) do nothing; end", []Statement{
			CreateFunction{Name: name("f"), Language: "sql", Body: "insert into t values (1) on conflict (k) do nothing;"}, onT}},
		{"create procedure p() language sql begin atomic insert into t values (1) on conflict (k) do nothing; end", []Statement{
			CreateFunction{Name: name("p"), Language: "sql", Body: "insert into t values (1) on conflict (k) do nothing;"}, onT}},
	} {
		t.Run(row.sql, func(t *testing.T) {
			t.Parallel()
			requireStatements(t, row.sql, readsAsLibpgQueryDoes(t, row.sql), row.want)
		})
	}
}

// A search clause whose tokens do not fit search breadth | depth first by <columns> set <column> is
// refused at any size, as an Unclassified: no write or conflict after it is read. PostgreSQL
// refuses each of these texts, so libpg_query has no reading to compare.
func TestReadStatementsRefusesAnUnplacedSearchClause(t *testing.T) {
	t.Parallel()
	for _, search := range []string{
		"search first by n set ord",
		"search sideways first by n set ord",
		"search depth by n set ord",
		"search depth first n set ord",
		"search depth first by set ord",
		"search depth first by n, set ord",
		"search depth first by n set",
		"search depth first by n.x set ord",
		"search depth first by n set ord.x insert into t values (1) on conflict (k) do nothing",
		"search depth first by n set ord extra insert into t values (1) on conflict (k) do nothing",
	} {
		t.Run(search, func(t *testing.T) {
			t.Parallel()
			sql := "with recursive r(n) as (select 1) " + search
			statements, err := ReadStatements(sql)
			if err != nil {
				t.Fatalf("ReadStatements(%q): %v", sql, err)
			}
			if len(statements) != 1 {
				t.Fatalf("read %#v, want one refused statement", statements)
			}
			if _, ok := statements[0].(Unclassified); !ok {
				t.Fatalf("read %#v, want an unclassified statement for the unplaced SEARCH tokens", statements[0])
			}
		})
	}
}
