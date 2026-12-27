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
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
	pgparser "github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/proto"
)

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

func sortedNames(texts map[string]string) []string {
	var names []string
	for name := range texts {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func shortSQL(sql string) string {
	if len(sql) <= 160 {
		return sql
	}
	return firstLine(sql) + " …"
}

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

func requireStatements(t *testing.T, sql string, got, want []Statement) {
	t.Helper()
	if err := sameReadings(got, want, nil, false); err != nil {
		t.Fatalf("%q: against the row's statements: %v", shortSQL(sql), err)
	}
}

func callsOf(t *testing.T, sql string) []RelationName {
	t.Helper()
	_, calls, err := ReadStatementsAndCalls(sql)
	if err != nil {
		t.Fatalf("ReadStatementsAndCalls(%q): %v", sql, err)
	}
	return calls
}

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
		for _, name := range sortedNames(texts) {
			if _, err := libpgQueryStatements(texts[name]); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	for _, name := range sortedNames(texts) {
		t.Run(name, func(t *testing.T) {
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
	domain := RelationName{Name: "d"}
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
		{"alter table t add column c int references u", []Statement{AddColumn{Table: tbl, Column: AddedColumn{Name: "c", Type: "int4", TypeSchema: "pg_catalog", Catalog: true}, References: []RelationName{{Name: "u"}}}}},
		{"reindex table t", []Statement{ReindexTable{Table: tbl}}},
		{"reindex (verbose) index x", []Statement{ReindexIndex{Index: RelationName{Name: "x"}}}},
		{"alter function ib_f() rename to ib_g", []Statement{RenameFunction{Function: RelationName{Name: "ib_f"}, To: RelationName{Name: "ib_g"}}}},
		{"alter procedure ib_p() set schema s", []Statement{RenameFunction{Function: RelationName{Name: "ib_p"}, To: RelationName{Schema: "s", Name: "ib_p"}}}},
		{"alter routine ib_f(int) rename to ib_h", []Statement{RenameFunction{Function: RelationName{Name: "ib_f"}, To: RelationName{Name: "ib_h"}}}},
		{"alter schema ib rename to ib2", []Statement{RenameSchema{Schema: "ib", To: "ib2"}}},
		{"alter domain d_positive add constraint c check (value > 1)", []Statement{AlterDomain{Domain: RelationName{Name: "d_positive"}, movesNoName: true}}},
		{"alter domain d drop constraint if exists c cascade", []Statement{AlterDomain{Domain: domain, movesNoName: true}}},
		{"alter domain d validate constraint c", []Statement{AlterDomain{Domain: domain, movesNoName: true}}},
		{"alter domain d rename constraint c to c2", []Statement{AlterDomain{Domain: domain, movesNoName: true}}},
		{"alter domain d set default 1", []Statement{AlterDomain{Domain: domain, movesNoName: true}}},
		{"alter domain d drop default", []Statement{AlterDomain{Domain: domain, movesNoName: true}}},
		{"alter domain d set not null", []Statement{AlterDomain{Domain: domain, movesNoName: true}}},
		{"alter domain d drop not null", []Statement{AlterDomain{Domain: domain, movesNoName: true}}},
		{"alter domain d owner to current_user", []Statement{AlterDomain{Domain: domain, movesNoName: true}}},
		{"create domain d as integer", []Statement{AlterDomain{Domain: domain}}},
		{"drop domain d", []Statement{AlterDomain{Domain: domain}}},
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
		{"comment on role postgres is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentShared, CommentTarget: "role"}}},
		{"comment on database postgres is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentShared, CommentTarget: "database"}}},
		{"comment on tablespace pg_default is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentShared, CommentTarget: "tablespace"}}},
		{"comment on table t is 'fixture'", []Statement{TableStatement{Kind: TableComment, Table: tbl, CommentScope: CommentLocal, CommentTarget: "table"}}},
		{"comment on column t.c is 'fixture'", []Statement{TableStatement{Kind: TableComment, Table: tbl, Column: "c", CommentScope: CommentLocal, CommentTarget: "column"}}},
		{"comment on index x is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "index"}}},
		{"comment on sequence q is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "sequence"}}},
		{"comment on view v is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "view"}}},
		{"comment on materialized view v is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "materialized view"}}},
		{"comment on function f() is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "function"}}},
		{"comment on procedure p() is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "procedure"}}},
		{"comment on routine f() is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "routine"}}},
		{"comment on type ty is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "type"}}},
		{"comment on domain d is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "domain"}}},
		{"comment on schema public is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "schema"}}},
		{"comment on extension vector is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentLocal, CommentTarget: "extension"}}},
		{"comment on publication p is 'fixture'", []Statement{TableStatement{Kind: TableComment, CommentTarget: "publication"}}},
		{`alter table t owner to "pg_database_owner"`, []Statement{TableStatement{Kind: TableSafeAlter, Table: tbl, ChangesOwner: true}}},
		{`alter table t owner to"pg_database_owner"`, []Statement{TableStatement{Kind: TableSafeAlter, Table: tbl, ChangesOwner: true}}},
		{"do $$ begin begin comment on role postgres is 'fixture'; end; end $$", []Statement{TableStatement{Kind: TableComment, CommentScope: CommentShared, CommentTarget: "role"}}},
		{"create function f() returns void language plpgsql as $$ begin comment on database postgres is 'fixture'; end $$", []Statement{
			CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: " begin comment on database postgres is 'fixture'; end "},
			TableStatement{Kind: TableComment, CommentScope: CommentShared, CommentTarget: "database"}}},
		{`create procedure p() language plpgsql as $$ begin alter table t owner to"pg_database_owner"; end $$`, []Statement{
			CreateFunction{Name: RelationName{Name: "p"}, Language: "plpgsql", Body: ` begin alter table t owner to"pg_database_owner"; end `},
			TableStatement{Kind: TableSafeAlter, Table: tbl, ChangesOwner: true}}},
		{"truncate only t", []Statement{Truncate{Table: tbl, Only: true}}},
		{"truncate t cascade", []Statement{Truncate{Table: tbl, Cascade: true}}},
		{"truncate only t restart identity cascade", []Statement{Truncate{Table: tbl, Only: true, Cascade: true}}},
		{"truncate t * continue identity restrict", []Statement{Truncate{Table: tbl}}},
		{`truncate "cascade"`, []Statement{Truncate{Table: RelationName{Name: "cascade"}}}},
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
		{"alter user r reset track_counts", []Statement{NoTable{role: true, ChangesRole: true}}},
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
		{"set session authorization default", []Statement{NoTable{ChangesRole: true}}},
		{"set time zone 'UTC'", []Statement{NoTable{}}},
		{"alter role r in database d set search_path from current", []Statement{NoTable{role: true, ChangesRole: true}}},
		{"do $$\n#variable_conflict use_variable\nbegin perform 1; end $$", []Statement{DML{}}},
		{"create function ib_f() returns void language plpgsql as $f$\n#variable_conflict use_column\ndeclare x int; begin x := 1; end $f$",
			[]Statement{CreateFunction{Name: RelationName{Name: "ib_f"}, Language: "plpgsql", Body: "\n#variable_conflict use_column\ndeclare x int; begin x := 1; end "}}},
		{"do $$\n#print_strict_params on\nbegin perform 1; end $$", []Statement{DML{}}},
		{"create operator family ib_fam using btree", []Statement{NoTable{}}},
		{"alter operator family ib_fam using btree rename to ib_fam2", []Statement{NoTable{}}},
		{"alter operator public.=== (integer, integer) owner to current_user", []Statement{NoTable{}}},
		{"create view s.v as select 1", []Statement{NoTable{Created: RelationName{Schema: "s", Name: "v"}}}},
		{"create temp sequence q", []Statement{NoTable{}}},
		{"alter sequence s.q restart", []Statement{NoTable{}}},
		{"alter view s.v owner to current_user", []Statement{NoTable{}}},
		{"create schema authorization r", []Statement{NoTable{}}},
		{"create schema if not exists public", []Statement{NoTable{}}},
	}
	for _, row := range rows {
		t.Run(row.sql, func(t *testing.T) {
			got := readsAsLibpgQueryDoes(t, row.sql)
			requireStatements(t, row.sql, got, row.want)
			for _, statement := range got {
				if s, ok := statement.(TableStatement); ok && s.ChangesOwner && ReadInPart(s) != "" {
					t.Errorf("the ownership subcommand was not read whole: %s", ReadInPart(s))
				}
			}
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

func TestSameReadingsKeepsMandatoryPartialFacts(t *testing.T) {
	table := RelationName{Name: "ib_child"}
	parent := RelationName{Name: "ib_parent"}
	other := RelationName{Schema: "ib_other", Name: "ib_parent"}
	unknown := RelationName{Name: "ib_parent", Placeholder: "%I", SchemaPlaceholder: "%I"}
	for _, row := range []struct {
		name      string
		got, want Statement
		equal     bool
	}{
		{"creation_target", CreateTable{Table: table, partial: "expression"}, CreateTable{Table: parent}, false},
		{"creation_qualifier", CreateTable{Table: parent, partial: "expression"}, CreateTable{Table: other}, false},
		{"creation_schema_placeholder", CreateTable{Table: RelationName{Name: "ib_parent", Placeholder: "%I"}, partial: "expression"}, CreateTable{Table: unknown}, false},
		{"temporary_creation", CreateTable{Table: table, partial: "expression"}, CreateTable{Table: table, Temporary: true}, false},
		{"partitioned_creation", CreateTable{Table: table, partial: "expression"}, CreateTable{Table: table, Partitioned: true}, false},
		{"partition_parent", CreateTable{Table: table, partial: "expression"}, CreateTable{Table: table, PartitionOf: parent}, false},
		{"partition_parent_qualifier", CreateTable{Table: table, PartitionOf: parent, partial: "expression"}, CreateTable{Table: table, PartitionOf: other}, false},
		{"inheritance_parent", CreateTable{Table: table, Inherits: []RelationName{parent}, partial: "expression"}, CreateTable{Table: table, Inherits: []RelationName{parent, other}}, false},
		{"creation_reference", CreateTable{Table: table, partial: "expression"}, CreateTable{Table: table, References: []RelationName{other}}, false},
		{"column_reference", AddColumn{Table: table, Column: AddedColumn{Name: "d"}, partial: "default"}, AddColumn{Table: table, Column: AddedColumn{Name: "d"}, References: []RelationName{other}}, false},
		{"column_reference_qualifier", AddColumn{Table: table, References: []RelationName{parent}, partial: "default"}, AddColumn{Table: table, References: []RelationName{other}}, false},
		{"column_reference_schema_placeholder", AddColumn{Table: table, References: []RelationName{{Name: "ib_parent", Placeholder: "%I"}}, partial: "default"}, AddColumn{Table: table, References: []RelationName{unknown}}, false},
		{"column_later_reference", AddColumn{Table: table, References: []RelationName{parent}, partial: "default"}, AddColumn{Table: table, References: []RelationName{parent, other}}, false},
		{"column_table", AddColumn{Table: table, partial: "default"}, AddColumn{Table: other}, false},
		{"column_name", AddColumn{Table: table, Column: AddedColumn{Name: "d"}, partial: "default"}, AddColumn{Table: table, Column: AddedColumn{Name: "v"}}, false},
		{"constraint_reference", TableStatement{Kind: TableSafeAlter, Table: table, partial: "constraint"}, TableStatement{Kind: TableSafeAlter, Table: table, References: []RelationName{other}}, false},
		{"attach_parent", AttachPartition{Table: parent, Partition: table, partial: "bound"}, AttachPartition{Table: other, Partition: table}, false},
		{"attach_child", AttachPartition{Table: parent, Partition: table, partial: "bound"}, AttachPartition{Table: parent, Partition: other}, false},
		{"index_table", IndexBuildStatement{Table: table, Index: parent, partial: "expression"}, IndexBuildStatement{Table: other, Index: parent}, false},
		{"index_name", IndexBuildStatement{Table: table, Index: parent, partial: "expression"}, IndexBuildStatement{Table: table, Index: other}, false},
		{"type_change_table", AlterColumnType{Table: table, Column: "d", partial: "expression"}, AlterColumnType{Table: other, Column: "d"}, false},
		{"complete_column_default", AddColumn{Table: table, Column: AddedColumn{Name: "d"}}, AddColumn{Table: table, Column: AddedColumn{Name: "d", DefaultCalls: []RelationName{{Name: "ib_default"}}}}, false},
		{"partial_creation_same_facts", CreateTable{Table: table, PartitionOf: parent, References: []RelationName{other}, partial: "expression"}, CreateTable{Table: table, PartitionOf: parent, References: []RelationName{other}}, true},
		{"partial_column_size_only", AddColumn{Table: table, Column: AddedColumn{Name: "d"}, References: []RelationName{parent}, partial: "default"}, AddColumn{Table: table, Column: AddedColumn{Name: "d", Type: "date", TypeSchema: "pg_catalog", Catalog: true, DefaultCalls: []RelationName{{Name: "ib_default"}}}, References: []RelationName{parent}}, true},
		{"partial_type_size_only", AlterColumnType{Table: table, Column: "d", partial: "expression"}, AlterColumnType{Table: table, Column: "d", Type: "text", TypeSchema: "pg_catalog", Using: true}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := sameReadings([]Statement{row.got}, []Statement{row.want}, nil, false)
			if (err == nil) != row.equal {
				t.Fatalf("sameReadings(%#v, %#v) = %v; want equal: %v", row.got, row.want, err, row.equal)
			}
		})
	}
}

func requireTemplateRefusal(t *testing.T, reader string, placed Placed, class string) {
	t.Helper()
	why, fix := AnySizeRefusal(placed)
	switch class {
	case "keyword", "template":
		if _, ok := placed.Statement.(DynamicSQL); !ok {
			t.Errorf("%s = %#v, want DynamicSQL for an uncertain %s production", reader, placed.Statement, class)
		}
		matches := why != "" && why != dynamicKeyword
		if class == "keyword" {
			matches = why == dynamicKeyword
		}
		if !matches || fix != fixDynamic {
			t.Errorf("%s refusal = (%q, %q), want the %s-template class and its supported route", reader, why, fix, class)
		}
	case "conflict":
		if _, ok := placed.Statement.(DML); !ok || why != conflictRefusal.why || fix != conflictRefusal.fix {
			t.Errorf("%s = %#v, refusal (%q, %q); want retained DML with uncertain conflict facts", reader, placed.Statement, why, fix)
		}
	default:
		t.Fatalf("unknown template refusal class %q", class)
	}
}

func comparableTemplateConflictTargets(t *testing.T, target, expected, leaf, literal string) (string, string) {
	t.Helper()
	tree, err := parseTree("insert into ib_conflict values (1) on conflict " + target + " do nothing")
	if err != nil {
		t.Fatalf("conflict target %q is not parseable: %v", target, err)
	}
	want, err := parseTree("insert into ib_conflict values (1) on conflict " + expected + " do nothing")
	if err != nil {
		t.Fatalf("expected conflict target %q is not parseable: %v", expected, err)
	}
	infer := tree.GetStmts()[0].GetStmt().GetInsertStmt().GetOnConflictClause().GetInfer()
	expectedInfer := want.GetStmts()[0].GetStmt().GetInsertStmt().GetOnConflictClause().GetInfer()
	if infer == nil {
		t.Fatalf("conflict target %q has no inference or constraint production", target)
	}
	switch leaf {
	case "arbiter_integer":
		if len(infer.GetIndexElems()) != 1 {
			t.Fatalf("conflict target %q has %d arbiters, want one expression", target, len(infer.GetIndexElems()))
		}
		expression := infer.GetIndexElems()[0].GetIndexElem().GetExpr().GetAExpr()
		if expression.GetRexpr().GetAConst().GetIval() == nil {
			t.Fatalf("conflict target %q has no integer placeholder leaf on the expression's right", target)
		}
		expression.Rexpr = expectedInfer.GetIndexElems()[0].GetIndexElem().GetExpr().GetAExpr().GetRexpr()
	case "predicate_integer":
		expression := infer.GetWhereClause().GetAExpr()
		if expression.GetRexpr().GetAConst().GetIval() == nil {
			t.Fatalf("conflict target %q has no integer placeholder leaf on the predicate's right", target)
		}
		expression.Rexpr = expectedInfer.GetWhereClause().GetAExpr().GetRexpr()
	case "constraint_identifier":
		if infer.GetConname() == "" || infer.GetConname() == literal {
			t.Fatalf("conflict target %q loses its unknown constraint identifier or promotes the argument %q to a literal target", target, literal)
		}
		infer.Conname = expectedInfer.GetConname()
	case "arbiter_identifier":
		if len(infer.GetIndexElems()) != 1 {
			t.Fatalf("conflict target %q has %d arbiters, want one identifier", target, len(infer.GetIndexElems()))
		}
		element := infer.GetIndexElems()[0].GetIndexElem()
		if element.GetName() == "" || element.GetName() == literal {
			t.Fatalf("conflict target %q loses its unknown arbiter identifier or promotes the argument %q to a literal target", target, literal)
		}
		element.Name = expectedInfer.GetIndexElems()[0].GetIndexElem().GetName()
	default:
		t.Fatalf("unknown conflict placeholder leaf %q", leaf)
	}
	encoded, err := proto.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	gotSQL, err := pgparser.DeparseFromProtobuf(encoded)
	if err != nil {
		t.Fatalf("deparse conflict target %q after masking its placeholder leaf: %v", target, err)
	}
	encoded, err = proto.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	wantSQL, err := pgparser.DeparseFromProtobuf(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return gotSQL, wantSQL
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
	keyword := "keyword"
	conflict := "conflict"
	type templateRendering struct {
		name, sql string
		want      []Statement
		calls     []RelationName
		followed  []Statement
		invalid   bool
		refused   bool
	}
	publicFacts := func(statements []Statement) []Statement {
		facts := slices.Clone(statements)
		for i, statement := range facts {
			if setting, ok := statement.(NoTable); ok {
				facts[i] = NoTable{Head: setting.Head, ChangesRole: setting.ChangesRole}
			}
		}
		return facts
	}
	hidden := []CreateFunction{
		{Name: RelationName{Name: "ib_hidden"}, Args: "int4", Language: "sql", Body: "insert into t values (1) on conflict (id) do nothing returning id"},
		{Name: RelationName{Name: "ib_hidden_independent"}, Args: "int4", Language: "sql", Body: "insert into t values (1) on conflict (independent_id) do nothing returning id"},
	}
	type bodyRow struct {
		name          string
		sql           string
		want          []Statement
		readerOnly    bool
		refusal       string
		targetLeaf    string
		targetLiteral string
		renderings    []templateRendering
		calls         []RelationName
	}
	rows := []bodyRow{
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
		{sql: inDo("begin execute format('alter role %I in database %I set statement_timeout = %L', 'r', 'd', '30s'); end"), want: []Statement{NoTable{role: true, ChangesRole: true}}},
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
		{sql: inDo("begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end"), want: []Statement{NoTable{role: true, ChangesRole: true}}},
		{sql: function("begin return query execute 'select 1'; end"), want: []Statement{f("begin return query execute 'select 1'; end"), DynamicSQL{}}},
		{sql: inDo("declare q text := 'create index x on t (c)'; begin execute q; end"), want: dynamic},
		{sql: inDo("begin execute 'create index ' || 'x on t (c)'; end"), want: dynamic},
		{sql: "create trigger g before insert on t for each row execute function f()", want: []Statement{TableStatement{Kind: TableCreateTrigger, Table: tbl}}},
		{sql: function("begin perform cluster from t; end"), want: []Statement{f("begin perform cluster from t; end"), DML{}}},
		{sql: inDo(nested), want: []Statement{build}},
		{sql: function(nested), want: []Statement{f(nested), build}},
		{sql: "create function f() returns trigger language plpgsql as $f$ " + trigger + " $f$", want: []Statement{CreateFunction{Name: RelationName{Name: "f"}, Language: "plpgsql", Body: " " + trigger + " ", trigger: true}}},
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
		{sql: inDo("begin if not exists (select from pg_roles where rolname = 'ib_reader') then create role ib_reader nologin; end if; end"), want: []Statement{NoTable{role: true, ChangesRole: true}}},
		{sql: inDo("begin lock table t in share mode; create policy p on t using (true); grant select on t to public; revoke select on t from public; alter default privileges grant select on tables to public; alter function ib_f() security definer; end"),
			want: []Statement{TableStatement{Kind: TableLock, Table: tbl}, TableStatement{Kind: TablePolicy, Table: tbl}, TableStatement{Kind: TableGrant, Table: tbl},
				TableStatement{Kind: TableRevoke, Table: tbl}, NoTable{}, AlterFunction{Function: RelationName{Name: "ib_f"}}}},
		{sql: inDo("declare v text := '), add constraint j unique (c) --'; begin execute format('alter table t add constraint k check (c = '' %L '')', v); end"), want: dynamic},
		{sql: "do 'declare v text := ''), add constraint j unique (c) --''; begin execute format(''alter table t add constraint k check (c = '''' %L '''')'', v); end'", want: dynamic},
		{sql: inDo("begin execute format('create index x on t (c) -- %I', 'y'); end"), want: dynamic},
		{sql: inDo(`begin execute format('create index "x %I" on t (c)', 'y'); end`), want: dynamic},
		{sql: inDo("begin execute format('select $q$ %L $q$', 'y'); end"), want: dynamic},
		{sql: inDo("declare v text := 'x'; begin raise notice '%', format('select %s from %I where c = ''%L''', v, 't', v); end"), want: []Statement{DML{}}},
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
		{sql: inDo("begin execute format('insert into %I.%I (a) values (1)', 's', 't'); end"), want: []Statement{DML{Writes: []RelationName{{Placeholder: "%I", SchemaPlaceholder: "%I"}}}}},
		{sql: inDo("begin execute format('insert into %I.ib_child (a) values (1)', 's'); end"), want: []Statement{DML{Writes: []RelationName{{Name: "ib_child", Placeholder: "%I", SchemaPlaceholder: "%I"}}}}},
		{sql: inDo(`begin perform E'a\'b', substring('v12' from '(\\d+)'); end`), want: []Statement{DML{}}},
		{sql: "set local standard_conforming_strings = off;\n" + inDo(`begin perform 'a\'' ; alter table t add constraint j unique (c); --'; end`),
			want: []Statement{NoTable{}, DynamicSQL{}}, readerOnly: true},
		{sql: function(`begin perform 'a\'' ; alter table t add constraint j unique (c); --'; end`),
			want: []Statement{f(`begin perform 'a\'' ; alter table t add constraint j unique (c); --'; end`), DynamicSQL{}}, readerOnly: true},
		{sql: inDo(`begin perform set_config('standard_conforming_strings', 'off', true); execute $e$select 'a\'' ; alter table t add constraint j unique (c); --'$e$; end`),
			want: []Statement{DML{}, DynamicSQL{}, NoTable{Head: "set_config"}}, readerOnly: true},
		{name: "cte_insert_head_identifier", sql: inDo("begin execute format('with c as (%I into %I values (1) on conflict (id) do nothing returning id) select * from c', 'insert', 't'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "cte_update_head_identifier", sql: inDo("begin execute format('with c as (%I t set id = 1 returning id) select * from c', 'update'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "cte_delete_head_identifier", sql: inDo("begin execute format('with c as (%I from t returning id) select * from c', 'delete'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "cte_merge_head_identifier", sql: inDo("begin execute format('with c as (%I into t using s on t.id = s.id when matched then delete returning t.id) select * from c', 'merge'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "nested_recursive_insert_head_identifier", sql: inDo("begin execute format('with c as (with recursive d as (%I into t values (1) returning id) select * from d) select * from c', 'insert'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "nested_recursive_delete_head_identifier", sql: inDo("begin execute format('with c as (with recursive d as (%I from t returning id) select * from d) select * from c', 'delete'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "nested_recursive_merge_head_identifier", sql: inDo("begin execute format('with c as (with recursive d as (%I into t using s on t.id = s.id when matched then delete returning t.id) select * from d) select * from c', 'merge'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "second_cte_head_identifier", sql: inDo("begin execute format('with a as (select 1), c as (%I into t values (1) returning id) select * from c', 'insert'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "recursive_cte_head_identifier", sql: inDo("begin execute format('with recursive c as (%I into t values (1) returning id) select * from c', 'insert'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "nested_recursive_cte_head_identifier", sql: inDo("begin execute format('with c as (with recursive d as (%I t set id = 1 returning id) select * from d) select * from c', 'update'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "nested_parenthesized_head_identifier", sql: inDo("begin execute format('select * from ((with recursive c as (select 1) %I from t returning id)) q', 'delete'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "insert_source_cte_head_identifier", sql: inDo("begin execute format('insert into t with c as (%I s set id = 1 returning id) select id from c', 'update'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "null_integer_after_on", sql: inDo("declare pad integer; begin execute format('insert into %I values (10) on %s conflict (%I) do nothing', 't', pad, 'id'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "nonnull_integer_after_on", sql: inDo("declare pad integer := 1; begin execute format('insert into %I values (10) on %s conflict (%I) do nothing', 't', pad, 'id'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "null_integer_after_on_literal_facts", sql: inDo("declare pad integer; begin execute format('insert into t values (10) on %s conflict (id) do nothing', pad); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "nonnull_integer_after_on_literal_facts", sql: inDo("declare pad integer := 1; begin execute format('insert into t values (10) on %s conflict (id) do nothing', pad); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "no_from_source_keyword_placeholder", sql: inDo("begin execute format('insert into t select 6 on %I do nothing', 'conflict'); end"), want: dynamic, refusal: keyword, readerOnly: true},
		{name: "null_integer_arbiter_expression", sql: inDo("declare pad integer; begin execute format('insert into t values (10) on conflict ((id + %s)) do nothing', pad); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "((id + 0))"}}}}, refusal: conflict, targetLeaf: "arbiter_integer", readerOnly: true},
		{name: "nonnull_integer_arbiter_expression", sql: inDo("declare pad integer := 1; begin execute format('insert into t values (10) on conflict ((id + %s)) do nothing', pad); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "((id + 0))"}}}}, refusal: conflict, targetLeaf: "arbiter_integer", readerOnly: true},
		{name: "integer_arbiter_predicate", sql: inDo("declare pad integer := 1; begin execute format('insert into t values (10) on conflict (id) where id > %s do nothing', pad); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id) where id > 0"}}}}, refusal: conflict, targetLeaf: "predicate_integer", readerOnly: true},
		{name: "conflict_table_identifier", sql: inDo("begin execute format('insert into %I values (10) on conflict (id) do nothing', 't'); end"), want: []Statement{DML{Writes: []RelationName{{Placeholder: "%I"}}, Conflicts: []Conflict{{Table: RelationName{Placeholder: "%I"}, Target: "(id)"}}}}, refusal: conflict},
		{name: "conflict_public_table_identifier", sql: inDo("begin execute format('insert into public.%I values (10) on conflict (id) do nothing', 't'); end"), want: []Statement{DML{Writes: []RelationName{{Placeholder: "%I"}}, Conflicts: []Conflict{{Table: RelationName{Placeholder: "%I"}, Target: "(id)"}}}}, refusal: conflict},
		{name: "conflict_constraint_identifier", sql: inDo("begin execute format('insert into t values (10) on conflict on constraint %I do nothing', 't_pkey'); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "on constraint ib_unknown_constraint"}}}}, refusal: conflict, targetLeaf: "constraint_identifier", targetLiteral: "t_pkey", readerOnly: true},
		{name: "conflict_target_identifier", sql: inDo("begin execute format('insert into t values (10) on conflict (%I) do nothing', 'id'); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(ib_unknown_arbiter)"}}}}, refusal: conflict, targetLeaf: "arbiter_identifier", targetLiteral: "id", readerOnly: true},
		{name: "safe_join_identifier_with_conflict_tail", sql: inDo("begin execute format('insert into t select a.id from a join b on %I = b.id on conflict (id) do nothing', 'id'); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}, refusal: "none"},
		{name: "safe_qualified_cross_join_identifier", sql: inDo("begin execute format('insert into t select 9 from public.cross join b on %I on conflict (id) do nothing', 'conflict'); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}, refusal: "none"},
		{name: "safe_qualified_natural_join_identifier", sql: inDo("begin execute format('insert into t select 9 from public.natural join b on %I on conflict (id) do nothing', 'conflict'); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}, refusal: "none"},
		{name: "safe_conflict_set_literal", sql: inDo("begin execute format('insert into t values (10) on conflict (id) do update set c = %L', 'value'); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}, refusal: "none"},
		{name: "safe_conflict_set_integer", sql: inDo("declare pad integer := 1; begin execute format('insert into t values (10) on conflict (id) do update set c = %s', pad); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}, refusal: "none"},
		{name: "safe_integer_data_expression", sql: inDo("declare pad integer := 1; begin execute format('insert into t values (1 + %s) on conflict (id) do nothing', pad); end"), want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}, refusal: "none"},
		{name: "safe_integer_update_expression", sql: inDo("declare pad integer := 1; begin execute format('update t set c = c + %s where id = 10', pad); end"), want: []Statement{DML{Writes: []RelationName{tbl}}}, refusal: "none"},
		{name: "safe_literal_cte_insert_head", sql: inDo("begin execute format('with c as (insert into t values (%L) returning id) select * from c', '1'); end"), want: []Statement{DML{Writes: []RelationName{tbl}}}, refusal: "none"},
		{name: "safe_literal_cte_update_head", sql: inDo("begin execute format('with c as (update t set id = %L returning id) select * from c', '1'); end"), want: []Statement{DML{Writes: []RelationName{tbl}}}, refusal: "none"},
		{name: "safe_literal_cte_delete_head", sql: inDo("begin execute format('with c as (delete from t where id = %L returning id) select * from c', '1'); end"), want: []Statement{DML{Writes: []RelationName{tbl}}}, refusal: "none"},
		{name: "safe_literal_cte_merge_head", sql: inDo("begin execute format('with c as (merge into t using s on t.id = s.id when matched then update set id = %L returning t.id) select * from c', '1'); end"), want: []Statement{DML{Writes: []RelationName{tbl}}}, refusal: "none", readerOnly: true},
		{name: "safe_recursive_select_head", sql: inDo("begin execute format('with recursive c as (select %L) select * from c', '1'); end"), want: []Statement{DML{}}, refusal: "none"},
		{
			name: "safe_literal_call_ordinary",
			sql:  inDo("begin execute format('select (ib_hidden(%L))', '1'); end"),
			want: []Statement{DML{}}, readerOnly: true, refusal: "none",
			calls: []RelationName{{Name: "ib_hidden"}, {Name: "format"}},
			renderings: []templateRendering{
				{name: "literal", sql: "select (ib_hidden('1'))", want: []Statement{DML{}}, calls: []RelationName{{Name: "ib_hidden"}}, followed: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}},
			},
		},
		{
			name: "with_outer_insert_head_identifier",
			sql:  inDo("begin execute format('with c as (select 1) %I into t values (1) on conflict (id) do nothing', 'insert'); end"),
			want: dynamic, readerOnly: true, refusal: "keyword",
			renderings: []templateRendering{
				{name: "keyword", sql: "with c as (select 1) insert into t values (1) on conflict (id) do nothing", want: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}},
				{name: "quoted", sql: `with c as (select 1) "Insert Head" into t values (1) on conflict (id) do nothing`, invalid: true},
			},
		},
		{
			name: "with_outer_delete_head_identifier",
			sql:  inDo("begin execute format('with c as (select 1) %I from t where id = 1', 'delete'); end"),
			want: dynamic, readerOnly: true, refusal: "keyword",
			renderings: []templateRendering{
				{name: "keyword", sql: "with c as (select 1) delete from t where id = 1", want: []Statement{DML{Writes: []RelationName{tbl}}}},
				{name: "quoted", sql: `with c as (select 1) "Delete Head" from t where id = 1`, invalid: true},
			},
		},
		{
			name: "safe_literal_call_independent_key",
			sql:  inDo("begin execute format('select (ib_hidden_independent(%L))', '1'); end"),
			want: []Statement{DML{}}, readerOnly: true, refusal: "none",
			calls: []RelationName{{Name: "ib_hidden_independent"}, {Name: "format"}},
			renderings: []templateRendering{
				{name: "literal", sql: "select (ib_hidden_independent('1'))", want: []Statement{DML{}}, calls: []RelationName{{Name: "ib_hidden_independent"}}, followed: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(independent_id)"}}}}},
			},
		},
		{
			name:  "safe_literal_set_config_call",
			sql:   inDo("begin perform pg_catalog.set_config('application_name', 'ib_witness', true); end"),
			want:  []Statement{DML{}},
			calls: []RelationName{{Schema: "pg_catalog", Name: "set_config"}},
			renderings: []templateRendering{
				{name: "literal", sql: "select (pg_catalog.set_config('application_name','ib_witness',true))", want: []Statement{DML{}}, calls: []RelationName{{Schema: "pg_catalog", Name: "set_config"}}},
			},
		},
		{
			name: "null_integer_call_gap",
			sql:  inDo("declare pad integer; begin execute format('select (pg_catalog.set_config %s (%L,%L,true))', pad, 'search_path', 'pg_catalog'); end"),
			want: dynamic, readerOnly: true, refusal: "template",
			renderings: []templateRendering{
				{name: "null", sql: "select (pg_catalog.set_config  ('search_path','pg_catalog',true))", want: []Statement{DML{}, NoTable{Head: "set_config"}}, calls: []RelationName{{Schema: "pg_catalog", Name: "set_config"}}, refused: true},
				{name: "integer", sql: "select (pg_catalog.set_config 7 ('search_path','pg_catalog',true))", invalid: true},
			},
		},
		{
			name: "null_integer_nested_call_gap",
			sql:  inDo("declare pad integer; begin execute format('select coalesce((pg_catalog.set_config %s (%L,%L,true)), %L)', pad, 'search_path', 'pg_catalog', 'fallback'); end"),
			want: dynamic, readerOnly: true, refusal: "template",
			renderings: []templateRendering{
				{name: "null", sql: "select coalesce((pg_catalog.set_config  ('search_path','pg_catalog',true)), 'fallback')", want: []Statement{DML{}, NoTable{Head: "set_config"}}, calls: []RelationName{{Schema: "pg_catalog", Name: "set_config"}}, refused: true},
				{name: "integer", sql: "select coalesce((pg_catalog.set_config -7 ('search_path','pg_catalog',true)), 'fallback')", invalid: true},
			},
		},
		{
			name: "null_integer_values_call_gap",
			sql:  inDo("declare pad integer; begin execute format('values (pg_catalog.set_config %s (%L,%L,true))', pad, 'search_path', 'pg_catalog'); end"),
			want: dynamic, readerOnly: true, refusal: "template",
			renderings: []templateRendering{
				{name: "null", sql: "values (pg_catalog.set_config  ('search_path','pg_catalog',true))", want: []Statement{DML{}, NoTable{Head: "set_config"}}, calls: []RelationName{{Schema: "pg_catalog", Name: "set_config"}}, refused: true},
				{name: "integer", sql: "values (pg_catalog.set_config 7 ('search_path','pg_catalog',true))", invalid: true},
			},
		},
		{
			name: "null_integer_ordinary_call_gap",
			sql:  inDo("declare pad integer; begin execute format('select (ib_hidden %s (1))', pad); end"),
			want: dynamic, readerOnly: true, refusal: "template",
			renderings: []templateRendering{
				{name: "null", sql: "select (ib_hidden  (1))", want: []Statement{DML{}}, calls: []RelationName{{Name: "ib_hidden"}}, followed: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}},
				{name: "integer", sql: "select (ib_hidden 7 (1))", invalid: true},
			},
		},
		{
			name: "null_integer_independent_key_call_gap",
			sql:  inDo("declare pad integer; begin execute format('select (ib_hidden_independent %s (1))', pad); end"),
			want: dynamic, readerOnly: true, refusal: "template",
			renderings: []templateRendering{
				{name: "null", sql: "select (ib_hidden_independent  (1))", want: []Statement{DML{}}, calls: []RelationName{{Name: "ib_hidden_independent"}}, followed: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(independent_id)"}}}}},
				{name: "integer", sql: "select (ib_hidden_independent 7 (1))", invalid: true},
			},
		},
		{
			name: "two_independently_nullable_call_gaps",
			sql:  inDo("declare first_pad integer; second_pad integer; begin execute format('select (ib_hidden %s %s (1))', first_pad, second_pad); end"),
			want: dynamic, readerOnly: true, refusal: "template",
			renderings: []templateRendering{
				{name: "both_null", sql: "select (ib_hidden   (1))", want: []Statement{DML{}}, calls: []RelationName{{Name: "ib_hidden"}}, followed: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}},
				{name: "first_null", sql: "select (ib_hidden  11 (1))", invalid: true},
				{name: "second_null", sql: "select (ib_hidden -7  (1))", invalid: true},
				{name: "neither_null", sql: "select (ib_hidden -7 11 (1))", invalid: true},
			},
		},
		{
			name: "safe_integer_argument_preserves_call",
			sql:  inDo("declare pad integer := 7; begin execute format('select (ib_hidden(1 + %s))', pad); end"),
			want: []Statement{DML{}}, readerOnly: true, refusal: "none",
			calls: []RelationName{{Name: "ib_hidden"}, {Name: "format"}},
			renderings: []templateRendering{
				{name: "null", sql: "select (ib_hidden(1 + ))", invalid: true},
				{name: "integer", sql: "select (ib_hidden(1 + 7))", want: []Statement{DML{}}, calls: []RelationName{{Name: "ib_hidden"}}, followed: []Statement{DML{Writes: []RelationName{tbl}, Conflicts: []Conflict{{Table: tbl, Target: "(id)"}}}}},
			},
		},
		{
			name: "safe_nullable_integer_operand",
			sql:  inDo("declare pad integer; begin execute format('select (%s + 1)', pad); end"),
			want: []Statement{DML{}}, readerOnly: true, refusal: "none",
			calls: []RelationName{{Name: "format"}},
			renderings: []templateRendering{
				{name: "null", sql: "select ( + 1)", want: []Statement{DML{}}},
				{name: "integer", sql: "select (-7 + 1)", want: []Statement{DML{}}},
			},
		},
	}
	for _, command := range []string{"role", "user"} {
		for _, slot := range []struct {
			name, clause, arguments, declaration string
			alternatives                         []templateRendering
		}{
			{
				name: "identifier_database_keyword", clause: "in %I ib_database", arguments: "'database'",
				alternatives: []templateRendering{
					{name: "keyword", sql: "alter " + command + " ib_reader in database ib_database set search_path to pg_catalog", want: []Statement{NoTable{ChangesRole: true}}, refused: true},
					{name: "quoted_identifier", sql: "alter " + command + ` ib_reader in "Data Base" ib_database set search_path to pg_catalog`, invalid: true},
				},
			},
			{
				name: "nullable_before_database", clause: "in %s database ib_database", arguments: "pad", declaration: "declare pad integer; ",
				alternatives: []templateRendering{
					{name: "null", sql: "alter " + command + " ib_reader in  database ib_database set search_path to pg_catalog", want: []Statement{NoTable{ChangesRole: true}}, refused: true},
					{name: "integer", sql: "alter " + command + " ib_reader in 7 database ib_database set search_path to pg_catalog", invalid: true},
				},
			},
			{
				name: "two_nullable_database_gaps", clause: "in %s database %s ib_database", arguments: "first_pad, second_pad", declaration: "declare first_pad integer; second_pad integer; ",
				alternatives: []templateRendering{
					{name: "both_null", sql: "alter " + command + " ib_reader in  database  ib_database set search_path to pg_catalog", want: []Statement{NoTable{ChangesRole: true}}, refused: true},
					{name: "first_null", sql: "alter " + command + " ib_reader in  database 11 ib_database set search_path to pg_catalog", invalid: true},
					{name: "second_null", sql: "alter " + command + " ib_reader in -7 database  ib_database set search_path to pg_catalog", invalid: true},
					{name: "neither_null", sql: "alter " + command + " ib_reader in -7 database 11 ib_database set search_path to pg_catalog", invalid: true},
				},
			},
		} {
			rows = append(rows, bodyRow{
				name: command + "_" + slot.name,
				sql:  inDo(slot.declaration + "begin execute format('alter " + command + " ib_reader " + slot.clause + " set search_path to pg_catalog', " + slot.arguments + "); end"),
				want: dynamic, readerOnly: true, refusal: keyword, renderings: slot.alternatives,
			})
		}
		rows = append(rows, bodyRow{
			name: command + "_safe_identifier_and_value_slots",
			sql:  inDo("begin execute format('alter " + command + " %I in database %I set statement_timeout = %L', 'ib_reader', 'ib_database', '30s'); end"),
			want: []Statement{NoTable{ChangesRole: true}}, readerOnly: true, refusal: "none",
			calls: []RelationName{{Name: "format"}},
			renderings: []templateRendering{
				{name: "plain", sql: "alter " + command + " ib_reader in database ib_database set statement_timeout = '30s'", want: []Statement{NoTable{ChangesRole: true}}},
				{name: "quoted", sql: "alter " + command + ` "Reader Name" in database "Data Base" set statement_timeout = '30s'`, want: []Statement{NoTable{ChangesRole: true}}},
				{name: "keyword_names", sql: "alter " + command + " database in database database set statement_timeout = '30s'", want: []Statement{NoTable{ChangesRole: true}}},
			},
		})
	}
	for _, row := range rows {
		name := row.name
		if name == "" {
			name = row.sql
		}
		t.Run(name, func(t *testing.T) {
			for _, rendered := range row.renderings {
				t.Run("rendered/"+rendered.name, func(t *testing.T) {
					if rendered.invalid {
						if _, err := parseTree(rendered.sql); err == nil {
							t.Fatalf("libpg_query accepts the independently rendered invalid alternative %q", rendered.sql)
						}
						return
					}
					got := readsAsLibpgQueryDoes(t, rendered.sql)
					requireStatements(t, rendered.sql, publicFacts(got), publicFacts(rendered.want))
					oracle, err := libpgQueryRead(rendered.sql)
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(oracle.calls, rendered.calls) {
						t.Errorf("libpg_query calls = %#v, want independently specified %#v", oracle.calls, rendered.calls)
					}
					calls := callsOf(t, rendered.sql)
					for _, required := range rendered.calls {
						if !slices.Contains(calls, required) {
							t.Errorf("ReadStatementsAndCalls calls = %#v, missing required PostgreSQL call %#v", calls, required)
						}
					}
					reading, err := ReadPieces(rendered.sql)
					if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
						t.Fatalf("ReadPieces = %#v, %v; want one complete rendered statement", reading, err)
					}
					piece := reading.Pieces[0]
					for _, required := range rendered.calls {
						if !slices.Contains(piece.Calls, required) || !slices.Contains(piece.ExecutedCalls, required) {
							t.Errorf("rendered calls = %#v, executed = %#v; missing required PostgreSQL call %#v", piece.Calls, piece.ExecutedCalls, required)
						}
					}
					refused := false
					for _, placed := range piece.Placed {
						why, fix := AnySizeRefusal(placed)
						if (why == "") != (fix == "") {
							t.Errorf("rendered refusal has no matching reason or remedy: %q; %q", why, fix)
						}
						refused = refused || why != ""
					}
					if refused != rendered.refused {
						t.Errorf("rendered refusal = %t, want %t", refused, rendered.refused)
					}
					if rendered.followed != nil {
						followed, err := FollowCalls(rendered.calls, func(call RelationName) []CreateFunction {
							for _, definition := range hidden {
								if call.Same(definition.Name) {
									return []CreateFunction{definition}
								}
							}
							return nil
						})
						if err != nil {
							t.Fatal(err)
						}
						var effects []Statement
						for _, effect := range followed {
							if !slices.Contains(rendered.calls, effect.Function) || effect.Template || effect.Retained {
								t.Errorf("followed effect = %#v, want the named callee's immediate literal body", effect)
							}
							effects = append(effects, effect.Statement)
						}
						requireStatements(t, rendered.sql, effects, rendered.followed)
					}
				})
			}
			want := row.want
			checkFacts := func(reader string, statements []Statement) {
				t.Helper()
				facts, expected := statements, want
				if row.targetLeaf != "" && len(statements) == 1 {
					if dml, ok := statements[0].(DML); ok {
						pattern := want[0].(DML)
						if len(dml.Conflicts) != 1 {
							t.Fatalf("%s read %#v, want exactly one conflict with its placeholder-bearing target", reader, dml)
						}
						dml.Conflicts = slices.Clone(dml.Conflicts)
						pattern.Conflicts = slices.Clone(pattern.Conflicts)
						dml.Conflicts[0].Target, pattern.Conflicts[0].Target = comparableTemplateConflictTargets(t, dml.Conflicts[0].Target, pattern.Conflicts[0].Target, row.targetLeaf, row.targetLiteral)
						facts, expected = []Statement{dml}, []Statement{pattern}
					}
				}
				if row.renderings != nil {
					requireStatements(t, reader+": "+row.sql, publicFacts(facts), publicFacts(expected))
				} else {
					requireStatements(t, reader+": "+row.sql, facts, expected)
				}
			}
			var got []Statement
			if row.readerOnly {
				var err error
				if got, err = ReadStatements(row.sql); err != nil {
					t.Fatal(err)
				}
			} else {
				got = readsAsLibpgQueryDoes(t, row.sql)
			}
			if row.refusal != "" {
				if len(got) != 1 {
					t.Fatalf("read %#v, want exactly one template outcome", got)
				}
				reading, err := ReadPieces(row.sql)
				if err != nil || len(reading.Pieces) != 1 {
					t.Fatalf("ReadPieces = %#v, %v; want one complete DO block", reading, err)
				}
				piece := reading.Pieces[0]
				if piece.Err != nil || len(piece.Placed) != 1 {
					t.Fatalf("DO block = %#v, want one placed template outcome", piece)
				}
				placed := piece.Placed[0]
				if !placed.InBody || !placed.Template {
					t.Errorf("template origin lost from placed statement: %#v", placed)
				}
				checkFacts("ReadPieces", []Statement{placed.Statement})
				withCalls, _, err := ReadStatementsAndCalls(row.sql)
				if err != nil {
					t.Fatal(err)
				}
				checkFacts("ReadStatementsAndCalls", withCalls)
				if len(withCalls) != 1 {
					t.Fatalf("ReadStatementsAndCalls = %#v, want exactly one template outcome", withCalls)
				}
				why, fix := AnySizeRefusal(placed)
				switch row.refusal {
				case "none":
					if why != "" || fix != "" {
						t.Errorf("safe identifier or data-value slot refused: %q; %q", why, fix)
					}
				default:
					requireTemplateRefusal(t, "template", placed, row.refusal)
					requireTemplateRefusal(t, "ReadStatementsAndCalls template", Placed{Statement: withCalls[0], InBody: true, Template: true}, row.refusal)
				}
			}
			checkFacts("ReadStatements", got)
			if row.calls != nil {
				if calls := callsOf(t, row.sql); !slices.Equal(calls, row.calls) {
					t.Errorf("ReadStatementsAndCalls calls = %#v, want %#v", calls, row.calls)
				}
				reading, err := ReadPieces(row.sql)
				if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
					t.Fatalf("ReadPieces = %#v, %v; want one complete body", reading, err)
				}
				if calls := reading.Pieces[0].Calls; !slices.Equal(calls, row.calls) {
					t.Errorf("ReadPieces calls = %#v, want %#v", calls, row.calls)
				}
			}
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
		if entries := unclassified(t, texts); len(entries) != 0 {
			t.Fatalf("statements the reader does not know, each to be classified with its libpg_query row:\n%s", strings.Join(entries, "\n"))
		}
	})
	t.Run("the embedded set and a refresh of a materialized view", func(t *testing.T) {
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
		{"truncate a, only b", []Statement{Truncate{Table: RelationName{Name: "a"}}, Truncate{Table: RelationName{Name: "b"}, Only: true}}},
		{"drop table if exists a, public.b cascade", []Statement{NoTable{DropKind: DropTable, Dropped: []RelationName{{Name: "a"}, {Name: "b"}}}}},
		{"drop type d", []Statement{NoTable{DropKind: DropType, Dropped: []RelationName{{Name: "d"}}}}},
		{"drop function if exists ib_f(int), s.ib_g()", []Statement{NoTable{DropKind: DropFunction, Dropped: []RelationName{{Name: "ib_f"}, {Schema: "s", Name: "ib_g"}}}}},
		{"drop view v", []Statement{NoTable{DropKind: DropView, Dropped: []RelationName{{Name: "v"}}}}},
		{"drop rule r on t", []Statement{NoTable{DropKind: DropOther}}},
		{"create role ib_reader nologin", []Statement{NoTable{role: true, ChangesRole: true}}},
		{"create user ib_login", []Statement{NoTable{role: true, ChangesRole: true}}},
		{"create user mapping for current_user server s", []Statement{Unclassified{}}},
		{"alter default privileges in schema public grant select on tables to ib_reader", []Statement{NoTable{}}},
		{"alter default privileges revoke all on tables from ib_reader", []Statement{NoTable{}}},
		{"create policy p on public.t for all to ib_reader using (true) with check (true)", []Statement{TableStatement{Kind: TablePolicy, Table: tbl}}},
		{"grant select (c, d) on t to ib_reader", []Statement{TableStatement{Kind: TableGrant, Table: tbl}}},
		{"revoke all on all tables in schema public from ib_reader", []Statement{TableStatement{Kind: TableRevoke}}},
		{"grant usage on schema public to ib_reader", []Statement{TableStatement{Kind: TableGrant}}},
		{"grant ib_reader to ib_login with inherit true, set false", []Statement{NoTable{role: true, ChangesRole: true}}},
		{"alter function ib_f(text) security definer", []Statement{AlterFunction{Function: RelationName{Name: "ib_f"}}}},
		{"alter function public.ib_f() set search_path = public, pg_temp", []Statement{AlterFunction{Function: RelationName{Name: "ib_f"}}}},
	}
	for _, row := range rows {
		t.Run(row.sql, func(t *testing.T) {
			requireStatements(t, row.sql, readsAsLibpgQueryDoes(t, row.sql), row.want)
		})
	}
	t.Run("call ib_p() calls ib_p", func(t *testing.T) {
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
			sql := inFunction(row.declare, row.body)
			got := readsAsLibpgQueryDoes(t, sql)
			if _, ok := got[0].(CreateFunction); !ok {
				t.Fatalf("%q reads %#v first, want its CreateFunction", sql, got)
			}
			requireStatements(t, sql, got[1:], row.want)
		})
	}
	t.Run("a trigger body's assignment to new and its return new", func(t *testing.T) {
		sql := "create function f() returns trigger language plpgsql as $f$ begin new.version = nextval('s'); return new; end $f$"
		got := readsAsLibpgQueryDoes(t, sql)
		requireStatements(t, sql, got[1:], nil)
	})
}

func TestReadStatementsReadsACreateFunctionAndTheNamesItsCallersCall(t *testing.T) {
	t.Parallel()
	t.Run("a create function", func(t *testing.T) {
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
			for _, call := range calledNames(t, sql) {
				if strings.HasPrefix(call, "%") {
					t.Fatalf("the calls of %q hold a placeholder call", sql)
				}
			}
		})
	}
	t.Run("FollowCalls refuses a placeholder call", func(t *testing.T) {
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
			if names := calledNames(t, sql); slices.Contains(names, "ib_k") {
				t.Fatalf("the calls of %q = %q, holding the function it defines or names", sql, names)
			}
		})
	}
	t.Run("each call libpg_query finds in a migration of the set", func(t *testing.T) {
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

func TestReadStatementsReservedWordsAreTheServersReservedKeywords(t *testing.T) {
	t.Parallel()
	server := serverKeywords(t, "catcode = 'R'")
	var reader []string
	for word := range reservedKeywords {
		reader = append(reader, word)
	}
	slices.Sort(reader)
	if !slices.Equal(reader, server) {
		t.Fatalf("the reader's reserved words %q, the server's %q", reader, server)
	}
}

func serverKeywords(t *testing.T, predicate string) []string {
	t.Helper()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	rows, err := conn.Query(ctx, "select word from pg_get_keywords() where "+predicate+" order by word")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var words []string
	for rows.Next() {
		var word string
		if err := rows.Scan(&word); err != nil {
			t.Fatal(err)
		}
		words = append(words, word)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return words
}

func TestReadStatementsPLReservedWordsMatchThePinnedParser(t *testing.T) {
	t.Parallel()
	path := os.Getenv("PG_MIGRATE_PL_RESERVED_KEYWORDS")
	if path == "" {
		t.Fatal("PG_MIGRATE_PL_RESERVED_KEYWORDS must name the pinned parser's PL reserved-keyword header")
	}
	if !filepath.IsAbs(path) {
		root := os.Getenv("RUNFILES_DIR")
		if root == "" {
			root = os.Getenv("TEST_SRCDIR")
		}
		if root == "" || !filepath.IsLocal(filepath.FromSlash(path)) {
			t.Fatalf("relative PG_MIGRATE_PL_RESERVED_KEYWORDS %q needs a runfiles root", path)
		}
		path = filepath.Join(root, filepath.FromSlash(path))
	}
	header, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, keywords, ok := strings.Cut(string(header), "static const char ReservedPLKeywords_kw_string[] =")
	if !ok {
		t.Fatal("the pinned parser header has no PL reserved-keyword string table")
	}
	keywords, _, ok = strings.Cut(keywords, ";")
	if !ok {
		t.Fatal("the pinned parser's PL reserved-keyword string table is incomplete")
	}
	var parserWords []string
	for _, match := range regexp.MustCompile(`"([a-z]+)(?:\\0)?"`).FindAllStringSubmatch(keywords, -1) {
		parserWords = append(parserWords, match[1])
	}
	if len(parserWords) == 0 {
		t.Fatal("the pinned parser's PL reserved-keyword string table contains no words")
	}
	var readerWords []string
	for word := range plReserved {
		readerWords = append(readerWords, word)
	}
	slices.Sort(readerWords)
	slices.Sort(parserWords)
	if !slices.Equal(readerWords, parserWords) {
		t.Fatalf("the reader's PL reserved words %q, the pinned parser's %q", readerWords, parserWords)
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
		f := definition(t, "create function ib_f(a int, b text default 'x') returns void language plpgsql as $$ begin null; end $$")
		if f.Args != "int4, text" {
			t.Fatalf("Args = %q, want int4, text", f.Args)
		}
	})
	t.Run("ReadFunctionBody", func(t *testing.T) {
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
		followed, err := FollowCalls([]RelationName{{Name: "ib_nowhere"}}, defines())
		if err != nil || len(followed) != 0 {
			t.Fatalf("FollowCalls = %#v, %v, want nothing read", followed, err)
		}
	})
	t.Run("a placeholder call", func(t *testing.T) {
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
		{`alter domain U&"d_any" add constraint d_any_pos check (value > 0)`, []Statement{AlterDomain{Domain: name("d_any"), movesNoName: true}}},
		{`alter domain public.U&"d_any" add constraint d_any_pos check (value > 0)`, []Statement{AlterDomain{Domain: name("d_any"), movesNoName: true}}},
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
		{"do $$ begin alter domain U&\"d_any\" add constraint d_any_pos check (value > 0); end $$", []Statement{AlterDomain{Domain: name("d_any"), movesNoName: true}}},
		{`select U&"set_config"('search_path', 'x', true)`, []Statement{DML{}, NoTable{Head: "set_config"}}},
	} {
		t.Run(row.sql, func(t *testing.T) {
			requireStatements(t, row.sql, readsAsLibpgQueryDoes(t, row.sql), row.want)
		})
	}
	t.Run("a dollar-quoted escape character after a comment, which libpg_query's parser refuses and PostgreSQL 18 reads", func(t *testing.T) {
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
