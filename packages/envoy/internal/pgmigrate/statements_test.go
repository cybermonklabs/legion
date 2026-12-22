package pgmigrate

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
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
	if err := sameReadings(got, walk.statements, walk.sqlBodies); err != nil {
		t.Fatalf("%q: %v", shortSQL(sql), err)
	}
	return got
}

// requireStatements requires got to be want, the reader's words (comparableReading) left out.
func requireStatements(t *testing.T, sql string, got, want []Statement) {
	t.Helper()
	if err := sameReadings(got, want, nil); err != nil {
		t.Fatalf("%q: against the row's statements: %v", shortSQL(sql), err)
	}
}

// calledNames is the last name of each of CalledNames(sql), or its placeholder.
func calledNames(t *testing.T, sql string) []string {
	t.Helper()
	calls, err := CalledNames(sql)
	if err != nil {
		t.Fatalf("CalledNames(%q): %v", sql, err)
	}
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
	safe := func(column, constraint string) TableStatement {
		return TableStatement{Kind: TableSafeAlter, Table: tbl, Column: column, Constraint: constraint}
	}
	added := func(column AddedColumn) AddColumn { return AddColumn{Table: tbl, Column: column} }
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
		{"alter table t add constraint u unique using index x", []Statement{safe("", "u")}},
		{"alter table t add column c int unique", []Statement{added(AddedColumn{Name: "c", Type: "int4", Catalog: true, Unique: true})}},
		{"alter table t add column if not exists c int primary key", []Statement{added(AddedColumn{Name: "c", Type: "int4", Catalog: true, PrimaryKey: true})}},
		{"alter table t add column c int references u", []Statement{added(AddedColumn{Name: "c", Type: "int4", Catalog: true})}},
		{"reindex table t", []Statement{ReindexTable{Table: tbl}}},
		{"reindex (verbose) index x", []Statement{ReindexIndex{Index: RelationName{Name: "x"}}}},
		{"alter function ib_f() rename to ib_g", []Statement{RenameFunction{Function: RelationName{Name: "ib_f"}, To: RelationName{Name: "ib_g"}}}},
		{"alter procedure ib_p() set schema s", []Statement{RenameFunction{Function: RelationName{Name: "ib_p"}, To: RelationName{Schema: "s", Name: "ib_p"}}}},
		{"alter routine ib_f(int) rename to ib_h", []Statement{RenameFunction{Function: RelationName{Name: "ib_f"}, To: RelationName{Name: "ib_h"}}}},
		{"alter schema ib rename to ib2", []Statement{RenameSchema{Schema: "ib", To: "ib2"}}},
		{"alter domain d_positive add constraint c check (value > 1)", []Statement{AlterDomain{Domain: RelationName{Name: "d_positive"}}}},
		{"reindex table concurrently t", []Statement{ReindexTable{Table: tbl}}},
		{"reindex (concurrently false) table t", []Statement{ReindexTable{Table: tbl}}},
		{"reindex (verbose, concurrently off) index x", []Statement{ReindexIndex{Index: RelationName{Name: "x"}}}},
		{"reindex schema s", []Statement{Unclassified{}}},
		{"cluster", []Statement{Unclassified{}}},
		{"vacuum full t", []Statement{Unclassified{}}},
		{"alter table t add constraint t_u unique (c) using index tablespace pg_default", []Statement{AddIndexConstraint{Table: tbl, Kind: ConstraintUnique, Name: "t_u"}}},
		{"alter table t add primary key (c) using index tablespace pg_default", []Statement{AddIndexConstraint{Table: tbl, Kind: ConstraintPrimaryKey}}},
		{"alter table t add column u int unique using index tablespace pg_default", []Statement{added(AddedColumn{Name: "u", Type: "int4", Catalog: true, Unique: true})}},
		{"cluster t using x", []Statement{ClusterTable{Table: tbl}}},
		{"cluster verbose t using x", []Statement{ClusterTable{Table: tbl}}},
		{"cluster (verbose) t using x", []Statement{ClusterTable{Table: tbl}}},
		{"cluster x on t", []Statement{ClusterTable{Table: tbl}}},
		{"alter table t alter column c type bigint", []Statement{AlterColumnType{Table: tbl, Column: "c", Type: "int8"}}},
		{`alter table t alter c set data type text collate "C"`, []Statement{AlterColumnType{Table: tbl, Column: "c", Type: "text", Collate: "C"}}},
		{"alter table t alter column v type varchar(20)", []Statement{AlterColumnType{Table: tbl, Column: "v", Type: "varchar(20)"}}},
		{"alter table t alter column c type bigint using c::bigint", []Statement{AlterColumnType{Table: tbl, Column: "c", Type: "int8", Using: true}}},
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
		{"alter table t add column c pg_catalog.text", []Statement{added(AddedColumn{Name: "c", Type: "text", Catalog: true})}},
		{"alter table t add column c public.text", []Statement{added(AddedColumn{Name: "c", Type: "text"})}},
		{"alter table t add column c timestamp with time zone", []Statement{added(AddedColumn{Name: "c", Type: "timestamptz", Catalog: true})}},
		{"alter table t add column c character varying(20)[]", []Statement{added(AddedColumn{Name: "c", Type: "varchar[]", Catalog: true})}},
		{"alter table t add column c int generated always as (a + 1) stored", []Statement{added(AddedColumn{Name: "c", Type: "int4", Catalog: true, StoredGenerated: true})}},
		{"alter table t add column c int generated by default as identity", []Statement{added(AddedColumn{Name: "c", Type: "int4", Catalog: true, Identity: true})}},
		{"alter table t add column c uuid default gen_random_uuid()", []Statement{added(AddedColumn{Name: "c", Type: "uuid", DefaultCalls: []string{"gen_random_uuid"}})}},
		{"alter table t add column c timestamptz default now()", []Statement{added(AddedColumn{Name: "c", Type: "timestamptz", DefaultCalls: []string{"now"}})}},
		{"alter table t add column c int default 0", []Statement{added(AddedColumn{Name: "c", Type: "int4", Catalog: true})}},
		{"alter table t add check (c > 0)", []Statement{safe("", "")}},
		{"create trigger g before insert on t for each row execute function f()", []Statement{TableStatement{Kind: TableCreateTrigger, Table: tbl}}},
		{"create trigger g before insert on t for each row execute procedure f()", []Statement{TableStatement{Kind: TableCreateTrigger, Table: tbl}}},
		{"alter table t enable always trigger g", []Statement{safe("", "")}},
		{"alter table t alter column c add generated by default as identity", []Statement{safe("c", "")}},
		{"alter table t set (fillfactor = 90)", []Statement{safe("", "")}},
		{"alter table t rename to u", []Statement{RenameRelation{Relation: tbl, To: RelationName{Name: "u"}}}},
		{"alter table t rename column c to d", []Statement{RenameColumn{Table: tbl, From: "c", To: "d"}}},
		{"alter table t drop constraint k", []Statement{DropConstraint{Table: tbl, Name: "k"}}},
		{"alter table p attach partition c for values in (1)", []Statement{AttachPartition{Table: RelationName{Name: "p"}, Partition: RelationName{Name: "c"}}}},
		{"alter table p detach partition c", []Statement{TableStatement{Kind: TableSafeAlter, Table: RelationName{Name: "p"}, Detached: RelationName{Name: "c"}}}},
		{"alter table p detach partition s.c finalize", []Statement{TableStatement{Kind: TableSafeAlter, Table: RelationName{Name: "p"}, Detached: RelationName{Schema: "s", Name: "c"}}}},
		{"alter table t rename constraint k to k2", []Statement{TableStatement{Kind: TableRename, Table: tbl, Constraint: "k", RenamedTo: "k2"}}},
		{"alter table t no inherit u", []Statement{UnclassifiedAlter{Table: tbl}}},
		{"alter table t inherit u", []Statement{UnclassifiedAlter{Table: tbl, Inherits: RelationName{Name: "u"}}}},
		{"alter table t inherit s.u", []Statement{UnclassifiedAlter{Table: tbl, Inherits: RelationName{Schema: "s", Name: "u"}}}},
		{"alter table t drop column if exists c", []Statement{TableStatement{Kind: TableSafeAlter, Table: tbl, Column: "c", DropsColumn: true}}},
		{"alter table t set tablespace pg_default", []Statement{UnclassifiedAlter{Table: tbl}}},
		{"alter table t add column a int, alter column b type text", []Statement{added(AddedColumn{Name: "a", Type: "int4", Catalog: true}), AlterColumnType{Table: tbl, Column: "b", Type: "text"}}},
		{"select 'create index x on t (c)' -- alter table t set logged\n", []Statement{DML{}}},
		{"/* reindex table t; cluster t using x */ select $$ alter table t set logged $$", []Statement{DML{}}},
	}
	for _, row := range rows {
		t.Run(row.sql, func(t *testing.T) {
			t.Parallel()
			requireStatements(t, row.sql, readsAsLibpgQueryDoes(t, row.sql), row.want)
		})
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
	checked := []Statement{TableStatement{Kind: TableSafeAlter, Table: tbl, Constraint: "k"}}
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
		{sql: inDo("declare a text; b int; begin for a, b in execute 'select ib_f(), 1' loop end loop; end"), want: []Statement{DML{}}},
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
		{sql: inDo("begin execute format('alter role %I in database %I set statement_timeout = %L', 'r', 'd', '30s'); end"), want: []Statement{NoTable{}}},
		{sql: inDo("begin if true then alter table t alter column c type bigint; end if; end"), want: []Statement{AlterColumnType{Table: tbl, Column: "c", Type: "int8"}}},
		{sql: inDo("begin reindex table t; end"), want: []Statement{ReindexTable{Table: tbl}}},
		{sql: "create function f() returns void language plpgsql as $f$ begin create index x on t (c); end $f$", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: " begin create index x on t (c); end "}, build}},
		{sql: "create function f() returns void language plpgsql as 'begin create index x on t (c); end'", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: "begin create index x on t (c); end"}, build}},
		{sql: "create function f() returns void language sql as $f$create index x on t (c)$f$", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "sql", Body: "create index x on t (c)"}, build}},
		{sql: "create function f() returns int language sql begin atomic select 1; end", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "sql", Body: "select 1;"}}},
		{sql: inDo("begin execute 'create index x on t (c)'; end"), want: []Statement{build}},
		{sql: "create function f() returns void language plpgsql as $f$ begin execute format('reindex table %I', 't'); end $f$", want: []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: " begin execute format('reindex table %I', 't'); end "},
			ReindexTable{Table: RelationName{Placeholder: "%I"}}}},
		{sql: inDo("begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end"), want: []Statement{NoTable{}}},
		{sql: function("begin return query execute 'select 1'; end"), want: []Statement{f("begin return query execute 'select 1'; end"), DML{}}},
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
		{sql: inDo("begin execute 'create index x on t (c) where c <> ''a'''; end"), want: []Statement{build}},
		{sql: "do 'begin create index x on t (c); end'", want: []Statement{build}},
		{sql: "do E'begin create index x on t (c); end'", want: []Statement{build}},
		{sql: "do language 'plpgsql' $$ begin create index x on t (c); end $$", want: []Statement{build}},
		{sql: "do 'begin execute ''create index x on t (c)''; end'", want: []Statement{build}},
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
			TableStatement{Kind: TableSafeAlter, Table: RelationName{Placeholder: "%I"}, Constraint: "k"}}},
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
		{sql: inDo("begin if not exists (select from pg_roles where rolname = 'ib_reader') then create role ib_reader nologin; end if; end"), want: []Statement{NoTable{}}},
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
			TableStatement{Kind: TableSafeAlter, Table: tbl, Constraint: "k"}, TableStatement{Kind: TableSafeAlter, Table: tbl, Constraint: "m"}}},
		{sql: inDo("declare v text := '1'; begin execute format('alter table t add constraint k check (c = %s)', v); end"), want: dynamic},
		{sql: inDo("begin execute format('alter table %I add constraint k check (c in (%L,%L))', 't', 'a', 'b'); end"), want: []Statement{
			TableStatement{Kind: TableSafeAlter, Table: RelationName{Placeholder: "%I"}, Constraint: "k"}}},
		{sql: inDo("declare v text := 'true), add constraint j unique (c'; begin execute format('alter table t add constraint k check (%-s)', v); end"), want: dynamic},
		{sql: inDo("begin execute format('select %*s', 3, 'x'); end"), want: dynamic},
		{sql: inDo("begin execute format('select %L \\ 1', 'x'); end"), want: dynamic},
		{sql: inDo("begin execute format('create index x on %I (c) /* a */', 't'); end"), want: dynamic},
		{sql: inDo("begin execute format('select $q$x$q$, %L', 'y'); end"), want: dynamic},
		{sql: inDo("begin execute format('select ''a'', %L', 'b'); end"), want: dynamic},
		{sql: inDo(`begin execute format('create index "x" on %I (c)', 't'); end`), want: dynamic},
		{sql: inDo("begin execute format('select %I()', 'f'); end"), want: dynamic},
		{sql: inDo("begin execute format('select %L, %L', 'a', 'b'); end"), want: []Statement{DML{}}},
		{sql: inDo("begin execute format('insert into %I.%I (a) values (1)', 's', 't'); end"), want: []Statement{DML{}}},
		{sql: inDo(`begin perform E'a\'b', substring('v12' from '(\\d+)'); end`), want: []Statement{DML{}}},
		{sql: "set local standard_conforming_strings = off;\n" + inDo(`begin perform 'a\'' ; alter table t add constraint j unique (c); --'; end`),
			want: []Statement{NoTable{}, DynamicSQL{}}, readerOnly: true},
		{sql: function(`begin perform 'a\'' ; alter table t add constraint j unique (c); --'; end`),
			want: []Statement{f(`begin perform 'a\'' ; alter table t add constraint j unique (c); --'; end`), DynamicSQL{}}, readerOnly: true},
		{sql: inDo(`begin perform set_config('standard_conforming_strings', 'off', true); execute $e$select 'a\'' ; alter table t add constraint j unique (c); --'$e$; end`),
			want: []Statement{DML{}, DynamicSQL{}}, readerOnly: true},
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
	t.Run("a literal for loop's calls are read", func(t *testing.T) {
		t.Parallel()
		sql := inDo("declare a text; b int; begin for a, b in execute 'select ib_f(), 1' loop end loop; end")
		if names := calledNames(t, sql); !slices.Contains(names, "ib_f") {
			t.Fatalf("CalledNames(%q) = %q, want ib_f among them", sql, names)
		}
	})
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
	t.Run("no landed function body runs a statement other than a data statement", func(t *testing.T) {
		t.Parallel()
		definitions, truncates, doBlocks, unfollowed := 0, 0, 0, 0
		var refused []string
		for _, name := range sortedNames(texts) {
			statements, _, effects, err := ReadWithEffects(texts[name])
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for i, st := range statements {
				if effects[i].Unfollowed {
					unfollowed++
				}
				f, ok := st.(CreateFunction)
				if !ok {
					continue
				}
				definitions++
				forms, err := DefinitionRefusals(f)
				if err != nil || len(forms) > 0 {
					refused = append(refused, fmt.Sprintf("%s: %s: %q %v", name, qualifiedName(f.Name), forms, err))
				}
				body, _, _ := ReadFunctionBody(f)
				for _, st := range body {
					if _, ok := st.(Truncate); ok {
						truncates++
					}
				}
			}
			for _, text := range Statements(texts[name]) {
				if tokens, err := significantTokens(text); err == nil && wordAt(text, tokens, 0) == "do" {
					doBlocks++
				}
			}
		}
		t.Logf("read %d definitions of a function or a procedure, whose bodies hold %d truncates, and %d do blocks, whose bodies hold %d statements other than a data statement", definitions, truncates, doBlocks, unfollowed)
		if definitions == 0 || doBlocks == 0 || len(refused) != 0 {
			t.Fatalf("read %d definitions; these bodies run a form CI and the guard refuse in a body at any size:\n%s", definitions, strings.Join(refused, "\n"))
		}
		for body, want := range map[string]int{
			"begin create index x on t (c); end":                                                                   1,
			"begin if false then alter table t rename to t2; end if; end":                                          1,
			"begin drop table if exists t; drop index i; end":                                                      2,
			"begin alter table p detach partition c; end":                                                          1,
			"begin alter table c no inherit p; end":                                                                1,
			"begin alter table t drop column c, drop constraint if exists k; end":                                  2,
			"begin alter table l inherit p; end":                                                                   1,
			"begin alter table t add column z int; create table u (c int); end":                                    2,
			"begin update t set c = 1; insert into t values (1); perform 1; truncate t; end":                       0,
			"begin if true then raise notice 'n'; end if; for i in 1..2 loop delete from t; end loop; return; end": 0,
			"begin if tg_op = 'INSERT' then lock table t, s.u in row exclusive mode; end if; return new; end":      0,
			"begin grant select on t to public; create policy p on t using (true); end":                            2,
			"begin create role r; alter default privileges grant select on tables to public; end":                  2,
		} {
			if forms, err := DefinitionRefusals(CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: body}); err != nil || len(forms) != want {
				t.Errorf("the body %q reads as %q, %v; want %d forms", body, forms, err, want)
			}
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
		{"create role ib_reader nologin", []Statement{NoTable{}}},
		{"create user ib_login", []Statement{NoTable{}}},
		{"create user mapping for current_user server s", []Statement{Unclassified{}}},
		{"alter default privileges in schema public grant select on tables to ib_reader", []Statement{NoTable{}}},
		{"alter default privileges revoke all on tables from ib_reader", []Statement{NoTable{}}},
		{"create policy p on public.t for all to ib_reader using (true) with check (true)", []Statement{TableStatement{Kind: TablePolicy, Table: tbl}}},
		{"grant select (c, d) on t to ib_reader", []Statement{TableStatement{Kind: TableGrant, Table: tbl}}},
		{"revoke all on all tables in schema public from ib_reader", []Statement{TableStatement{Kind: TableRevoke}}},
		{"grant usage on schema public to ib_reader", []Statement{TableStatement{Kind: TableGrant}}},
		{"grant ib_reader to ib_login with inherit true, set false", []Statement{NoTable{}}},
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
			t.Fatalf("CalledNames = %q, want ib_p among them", names)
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

// A do body's statement other than a data statement leaves each name it touches unknown once it is
// judged, and a loop's such statement from the loop's first statement, each until a plain create
// of the name with its schema written, outside a loop, holds: for later statements of its arm and
// the arms inside it, never past the end of that arm, and never from inside a loop; a placeholder
// leaves every name unknown, and a statement outside a do body leaves none. A lock is a data
// statement, followed as done; a grant, a revoke, a policy, a role, default privileges and a
// function's options touch no fact either check reads, so in a loop they leave the table they name
// known.
func TestADoBodyLeavesTheNamesItTouchesUnknown(t *testing.T) {
	t.Parallel()
	tbl, u := RelationName{Name: "t"}, RelationName{Name: "u"}
	for _, row := range []struct {
		name    string
		sql     string
		unknown []RelationName // at the text's last statement
		known   []RelationName
		// followed says each statement of sql is followed as done: no effect is Unfollowed.
		followed bool
	}{
		{name: "a rename in a branch that never runs", sql: "do $$ begin if false then alter table t rename to u; end if; end $$;\nselect 1;\n", unknown: []RelationName{tbl, u}},
		{name: "an addition in a branch", sql: "do $$ begin if false then alter table t add constraint t_a primary key using index t_a; end if; end $$;\nselect 1;\n", unknown: []RelationName{tbl}, known: []RelationName{u}},
		{name: "a data statement", sql: "do $$ begin update t set c = 1; end $$;\nselect 1;\n", known: []RelationName{tbl}, followed: true},
		{name: "a lock in a loop", sql: "do $$ begin for i in 1..2 loop lock table t, u in share mode; perform 1; end loop; end $$;\nselect 1;\n", known: []RelationName{tbl, u}, followed: true},
		{name: "a grant, a revoke, a policy, a role, default privileges and a function's security in a loop",
			sql: "do $$ begin for i in 1..2 loop grant select on t to public; revoke select on t from public; create policy p on t using (true); create role r; " +
				"alter default privileges grant select on tables to public; alter function ib_f() security definer; end loop; end $$;\nselect 1;\n",
			known: []RelationName{tbl, u}},
		{name: "the same statements at top level", sql: "alter table t rename to u;\nalter table u add column z int;\nselect 1;\n", known: []RelationName{tbl, u}},
		{name: "a placeholder in a loop", sql: "do $$ declare n text; begin for n in select 'x' loop execute format('drop table public.%I', n); end loop; end $$;\nselect 1;\n", unknown: []RelationName{tbl, u}},
		{name: "a plain create in the same arm", sql: "do $$ begin if true then drop table public.t; create table public.t (c int); perform 1; end if; end $$;\n",
			known: []RelationName{tbl}},
		{name: "a plain create past its arm", sql: "do $$ begin if true then drop table public.t; create table public.t (c int); end if; perform 1; end $$;\n", unknown: []RelationName{tbl}},
		{name: "an unqualified create", sql: "do $$ begin drop table t; create table t (c int); perform 1; end $$;\n", unknown: []RelationName{tbl}},
		{name: "a plain create in a loop", sql: "do $$ begin for i in 1..2 loop drop table if exists public.t; create table public.t (c int); perform 1; end loop; end $$;\n", unknown: []RelationName{tbl}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			statements, _, effects, err := ReadWithEffects(row.sql)
			if err != nil || len(effects) != len(statements) || len(statements) == 0 {
				t.Fatalf("ReadWithEffects: %d statements, %d effects, %v", len(statements), len(effects), err)
			}
			for i, effect := range effects {
				if row.followed && effect.Unfollowed {
					t.Errorf("statement %d, %#v, is not followed; want each statement of the text followed as done", i, statements[i])
				}
			}
			var known KnownNames
			for _, effect := range effects[:len(effects)-1] {
				known.Apply(effect)
				known.Settle(effect)
			}
			last := effects[len(effects)-1]
			known.Apply(last)
			for _, name := range row.unknown {
				if !known.Unknown(name, last.Arms) {
					t.Errorf("%s is known at the last statement; want it unknown (effects %+v)", qualifiedName(name), effects)
				}
			}
			for _, name := range row.known {
				if known.Unknown(name, last.Arms) {
					t.Errorf("%s is unknown at the last statement; want it known (effects %+v)", qualifiedName(name), effects)
				}
			}
		})
	}
}

// A statement a format template gives is read on pg_catalog's format. Where an earlier statement
// holds a function named format outside pg_catalog, Shadows reads it as SQL the reader cannot
// read, naming that function; a statement no template gave stays as read.
func TestReadStatementsReadsATemplateOnPgCatalogsFormat(t *testing.T) {
	t.Parallel()
	const template = "do $$ declare h integer := 1; begin execute format('alter table t add constraint k check (c > %s)', h); end $$"
	format := func(schema string) string {
		return "create function " + schema + "format(text, integer) returns text language sql as $f$ select '' $f$"
	}
	for _, row := range []struct {
		name, sql, earlier string // earlier is read first, its statements noted as Shadows
		format             string // the function the last statement's DynamicSQL names, or "": kept as read
	}{
		{name: "a template", sql: template},
		{name: "a literal execute after public.format", sql: "do $$ begin execute 'alter table t add column z int'; end $$", earlier: format("public.")},
		{name: "a template after public.format", sql: template, earlier: format("public."), format: "public.format"},
		{name: "a template after an unqualified format", sql: template, earlier: format(""), format: "public.format"},
		{name: "a template after another schema's format", sql: template, earlier: format("s."), format: "s.format"},
		{name: "a template after pg_catalog's format", sql: template, earlier: format("pg_catalog.")},
		{name: "a template after a domain named int4", sql: template, earlier: "create domain public.int4 as text"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			statements, _, effects, err := ReadWithEffects(row.sql)
			if err != nil || len(statements) == 0 {
				t.Fatalf("ReadWithEffects: %d statements, %v", len(statements), err)
			}
			var shadows Shadows
			earlier, err := ReadStatements(row.earlier)
			if err != nil {
				t.Fatal(err)
			}
			for _, st := range earlier {
				shadows.Note(st)
			}
			last := statements[len(statements)-1]
			want := last
			if row.format != "" {
				want = DynamicSQL{Format: row.format}
			}
			if got := shadows.Read(last, effects[len(effects)-1].Template); !reflect.DeepEqual(got, want) {
				t.Errorf("after %q, %#v reads as %#v; want %#v", row.earlier, last, got, want)
			}
		})
	}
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
		"do $$ declare x int; begin x := ib_f(); end $$":  "ib_f",
		"do $$ begin if ib_f() then null; end if; end $$": "ib_f",
		"do $$ begin execute 'select ib_f()'; end $$":     "ib_f",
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
					t.Errorf("CalledNames(%q) = %q, holding the reserved word %s", sql, names, reserved)
				}
			}
			if name != "" && !slices.Contains(names, name) {
				t.Errorf("CalledNames(%q) = %q, want %s among them", sql, names, name)
			}
		})
	}
	t.Run("a qualified call keeps its schema and a quoted reserved word is a call", func(t *testing.T) {
		t.Parallel()
		calls, err := CalledNames(`select "and"(1), s.or(2)`)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []RelationName{{Name: "and"}, {Schema: "s", Name: "or"}} {
			if !slices.Contains(calls, want) {
				t.Errorf("CalledNames = %#v, want %#v among them", calls, want)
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
					t.Fatalf("CalledNames(%q) holds a placeholder call", sql)
				}
			}
		})
	}
	t.Run("FollowCalls refuses a placeholder call", func(t *testing.T) {
		t.Parallel()
		calls, err := CalledNames("do $$ begin execute format('select * from %I ()', 'ib_g'); end $$")
		if err != nil {
			t.Fatal(err)
		}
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
				t.Fatalf("CalledNames(%q) = %q, holding the function it defines or names", sql, names)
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
				if !slices.Contains(names, call) {
					t.Errorf("%s: libpg_query finds a call of %s, which CalledNames leaves out", name, call)
				}
			}
		}
	})
}

