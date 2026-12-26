package store

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestAddedMigrationsFixtureTransfersTOCLikeIndexNames(t *testing.T) {
	t.Parallel()
	requireFixtureDumpRoundTrip(t, `create table transfer_t (a integer primary key);
insert into transfer_t values (1);
create index "ix COMMENT - EXTENSION x" on transfer_t (a);
comment on index "ix COMMENT - EXTENSION x" is 'the index and its comment survive';
`)
}

func TestAddedMigrationsFixtureTransfersOriginalIndexAttributes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
	}{
		{name: "indexed column", sql: `create table transfer_t (c integer primary key, v text);
insert into transfer_t values (1, 'kept');
create index transfer_label_idx on transfer_t (v);
alter table transfer_t rename column v to label;
`},
		{name: "swap and temporary collision", sql: `create table transfer_t (a integer, b text, c bigint, __dispatch_index_attribute_1 integer);
insert into transfer_t values (1, 'two', 3, 4);
create index transfer_swap_idx on transfer_t (a, b, c) include (__dispatch_index_attribute_1);
alter table transfer_t rename column a to moved;
alter table transfer_t rename column b to a;
alter table transfer_t rename column c to b;
alter table transfer_t rename column moved to c;
`},
		{name: "partitioned and leaf indexes", sql: `create table transfer_t (c integer, v text) partition by range (c);
create table transfer_leaf_a partition of transfer_t for values from (0) to (10);
create table transfer_leaf_b partition of transfer_t for values from (10) to (20);
insert into transfer_t values (1, 'kept'), (11, 'also kept');
create index transfer_label_idx on transfer_t (v, c);
alter table transfer_t rename column v to label;
alter table transfer_t rename column c to renamed_c;
`},
		{name: "independent partition index names", sql: `create table transfer_t (c integer, label text) partition by range (c);
create table transfer_leaf (c integer, v text);
insert into transfer_leaf values (1, 'kept');
create index transfer_leaf_idx on transfer_leaf (v, c);
alter table transfer_leaf rename column v to label;
create index transfer_label_idx on only transfer_t (label, c);
alter table transfer_t attach partition transfer_leaf for values from (0) to (10);
`},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireFixtureDumpRoundTrip(t, row.sql)
		})
	}
}

func TestAddedMigrationsFixtureRejectsMissingOrTamperedIndexMetadata(t *testing.T) {
	t.Parallel()
	set := craftedSet(map[string]string{"0001_transfer.up.sql": `create table transfer_t (c integer primary key, v text);
insert into transfer_t values (1, 'kept');
create index transfer_label_idx on transfer_t (v, c);
alter table transfer_t rename column v to label;
`})
	admin := isolatedTemplateAdmin(t)
	base := newFixtureBaseOn(t, admin, set, nil, false)
	dump := dumpSeededFixture(t, base)
	original := readSeededTemplateMade(t, dump)
	for _, row := range []struct {
		name string
		edit func(*seededTemplateMade)
	}{
		{name: "missing metadata", edit: func(w *seededTemplateMade) { w.IndexAttributes = nil }},
		{name: "missing index", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes = w.IndexAttributes.Indexes[:1] }},
		{name: "missing parents", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Parents = nil }},
		{name: "wrong index", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Index = "missing" }},
		{name: "wrong table", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Table = "missing" }},
		{name: "wrong partition", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Partition = true }},
		{name: "missing attribute", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Attributes = nil }},
		{name: "wrong number", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Attributes[0].Number = 30 }},
		{name: "wrong kind", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Kind = "I" }},
		{name: "wrong type", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Attributes[0].Type = "boolean" }},
		{name: "wrong collation", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Attributes[0].Collation = "missing" }},
		{name: "wrong inheritance", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Attributes[0].Inherited = 1 }},
		{name: "wrong definition", edit: func(w *seededTemplateMade) { w.IndexAttributes.Indexes[0].Definition += " tampered" }},
		{name: "wrong parent", edit: func(w *seededTemplateMade) {
			w.IndexAttributes.Indexes[0].Parents = []templateIndexParent{{Schema: "public", Index: "missing", Sequence: 1}}
		}},
		{name: "duplicate name", edit: func(w *seededTemplateMade) {
			index := &w.IndexAttributes.Indexes[0]
			index.Attributes[1].Name = index.Attributes[0].Name
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			encoded, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			var changed seededTemplateMade
			if err := json.Unmarshal(encoded, &changed); err != nil {
				t.Fatal(err)
			}
			row.edit(&changed)
			encoded, err = json.Marshal(changed)
			if err != nil {
				t.Fatal(err)
			}
			directory := t.TempDir()
			altered := filepath.Join(directory, "base.dump")
			if err := os.Symlink(dump, altered); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "base.keys"), encoded, 0o600); err != nil {
				t.Fatal(err)
			}
			destination := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
			u, err := url.Parse(destination)
			if err != nil {
				t.Fatal(err)
			}
			_, _, _, err = restoreSeededTemplateError(t, admin, strings.TrimPrefix(u.Path, "/"), set, altered)
			if err == nil || !strings.Contains(err.Error(), "index attribute metadata") {
				t.Fatalf("tampered metadata restored without its structural refusal: %v", err)
			}
			conn, err := pgx.Connect(t.Context(), destination)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			var attribute string
			if err := conn.QueryRow(t.Context(), `select attname::text from pg_attribute
				where attrelid = 'transfer_label_idx'::regclass and attnum = 1`).Scan(&attribute); err != nil {
				t.Fatal(err)
			}
			if attribute != "label" {
				t.Errorf("invalid metadata changed the restored index attribute to %q before refusing it", attribute)
			}
		})
	}
}

