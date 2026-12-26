package store

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestAddedMigrationsFixtureRouteUsesClosedTransferContracts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		sql      string
		isolated bool
	}{
		{sql: "set local role pg_database_owner", isolated: true},
		{sql: "set session role pg_database_owner", isolated: true},
		{sql: "reset role", isolated: true},
		{sql: "set session authorization default", isolated: true},
		{sql: "reset session authorization", isolated: true},
		{sql: "reset all", isolated: true},
		{sql: "select set_config('role', 'pg_database_owner', true)", isolated: true},
		{sql: "comment on extension plpgsql is 'required'", isolated: true},
		{sql: "comment on table t is 'extension role owner to'"},
		{sql: "alter table t owner to current_user", isolated: true},
		{sql: "alter view v owner to current_user", isolated: true},
		{sql: "alter sequence q owner to current_user", isolated: true},
		{sql: "alter extension vector update to '0.8.6'", isolated: true},
		{sql: "alter extension vector update to '" + vectorUpdateTarget + "'"},
		{sql: "create extension vector version '0.8.6'", isolated: true},
		{sql: "create extension vector version '" + vectorUpdateTarget + "'"},
		{sql: "create extension vector"},
		{sql: "create extension btree_gin"},
		{sql: "create extension pg_textsearch"},
		{sql: "create extension unproved_extension", isolated: true},
		{sql: "alter sequence q owned by t.c"},
		{sql: "alter sequence q restart with 9", isolated: true},
		{sql: "alter table t set (fillfactor = 90)"},
		{sql: "alter table t add column k integer"},
		{sql: "alter default privileges grant select on tables to public", isolated: true},
		{sql: "alter table t rename column c to renamed"},
		{sql: "alter table t rename column c to renamed; set local role pg_database_owner", isolated: true},
		{sql: "alter table t rename column c to renamed; alter table t owner to current_user", isolated: true},
		{sql: "alter table t rename column c to renamed; create materialized view v as select 1", isolated: true},
		{sql: "select pg_catalog.query_to_xml('select 1', false, false, '')", isolated: true},
		{sql: "create function opaque_query() returns xml language sql as $$ select query_to_xml('select 1', false, false, '') $$", isolated: true},
		{sql: "create procedure opaque_query() language sql as $$ select pg_catalog.query_to_xml('select 1', false, false, '') $$", isolated: true},
		{sql: "insert into t values (1); update t set c = 2; delete from t where c = 2"},
	} {
		t.Run(row.sql, func(t *testing.T) {
			got := templateMigrationRoutes.get(row.sql, readTemplateMigrationRoute)
			if got.isolated != row.isolated {
				t.Errorf("private replay=%t; want %t", got.isolated, row.isolated)
			}
		})
	}
	for _, statement := range []pgmigrate.Statement{
		pgmigrate.NoTable{}, pgmigrate.TableStatement{}, pgmigrate.Unclassified{},
		pgmigrate.TableStatement{Kind: pgmigrate.TableComment, CommentScope: pgmigrate.CommentLocal},
		pgmigrate.TableStatement{Kind: pgmigrate.TableComment, CommentScope: pgmigrate.CommentLocal, CommentTarget: "extension"},
	} {
		if templateStatementTransfers(pgmigrate.Placed{Statement: statement}, "") {
			t.Errorf("an unproved field contract transferred: %#v", statement)
		}
	}
	t.Run("covered history", func(t *testing.T) {
		set := craftedSet(map[string]string{
			"0001_covered.up.sql": "create table t (c integer); alter table t rename column c to renamed;",
		})
		migrations, err := pgmigrate.LoadBuilt(set, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/0002_baseline.up.sql"] = &fstest.MapFile{Data: []byte(
			"-- pgmigrate:baseline\n-- pgmigrate:from " + strings.Repeat("a", 40) +
				"\n-- pgmigrate:release " + strings.Repeat("b", 40) + "\n" +
				pgmigrate.CoveredRecord(migrations[0]).Line() + "\ncreate table t (renamed integer);\n")}
		if route := templateSetRoute(t, set); route.isolated {
			t.Fatal("the complete covered history did not admit dump restoration")
		}
	})
}

