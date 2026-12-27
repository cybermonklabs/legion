package sqltree

import (
	"reflect"
	"slices"
	"testing"

	pgquery "github.com/wasilibs/go-pgquery"
)

func TestRelationUsesRetainColumnsAndCTEScope(t *testing.T) {
	for _, row := range []struct {
		name string
		sql  string
		want []RelationUse
	}{
		{
			"explicit join attribution",
			"select e.id, o.label from entries e join other o on o.id=e.id",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id", "label"}}},
		},
		{
			"CTE projection star",
			"with entries as (select id from other) select * from entries",
			[]RelationUse{{Table: "other", Columns: []string{"id"}}},
		},
		{
			"bare star also includes visible base relation",
			"with selected as (select id from entries) select * from selected join projects p on p.id=selected.id",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "projects", AllColumns: true}},
		},
		{
			"schema qualification escapes CTE shadow",
			"with entries as (select id from other) select e.label from public.entries e join entries c on c.id=e.id",
			[]RelationUse{{Table: "entries", Columns: []string{"id", "label"}}, {Table: "other", Columns: []string{"id"}}},
		},
		{
			"nonrecursive CTE body sees base of same name",
			"with entries as (select id from entries) select * from entries",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}},
		},
		{
			"sibling CTE outputs",
			"with selected as (select id from entries), named as (select name from other) select selected.id from selected join named on true",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"name"}}},
		},
		{
			"later sibling is not visible in earlier body",
			"with selected as (select id from entries), entries as (select id from other) select * from selected",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}},
		},
		{
			"unused CTE body remains a dependency",
			"with unused as (select label from entries) select p.id from projects p",
			[]RelationUse{{Table: "entries", Columns: []string{"label"}}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"recursive body is read without expanding self reference",
			"with recursive selected(id) as (select id from entries union all select e.id from selected s join other e on e.parent_id=s.id) select * from selected",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id", "parent_id"}}},
		},
		{
			"nested CTE does not escape its query",
			"select p.id from projects p where exists (with projects as (select id from entries) select * from projects)",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"nested base star stays local",
			"select p.id from projects p where exists (select * from entries e where e.project_id=p.id)",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"derived star retains projection dependencies",
			"select d.* from (select e.id from entries e) d join projects p on p.id=d.id",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"derived column aliases retain projection dependencies",
			"select * from (select id from entries) d(renamed)",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}},
		},
		{
			"known local unqualified output shadows outer columns",
			"select p.id from projects p where exists (select name from (select e.label as name from entries e) local_names)",
			[]RelationUse{{Table: "entries", Columns: []string{"label"}}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"qualified correlation retains outer column",
			"select p.id from projects p where exists (select e.id from entries e where e.label=p.name)",
			[]RelationUse{{Table: "entries", Columns: []string{"id", "label"}}, {Table: "projects", Columns: []string{"id", "name"}}},
		},
		{
			"empty local range resolves correlation outward",
			"select p.id from projects p where exists (select name)",
			[]RelationUse{{Table: "projects", Columns: []string{"id", "name"}}},
		},
		{
			"local row alias does not hide a possible outer column",
			"select p.id from projects p where exists (select name from entries name)",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "projects", Columns: []string{"id", "name"}}},
		},
		{
			"qualified alias shadow is lexical",
			"select p.id from projects p where exists (select p.name from entries p)",
			[]RelationUse{{Table: "entries", Columns: []string{"name"}}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"union branches have independent aliases",
			"select p.id from projects p union all select p.name from entries p",
			[]RelationUse{{Table: "entries", Columns: []string{"name"}}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"unqualified join remains ambiguous",
			"select name from entries e join projects p on p.id=e.project_id",
			[]RelationUse{{Table: "entries", Columns: []string{"name", "project_id"}}, {Table: "projects", Columns: []string{"id", "name"}}},
		},
		{
			"unknown local columns retain possible outer correlation",
			"select p.id from projects p where exists (select 1 from entries e where name <> '')",
			[]RelationUse{{Table: "entries", Columns: []string{"name"}}, {Table: "projects", Columns: []string{"id", "name"}}},
		},
		{
			"spelled qualified base whole row",
			"select spelled.* from public.pull_request_heads spelled",
			[]RelationUse{{Table: "pull_request_heads", AllColumns: true}},
		},
		{
			"bare alias whole row",
			"select row_to_json(e), p.id from entries e join projects p on p.id=e.project_id",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "projects", Columns: []string{"e", "id"}}},
		},
		{
			"qualified composite field retains owning column",
			"select (e.payload).name from entries e join projects p on p.id=e.project_id",
			[]RelationUse{{Table: "entries", Columns: []string{"payload", "project_id"}}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"base column aliases are conservative only for their base",
			"select e.renamed, p.id from entries e(renamed) join projects p on true",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"using columns belong to joined inputs",
			"select p.key from entries e join other o using(id), projects p",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"key"}}},
		},
		{
			"natural join uncertainty stays with operands",
			"select p.id from entries natural join other, projects p",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "other", AllColumns: true}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"join alias uncertainty stays with operands",
			"select j.id, p.key from (entries e join other o using(id)) j, projects p",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "other", AllColumns: true}, {Table: "projects", Columns: []string{"key"}}},
		},
		{
			"lateral function uses preceding range",
			"select p.id from projects p cross join lateral unnest(p.tags) as named(tag)",
			[]RelationUse{{Table: "projects", Columns: []string{"id", "tags"}}},
		},
		{
			"lateral subquery binds its alias after its body",
			"select p.id, a.name from projects p join lateral (select a.name from artifacts a where a.project_id=p.id) a on true",
			[]RelationUse{{Table: "artifacts", Columns: []string{"name", "project_id"}}, {Table: "projects", Columns: []string{"id"}}},
		},
		{
			"XML table expressions retain owning columns",
			"select p.id from projects p cross join xmltable('/row' passing p.body columns name pg_catalog.text) x",
			[]RelationUse{{Table: "projects", Columns: []string{"body", "id"}}},
		},
		{
			"row locking names an existing alias",
			"select p.id from projects p for update of p",
			[]RelationUse{{Table: "projects", Columns: []string{"id"}}},
		},
		{
			"using alias keeps only joined inference columns",
			"select paired.id, p.key from entries e join other o using(id) as paired, projects p",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"key"}}},
		},
		{
			"renamed prefix does not invent remaining derived names",
			"select p.id from projects p where exists (select name from (select e.label, e.id as name from entries e) d(renamed))",
			[]RelationUse{{Table: "entries", Columns: []string{"id", "label"}}, {Table: "projects", Columns: []string{"id", "name"}}},
		},
		{
			"insert target and conflict update",
			"insert into entries(id) values(1) on conflict(id) do update set label='text'",
			[]RelationUse{{Table: "entries", Columns: []string{"id", "label"}}},
		},
		{
			"named conflict constraint conservatively keeps whole target",
			"insert into entries(id) values(1) on conflict on constraint entries_pkey do nothing",
			[]RelationUse{{Table: "entries", AllColumns: true}},
		},
		{
			"conflict inference belongs to target rather than source",
			"insert into entries(id) select s.id from other s where true on conflict (lookup) where active do update set label=excluded.label",
			[]RelationUse{{Table: "entries", Columns: []string{"active", "id", "label", "lookup"}}, {Table: "other", Columns: []string{"id"}}},
		},
		{
			"excluded bare whole row keeps target",
			"insert into entries(id) values(1) on conflict(id) do update set label=row_to_json(excluded)",
			[]RelationUse{{Table: "entries", AllColumns: true}},
		},
		{
			"columnless insert and source star",
			"insert into entries select * from other",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "other", AllColumns: true}},
		},
		{
			"source star does not expand explicit insert target",
			"insert into entries(id) select * from other",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "other", AllColumns: true}},
		},
		{
			"insert target ignores CTE shadow",
			"with entries as (select id from other) insert into entries(id) select id from entries",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}},
		},
		{
			"update targets stay on target relation",
			"update entries e set label=o.name from other o where o.id=e.id",
			[]RelationUse{{Table: "entries", Columns: []string{"id", "label"}}, {Table: "other", Columns: []string{"id", "name"}}},
		},
		{
			"merge targets stay on target relation",
			"merge into entries e using other o on e.id=o.id when matched then update set label=o.name when not matched then insert (id,label) values (o.id,o.name)",
			[]RelationUse{{Table: "entries", Columns: []string{"id", "label"}}, {Table: "other", Columns: []string{"id", "name"}}},
		},
		{
			"merge columnless insert expands only target",
			"merge into entries e using other o on e.id=o.id when not matched then insert values (o.id,o.name)",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "other", Columns: []string{"id", "name"}}},
		},
		{
			"copy explicit columns",
			"copy entries(id,label) from stdin",
			[]RelationUse{{Table: "entries", Columns: []string{"id", "label"}}},
		},
		{
			"copy without columns",
			"copy entries to stdout",
			[]RelationUse{{Table: "entries", AllColumns: true}},
		},
		{
			"copy query retains derived projection",
			"copy (with selected as (select id from entries) select * from selected) to stdout",
			[]RelationUse{{Table: "entries", Columns: []string{"id"}}},
		},
		{
			"delete returning star includes visible using relation",
			"delete from entries e using projects p where p.id=e.project_id returning *",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "projects", AllColumns: true}},
		},
		{
			"public composite type keeps whole row",
			"select null::public.entries",
			[]RelationUse{{Table: "entries", AllColumns: true}},
		},
		{
			"static regclass keeps relation",
			"select 'public.entries'::regclass",
			[]RelationUse{{Table: "entries", AllColumns: true}},
		},
		{
			"static object call keeps relation",
			"select nextval('public.entries')",
			[]RelationUse{{Table: "entries", AllColumns: true}},
		},
		{
			"DDL target keeps whole row",
			"alter table entries drop column label",
			[]RelationUse{{Table: "entries", AllColumns: true}},
		},
		{
			"index columns belong to indexed relation",
			"create index entries_lookup on entries (id) include (label)",
			[]RelationUse{{Table: "entries", Columns: []string{"id", "label"}}},
		},
		{
			"view query retains derived projection",
			"create view entries as with selected as (select id from other) select * from selected",
			[]RelationUse{{Table: "entries", AllColumns: true}, {Table: "other", Columns: []string{"id"}}},
		},
		{
			"vacuum column names remain attributed",
			"analyze entries(label)",
			[]RelationUse{{Table: "entries", Columns: []string{"label"}}},
		},
		{
			"vacuum without columns retains relation only",
			"vacuum entries",
			[]RelationUse{{Table: "entries"}},
		},
		{
			"other schemas still bind without public dependencies",
			"select p.id from projects p join private.entries e on e.id=p.id",
			[]RelationUse{{Table: "projects", Columns: []string{"id"}}},
		},
		{
			"an object id prints its name",
			"select l.relation::regclass::text from pg_catalog.pg_locks l join projects p on p.id=l.pid",
			[]RelationUse{{Table: "projects", Columns: []string{"id"}}, {Table: "text", AllColumns: true}},
		},
		{
			"a list of object ids prints names",
			"select r, r::regclass::text, $2::oid::regclass from unnest($1::oid[]) r",
			[]RelationUse{{Table: "oid", AllColumns: true}, {Table: "text", AllColumns: true}},
		},
		{
			"a constant query of a text search count",
			"select word from ts_stat(format('select name from projects where id = %1$L', $1::text))",
			[]RelationUse{{Table: "projects", Columns: []string{"id", "name"}}, {Table: "text", AllColumns: true}},
		},
		{
			"a dropped table",
			"drop table if exists public.entries",
			[]RelationUse{{Table: "entries", AllColumns: true}},
		},
		{
			"a dropped trigger's table",
			"drop trigger if exists noted on public.entries",
			[]RelationUse{{Table: "entries", AllColumns: true}},
		},
		{
			"a server setting",
			"alter system reset log_min_duration_statement",
			nil,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			parsed, err := pgquery.Parse(row.sql)
			if err != nil {
				t.Fatal(err)
			}
			tree := parsed.Stmts[0].Stmt.ProtoReflect()
			uses, err := RelationUses(tree)
			if err != nil || !reflect.DeepEqual(uses, row.want) {
				t.Fatalf("relation dependencies = %+v, %v; want %+v", uses, err, row.want)
			}
		})
	}
}