func TestAddedMigrationsFixtureRoutesDiscardedGINCleanup(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"select gin_clean_pending_list('transfer_search_idx')",
		"select pg_catalog.gin_clean_pending_list('public.transfer_search_idx')",
		"select gin_clean_pending_list('transfer_search_idx'::regclass)",
		"select pg_catalog.gin_clean_pending_list(cast('transfer_search_idx' as pg_catalog.regclass))",
	} {
		t.Run(sql, func(t *testing.T) {
			if route := readTemplateMigrationRoute(sql); route.isolated || route.addedIsolated {
				t.Fatalf("a discarded standalone GIN cleanup selected private replay: %#v", route)
			}
		})
	}
}

func TestAddedMigrationsFixtureTransfersDiscardedGINCleanup(t *testing.T) {
	t.Parallel()
	requireFixtureDumpRoundTrip(t, `create table transfer_t (c integer primary key, document tsvector);
create index transfer_search_idx on transfer_t using gin (document pg_catalog.tsvector_ops) with (fastupdate = on);
insert into transfer_t values (1, 'alpha beta'::tsvector), (2, 'beta gamma'::tsvector), (3, 'delta'::tsvector);
alter index transfer_search_idx set (fastupdate = off);
alter table transfer_t rename column document to words;
select gin_clean_pending_list('transfer_search_idx');
`, fixtureDumpRoundTripChecks{
		setup: func(t *testing.T, q *pgx.Conn) {
			if _, err := q.Exec(t.Context(), `alter index transfer_search_idx set (fastupdate = on);
insert into transfer_t values (4, 'alpha beta gamma'::tsvector);
alter index transfer_search_idx set (fastupdate = off);`); err != nil {
				t.Fatal(err)
			}
			var removed int64
			if err := q.QueryRow(t.Context(), "select gin_clean_pending_list('transfer_search_idx')").Scan(&removed); err != nil {
				t.Fatal(err)
			}
			if removed <= 0 {
				t.Fatalf("the GIN cleanup removed %d pending pages; want a populated pending list", removed)
			}
		},
		check: func(t *testing.T, q pgmigrate.Querier) {
			var beta, gammaWithoutAlpha []int32
			if err := q.QueryRow(t.Context(), `select array_agg(c order by c) from transfer_t
				where words @@ 'beta'::tsquery`).Scan(&beta); err != nil {
				t.Fatal(err)
			}
			if err := q.QueryRow(t.Context(), `select array_agg(c order by c) from transfer_t
				where words @@ 'gamma & !alpha'::tsquery`).Scan(&gammaWithoutAlpha); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(beta, []int32{1, 2, 4}) || !slices.Equal(gammaWithoutAlpha, []int32{2}) {
				t.Errorf("GIN search results differ: beta=%v, gamma without alpha=%v", beta, gammaWithoutAlpha)
			}
		},
	})
}