type fixtureTransferFacts struct {
	catalog string
	rows    map[string]string
}

func fixtureTransferState(t *testing.T, q pgmigrate.Querier) fixtureTransferFacts {
	t.Helper()
	var facts fixtureTransferFacts
	err := q.QueryRow(t.Context(), `with facts(kind, name, state) as (
		select 'schema', n.nspname, jsonb_build_array(pg_get_userbyid(n.nspowner), n.nspacl, obj_description(n.oid, 'pg_namespace'))
		from pg_namespace n where n.nspname = 'public'
		union all
		select 'relation', c.oid::regclass::text, jsonb_build_array(c.relkind, pg_get_userbyid(c.relowner), c.relacl,
			c.reloptions, c.relpersistence, c.relreplident, c.relrowsecurity, c.relforcerowsecurity,
			a.amname, obj_description(c.oid, 'pg_class'), pg_get_expr(c.relpartbound, c.oid))
		from pg_class c join pg_namespace n on n.oid = c.relnamespace left join pg_am a on a.oid = c.relam where n.nspname = 'public'
		union all
		select 'column', c.oid::regclass::text || '.' || a.attname, jsonb_build_array(format_type(a.atttypid, a.atttypmod),
			a.attnotnull, a.attidentity, a.attgenerated, a.attstorage, a.attcompression, a.attstattarget,
			a.attacl, col_description(c.oid, a.attnum), pg_get_expr(d.adbin, d.adrelid))
		from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where n.nspname = 'public' and a.attnum > 0 and not a.attisdropped
		union all
		select 'constraint', c.conrelid::regclass::text || '.' || c.conname,
			jsonb_build_array(pg_get_constraintdef(c.oid), c.convalidated, c.condeferrable, c.condeferred, obj_description(c.oid, 'pg_constraint'))
		from pg_constraint c join pg_namespace n on n.oid = c.connamespace where n.nspname = 'public'
		union all
		select 'index', i.indexrelid::regclass::text, jsonb_build_array(pg_get_indexdef(i.indexrelid), i.indisvalid, i.indisready, i.indisclustered, i.indisreplident)
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'
		union all
		select 'trigger', c.oid::regclass::text || '.' || t.tgname, jsonb_build_array(pg_get_triggerdef(t.oid), t.tgenabled, obj_description(t.oid, 'pg_trigger'))
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and not t.tgisinternal
		union all
		select 'function', p.oid::regprocedure::text, jsonb_build_array(pg_get_functiondef(p.oid), pg_get_userbyid(p.proowner), p.proacl, obj_description(p.oid, 'pg_proc'))
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace where n.nspname = 'public' and p.prokind <> 'a'
		union all
		select 'policy', p.polrelid::regclass::text || '.' || p.polname, jsonb_build_array(p.polcmd, p.polpermissive,
			(select array_agg(case when r = 0 then 'public' else pg_get_userbyid(r)::text end order by r) from unnest(p.polroles) r),
			pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid))
		from pg_policy p join pg_class c on c.oid = p.polrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'
		union all
		select 'sequence', schemaname || '.' || sequencename, to_jsonb(s) - 'schemaname' - 'sequencename'
		from pg_sequences s where schemaname = 'public'
		union all
		select 'inheritance', i.inhrelid::regclass::text || '.' || i.inhparent::regclass::text, to_jsonb(i.inhseqno)
		from pg_inherits i join pg_class c on c.oid = i.inhrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public'
		union all
		select 'dependency', c.oid::regclass::text, jsonb_build_array(d.deptype, r.oid::regclass::text, a.attname)
		from pg_depend d join pg_class c on d.classid = 'pg_class'::regclass and d.objid = c.oid
		join pg_namespace n on n.oid = c.relnamespace join pg_class r on d.refclassid = 'pg_class'::regclass and d.refobjid = r.oid
		left join pg_attribute a on a.attrelid = r.oid and a.attnum = d.refobjsubid where n.nspname = 'public'
		union all
		select 'extension', e.extname, jsonb_build_array(e.extversion, pg_get_userbyid(e.extowner), n.nspname)
		from pg_extension e join pg_namespace n on n.oid = e.extnamespace
		union all
		select 'extension member', e.extname || '.' || x.type || '.' || coalesce(x.schema, '') || '.' || x.identity,
			to_jsonb(obj_description(d.objid, d.classid::regclass::text))
		from pg_depend d join pg_extension e on d.refclassid = 'pg_extension'::regclass and d.refobjid = e.oid
		cross join lateral pg_identify_object(d.classid, d.objid, d.objsubid) x where d.deptype = 'e'
		union all
		select 'default privilege', pg_get_userbyid(d.defaclrole)::text || '.' || coalesce(n.nspname, '') || '.' || d.defaclobjtype::text,
			to_jsonb(d.defaclacl)
		from pg_default_acl d left join pg_namespace n on n.oid = d.defaclnamespace
		union all
		select 'database setting', case when s.setrole = 0 then '' else pg_get_userbyid(s.setrole)::text end, to_jsonb(s.setconfig)
		from pg_db_role_setting s where s.setdatabase = (select oid from pg_database where datname = current_database())
	) select coalesce(jsonb_agg(jsonb_build_array(kind, name, state) order by kind, name, state), '[]'::jsonb)::text from facts`).Scan(&facts.catalog)
	if err != nil {
		t.Fatalf("read the fixture's semantic catalog: %v", err)
	}
	tables, err := comparedTableNames(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	facts.rows = make(map[string]string, len(tables))
	for _, table := range tables {
		selected := "to_jsonb(r)"
		if table == versionTable {
			selected = "(to_jsonb(r) - 'applied_at')"
		}
		var rows string
		if err := q.QueryRow(t.Context(), "select coalesce(jsonb_agg("+selected+" order by "+selected+"), '[]'::jsonb)::text from "+table+" r").Scan(&rows); err != nil {
			t.Fatalf("read %s rows: %v", table, err)
		}
		facts.rows[table] = rows
	}
	return facts
}

func requireFixtureTransferState(t *testing.T, want fixtureTransferFacts, q pgmigrate.Querier) {
	t.Helper()
	got := fixtureTransferState(t, q)
	if got.catalog != want.catalog {
		t.Errorf("the transferred semantic catalog differs:\nwant %s\ngot  %s", want.catalog, got.catalog)
	}
	if !maps.Equal(got.rows, want.rows) {
		t.Errorf("the transferred row values differ:\nwant %v\ngot  %v", want.rows, got.rows)
	}
}

type fixtureDumpRoundTripChecks struct {
	setup func(*testing.T, *pgx.Conn)
	check func(*testing.T, pgmigrate.Querier)
}

func requireFixtureDumpRoundTrip(t *testing.T, sql string, checks ...fixtureDumpRoundTripChecks) {
	t.Helper()
	set := craftedSet(map[string]string{"0001_transfer.up.sql": sql})
	if route := templateSetRoute(t, set); route.isolated {
		t.Fatal("the admitted transfer proof did not select dump restoration")
	}
	admin := isolatedTemplateAdmin(t)
	base := newFixtureBaseOn(t, admin, set, nil, false)
	for _, callbacks := range checks {
		if callbacks.setup != nil {
			conn, err := pgx.Connect(t.Context(), databaseOn(admin, base.name))
			if err != nil {
				t.Fatal(err)
			}
			func() {
				defer conn.Close(context.Background())
				callbacks.setup(t, conn)
			}()
		}
	}
	source := openCountingCopy(t, admin, base.name)
	want := fixtureTransferState(t, source.Pool)
	wantAttributes := fixtureIndexAttributeOrder(t, source.Pool)
	for _, callbacks := range checks {
		if callbacks.check != nil {
			callbacks.check(t, source.Pool)
		}
	}
	dump := dumpSeededFixture(t, base)
	destination := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	u, err := url.Parse(destination)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = restoreSeededTemplate(t, admin, strings.TrimPrefix(u.Path, "/"), set, dump)
	conn, err := pgx.Connect(t.Context(), destination)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	requireFixtureTransferState(t, want, conn)
	if got := fixtureIndexAttributeOrder(t, conn); got != wantAttributes {
		t.Errorf("the transferred index attribute order differs:\nwant %s\ngot  %s", wantAttributes, got)
	}
	for _, callbacks := range checks {
		if callbacks.check != nil {
			callbacks.check(t, conn)
		}
	}
}

func fixtureIndexAttributeOrder(t *testing.T, q pgmigrate.Querier) string {
	t.Helper()
	var attributes string
	if err := q.QueryRow(t.Context(), `select coalesce(jsonb_agg(jsonb_build_array(n.nspname, c.relname, a.attnum, a.attname,
		format_type(a.atttypid, a.atttypmod)) order by n.nspname, c.relname, a.attnum), '[]'::jsonb)::text
		from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('i', 'I') and a.attnum > 0 and not a.attisdropped`).Scan(&attributes); err != nil {
		t.Fatalf("read the index attributes in ordinal order: %v", err)
	}
	return attributes
}

func TestAddedMigrationsFixtureTransfersTableKindsAndRows(t *testing.T) {
	t.Parallel()
	requireFixtureDumpRoundTrip(t, `create table transfer_t (c integer primary key, label text default 'initial');
insert into transfer_t values (1, 'before'), (2, 'remove');
update transfer_t set label = 'after' where c = 1;
delete from transfer_t where c = 2;
create index transfer_v_idx on transfer_t (label);
alter index transfer_v_idx set (fillfactor = 80);
alter index transfer_v_idx rename to transfer_label_idx;
create index transfer_dropped_idx on transfer_t (c);
drop index transfer_dropped_idx;
alter table transfer_t add column k integer default 7;
alter table transfer_t alter column k type bigint;
alter table transfer_t add constraint transfer_k_unique unique (k);
alter table transfer_t add constraint transfer_positive check (c > 0);
alter table transfer_t rename constraint transfer_positive to transfer_positive_final;
alter table transfer_t add constraint transfer_removed check (c < 10);
alter table transfer_t drop constraint transfer_removed;
alter table transfer_t set (fillfactor = 85);
alter table transfer_t alter column label set storage external;
alter table transfer_t rename to transfer_rows;
create function transfer_trigger() returns trigger language plpgsql as $$ begin new.label := upper(new.label); return new; end $$;
create trigger transfer_trigger before insert on transfer_rows for each row execute function transfer_trigger();
alter trigger transfer_trigger on transfer_rows rename to transfer_trigger_final;
create trigger transfer_removed before update on transfer_rows for each row execute function transfer_trigger();
drop trigger transfer_removed on transfer_rows;
lock table transfer_rows in share mode;
create table transfer_partitioned (c integer) partition by range (c);
create table transfer_leaf (c integer);
insert into transfer_leaf values (3);
alter table transfer_partitioned attach partition transfer_leaf for values from (0) to (10);
create table transfer_truncated (c integer);
insert into transfer_truncated values (1);
truncate transfer_truncated;
insert into transfer_truncated values (4);
alter table transfer_truncated set unlogged;
create table transfer_generated (c integer, k integer generated always as (c + 1) stored);
insert into transfer_generated (c) values (5);
alter table transfer_generated alter column k set expression as (c + 2);
create table transfer_dropped (c integer);
drop table transfer_dropped;
`)
}

func TestAddedMigrationsFixtureTransfersNamedObjectsAndComments(t *testing.T) {
	t.Parallel()
	requireFixtureDumpRoundTrip(t, `create table transfer_t (c integer primary key, note text default 'kept');
insert into transfer_t values (1, 'exact row');
create sequence transfer_sequence start with 11;
alter sequence transfer_sequence owned by transfer_t.c;
select nextval('transfer_sequence');
create view transfer_view as select * from transfer_t;
create view transfer_removed_view as select c from transfer_t;
drop view transfer_removed_view;
create sequence transfer_removed_sequence;
drop sequence transfer_removed_sequence;
create function transfer_function() returns integer language sql as $$ select 9 $$;
create function transfer_routine() returns integer language sql as $$ select 10 $$;
create function transfer_removed_function() returns integer language sql as $$ select 0 $$;
drop function transfer_removed_function();
create procedure transfer_procedure() language sql as $$ select 1 $$;
create procedure transfer_removed_procedure() language sql as $$ select 0 $$;
drop procedure transfer_removed_procedure();
create function transfer_removed_routine() returns integer language sql as $$ select 0 $$;
drop routine transfer_removed_routine();
comment on table transfer_t is 'table description';
comment on column transfer_t.note is 'column description';
comment on index transfer_t_pkey is 'index description';
comment on sequence transfer_sequence is 'sequence description';
comment on view transfer_view is 'view description';
comment on function transfer_function() is 'function description';
comment on procedure transfer_procedure() is 'procedure description';
comment on routine transfer_routine() is 'routine description';
set local lock_timeout = '2s';
set local statement_timeout = '30s';
set local check_function_bodies = false;
set local client_min_messages = warning;
set local timezone = 'UTC';
set local application_name = 'transfer-proof';
set local idle_in_transaction_session_timeout = '30s';
set constraints all deferred;
`)
}

func TestAddedMigrationsFixtureTransfersPinnedExtensionsAndDefaults(t *testing.T) {
	t.Parallel()
	set := craftedSet(map[string]string{
		"0001_extensions.up.sql": `create extension if not exists vector with schema public;
create extension if not exists btree_gin with schema public;
create extension if not exists pg_textsearch with schema public;
create table transfer_vectors (c integer, embedding vector(3));
insert into transfer_vectors values (1, '[1,2,3]');
do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$;
`,
	})
	if templateSetRoute(t, set).isolated {
		t.Fatal("the pinned extension/default contract selected private replay")
	}
	admin := isolatedTemplateAdmin(t)
	base := newFixtureBaseOn(t, admin, set, nil, false)
	source := openCountingCopy(t, admin, base.name)
	requireVectorTarget(t, source)
	var defaultVersion string
	if err := source.Pool.QueryRow(t.Context(), "select default_version from pg_available_extensions where name = 'vector'").Scan(&defaultVersion); err != nil {
		t.Fatal(err)
	}
	if defaultVersion != vectorUpdateTarget {
		t.Fatalf("the pinned input's vector default is %s, want %s", defaultVersion, vectorUpdateTarget)
	}
	recordVectorAt(t, source, "0.8.5")
	if _, err := source.Pool.Exec(t.Context(), unguardedVectorUpdate); err != nil {
		t.Fatalf("run the actual extension update: %v", err)
	}
	if state := readVectorState(t, source); state.Version != vectorUpdateTarget || state.Commented == 0 {
		t.Fatalf("the update left vector at %#v", state)
	}
	want := fixtureTransferState(t, source.Pool)
	updated := fixtureBase{admin: admin, name: source.Pool.Config().ConnConfig.Database, files: set}
	source.Pool.Close()
	dump := dumpSeededFixture(t, updated)
	destination := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	u, err := url.Parse(destination)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = restoreSeededTemplate(t, admin, strings.TrimPrefix(u.Path, "/"), set, dump)
	conn, err := pgx.Connect(t.Context(), destination)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	requireFixtureTransferState(t, want, conn)
	var timeout string
	if err := conn.QueryRow(t.Context(), "show statement_timeout").Scan(&timeout); err != nil {
		t.Fatal(err)
	}
	if timeout != "30s" {
		t.Errorf("the restored database/login default is %s, want 30s", timeout)
	}
}

func TestAddedMigrationsFixtureReplaysExtensionCommentsPrivately(t *testing.T) {
	t.Parallel()
	set := craftedSet(map[string]string{"0001_extension_comment.up.sql": `comment on extension plpgsql is 'ib-required-extension-comment';
create table ib_ext_t (a integer);
insert into ib_ext_t values (1);
comment on table ib_ext_t is 'ib-required-table-comment';
`})
	if !templateSetRoute(t, set).isolated {
		t.Fatal("the extension comment selected reusable restoration")
	}
	source := newFixtureBaseOn(t, isolatedTemplateAdmin(t), set, nil, true)
	dump := dumpSeededFixture(t, source)
	for _, route := range []string{"without dump", "with dump"} {
		t.Run(route, func(t *testing.T) {
			input := ""
			if route == "with dump" {
				input = dump
			}
			template := seededTemplateOf(t, "the extension-comment loss witness", set, input, nil)
			if !template.isolated {
				t.Fatal("the extension-comment consumer did not replay privately")
			}
			store := openCountingCopy(t, template.admin, template.name)
			var extension, table string
			var rows []int32
			if err := store.Pool.QueryRow(t.Context(), `select
				obj_description((select oid from pg_extension where extname = 'plpgsql'), 'pg_extension'),
				obj_description('ib_ext_t'::regclass, 'pg_class'), (select array_agg(a order by a) from ib_ext_t)`).
				Scan(&extension, &table, &rows); err != nil {
				t.Fatal(err)
			}
			if extension != "ib-required-extension-comment" || table != "ib-required-table-comment" || !slices.Equal(rows, []int32{1}) {
				t.Errorf("the selected consumer lost source state: extension=%q table=%q rows=%v", extension, table, rows)
			}
		})
	}
}

func TestAddedMigrationsFixtureReplaysLocalRoleOwnershipPrivately(t *testing.T) {
	t.Parallel()
	set := craftedSet(map[string]string{"0001_local_role.up.sql": `set local role pg_database_owner;
create table ib_owner (a integer);
reset role;
insert into ib_owner values (1);
`})
	if !templateSetRoute(t, set).isolated {
		t.Fatal("the local role selected reusable restoration")
	}
	source := newFixtureBaseOn(t, isolatedTemplateAdmin(t), set, nil, true)
	dump := dumpSeededFixture(t, source)
	for _, route := range []string{"without dump", "with dump"} {
		t.Run(route, func(t *testing.T) {
			input := ""
			if route == "with dump" {
				input = dump
			}
			template := seededTemplateOf(t, "the local-role ownership loss witness", set, input, nil)
			if !template.isolated {
				t.Fatal("the local-role consumer did not replay privately")
			}
			store := openCountingCopy(t, template.admin, template.name)
			var owner string
			var rows []int32
			if err := store.Pool.QueryRow(t.Context(), `select pg_get_userbyid(relowner),
				(select array_agg(a order by a) from ib_owner) from pg_class where oid = 'ib_owner'::regclass`).
				Scan(&owner, &rows); err != nil {
				t.Fatal(err)
			}
			if owner != "pg_database_owner" || !slices.Equal(rows, []int32{1}) {
				t.Errorf("the selected consumer lost source state: owner=%q rows=%v", owner, rows)
			}
		})
	}
}

func TestAddedMigrationsFixtureReplaysPoliciesGrantsAndDefaultsPrivately(t *testing.T) {
	t.Parallel()
	set := craftedSet(map[string]string{"0001_privileges.up.sql": `create table transfer_t (c integer primary key, note text default 'kept');
insert into transfer_t values (1, 'visible'), (-1, 'hidden');
grant select (c) on transfer_t to pg_monitor;
grant select on transfer_t to public;
revoke select on transfer_t from public;
create policy transfer_read on transfer_t for select to pg_monitor using (c > 0);
alter table transfer_t enable row level security;
alter default privileges in schema public grant select on tables to pg_monitor;
comment on table transfer_t is 'private policy table';
`})
	if !templateSetRoute(t, set).isolated {
		t.Fatal("the role-dependent privileges selected reusable restoration")
	}
	source := newFixtureBaseOn(t, isolatedTemplateAdmin(t), set, nil, true)
	reference := openCountingCopy(t, source.admin, source.name)
	want := fixtureTransferState(t, reference.Pool)
	dump := dumpSeededFixture(t, source)
	for _, route := range []string{"without dump", "with dump"} {
		t.Run(route, func(t *testing.T) {
			input := ""
			if route == "with dump" {
				input = dump
			}
			template := seededTemplateOf(t, "the role-dependent privilege contract", set, input, nil)
			if !template.isolated {
				t.Fatal("the privilege consumer did not replay privately")
			}
			store := openCountingCopy(t, template.admin, template.name)
			requireFixtureTransferState(t, want, store.Pool)
			conn, err := pgx.ConnectConfig(t.Context(), store.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			if err := pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), "set local role pg_monitor"); err != nil {
					return err
				}
				var rows []int32
				if err := tx.QueryRow(t.Context(), "select array_agg(c order by c) from transfer_t").Scan(&rows); err != nil {
					return err
				}
				if !slices.Equal(rows, []int32{1}) {
					return fmt.Errorf("the replayed policy exposed %v, want [1]", rows)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