func TestRelationUsesOfStatementsThatNameNoTable(t *testing.T) {
	for _, sql := range []string{
		"create extension if not exists pg_textsearch with schema public", "alter extension vector update to '0.8.7'",
		"create database entries template projects", "alter database entries set jit to off", "alter database entries refresh collation version", "drop database if exists entries",
		"create role entries login password 'projects'", "alter role entries nologin", "alter role entries set statement_timeout to 0", "grant entries to projects", "drop role entries",
		"create tablespace entries location '/tmp/projects'", "alter tablespace entries set (seq_page_cost = 1)", "drop tablespace entries",
		"checkpoint", "load 'entries'", "set constraints all deferred", "deallocate entries", "fetch 10 from entries", "close entries",
	} {
		t.Run(sql, func(t *testing.T) {
			parsed, err := pgquery.Parse(sql)
			if err != nil {
				t.Fatal(err)
			}
			if uses, err := RelationUses(parsed.ProtoReflect()); err != nil || len(uses) != 0 {
				t.Fatalf("relation dependencies = %+v, %v; want none", uses, err)
			}
		})
	}
}

func TestRelationUsesKeepIndependentAlternativesAndStatements(t *testing.T) {
	for _, row := range []struct {
		sql  string
		want []RelationUse
	}{
		{"with selected as (select id from entries) select * from selected", []RelationUse{{Table: "entries", Columns: []string{"id"}}}},
		{"select p.id from projects p", []RelationUse{{Table: "projects", Columns: []string{"id"}}}},
		{"with projects as (select name from entries) select * from projects; select p.id from projects p", []RelationUse{{Table: "entries", Columns: []string{"name"}}, {Table: "projects", Columns: []string{"id"}}}},
		{"select * from entries; select p.id from projects p", []RelationUse{{Table: "entries", AllColumns: true}, {Table: "projects", Columns: []string{"id"}}}},
	} {
		t.Run(row.sql, func(t *testing.T) {
			parsed, err := pgquery.Parse(row.sql)
			if err != nil {
				t.Fatal(err)
			}
			uses, err := RelationUses(parsed.ProtoReflect())
			if err != nil || !reflect.DeepEqual(uses, row.want) {
				t.Fatalf("relation dependencies = %+v, %v; want %+v", uses, err, row.want)
			}
		})
	}
}