func TestAddedMigrationsFixtureIsolatesUnprovedGINCleanup(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"insert into counts select gin_clean_pending_list('transfer_search_idx')",
		"do $$ begin if gin_clean_pending_list('transfer_search_idx') > 0 then insert into counts values (1); end if; end $$",
		"select gin_clean_pending_list('transfer_search_idx') + 1",
		"select coalesce(gin_clean_pending_list('transfer_search_idx'), 0)",
		"select gin_clean_pending_list('transfer_search_idx')::text",
		"select (select gin_clean_pending_list('transfer_search_idx'))",
		"create function cleanup() returns bigint language sql as $$ select gin_clean_pending_list('transfer_search_idx') $$",
		"create procedure cleanup() language plpgsql as $$ begin perform gin_clean_pending_list('transfer_search_idx'); end $$",
		"select gin_clean_pending_list(current_setting('application_name')::regclass)",
		"select gin_clean_pending_list('transfer_' || 'search_idx')",
		"select gin_clean_pending_list($1)",
		"select gin_clean_pending_list(null)",
		"select gin_clean_pending_list(1)",
		"select gin_clean_pending_list('')",
		"select gin_clean_pending_list()",
		"select gin_clean_pending_list(*)",
		"select gin_clean_pending_list('transfer_search_idx', 1)",
		"select gin_clean_pending_list(index_name => 'transfer_search_idx')",
		"select gin_clean_pending_list(variadic array['transfer_search_idx'])",
		"select gin_clean_pending_list('transfer_search_idx'::text)",
		"select gin_clean_pending_list('transfer_search_idx'::oid)",
		"select gin_clean_pending_list('transfer_search_idx'::public.regclass)",
		"select gin_clean_pending_list('transfer_search_idx'::other.regclass)",
		"select gin_clean_pending_list('transfer_search_idx'::regclass[])",
		"select gin_clean_pending_list('transfer_search_idx'::regclass(1))",
		"select gin_clean_pending_list('transfer_search_idx'::text::regclass)",
		"select gin_clean_pending_list('transfer_search_idx'::regclass::regclass)",
		"select public.gin_clean_pending_list('transfer_search_idx')",
		"select gin_clean_pending_list('transfer_search_idx') from transfer_t",
		"with q as (select 1) select gin_clean_pending_list('transfer_search_idx')",
		"select gin_clean_pending_list('transfer_search_idx') into cleanup_count",
		"select gin_clean_pending_list('transfer_search_idx') where true",
		"select gin_clean_pending_list('transfer_search_idx'), 1",
		"select gin_clean_pending_list('transfer_search_idx') as removed",
		"select distinct gin_clean_pending_list('transfer_search_idx')",
		"select gin_clean_pending_list(distinct 'transfer_search_idx')",
		"select gin_clean_pending_list('transfer_search_idx' order by 1)",
		"select gin_clean_pending_list('transfer_search_idx') within group (order by 1)",
		"select gin_clean_pending_list('transfer_search_idx') filter (where true)",
		"select gin_clean_pending_list('transfer_search_idx') over ()",
		"select gin_clean_pending_list('transfer_search_idx') group by 1",
		"select gin_clean_pending_list('transfer_search_idx') having true",
		"select gin_clean_pending_list('transfer_search_idx') window w as ()",
		"select gin_clean_pending_list('transfer_search_idx') order by 1",
		"select gin_clean_pending_list('transfer_search_idx') limit 1",
		"select gin_clean_pending_list('transfer_search_idx') offset 0",
		"select gin_clean_pending_list('transfer_search_idx') for update",
		"select gin_clean_pending_list('transfer_search_idx') union all select 1",
		"create operator class cleanup_ops for type tsvector using gin as operator 1 @@ (tsvector, tsquery); select gin_clean_pending_list('transfer_search_idx'); drop operator class cleanup_ops using gin",
		"create operator family cleanup_ops using gin; select gin_clean_pending_list('transfer_search_idx'); drop operator family cleanup_ops using gin",
		"create extension unproved_extension; select gin_clean_pending_list('transfer_search_idx')",
		"select gin_clean_pending_list('transfer_search_idx'); select query_to_xml('select gin_clean_pending_list(''transfer_search_idx'')', false, false, '')",
		"create function nested_query() returns xml language sql as $$ select query_to_xml('select gin_clean_pending_list(''transfer_search_idx'')', false, false, '') $$; select gin_clean_pending_list('transfer_search_idx')",
	} {
		t.Run(sql, func(t *testing.T) {
			route := readTemplateMigrationRoute(sql)
			if !route.isolated || !route.addedIsolated {
				t.Fatalf("an unproved GIN cleanup selected shared execution: %#v", route)
			}
			base := []pgmigrate.Migration{{Version: 1, SQL: "create table transfer_t (c integer)"}}
			head := append(slices.Clone(base), pgmigrate.Migration{Version: 2, SQL: sql})
			if !templateMigrationsRoute(base, head).isolated {
				t.Fatal("an unproved GIN cleanup in an added migration selected shared execution")
			}
		})
	}
}