// TestReadStatementsReservedWordsAreTheServersReservedKeywords holds the words CalledNames leaves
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

// No landed migration defines a function of a pg_catalog function's name, or a type, a domain or a
// table of a pg_catalog type's name, read from the test server, so the checks' reading of such a
// name as unknown (Shadows) refuses nothing a later migration writes against the embedded set. It
// logs each landed create type and each create, alter or drop domain.
func TestReadStatementsLandedNamesShadowNoCatalogName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	texts := dispatchMigrations(t)
	var shadows Shadows
	var types []string
	for _, name := range sortedNames(texts) {
		statements, err := ReadStatements(texts[name])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, st := range statements {
			shadows.Note(st)
			switch s := st.(type) {
			case CreateType:
				types = append(types, name+": create type "+qualifiedName(s.Type))
			case AlterDomain:
				types = append(types, name+": create, alter or drop domain "+qualifiedName(s.Domain))
			}
		}
	}
	t.Logf("the landed set's types and domains (%d statements):\n%s", len(types), strings.Join(types, "\n"))
	catalogNames := func(query string, names map[string]string) []string {
		t.Helper()
		rows, err := conn.Query(ctx, query, slices.Sorted(maps.Keys(names)))
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			found = append(found, names[name])
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return found
	}
	functions := catalogNames("select distinct proname::text from pg_proc where pronamespace = 'pg_catalog'::regnamespace and proname = any($1)", shadows.Functions)
	typeNames := catalogNames("select typname::text from pg_type where typnamespace = 'pg_catalog'::regnamespace and typname = any($1)", shadows.Types)
	t.Logf("read %d landed function names and %d landed type, domain and table names", len(shadows.Functions), len(shadows.Types))
	if len(shadows.Functions) == 0 || len(shadows.Types) == 0 || len(functions)+len(typeNames) != 0 {
		t.Fatalf("landed definitions of a pg_catalog function's name %q, of a pg_catalog type's name %q", functions, typeNames)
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
			{Function: RelationName{Name: "ib_f"}, Statement: IndexBuildStatement{Table: RelationName{Name: "t"}, Index: RelationName{Name: "x"}}},
			{Function: RelationName{Name: "ib_f"}, Statement: IndexBuildStatement{Table: RelationName{Name: "t"}, Index: RelationName{Name: "y"}}},
		}
		if !reflect.DeepEqual(followed, want) {
			t.Fatalf("FollowCalls = %#v, want %#v", followed, want)
		}
	})
	t.Run("a qualified call of an unqualified definition", func(t *testing.T) {
		t.Parallel()
		calls, err := CalledNames("select public.ib_f()")
		if err != nil {
			t.Fatal(err)
		}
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
		calls, err := CalledNames("do $$ begin execute format('select %I ()', 'ib_f'); end $$")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(calls, RelationName{Placeholder: "%I"}) {
			t.Fatalf("CalledNames = %#v, want the placeholder call", calls)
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
		calls, err := CalledNames(m.SQL)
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
			if len(statements) != 1 {
				t.Fatalf("%q reads %#v, want one CreateFunction", sql, statements)
			}
			f, ok := statements[0].(CreateFunction)
			if !ok || f.Language != "sql" || strings.Count(f.Body, ";") != 2 || !strings.Contains(strings.ToLower(f.Body), "ib_g()") {
				t.Fatalf("%q reads %#v, want a CreateFunction whose Body holds both statements", sql, statements[0])
			}
			if names := calledNames(t, sql); !slices.Contains(names, "ib_g") {
				t.Fatalf("CalledNames(%q) = %q, want ib_g among them", sql, names)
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
			// The runner's scanner keeps no only, which the runner does not read.
			got.Only = false
			if !ok || got != want {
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

func TestTouchesNamesWhatEachKindChanges(t *testing.T) {
	t.Parallel()
	tbl := RelationName{Name: "t"}
	rel := func(n RelationName) Touch { return Touch{Kind: TouchRelation, Relation: n} }
	column := func(table RelationName, c string) Touch { return Touch{Kind: TouchColumn, Relation: table, Object: c} }
	constraint := func(table RelationName, c string) Touch {
		return Touch{Kind: TouchConstraint, Relation: table, Object: c}
	}
	indexes := func(table RelationName) Touch { return Touch{Kind: TouchIndexes, Relation: table} }
	index := func(n string) Touch { return Touch{Kind: TouchIndexes, Index: RelationName{Name: n}} }
	typ := func(n string) Touch { return Touch{Kind: TouchType, Relation: RelationName{Name: n}} }
	function := func(n string) Touch { return Touch{Kind: TouchFunction, Relation: RelationName{Name: n}} }
	rows := []struct {
		sql  string
		want []Touch
	}{
		{"update t set c = 1", nil},
		{"create trigger g before insert on t for each row execute function f()", nil},
		{"comment on table t is 'x'", nil},
		{"alter table t drop column c", []Touch{column(tbl, "c")}},
		{"alter table t add constraint k check (c > 0)", []Touch{constraint(tbl, "k")}},
		{"alter table t rename constraint k to k2", []Touch{constraint(tbl, "k")}},
		{"drop type d", []Touch{typ("d")}},
		{"drop table t", []Touch{rel(tbl)}},
		{"drop function ib_f(int)", []Touch{function("ib_f")}},
		{"create view v as select 1", nil},
		{"alter table t rename column a to b", []Touch{column(tbl, "a"), column(tbl, "b")}},
		{"alter type e rename to e2", []Touch{typ("e"), typ("e2")}},
		{"alter table t drop constraint k", []Touch{constraint(tbl, "k")}},
		{"truncate t", nil},
		{"create type e as enum ('a')", nil},
		{"alter type c add attribute b int", []Touch{typ("c")}},
		{"alter index x set tablespace pg_default", []Touch{index("x")}},
		{"refresh materialized view m", nil},
		{"create table t (c int)", []Touch{rel(tbl)}},
		{"create table if not exists t (c int)", nil},
		{"alter table t rename to u", []Touch{rel(tbl), rel(RelationName{Name: "u"})}},
		{"alter index x rename to y", []Touch{rel(RelationName{Name: "x"}), rel(RelationName{Name: "y"})}},
		{"create index i on t (c)", []Touch{indexes(tbl)}},
		{"drop index x", []Touch{index("x")}},
		{"reindex table t", []Touch{indexes(tbl)}},
		{"reindex index x", []Touch{index("x")}},
		{"cluster t using x", []Touch{indexes(tbl)}},
		{"alter table t add constraint k unique (c)", []Touch{indexes(tbl), constraint(tbl, "k")}},
		{"alter table t add column c int", []Touch{column(tbl, "c")}},
		{"alter table t alter column c type bigint", []Touch{indexes(tbl), column(tbl, "c")}},
		{"alter table t set logged", []Touch{indexes(tbl)}},
		{"alter table p attach partition q for values in (1)", []Touch{{Kind: TouchPartitions, Relation: RelationName{Name: "p"}}}},
		{"alter table t set tablespace pg_default", []Touch{indexes(tbl)}},
		{"alter function ib_f() rename to ib_g", []Touch{function("ib_f"), function("ib_g")}},
		{"alter function ib_f() stable", []Touch{function("ib_f")}},
		{"alter domain d set default 1", []Touch{typ("d")}},
		{"alter schema s rename to s2", nil},
		{"do $$ begin execute 'create index ' || 'x on t (c)'; end $$", nil},
		{"create function ib_f() returns int language sql as 'select 1'", []Touch{function("ib_f")}},
		{"do $$ begin execute format('create index x on %I (c)', 't'); end $$", []Touch{{Kind: TouchIndexes, Relation: RelationName{Placeholder: "%I"}, Any: true}}},
		{"do $$ begin execute format('drop index %I', 'x'); end $$", []Touch{{Kind: TouchIndexes, Index: RelationName{Placeholder: "%I"}, Any: true}}},
		{"do $$ begin execute format('alter table t add constraint k %s', 'unique (c)'); end $$", []Touch{indexes(tbl)}},
		{"lock table t in share mode", nil},
		{"grant select on t to public", nil},
		{"create role r", nil},
	}
	covered := map[reflect.Type]bool{}
	for _, row := range rows {
		statements, err := ReadStatements(row.sql)
		if err != nil {
			t.Fatalf("ReadStatements(%q): %v", row.sql, err)
		}
		covered[reflect.TypeOf(statements[0])] = true
		if got := Touches(statements[0]); !reflect.DeepEqual(got, row.want) {
			t.Errorf("Touches of %q (%#v) = %#v, want %#v", row.sql, statements[0], got, row.want)
		}
	}
	for _, kind := range StatementKinds() {
		if !covered[reflect.TypeOf(kind)] {
			t.Errorf("no row reads a %T", kind)
		}
	}
}

// SignificantTokens gives the reader's tokens of a text, space and comments left out, each with its
// kind, its text as written and, for a word or a quoted name, the name PostgreSQL reads: a word
// downcased, a quoted name with each doubled quote one, each cut to 63 bytes. A text the lexer
// refuses is an error.
func TestSignificantTokensGivesEachTokenAsTheReaderReadsIt(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 70)
	got, err := SignificantTokens("create TABLE \"My \"\"t\"\" \" ( -- a comment\n" + long + " int default E'it''s\\'' || $d$x$d$ || U&'\\0061', /* c */ b numeric(10, 2) default 1.5 check (b <> $1));")
	if err != nil {
		t.Fatal(err)
	}
	want := []Token{
		{TokenWord, "create", "create"}, {TokenWord, "TABLE", "table"}, {TokenQuotedIdentifier, `"My ""t"" "`, `My "t" `}, {TokenOther, "(", ""},
		{TokenWord, long, long[:63]}, {TokenWord, "int", "int"}, {TokenWord, "default", "default"}, {TokenLiteral, `E'it''s\''`, ""},
		{TokenOther, "||", ""}, {TokenLiteral, "$d$x$d$", ""}, {TokenOther, "||", ""}, {TokenUnicodeEscape, `U&'\0061'`, ""}, {TokenOther, ",", ""},
		{TokenWord, "b", "b"}, {TokenWord, "numeric", "numeric"}, {TokenOther, "(", ""}, {TokenNumber, "10", ""}, {TokenOther, ",", ""}, {TokenNumber, "2", ""},
		{TokenOther, ")", ""}, {TokenWord, "default", "default"}, {TokenNumber, "1.5", ""}, {TokenWord, "check", "check"}, {TokenOther, "(", ""},
		{TokenWord, "b", "b"}, {TokenOther, "<>", ""}, {TokenParam, "$1", ""}, {TokenOther, ")", ""}, {TokenOther, ")", ""}, {TokenOther, ";", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SignificantTokens read\n%#v\nwant\n%#v", got, want)
	}
	if _, err := SignificantTokens("create table t (a text default 'unterminated)"); err == nil {
		t.Error("SignificantTokens read an unterminated literal, which PostgreSQL's lexer refuses")
	}
}