func TestRelationUsesProjectsNameAdmissionReversesWithScopedRead(t *testing.T) {
	for _, row := range []struct {
		sql  string
		want bool
	}{
		{"with selected as (select id from entries) select selected.* from selected join projects p on p.id=selected.id", false},
		{"with selected as (select id from entries) select selected.* from selected join projects p on p.id=selected.id and p.name <> ''", true},
		{"select p.id from projects p where exists (select * from entries e where e.project_id=p.id)", false},
		{"select p.id from projects p where exists (select * from entries e where e.project_id=p.id and p.name <> '')", true},
		{"select p.id from projects p where exists (select name from (select e.label as name from entries e) local_names)", false},
	} {
		t.Run(row.sql, func(t *testing.T) {
			parsed, err := pgquery.Parse(row.sql)
			if err != nil {
				t.Fatal(err)
			}
			uses, err := RelationUses(parsed.Stmts[0].Stmt.ProtoReflect())
			got := slices.ContainsFunc(uses, func(use RelationUse) bool {
				return use.Table == "projects" && (use.AllColumns || slices.Contains(use.Columns, "name"))
			})
			if err != nil || got != row.want {
				t.Fatalf("projects.name dependency = %t, %v; want %t", got, err, row.want)
			}
		})
	}
}

func TestRelationUsesRefuseUnresolvedExecution(t *testing.T) {
	for _, sql := range []string{
		"select query_to_xml('select name from projects', true, false, '')",
		"select dblink('connection', 'select name from projects')",
		"select dblink_exec('connection', 'update projects set name = name')",
		"execute selected_query",
		"call refresh_projects()",
		"select $1::regclass",
		"select r::regclass from unnest($1::text[]) r",
		"select n::regclass from (values ('projects')) v(n)",
		"select word from ts_stat($1)",
		"select word from ts_stat(format('select name from %I', $1::text))",
		"select ts_rewrite($1, 'select id, name from projects')",
		"select nextval($1)",
		"select p.id from projects p for update of p; call refresh_projects()",
		"refresh materialized view entries",
		"alter extension vector add table entries",
		"comment on table entries is 'the entries'",
		"grant select (id) on entries to reader",
		"alter table entries rename column label to title",
		"reindex index entries_label",
		"alter sequence entries_id_seq owned by entries.id",
		"create schema archive create table entries (label text)",
	} {
		t.Run(sql, func(t *testing.T) {
			parsed, err := pgquery.Parse(sql)
			if err != nil {
				t.Fatal(err)
			}
			tree := parsed.ProtoReflect()
			if _, err := RelationUses(tree); err == nil {
				t.Fatal("unresolved execution returned known relation dependencies")
			}
		})
	}
}