func TestAddedMigrationsFixtureIsolatesOpaqueQueryCalls(t *testing.T) {
	t.Parallel()
	const opaque = `select pg_catalog.query_to_xml('select pg_catalog.set_config(''role'', ''pg_database_owner'', true)', false, false, '');
create table public.ib_owner (a integer);
select pg_catalog.query_to_xml('select pg_catalog.set_config(''role'', ''none'', true)', false, false, '');
insert into ib_owner values (1);
`
	for _, schema := range []string{"", "pg_catalog.", "public.", "other."} {
		for _, name := range pgmigrate.QueryFunctions() {
			for _, row := range []struct {
				sql       string
				discarded bool
			}{
				{sql: "select " + schema + name + "('select 1', false, false, '')"},
				{sql: "select " + schema + name + "('transfer_search_idx')", discarded: name == "gin_clean_pending_list" && (schema == "" || schema == "pg_catalog.")},
				{sql: "create function opaque_query() returns void language plpgsql as $$ begin perform " + schema + name + "('select 1', false, false, ''); end $$"},
				{sql: "create procedure opaque_query() language plpgsql as $$ begin perform " + schema + name + "('select 1', false, false, ''); end $$"},
			} {
				want := schema != "other." && !row.discarded
				if route := readTemplateMigrationRoute(row.sql); route.isolated != want || route.addedIsolated != want {
					t.Errorf("opaque call routing for %s: private=%t, added private=%t; want %t", row.sql, route.isolated, route.addedIsolated, want)
				}
			}
		}
	}
	set := craftedSet(map[string]string{"0001_opaque.up.sql": opaque})
	source := newFixtureBaseOn(t, isolatedTemplateAdmin(t), set, nil, true)
	dump := dumpSeededFixture(t, source)
	for _, supplied := range []bool{false, true} {
		t.Run(fmt.Sprintf("base supplied dump=%t", supplied), func(t *testing.T) {
			input := ""
			if supplied {
				input = dump
			}
			template := seededTemplateOf(t, "opaque role selection", set, input, nil)
			if !template.isolated || template.restored {
				t.Fatal("the opaque query selected shared-cluster execution or dump restoration")
			}
			store := openCountingCopy(t, template.admin, template.name)
			var owner string
			var values []int32
			if err := store.Pool.QueryRow(t.Context(), `select pg_get_userbyid(relowner),
				(select array_agg(a order by a) from ib_owner) from pg_class where oid = 'ib_owner'::regclass`).Scan(&owner, &values); err != nil {
				t.Fatal(err)
			}
			if owner != "pg_database_owner" || !slices.Equal(values, []int32{1}) {
				t.Errorf("opaque role selection lost its source state: owner=%q rows=%v", owner, values)
			}
		})
	}
	base := craftedSet(map[string]string{"0001_base.up.sql": "create table t (c integer); insert into t values (1);"})
	baseMigrations, err := pgmigrate.LoadBuilt(base, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	head, err := pgmigrate.LoadBuilt(craftedSet(fsFiles(base), map[string]string{"0002_opaque.up.sql": opaque}), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if !templateMigrationsRoute(baseMigrations, head).isolated {
		t.Fatal("an opaque query in an added migration selected shared execution")
	}
	template := seededTemplateOf(t, "an opaque-query addition", base, "", head)
	if !template.isolated {
		t.Fatal("the added opaque-query consumer touched the shared cluster")
	}
	requireFixtureDumpRoundTrip(t, "create table transfer_t (a integer); insert into transfer_t values (1); update transfer_t set a = a + 1;")
}
