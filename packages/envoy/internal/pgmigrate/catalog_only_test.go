package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// catalogOnlyFixtureSQL is the database the census tests of this file judge their rows against,
// <rows> rows in each of its three large tables. big is the table the forms change, big2 the
// table they reference, and big3, which references big2, the table DROP TABLE drops. big_words is
// a GIN index on big, for the rows that alter an index's fastupdate, and big_pad a btree beside
// it. Autovacuum is off on all three, so no vacuum holds a lock or reads a block while a row is
// measured. The types
// and the functions are the ones the rows resolve: an enum, a composite type made by CREATE TYPE …
// AS, a range, a domain with a constraint and one without, a function of another schema, a
// volatile cast to vol_target, and an enum named serial4, a name PostgreSQL does not look up for a
// column. other.statement_timestamp, which is volatile, shares the name of a pg_catalog function,
// and the default of its argument lets it take a call of no argument, so a search_path that lists
// other before pg_catalog gives it the call. vol_target_of is plpgsql because Postgres inlines a
// volatile sql function in its place and then does not rewrite the table, so the cast would show
// nothing. The schema early holds the table foo, with a volatile assignment cast from text to its
// row type, for the row that renames foo to mood under a search_path that lists early before
// public; foo_of is plpgsql for the same reason, and names no type in its body, which still runs
// after the rename. proc_view is a view over pg_proc, for the row that writes pg_proc through it.
// proc_view_nested reaches pg_proc only through proc_view.
// The schema late holds evt_shadow, a view over pg_event_trigger, under the name of the table
// public.evt_shadow, for the row that drops that table under a search_path that lists public
// before late. The schema sp_1792 holds mood, a domain with a constraint under the name of the
// enum public.mood. The view sp_view and the rule of the table sp_ruled each call set_config to
// put sp_1792 first in the session's search_path, for the rows whose statement runs one of them,
// and so do the column default of sp_default, the check constraint of sp_check, the check of the
// domain sp_domain that sp_domained's column has, and the default of the domain sp_domdef that
// sp_domdefed's column has, for the rows whose migration writes one of those tables and then
// adds a column of type mood.
const catalogOnlyFixtureSQL = `
create table schema_migrations (version bigint primary key);
insert into schema_migrations (version) values (1);
create type mood as enum ('calm', 'busy');
create type pair as (a int, b text);
create type floatrange as range (subtype = float8);
create domain positive as int check (value > 0);
create domain plain_int as int;
create type vol_target as (a int);
create function vol_target_of(int) returns vol_target volatile language plpgsql
  as $$ begin return row($1)::vol_target; end $$;
create cast (int as vol_target) with function vol_target_of(int) as assignment;
create type serial4 as enum ('a');
create schema other;
create function other.one() returns int immutable language sql as 'select 1';
create function other.statement_timestamp(a int default 0) returns timestamptz volatile language plpgsql
  as $$ begin return clock_timestamp(); end $$;
create schema early;
create table early.foo (a int);
create function early.foo_of(text) returns early.foo volatile language plpgsql
  as $$ begin return row(length($1)); end $$;
create cast (text as early.foo) with function early.foo_of(text) as assignment;
create function spare_fn() returns int language sql as 'select 1';
create table big2 (id int primary key, pad text not null) with (autovacuum_enabled = off);
create table big (
  id int primary key, kind text not null, pad text not null, ref int, token uuid,
  flag boolean default false, spare int, doubled int generated always as (id * 2) stored,
  constraint big_kind_check check (kind <> '')
) with (autovacuum_enabled = off);
create table big3 (id int primary key, big2_id int references big2 (id), pad text not null)
  with (autovacuum_enabled = off);
insert into big2 select g, repeat('x', 200) from generate_series(1, <rows>) g;
insert into big (id, kind, pad, ref) select g, 'k', repeat('y', 200), g from generate_series(1, <rows>) g;
insert into big3 select g, g, repeat('z', 200) from generate_series(1, <rows>) g;
create index big_pad on big (pad);
create index big_words on big using gin (to_tsvector('simple', pad));
create function big_noop() returns trigger language plpgsql as $$ begin return null; end $$;
create trigger big_noop after insert on big for each row execute function big_noop();
create view big_view as select id, kind from big;
create view proc_view as select * from pg_proc;
create view proc_view_nested as select * from proc_view;
create schema late;
create view late.evt_shadow as select * from pg_event_trigger;
create table public.evt_shadow (id int);
create schema sp_1792;
create domain sp_1792.mood as text check (value <> 'x');
create view sp_view as select set_config('search_path', 'sp_1792, public', false) as sp;
create table sp_ruled (id int);
create rule sp_ruled_sets as on insert to sp_ruled do also select set_config('search_path', 'sp_1792, public', false);
create table sp_default (id int, sp text default set_config('search_path', 'sp_1792, public', false));
create table sp_check (id int, constraint sp_check_sets check (set_config('search_path', 'sp_1792, public', false) is not null));
create domain sp_domain as int check (set_config('search_path', 'sp_1792, public', false) is not null);
create table sp_domained (v sp_domain);
create domain sp_domdef as text default set_config('search_path', 'sp_1792, public', false);
create table sp_domdefed (id int, sp sp_domdef);
`

// catalogOnlyFixture is catalogOnlyFixtureSQL with rows rows in each large table. The census
// tests load it with one row, since a table with a row and a primary key is above a one-byte
// limit, and the premise test with 40,000, which fill more than 1,000 heap pages a table.
func catalogOnlyFixture(rows int) string {
	return strings.ReplaceAll(catalogOnlyFixtureSQL, "<rows>", strconv.Itoa(rows))
}

// catalogOnlyDatabase connects to a database of the test's own, loaded with
// catalogOnlyFixture(rows) (fixtureDatabase).
func catalogOnlyDatabase(t *testing.T, ctx context.Context, rows int) *pgx.Conn {
	t.Helper()
	return fixtureDatabase(t, ctx, "pgmigrate_catalog", "catalog tests", catalogOnlyFixture(rows))
}

// fixtureDatabase connects to a database of the test's own, made under name on the server
// DISPATCH_TEST_DATABASE_URL names and loaded with fixture, and skips the test when that variable
// is unset, as the store's tests do, saying which of the census's tests (tests) need it. The
// database is dropped when the test ends.
func fixtureDatabase(t *testing.T, ctx context.Context, name, tests, fixture string) *pgx.Conn {
	t.Helper()
	server := fixtureServer(t, "DISPATCH_TEST_DATABASE_URL must be set to run the census's "+tests)
	conn := connect(t, ctx, testdb.DatabaseOn(t, server, "", name))
	if _, err := conn.Exec(ctx, fixture); err != nil {
		t.Fatalf("load the fixture: %v", err)
	}
	return conn
}

// fixtureServer is the URL of the server DISPATCH_TEST_DATABASE_URL names, at its postgres
// database, which testdb.DatabaseOn makes a test's own database from, and skips the test with
// skip when that variable is unset. It does not call testpg.URL, which starts a container when
// the variable is unset. It makes nothing and connects to nothing, so a test that splits into
// subtests skips at its start and makes its database in the subtest that uses it
// (TestRedactionAgainstServerOutcomes), where a test that holds one connection to the database
// takes it from fixtureDatabase.
func fixtureServer(t *testing.T, skip string) string {
	t.Helper()
	raw := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip(skip)
	}
	adminURL, err := url.Parse(raw)
	if err != nil {
		// url.Parse's own error quotes the URL, which carries a credential.
		t.Fatal("DISPATCH_TEST_DATABASE_URL is not a URL")
	}
	adminURL.Path = "/postgres"
	return adminURL.String()
}

// addColumn is the admitted row "bigint column". A row whose form touches no table the census
// sizes (a view, a LIKE source, a function, a materialized view) pairs the form with it in one
// migration, so that the census sizes big for that migration, and the second migration of a row
// of two is this statement.
const addColumn = "alter table big add column c bigint;"

// paired puts addColumn after the statements of sql, in the same migration.
func paired(sql string) string {
	return sql + " " + addColumn
}

// aboveTheLimit is what the census's refusal of a table above the one-byte limit says.
const aboveTheLimit = "above the 1 bytes a table a migration touches may be"

// admittedRow is one census of TestCensusAdmitsEveryCatalogOnlyForm: the SQL of each pending
// migration, in order, and the kind words the last one must be exempt as.
type admittedRow struct {
	name       string
	migrations []string
	kind       string
}

// admittedRows are every row of the Verification document's list "The rows of c-admit", the
// plan's own rows for its interpretations and departures, and the rows of the pull request's
// review. Each statement is on big unless it names another table.
// TestEveryAdmittedFormReadsAndRewritesNoRow runs each row of one migration.
var admittedRows = []admittedRow{
	{"text column", []string{"alter table big add column c text"}, "alter table"},
	{"text[] column", []string{"alter table big add column c text[]"}, "alter table"},
	{"bigint column", []string{addColumn}, "alter table"},
	{"integer column", []string{"alter table big add column c integer"}, "alter table"},
	{"timestamptz column", []string{"alter table big add column c timestamptz"}, "alter table"},
	{"jsonb column", []string{"alter table big add column c jsonb"}, "alter table"},
	{"uuid column", []string{"alter table big add column c uuid"}, "alter table"},
	{"boolean column", []string{"alter table big add column c boolean"}, "alter table"},
	{"enum column", []string{"alter table big add column c mood"}, "alter table"},
	// pair is a composite type made by CREATE TYPE … AS before the census runs, which departure
	// D3 keeps admitted: only the row type of a relation is judged on size.
	{"composite column", []string{"alter table big add column c pair"}, "alter table"},
	{"range column", []string{"alter table big add column c floatrange"}, "alter table"},
	{"references a second table above the limit", []string{"alter table big add column c int references big2 (id)"}, "alter table"},
	{"bigint not null default 0", []string{"alter table big add column c bigint not null default 0"}, "alter table"},
	{"boolean not null default false", []string{"alter table big add column c boolean not null default false"}, "alter table"},
	{"text[] not null default '{}'", []string{"alter table big add column c text[] not null default '{}'"}, "alter table"},
	{"text[] not null default array", []string{"alter table big add column c text[] not null default array['person','approve']"}, "alter table"},
	{"bigint default 0", []string{"alter table big add column c bigint default 0"}, "alter table"},
	{"boolean default false", []string{"alter table big add column c boolean default false"}, "alter table"},
	{"text[] default '{}'", []string{"alter table big add column c text[] default '{}'"}, "alter table"},
	{"text[] default array", []string{"alter table big add column c text[] default array['person','approve']"}, "alter table"},
	{"text default a cast constant", []string{"alter table big add column c text default 'x'::text"}, "alter table"},
	{"timestamptz not null default now()", []string{"alter table big add column c timestamptz not null default now()"}, "alter table"},
	{"timestamptz default current_timestamp", []string{"alter table big add column c timestamptz default current_timestamp"}, "alter table"},
	{"drop column", []string{"alter table big drop column spare"}, "alter table"},
	// A column's default applies only to the rows inserted later, so even a volatile one set on an
	// existing column reads and rewrites no row.
	{"set default gen_random_uuid()", []string{"alter table big alter column token set default gen_random_uuid()"}, "alter table"},
	{"drop default", []string{"alter table big alter column flag drop default"}, "alter table"},
	{"drop not null", []string{"alter table big alter column kind drop not null"}, "alter table"},
	{"drop expression", []string{"alter table big alter column doubled drop expression"}, "alter table"},
	{"foreign key not valid", []string{"alter table big add constraint big_ref_fkey foreign key (ref) references big2 (id) not valid"}, "alter table"},
	// The two lock modes the shipped migrations take.
	{"lock in access exclusive mode", []string{"lock table big in access exclusive mode"}, "lock table"},
	{"lock in exclusive mode", []string{"lock table big in exclusive mode"}, "lock table"},
	{"rename column", []string{"alter table big rename column spare to spare_renamed"}, "rename column"},
	{"create table and an index on it", []string{"create table fresh (id int primary key, big_id int references big (id)); create index fresh_big_id on fresh (big_id);"}, "create table and create index"},
	{"create table like", []string{paired("create table fresh_like (like big including all);")}, "create table and alter table"},
	{"create view", []string{paired("create view fresh_view as select id, kind from big;")}, "create view and alter table"},
	{"create or replace view", []string{paired("create or replace view big_view as select id, kind, pad from big;")}, "create view and alter table"},
	// big3 references big2: the census sizes big3 and reaches big2 through big3's key.
	{"drop table", []string{"drop table big3;"}, "drop table"},
	{"several subcommands", []string{"alter table big add column a bigint not null default 0, add column r int references big2 (id), drop column spare, alter column flag drop default, alter column kind drop not null;"}, "alter table"},

	// The forms the census admitted before it read the catalog.
	{"drop constraint", []string{"alter table big drop constraint big_kind_check"}, "alter table"},
	{"check not valid", []string{"alter table big add constraint big_pad_check check (pad <> '') not valid"}, "alter table"},
	{"plpgsql function and trigger", []string{"create function big_touched() returns trigger language plpgsql as $$ begin return null; end $$; create trigger t1 after update on big for each row execute function big_touched();"}, "create function and create trigger"},
	// Creating an sql function analyzes its query and runs none of it, so a body that counts big
	// reads no block of big.
	{"sql function", []string{paired("create function big_count() returns bigint language sql stable as 'select count(*) from big';")}, "create function and alter table"},
	{"drop trigger", []string{"drop trigger big_noop on big"}, "drop trigger"},
	{"drop function", []string{paired("drop function spare_fn();")}, "drop function and alter table"},
	{"drop index", []string{"drop index big_pad"}, "drop index"},
	{"set local", []string{paired("set local lock_timeout = '1s';")}, "set and alter table"},

	// The plan's own rows. COLLATE, STORAGE and COMPRESSION are no constraints (I4).
	{"storage, compression and collate", []string{`alter table big add column c text storage external compression pglz collate "C"`}, "alter table"},
	{"varchar default a cast constant", []string{"alter table big add column c varchar(5) default 'x'::varchar(5)"}, "alter table"},
	{"bigint[] default array", []string{"alter table big add column c bigint[] default array[1,2]"}, "alter table"},
	{"bigint default a negative constant", []string{"alter table big add column c bigint default -1"}, "alter table"},
	{"text not null default an empty string", []string{"alter table big add column c text not null default ''"}, "alter table"},
	// Without a default no cast runs, so the fixture's volatile cast to vol_target does not count.
	{"vol_target column without a default", []string{"alter table big add column c vol_target"}, "alter table"},
	{"deferrable references", []string{"alter table big add column c int references big2 (id) deferrable initially deferred"}, "alter table"},
	{"qualified type", []string{"alter table big add column c pg_catalog.int8"}, "alter table"},
	{"quoted type", []string{`alter table big add column c "timestamptz"`}, "alter table"},
	// CREATE TABLE is on the keep-on list (keepsReadsOn): no cast targets the new row type (I1).
	{"after a create table", []string{"create table later_tbl (id int)", addColumn}, "alter table"},
	// SET LOCAL ends with its migration's transaction (D1).
	{"after a set local search_path", []string{"set local search_path = public", addColumn}, "alter table"},
	// spare_fn is no cast's function, so Catalog read 5 leaves the reads on after a replace of it.
	{"after a replaced function no cast calls", []string{"create or replace function spare_fn() returns int language sql as 'select 2'", addColumn}, "alter table"},

	// The review's rows. An array's element type is held to the rules of the type (admittedType),
	// and a composite type made by CREATE TYPE … AS and an enum pass them, in a cast too.
	{"composite[] column", []string{"alter table big add column c pair[]"}, "alter table"},
	{"enum[] default a cast constant", []string{"alter table big add column c mood[] default '{}'::mood[]"}, "alter table"},
	// Postgres searches pg_catalog alone for pg_catalog.statement_timestamp, so the fixture's
	// other.statement_timestamp cannot take the call, and the name it shares does not refuse it.
	{"timestamptz default pg_catalog.statement_timestamp()", []string{"alter table big add column c timestamptz default pg_catalog.statement_timestamp()"}, "alter table"},

	// The keep-on list (keepsReadsOn): every statement of each first migration is on it, so the
	// second still reads the catalog, and its added column is admitted. A column rename renames
	// an attribute of big's row type and no type. The drops are with RESTRICT, the default.
	{"after a rename column", []string{"alter table big rename column spare to spare2", addColumn}, "alter table"},
	{"after insert, update, delete and select", []string{"insert into big2 (id, pad) values (0, 'x'); update big set spare = 1; delete from big2 where id = 0; with s as (select 1) select * from s;", addColumn}, "alter table"},
	// A statement that names a relation keeps the reads on while the relation is no relation of
	// pg_catalog and its rules read none (catalogRelation), as in the row above, whose statements
	// name big and big2. big_view is a view, and its rule reads big alone.
	{"after a select from a view over a table", []string{"select count(*) from big_view", addColumn}, "alter table"},
	{"after create index, create view, create trigger and lock", []string{"create index big_kind2 on big (kind); create view v_1792 as select id from big; create trigger t_1792 after update on big for each row execute function big_noop(); lock table big in share mode;", addColumn}, "alter table"},
	{"after alter index and alter table", []string{"alter index big_pad set (fillfactor = 90); alter table big alter column spare set statistics 100;", addColumn}, "alter table"},
	{"after drops", []string{"drop trigger big_noop on big; drop function spare_fn(); drop index big_pad; drop view big_view; drop table big3;", addColumn}, "alter table"},
	{"after a create function", []string{"create function later_fn() returns int language plpgsql as $$ begin return 1; end $$", addColumn}, "alter table"},
	// lock_timeout and statement_timeout are the two settings whose SET or RESET keeps the reads on
	// (catalogReadsOff), in a session SET, a RESET and a name written in another case too.
	{"after a session set of statement_timeout", []string{"set statement_timeout = '1min'", addColumn}, "alter table"},
	{"after a reset of lock_timeout", []string{"reset lock_timeout", addColumn}, "alter table"},
	{"after a set of a quoted Lock_Timeout", []string{`set "Lock_Timeout" = '1s'`, addColumn}, "alter table"},
	// early.foo is empty, so it is below the one-byte limit and the census counts its rows. It
	// counts them by the oid it found the table by (censusTable), so the name the migration writes
	// with its schema is read as the table it names.
	{"a table named with its schema", []string{paired("alter table early.foo add column b bigint;")}, "alter table"},
	// After a session SET of a setting off the list, the census reads no catalog for the later
	// migrations, and it still reads in its own transaction every relation of each name that a
	// later statement gives (catalogRelation). big is a table, and big_view is a view whose rule
	// reads big alone: neither is a relation of pg_catalog or reads one, so neither statement takes
	// the exemption of the last migration, whose DROP DEFAULT needs no catalog read.
	{"after a session set, an alter table of a table", []string{"set work_mem = '64MB'", "alter table big add column note text", "alter table big alter column flag drop default"}, "alter table"},
	{"after a session set, a select from a view over a table", []string{"set work_mem = '64MB'", "select count(*) from big_view", "alter table big alter column flag drop default"}, "alter table"},

	// An ALTER INDEX of a GIN index whose one subcommand sets fastupdate off writes the index's
	// pg_class row alone (catalogOnlyAlterIndex), in any spelling PostgreSQL reads as off. The
	// census sizes big, the table of big_words.
	{"fastupdate off on a GIN index", []string{"alter index big_words set (fastupdate = off)"}, "alter index"},
	{"fastupdate false on a GIN index named with its schema", []string{"alter index public.big_words set (fastupdate = false)"}, "alter index"},
	{"fastupdate 0 on a GIN index after a set local lock_timeout", []string{"set local lock_timeout = '1s'; alter index big_words set (fastupdate = 0)"}, "set and alter index"},
}

// refusedRow is one census of TestCensusStillRefusesEveryFormThatReadsOrRewritesRows: the SQL of
// each pending migration, in order, which of them must be refused on size, and the search_path
// the census runs under.
type refusedRow struct {
	name       string
	migrations []string
	// first says the first migration is the one refused, not the last.
	first bool
	// searchPath, where it is not "", is the search_path that the census's connection for the
	// row, and the premise test's for its statement, take from a connection option
	// (underSearchPath).
	searchPath string
	// says, where it is not "", is a text that the refusal on size must hold besides
	// aboveTheLimit.
	says string
}

// refusedRows are every row of the Verification document's list "The rows of c-refuse", the
// plan's own rows for its departures and for R4's list, and the rows of the pull request's
// review. Each statement is on big unless it names another table.
// TestEveryAdmittedFormReadsAndRewritesNoRow runs each row of one migration.
var refusedRows = []refusedRow{
	{name: "default gen_random_uuid()", migrations: []string{"alter table big add column c uuid default gen_random_uuid()"}},
	{name: "default clock_timestamp()", migrations: []string{"alter table big add column c timestamptz default clock_timestamp()"}},
	// The census refuses the six serial names by name, before Catalog read 1. serial and bigserial
	// resolve to no type, so the read would refuse them too.
	{name: "serial column", migrations: []string{"alter table big add column c serial"}},
	{name: "bigserial column", migrations: []string{"alter table big add column c bigserial"}},
	// The fixture's enum named serial4 resolves in the catalog, and PostgreSQL still makes the
	// column a serial, with a sequence and a nextval default that rewrites the table.
	{name: "serial4 column beside a type named serial4", migrations: []string{"alter table big add column c serial4"}},
	// other.one and abs are immutable: the schema refuses the one, the argument the other.
	{name: "default calls a function of another schema", migrations: []string{"alter table big add column c int default other.one()"}},
	{name: "default calls a pg_catalog function with an argument", migrations: []string{"alter table big add column c int default abs(-1)"}},
	{name: "domain with a constraint", migrations: []string{"alter table big add column c positive"}},
	{name: "domain without a constraint", migrations: []string{"alter table big add column c plain_int"}},
	// The census reads the catalog as it stands before any pending migration applies, so a type
	// or a function an earlier pending migration creates does not resolve. CREATE TABLE and
	// CREATE FUNCTION are on the keep-on list (keepsReadsOn), so the first and the third of these
	// rows leave the reads on and the census does not find the type or the function.
	{name: "type of a table a pending migration creates", migrations: []string{"create table later_tbl (id int)", "alter table big add column c later_tbl"}},
	{name: "type a pending migration creates", migrations: []string{"create type later_mood as enum ('a')", "alter table big add column c later_mood"}},
	{name: "default function a pending migration creates", migrations: []string{"create function later_one() returns int immutable language sql as 'select 1'", "alter table big add column c int default later_one()"}},
	{name: "after set search_path", migrations: []string{"set search_path = public; " + addColumn}},
	{name: "after set role", migrations: []string{"set role postgres; " + addColumn}},
	{name: "after set session authorization", migrations: []string{"set session authorization postgres; " + addColumn}},
	{name: "after reset role", migrations: []string{"reset role; " + addColumn}},
	{name: "after reset all", migrations: []string{"reset all; " + addColumn}},
	// Postgres finds a setting by its name without regard to case, and the parser keeps the case
	// of a quoted name.
	{name: "after set of a quoted Search_Path", migrations: []string{`set "Search_Path" = public; ` + addColumn}},
	{name: "after reset of a quoted ROLE", migrations: []string{`reset "ROLE"; ` + addColumn}},
	// A SET LOCAL of any setting but lock_timeout and statement_timeout turns off the reads of its
	// own migration (catalogReadsOff).
	{name: "after a set local of a setting off the list", migrations: []string{"set local client_min_messages = warning; " + addColumn}},
	{name: "enum replaced by a domain", migrations: []string{"drop type mood; create domain mood as int check (value > 0)", "alter table big add column c mood"}},
	{name: "check column", migrations: []string{"alter table big add column c int check (c > 0)"}},
	{name: "unique column", migrations: []string{"alter table big add column c int unique"}},
	{name: "primary key column", migrations: []string{"alter table big add column c int primary key"}},
	// With any DEFAULT clause, DEFAULT NULL included, Postgres checks the key against every row.
	{name: "default 1 references", migrations: []string{"alter table big add column c int default 1 references big2 (id)"}},
	{name: "default null references", migrations: []string{"alter table big add column c int default null references big2 (id)"}},
	{name: "default null::int references", migrations: []string{"alter table big add column c int default null::int references big2 (id)"}},
	{name: "identity column", migrations: []string{"alter table big add column c int generated always as identity"}},
	{name: "stored generated column", migrations: []string{"alter table big add column c int generated always as (id * 2) stored"}},
	{name: "not null without a default", migrations: []string{"alter table big add column c int not null"}},
	{name: "not null default null", migrations: []string{"alter table big add column c int not null default null"}},
	{name: "not null default null::int", migrations: []string{"alter table big add column c int not null default null::int"}},
	// ref is nullable and holds no null, so SET NOT NULL scans it. On pad, which is already NOT
	// NULL, PostgreSQL 18 scans nothing, so pad would prove nothing.
	{name: "set not null", migrations: []string{"alter table big alter column ref set not null"}},
	{name: "alter column type", migrations: []string{"alter table big alter column spare type bigint"}},
	{name: "validated check", migrations: []string{"alter table big add constraint big_pad_check check (pad <> '')"}},
	{name: "validate constraint", migrations: []string{"alter table big validate constraint big_kind_check"}},
	{name: "drop column cascade", migrations: []string{"alter table big drop column spare cascade"}},
	{name: "drop table cascade", migrations: []string{"drop table big3 cascade"}},
	{name: "rename table", migrations: []string{"alter table big rename to big_renamed"}},
	{name: "rename index", migrations: []string{"alter index big_pad rename to big_pad2"}},
	{name: "rename primary key", migrations: []string{"alter table big rename constraint big_pkey to big_pkey2"}},
	{name: "rename a view's column", migrations: []string{paired("alter view big_view rename column kind to kind2;")}},
	// The census finds no big_renamed, so it sizes no table for the index: the rename is what
	// must refuse.
	{name: "index on a renamed table", migrations: []string{"alter table big rename to big_renamed", "create index on big_renamed (pad)"}, first: true},
	// CREATE TABLE IF NOT EXISTS records no table, since where t_filled exists the index is built
	// on its rows.
	{name: "index after create table if not exists", migrations: []string{
		"create table t_filled (id int); insert into t_filled select id from big;",
		"alter table big add column c bigint; create table if not exists t_filled (id int); create index on t_filled (id);",
	}},
	{name: "index on an existing table", migrations: []string{"create index big_kind on big (kind)"}},
	{name: "create table as", migrations: []string{paired("create table t_as as select id from big;")}},
	{name: "select into", migrations: []string{paired("select id into t_into from big;")}},
	{name: "partition of", migrations: []string{paired("create table big_part partition of big for values in (1);")}},
	{name: "materialized view", migrations: []string{paired("create materialized view mv as select id from big;")}},
	{name: "update beside an admitted column", migrations: []string{"alter table big add column c bigint; update big set spare = 1;"}},

	// ALTER INDEX is admitted in one form alone (catalogOnlyAlterIndex). fastupdate on, with no
	// value and RESET are as catalog-only, and are refused because no migration turns the option
	// on; another option would need an argument of its own; SET TABLESPACE copies the index's
	// files; big_pad is a btree, which has no fastupdate. A migration's own SET of search_path
	// takes its catalog reads away, and the read of the index's access method with them.
	{name: "fastupdate on", migrations: []string{"alter index big_words set (fastupdate = on)"}},
	{name: "fastupdate with no value", migrations: []string{"alter index big_words set (fastupdate)"}},
	{name: "reset fastupdate", migrations: []string{"alter index big_words reset (fastupdate)"}},
	{name: "another option of a GIN index", migrations: []string{"alter index big_words set (gin_pending_list_limit = 128)"}},
	{name: "fastupdate off beside another option", migrations: []string{"alter index big_words set (fastupdate = off, gin_pending_list_limit = 128)"}},
	{name: "fastupdate off on a btree", migrations: []string{"alter index big_pad set (fastupdate = off)"}},
	{name: "set tablespace of a GIN index", migrations: []string{"alter index big_words set tablespace pg_default"}},
	{name: "fastupdate off and set tablespace", migrations: []string{"alter index big_words set (fastupdate = off), set tablespace pg_default"}},
	{name: "fastupdate off after its own set of search_path", migrations: []string{"set local search_path = public; alter index big_words set (fastupdate = off)"}},

	// The plan's own rows. Under a search_path the migration sets, even text can resolve to a type
	// of another schema, so without the catalog a text column is judged on size (D4).
	{name: "text column after its own search_path", migrations: []string{"set search_path = other, pg_catalog, public; alter table big add column c text;"}},
	{name: "inherits", migrations: []string{paired("create table t_inh () inherits (big);")}},
	// Postgres casts 1 to vol_target through the fixture's volatile cast function, and rewrites
	// the table to give each row a value of its own.
	{name: "default through a volatile cast", migrations: []string{"alter table big add column c vol_target default 1"}},
	// After a pending DROP TABLE big2 the name could resolve to a type of a later schema of the
	// search_path, which the census did not read (D3).
	{name: "row type of a table", migrations: []string{"alter table big add column c big2"}},
	// LOCK TABLE needs no catalog read and sizes big, so the refusal comes from ALTER TYPE alone,
	// which the census admitted as alter table before it read objtype (D5).
	{name: "alter type add attribute", migrations: []string{"alter type pair add attribute c text; lock table big in access exclusive mode;"}},
	// A session SET turns off the reads of every later migration (D1). The runner resets the
	// connection's session after each migration, so no later migration meets the setting, and the
	// rule only refuses more.
	{name: "after a session set search_path", migrations: []string{"set search_path = public", addColumn}},
	{name: "after a session set of a quoted Search_Path", migrations: []string{`set "Search_Path" = public`, addColumn}},
	// A session SET or a RESET of any setting but lock_timeout and statement_timeout, set time zone
	// included, turns off the reads of every later migration (catalogReadsOff).
	{name: "after a session set of a setting off the list", migrations: []string{"set standard_conforming_strings = off", addColumn}},
	{name: "after a reset of a setting off the list", migrations: []string{"reset backslash_quote", addColumn}},
	{name: "after set time zone", migrations: []string{"set time zone 'UTC'", addColumn}},
	// The census cannot see what a migration it cannot parse changes (D2).
	{name: "after a migration that does not parse", migrations: []string{"create tabel broken (id int)", addColumn}},

	// R4's list: each first migration changes what a name resolves to, and none of its statements
	// is on the keep-on list (keepsReadsOn), so the second reads no catalog and its added column
	// is judged on size. The census only parses these statements and never runs them, so the role
	// nobody_1792 need not exist. vol_target_of is the fixture's cast function, so a replace of it
	// alters the cast; an ALTER FUNCTION is off the list whatever function it alters.
	{name: "after create cast", migrations: []string{"create cast (text as mood) with inout", addColumn}},
	{name: "after drop cast", migrations: []string{"drop cast (int as vol_target)", addColumn}},
	{name: "after create schema", migrations: []string{"create schema s2", addColumn}},
	{name: "after drop schema", migrations: []string{"drop schema other", addColumn}},
	{name: "after rename type", migrations: []string{"alter type mood rename to mood2", addColumn}},
	{name: "after add enum value", migrations: []string{"alter type mood add value 'idle'", addColumn}},
	{name: "after set schema of a table", migrations: []string{"alter table big2 set schema other", addColumn}},
	{name: "after create extension", migrations: []string{"create extension if not exists pgcrypto", addColumn}},
	{name: "after create domain", migrations: []string{"create domain d2 as int", addColumn}},
	{name: "after reset search_path", migrations: []string{"reset search_path", addColumn}},
	{name: "after set schema", migrations: []string{"set schema 'public'", addColumn}},
	{name: "after type owner", migrations: []string{"alter type mood owner to current_user", addColumn}},
	{name: "after domain owner", migrations: []string{"alter domain positive owner to current_user", addColumn}},
	{name: "after schema owner", migrations: []string{"alter schema other owner to current_user", addColumn}},
	{name: "after drop owned", migrations: []string{"drop owned by nobody_1792", addColumn}},
	{name: "after reassign owned", migrations: []string{"reassign owned by nobody_1792 to current_user", addColumn}},
	{name: "after grant on schema", migrations: []string{"grant usage on schema other to public", addColumn}},
	{name: "after revoke on schema", migrations: []string{"revoke usage on schema other from public", addColumn}},
	{name: "after grant on type", migrations: []string{"grant usage on type mood to public", addColumn}},
	{name: "after alter of a cast's function", migrations: []string{"alter function vol_target_of(int) stable", addColumn}},
	{name: "after drop cascade", migrations: []string{"drop function spare_fn() cascade", addColumn}},
	{name: "after replace of a cast's function", migrations: []string{"create or replace function vol_target_of(int) returns vol_target stable language plpgsql as $$ begin return row($1)::vol_target; end $$", addColumn}},
	// A role holds the USAGE on a schema that each role it inherits from holds, so a change of a
	// role's memberships can change which schemas its lookup finds names in, and a rename of a role
	// changes which schema "$user" names. The roles other_owner_1792 and r_1792 need not exist
	// either.
	{name: "after grant of a role", migrations: []string{"grant other_owner_1792 to current_user", addColumn}},
	{name: "after revoke of a role", migrations: []string{"revoke other_owner_1792 from current_user", addColumn}},
	{name: "after create role in role", migrations: []string{"create role r_1792 in role other_owner_1792", addColumn}},
	{name: "after alter role noinherit", migrations: []string{"alter role nobody_1792 noinherit", addColumn}},
	{name: "after drop role", migrations: []string{"drop role nobody_1792", addColumn}},
	{name: "after rename role", migrations: []string{"alter role nobody_1792 rename to nobody_1792b", addColumn}},
	// A migration's own replace of a cast's function turns its own catalog reads off.
	{name: "beside replace of a cast's function", migrations: []string{"create or replace function vol_target_of(int) returns vol_target stable language plpgsql as $$ begin return row($1)::vol_target; end $$; " + addColumn}},

	// The review's rows. admittedType judges every type a statement names, so the type a default
	// casts to and the element type of an array are held to the rules of the column's type: big2
	// is a table, positive a domain with a constraint, and plain_int one without.
	{name: "default cast to a table's row type", migrations: []string{"alter table big add column c text default 1::big2"}},
	{name: "array of a table's row type", migrations: []string{"alter table big add column c big2[]"}},
	{name: "array of a table's row type with a cast default", migrations: []string{"alter table big add column c big2[] default '{}'::big2[]"}},
	// big2[][] is the type big2[].
	{name: "two-dimensional array of a table's row type", migrations: []string{"alter table big add column c big2[][]"}},
	{name: "array of a domain", migrations: []string{"alter table big add column c positive[]"}},
	{name: "default cast to an array of a domain", migrations: []string{"alter table big add column c int[] default '{}'::plain_int[]"}},
	{name: "default cast to a domain", migrations: []string{"alter table big add column c int default 1::positive"}},
	// The serial names are refused in a cast too, which only refuses more: serial4 resolves to the
	// fixture's enum there.
	{name: "default cast to a serial name", migrations: []string{"alter table big add column c int default 1::serial4"}},
	// admittedCall judges every call of a default. The fixture's other.statement_timestamp shares
	// the name of the pg_catalog function, so the census refuses the name, though other is not on
	// the census's search_path.
	{name: "default calls a name a function of another schema shares", migrations: []string{"alter table big add column c timestamptz default statement_timestamp()"}},
	// With other before pg_catalog, a function of no argument, or one whose arguments all have
	// defaults, that a pending migration creates in other would take the call.
	{name: "default now() under a search_path that lists other before pg_catalog", migrations: []string{"alter table big add column c timestamptz default now()"}, searchPath: "other, pg_catalog, public"},

	// A rename of a relation renames its row type, which keeps every cast that targets it. Under a
	// search_path that lists early before public, mood names the enum public.mood until the first
	// migration renames early.foo to mood. After it, mood names early.mood, and Postgres rewrites
	// big through the fixture's volatile cast from text to that row type, a cast the census never
	// read: so the rename must turn the reads off.
	{name: "after a rename of a table to an enum's name in an earlier schema", migrations: []string{"alter table early.foo rename to mood", "alter table big add column c mood default 'a'::text"}, searchPath: "early, public"},
	// Every rename of a relation turns the reads off as the one above does, since each renames a
	// row type. The census only parses the first statements of the last two rows, so mv_1792 and
	// ft_1792 need not exist.
	{name: "after a rename of a table", migrations: []string{"alter table big3 rename to big3_renamed", addColumn}},
	{name: "after a rename of a view", migrations: []string{"alter view big_view rename to big_view2", addColumn}},
	{name: "after a rename of a materialized view", migrations: []string{"alter materialized view mv_1792 rename to mv_1792b", addColumn}},
	{name: "after a rename of a foreign table", migrations: []string{"alter foreign table ft_1792 rename to ft_1792b", addColumn}},

	// The keep-on list (keepsReadsOn): each first migration holds a statement that is not on it,
	// so the second reads no catalog and its added column is judged on size, whatever the
	// statement changes. A DO block and a CALL run code the census does not read. CREATE TYPE
	// turns the reads off whatever type it makes, so a column of the fixture's enum mood, which
	// the census admits alone (the row "enum column"), is judged on size after it. ALTER ROLE …
	// SET and ALTER DATABASE … SET give a session a search_path the census does not read. CREATE
	// TABLE … AS and SELECT … INTO fill a new table with the rows their query reads, and neither
	// is on the list. A DROP COLUMN … CASCADE drops objects the statement does not name, and
	// creating a C function loads its library, which can run any code. The census only parses
	// these statements, so some_proc_1792, nobody_1792 and dispatch_1792 need not exist.
	{name: "after a DO block", migrations: []string{"do $$ begin end $$", addColumn}},
	{name: "after a call", migrations: []string{"call some_proc_1792()", addColumn}},
	{name: "after create type", migrations: []string{"create type later_t as enum ('a')", "alter table big add column c mood"}},
	{name: "after an altered function no cast calls", migrations: []string{"alter function spare_fn() volatile", addColumn}},
	{name: "after alter role set", migrations: []string{"alter role nobody_1792 set search_path = other", addColumn}},
	{name: "after alter database set", migrations: []string{"alter database dispatch_1792 set search_path = other", addColumn}},
	{name: "after create table as", migrations: []string{"create table t_as_1792 as select 1 as id", addColumn}},
	{name: "after select into", migrations: []string{"select 1 into t_into_1792", addColumn}},
	{name: "after drop column cascade", migrations: []string{"alter table big2 drop column pad cascade", addColumn}},
	{name: "after a function in c", migrations: []string{"create function c_fn_1792() returns int language c as 'mylib', 'f'", addColumn}},
	// A statement on the keep-on list keeps the reads on only while it names no relation of
	// pg_catalog, or one whose rules read one, and calls no set_config (keepsReadsOn): a write to
	// pg_proc or pg_cast can make a cast's function volatile or add a cast. An unqualified pg_ name
	// resolves in pg_catalog first, and a DELETE in a WITH names its table as the statement does.
	// Each statement writes no row (where false).
	{name: "after an update of pg_proc", migrations: []string{"update pg_proc set provolatile = 'v' where false", addColumn}},
	{name: "after an insert into pg_catalog.pg_cast", migrations: []string{"insert into pg_catalog.pg_cast select * from pg_cast where false", addColumn}},
	{name: "after a select whose with deletes from pg_cast", migrations: []string{"with w as (delete from pg_cast where false returning 1) select count(*) from w", addColumn}},

	// The census accounts for every statement that a pending migration's text shows, whoever may
	// run it, and it only parses the first migration of each row: so et_fn_1792 and et_1792 need
	// not exist.
	//
	// Rule 1 (catalogRelation): a statement that names a relation of pg_catalog turns the reads
	// off, a read as well as a write, and so does one that names a view over such a relation: the
	// fixture's proc_view over pg_proc, or a view of information_schema. The parse tree holds a
	// RangeVar bare where its field holds a RangeVar alone, as the table of a CREATE INDEX and of a
	// REFERENCES are, and the census reads it there too.
	{name: "after a select from pg_catalog.pg_proc", migrations: []string{"select count(*) from pg_catalog.pg_proc", addColumn}},
	{name: "after an update through a view over pg_proc", migrations: []string{"update proc_view set provolatile = 'v' where false", addColumn}},
	// Unlike proc_view, proc_view_nested names no catalog relation in its own rule.
	{name: "after a select through two views over pg_proc", migrations: []string{"select count(*) from proc_view_nested", addColumn}},
	{name: "after a select from an information_schema view", migrations: []string{"select count(*) from information_schema.columns", addColumn}},
	{name: "after a create index on a pg_catalog relation", migrations: []string{"create index on pg_catalog.pg_class (oid)", addColumn}},
	{name: "after a reference to a pg_catalog relation", migrations: []string{"alter table big2 add column r oid references pg_catalog.pg_class (oid)", addColumn}},
	// Rule 2 (catalogOrCastFunction, catalogTypeName): a create or a replace of a function whose
	// name pg_catalog holds, in any schema, and a CREATE TABLE whose name pg_catalog holds as the
	// name of a type turn the reads off. The first row is the review's: on PostgreSQL 18.6, after
	// the replace, Postgres rewrote the table for the second migration, which the census exempted.
	{name: "after a replace of pg_catalog.now()", migrations: []string{"create or replace function pg_catalog.now() returns timestamptz language sql volatile as $$ select clock_timestamp() $$", "alter table big add column stamp timestamptz not null default now()"}},
	{name: "after a create of a function whose name pg_catalog holds", migrations: []string{"create function public.now() returns timestamptz language sql stable as $$ select clock_timestamp() $$", addColumn}},
	{name: "after a create table whose name is a pg_catalog type", migrations: []string{"create table public.int4 (id int)", addColumn}},
	// Rule 3: a call of set_config anywhere in a statement on the keep-on list turns the reads off.
	{name: "after a select that calls set_config", migrations: []string{"select set_config('search_path', 'public', false)", addColumn}},
	{name: "after an insert whose value calls set_config", migrations: []string{"insert into big2 (id, pad) select 0, set_config('search_path', 'public', false) where false", addColumn}},
	// Rule 4 (laterExemptionsOff): a pending CREATE EVENT TRIGGER or ALTER EVENT TRIGGER takes the
	// exemption from every later pending migration, and so does a pending migration that does not
	// parse, since the census cannot see whether it creates one. The census admits the second
	// migration's DROP DEFAULT with no catalog read, and a marked concurrent index build without
	// one, so only the first migration refuses them, and the refusal names it.
	{name: "after a create event trigger", migrations: []string{"create event trigger et_pending_1792 on ddl_command_start execute function et_fn_1792()", "alter table big alter column flag drop default"}, says: "the earlier pending migration 0002_row.up.sql creates or alters an event trigger, which can run code of its own on them"},
	{name: "after an alter event trigger", migrations: []string{"alter event trigger et_1792 enable", "alter table big alter column flag drop default"}, says: "the earlier pending migration 0002_row.up.sql creates or alters an event trigger, which can run code of its own on them"},
	{name: "after a migration that does not parse, an admitted form without a catalog read is not exempt either", migrations: []string{"create tabel broken (id int)", "alter table big alter column flag drop default"}, says: "the earlier pending migration 0002_row.up.sql does not parse, so the census cannot see whether it creates or alters an event trigger"},
	{name: "after a create event trigger, a concurrent index build", migrations: []string{"create event trigger et_pending_1792 on ddl_command_start execute function et_fn_1792()", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists big_kind_concurrent on big (kind)"}, says: "the earlier pending migration 0002_row.up.sql creates or alters an event trigger, which can run code of its own on the concurrent index build"},
	// A pending write of pg_catalog.pg_event_trigger can enable a disabled event trigger, as an
	// ALTER EVENT TRIGGER … ENABLE does, and the statement shows the write in its own text. The
	// census reads pg_event_trigger as it stands before any pending migration applies, so it cannot
	// see the trigger the write enables, and the second migration's DROP DEFAULT needs no catalog
	// read. On PostgreSQL 18.6, with artifact_versions at 1.2 GiB, the census exempted such a
	// DROP COLUMN after this UPDATE, and at apply time the trigger counted every row of the table.
	{name: "after an update of pg_catalog.pg_event_trigger", migrations: []string{"update pg_catalog.pg_event_trigger set evtenabled = 'O' where evtname = 'et_1792'", "alter table big alter column flag drop default"}},
	{name: "after an update of pg_event_trigger without its schema", migrations: []string{"update pg_event_trigger set evtenabled = 'O' where evtname = 'et_1792'", "alter table big alter column flag drop default"}},
	// A pending statement of a kind off the keep-on list, and a pending statement that names a
	// relation of pg_catalog wherever it stands, take the exemption from every later pending
	// migration too (takesLaterExemptions), since the census cannot see whether such a statement
	// creates or enables an event trigger. The refusal says what the statement does. A DO block and
	// a CALL run code that the census does not read. A CREATE EXTENSION and an ALTER EXTENSION run
	// the extension's script, which can create an event trigger, as pg_graphql's and Citus's do.
	// CREATE TABLE … AS is of another kind off the list, and so is a SELECT … INTO of a new table.
	// A SELECT … INTO from pg_proc is off the list too, and the census reads the relations it names
	// all the same, so the refusal names pg_proc. The census only parses these statements, so
	// some_proc_1792 and the extension vector need not exist.
	{name: "after a DO block, an admitted form without a catalog read is not exempt either", migrations: []string{"do $$ begin end $$", "alter table big alter column flag drop default"}, says: "the earlier pending migration 0002_row.up.sql runs a DO block, so the census cannot see whether it creates or alters an event trigger, which can run code of its own on them"},
	{name: "after a call, an admitted form without a catalog read is not exempt either", migrations: []string{"call some_proc_1792()", "alter table big alter column flag drop default"}, says: "the earlier pending migration 0002_row.up.sql calls a procedure, so the census cannot see whether it creates or alters an event trigger, which can run code of its own on them"},
	{name: "after create extension, an admitted form without a catalog read is not exempt either", migrations: []string{"create extension if not exists pgcrypto", "alter table big alter column flag drop default"}, says: "the earlier pending migration 0002_row.up.sql creates or alters an extension, so the census cannot see whether it creates or alters an event trigger, which can run code of its own on them"},
	{name: "after alter extension, an admitted form without a catalog read is not exempt either", migrations: []string{"alter extension vector update", "alter table big alter column flag drop default"}, says: "the earlier pending migration 0002_row.up.sql creates or alters an extension, so the census cannot see whether it creates or alters an event trigger, which can run code of its own on them"},
	{name: "after create table as, an admitted form without a catalog read is not exempt either", migrations: []string{"create table t1792_ctas as select 1 as id", "alter table big alter column flag drop default"}, says: "the earlier pending migration 0002_row.up.sql holds a statement that is off the list of statements that keep the catalog reads on, so the census cannot see whether it creates or alters an event trigger, which can run code of its own on them"},
	{name: "after select into, an admitted form without a catalog read is not exempt either", migrations: []string{"select 1 as id into t1792_into_new", "alter table big alter column flag drop default"}, says: "the earlier pending migration 0002_row.up.sql holds a statement that is off the list of statements that keep the catalog reads on, so the census cannot see whether it creates or alters an event trigger, which can run code of its own on them"},
	{name: "after a select into from pg_catalog.pg_proc, an admitted form without a catalog read is not exempt either", migrations: []string{"select oid into t1792_into from pg_catalog.pg_proc where false", "alter table big alter column flag drop default"}, says: `the earlier pending migration 0002_row.up.sql names "pg_catalog"."pg_proc", which can resolve to a relation of pg_catalog or to a relation whose rules read one, so the census cannot see whether it creates or alters an event trigger, which can run code of its own on them`},
	// Under a search_path that lists public before late, evt_shadow names the table
	// public.evt_shadow until the first migration drops that table. After the drop, evt_shadow names
	// the fixture's view late.evt_shadow over pg_event_trigger, so the second migration's UPDATE can
	// enable an event trigger. Catalog read 7 reads every relation of the name in every schema, the
	// view among them, and not only the table that the name resolves to before the drop.
	{name: "after a drop of a table that hides a view over pg_event_trigger, an update of the name", migrations: []string{"drop table public.evt_shadow", "update evt_shadow set evtenabled = 'O' where evtname = 'et_1792'", "alter table big alter column flag drop default"}, searchPath: "public, late", says: `the earlier pending migration 0003_row.up.sql names "evt_shadow", which can resolve to a relation of pg_catalog or to a relation whose rules read one, so the census cannot see whether it creates or alters an event trigger, which can run code of its own on them`},
	// A SET or a RESET of a setting off the list, a set_config call and a create of a table whose
	// name pg_catalog holds turn the catalog reads off for what follows and take no exemption. An
	// UPDATE after one of them that names the fixture's view late.evt_shadow over pg_event_trigger
	// enables an event trigger all the same, so it takes the later exemptions, as the same UPDATE
	// does where the reads are on. On PostgreSQL 18.6, with artifact_versions at 1.2 GiB, the census
	// exempted a DROP COLUMN after each of these pairs, and when the migrations applied, the trigger
	// the UPDATE enabled counted every row of the table.
	{name: "after a session set, an update of a view over pg_event_trigger", migrations: []string{"set work_mem = '64MB'", "update late.evt_shadow set evtenabled = 'O' where evtname = 'et_1792'", "alter table big alter column flag drop default"}},
	{name: "after a set_config call, an update of a view over pg_event_trigger", migrations: []string{"select set_config('work_mem', '64MB', false)", "update late.evt_shadow set evtenabled = 'O' where evtname = 'et_1792'", "alter table big alter column flag drop default"}},
	{name: "after a set local in the same migration, an update of a view over pg_event_trigger", migrations: []string{"set local work_mem = '64MB'; update late.evt_shadow set evtenabled = 'O' where evtname = 'et_1792'", "alter table big alter column flag drop default"}},
	{name: "after a create of a table named like a pg_catalog type, an update of a view over pg_event_trigger", migrations: []string{"create table public.int8range (id int)", "update late.evt_shadow set evtenabled = 'O' where evtname = 'et_1792'", "alter table big alter column flag drop default"}},
	// A statement on the keep-on list that reads a view, or writes a table with a rule, runs the
	// query of that view or rule, and a query that calls set_config changes the session's
	// search_path as a set_config call in the statement does. After the fixture's sp_view or
	// sp_ruled puts sp_1792 first, mood names the domain sp_1792.mood, so the census must not judge
	// the second migration's column by the enum public.mood. On PostgreSQL 18.6, with
	// artifact_versions at 1.2 GiB, the census exempted such an ADD COLUMN after a select of such a
	// view, and when the migrations applied, Postgres gave the column the domain and rewrote the
	// table under ACCESS EXCLUSIVE.
	{name: "after a select of a view whose query calls set_config", migrations: []string{"select * from sp_view", "alter table big add column c mood default 'calm'"}},
	{name: "after an insert into a table whose rule calls set_config", migrations: []string{"insert into sp_ruled values (1)", "alter table big add column c mood default 'calm'"}},
	// A migration that holds an INSERT, an UPDATE, a DELETE, a MERGE, a SELECT or a COPY is never
	// exempt, because none of these is a kind that catalogOnlyStatements admits. Such a statement
	// can run stored code that the catalog holds for the table it writes: a column's default, a
	// check constraint, or a domain's check or default. Each of these in the fixture calls
	// set_config, so after the statement mood names the domain sp_1792.mood, and an added column
	// of the same migration is judged on size all the same. These rows show that refusal, and
	// they are no control for a rule of the census. The same statements in two migrations are
	// TestCensusAndTheRunnerResolveNamesAlikeAfterStoredCodeChangesTheSession in
	// internal/dispatch/store: there the runner gives search_path its reset value at the start of
	// the second migration (resetSettings), so mood names the enum public.mood, as the census read.
	{name: "an insert that runs a column default that calls set_config, beside an added column", migrations: []string{"insert into sp_default (id) values (1); alter table big add column c mood default 'calm'"}},
	{name: "an update that sets a column to a default that calls set_config, beside an added column", migrations: []string{"update sp_default set sp = default; alter table big add column c mood default 'calm'"}},
	{name: "an insert that runs a check constraint that calls set_config, beside an added column", migrations: []string{"insert into sp_check values (1); alter table big add column c mood default 'calm'"}},
	{name: "an insert that runs a domain check that calls set_config, beside an added column", migrations: []string{"insert into sp_domained values (1); alter table big add column c mood default 'calm'"}},
	{name: "an insert that runs a domain default that calls set_config, beside an added column", migrations: []string{"insert into sp_domdefed (id) values (1); alter table big add column c mood default 'calm'"}},
}

// censusOf runs one census, with the table limit at one byte, of sqls as pending migrations
// numbered from 2, after the version 1 the fixture records, and answers each one's census. A
// migration whose first line is the non-transactional marker is one, as Load reads it.
func censusOf(t *testing.T, ctx context.Context, conn *pgx.Conn, sqls []string) []MigrationCensus {
	t.Helper()
	return censusReviewing(t, ctx, conn, sqls, nil)
}

// censusReviewing is censusOf with reviewed as the census's list of reviewed triggers
// (CensusOptions.reviewedTriggers), nil for the package's own.
func censusReviewing(t *testing.T, ctx context.Context, conn *pgx.Conn, sqls []string, reviewed []reviewedTrigger) []MigrationCensus {
	t.Helper()
	migrations := make([]Migration, len(sqls))
	for i, sql := range sqls {
		version := i + 2
		migrations[i] = Migration{Version: version, Name: fmt.Sprintf("%04d_row.up.sql", version), SQL: sql, NonTransactional: nonTransactionalHeader(sql)}
	}
	report, err := Census(ctx, conn, migrations, "schema_migrations", CensusOptions{TableLimit: 1, reviewedTriggers: reviewed})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if len(report.Pending) != len(migrations) {
		t.Fatalf("the census read %d pending migrations, want %d: %+v", len(report.Pending), len(migrations), report.Pending)
	}
	return report.Pending
}

// underSearchPath is conn where searchPath is "", and otherwise a new connection to conn's
// database whose search_path is searchPath by a connection option, closed when the test ends.
// Census resolves names under the search_path that RESET gives (resetSettings), and a connection
// option sets that value, where a session SET of conn's would not reach the census.
func underSearchPath(t *testing.T, ctx context.Context, conn *pgx.Conn, searchPath string) *pgx.Conn {
	t.Helper()
	if searchPath == "" {
		return conn
	}
	config := conn.Config()
	config.RuntimeParams["search_path"] = searchPath
	under, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect with search_path %s: %v", searchPath, err)
	}
	t.Cleanup(func() { under.Close(context.Background()) })
	return under
}

// Each form this repository's migrations write that PostgreSQL runs in the catalog alone is
// exempt from the table limit, whatever the column type: an added column of any type that
// resolves and is neither a domain nor a relation's row type, nor an array of one, with a
// constant, a cast of a constant, a SQL value function or a call of a stable pg_catalog function
// with no argument as its default, and the other subcommands, renames, creates, drops and locks
// that read no existing row. The census runs with the limit at one byte, so every table of the
// fixture is above it, and each row's migration touches such a table: a form that touches no
// table the census sizes shares its migration with an added bigint column of big, which is
// admitted alone.
// Each row asserts that the census still sized a table above the limit for the migration, so a
// pass means the exemption kept the refusal away, not a table the census did not find. A row of
// two migrations shows that a first migration of statements that keep the catalog reads on
// (keepsReadsOn: a CREATE TABLE, a replace of a function whose name neither pg_catalog nor a
// cast's function has, a column rename and the rest; catalogReadsOff: a SET LOCAL, which ends with
// its own migration) leaves the catalog reads of the second one on. A row of three migrations
// shows that, after a first migration that turns the catalog reads off, a second one that names
// only relations that are not of pg_catalog and read none leaves the third one its exemption. The
// census is read-only and its catalog state lives inside one call, so the rows share one database
// and no row reaches the next.
func TestCensusAdmitsEveryCatalogOnlyForm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := catalogOnlyDatabase(t, ctx, 1)
	for _, row := range admittedRows {
		t.Run(row.name, func(t *testing.T) {
			pending := censusOf(t, ctx, conn, row.migrations)
			entry := pending[len(pending)-1]
			if entry.TableSizeExemption != row.kind || len(entry.Refusals) != 0 {
				t.Fatalf("%s: exemption %q, refusals %q; want exempt as %q and no refusal", entry.Migration.Name, entry.TableSizeExemption, entry.Refusals, row.kind)
			}
			if !sizesATableAboveTheLimit(entry) {
				t.Fatalf("%s sized no table above the limit, so the exemption proved nothing: %+v", entry.Migration.Name, entry.Tables)
			}
		})
	}
}

// sizesATableAboveTheLimit says whether the census sized, for entry, a table the migration names
// that exists and is above the one-byte limit.
func sizesATableAboveTheLimit(entry MigrationCensus) bool {
	for _, table := range entry.Tables {
		if table.Exists && table.Through == "" && table.Bytes > 1 {
			return true
		}
	}
	return false
}

// Every form that reads or rewrites rows is still held to the table limit: a volatile default, a
// default through a volatile cast, a column or a cast whose type, or whose array's element type,
// the catalog does not resolve or resolves to a domain or a relation's row type, a call of no
// argument that a function outside pg_catalog could take, a constraint the column's rows are
// checked against, and every other subcommand, rename and statement kind the census does not
// admit. So is an added column whose reading the census cannot trust: after the migration's own
// SET or RESET of a setting other than lock_timeout and statement_timeout, after an earlier
// pending migration's session SET or RESET of such a setting, and after an earlier pending
// migration that holds a statement off the keep-on list, or a statement on it that names a
// relation of pg_catalog or calls set_config (keepsReadsOn lists what keeps the catalog reads
// on), because the census reads the catalog as it stands before any pending migration applies.
// After an earlier pending migration that holds a statement of a kind off the keep-on list (a DO
// block, a CALL, a CREATE or ALTER EXTENSION and a CREATE or ALTER EVENT TRIGGER among them) or a
// statement that names a relation of pg_catalog, or that does not parse, every form is held to
// the limit, one that needs no catalog read included, and the refusal names that migration and
// says why (row.says). The census runs with the limit at one byte, so each refused migration is
// refused on the size of a table it touches; a form that touches no table the census sizes shares
// its migration with an added bigint column of big, which is admitted alone, so the refusal shows
// that the form cost the migration its exemption. A row with a searchPath runs its census under
// that search_path.
func TestCensusStillRefusesEveryFormThatReadsOrRewritesRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := catalogOnlyDatabase(t, ctx, 1)
	for _, row := range refusedRows {
		t.Run(row.name, func(t *testing.T) {
			pending := censusOf(t, ctx, underSearchPath(t, ctx, conn, row.searchPath), row.migrations)
			entry := pending[len(pending)-1]
			if row.first {
				entry = pending[0]
			}
			if entry.TableSizeExemption != "" || entry.ConcurrentIndex || !refusalSays(entry, aboveTheLimit, row.says) {
				t.Fatalf("%s: exemption %q, concurrent index %v, refusals %q; want no exemption and a refusal on size that says %q", entry.Migration.Name, entry.TableSizeExemption, entry.ConcurrentIndex, entry.Refusals, row.says)
			}
		})
	}
}

// TestCensusReadsTheCatalogOfEachRelationNameByItself checks that the census's one catalog read
// of every relation name of the pending migrations (Catalog read 7) gives each name its own
// answers. The first two added columns are exempt on a table above the limit, so neither true
// answer is given to big. The insert into sp_ruled turns off catalog reads through its rule's
// set_config call, so the next added column is refused on size. The read of proc_view_nested,
// which reaches pg_proc through proc_view, takes the exemption from the final DROP DEFAULT.
// That form needs no catalog read, and its size refusal names proc_view_nested.
func TestCensusReadsTheCatalogOfEachRelationNameByItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := catalogOnlyDatabase(t, ctx, 1)
	pending := censusOf(t, ctx, conn, []string{
		addColumn,
		"alter table big add column d mood",
		"insert into sp_ruled values (1)",
		"alter table big add column e bigint",
		"select count(*) from proc_view_nested",
		"alter table big alter column flag drop default",
	})
	for _, entry := range pending[:2] {
		if entry.TableSizeExemption != "alter table" || len(entry.Refusals) != 0 || !sizesATableAboveTheLimit(entry) {
			t.Errorf("%s: exemption %q, refusals %q, tables %+v; want exempt as %q, no refusal and a table sized above the limit", entry.Migration.Name, entry.TableSizeExemption, entry.Refusals, entry.Tables, "alter table")
		}
	}
	if afterRule := pending[3]; afterRule.TableSizeExemption != "" || !refusalSays(afterRule, aboveTheLimit) {
		t.Errorf("%s: exemption %q, refusals %q; want no exemption and a size refusal after the set_config rule", afterRule.Migration.Name, afterRule.TableSizeExemption, afterRule.Refusals)
	}
	const catalogReason = `names "proc_view_nested", which can resolve to a relation of pg_catalog or to a relation whose rules read one`
	if afterView := pending[5]; afterView.TableSizeExemption != "" || !refusalSays(afterView, aboveTheLimit, catalogReason) {
		t.Errorf("%s: exemption %q, refusals %q; want no exemption and a size refusal that says %q", afterView.Migration.Name, afterView.TableSizeExemption, afterView.Refusals, catalogReason)
	}
}

// refusalSays says whether a refusal of entry holds every one of texts.
func refusalSays(entry MigrationCensus, texts ...string) bool {
	for _, refusal := range entry.Refusals {
		holds := true
		for _, text := range texts {
			holds = holds && strings.Contains(refusal, text)
		}
		if holds {
			return true
		}
	}
	return false
}

// An enabled event trigger runs code of its own when a command of its tag runs, and that code can
// read any table, so one on the tag of any kind the census admits takes the exemption away from
// every migration, and the refusal on size names it. Each subtest enables an event trigger on one
// tag alone, runs the census on a migration that holds a statement of that kind and an added
// column of big, which makes the census size a table above the limit (a CREATE VIEW alone sizes
// none), and drops the trigger again. The census reads the tags CREATE TABLE, CREATE VIEW, DROP
// TABLE and ALTER INDEX because it admits those kinds: a census that did not read them would keep
// the exemption, and those four subtests would fail. CREATE EVENT TRIGGER needs a superuser, so the
// test fails under any other login rather than skip, since a skipped run reports ok.
func TestCensusEventTriggerOnAnAdmittedKindCancelsItsExemption(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := catalogOnlyDatabase(t, ctx, 1)
	if _, err := conn.Exec(ctx, "create function noop_event() returns event_trigger language plpgsql as $$ begin end $$"); err != nil {
		t.Fatal(err)
	}
	for i, row := range []struct{ tag, sql string }{
		{"ALTER TABLE", addColumn},
		{"CREATE TABLE", "create table et_new (id int); " + addColumn},
		{"CREATE INDEX", "create table et_idx (id int); create index on et_idx (id); " + addColumn},
		{"CREATE VIEW", "create view et_view as select id from big; " + addColumn},
		{"DROP TABLE", "drop table big3; " + addColumn},
		{"ALTER INDEX", "alter index big_words set (fastupdate = off); " + addColumn},
	} {
		trigger := fmt.Sprintf("et_%d", i+1)
		t.Run(row.tag, func(t *testing.T) {
			if _, err := conn.Exec(ctx, "create event trigger "+trigger+" on ddl_command_end when tag in ('"+row.tag+"') execute function noop_event()"); err != nil {
				t.Fatalf("create event trigger %s, which needs a superuser: %v", trigger, err)
			}
			t.Cleanup(func() {
				if _, err := conn.Exec(context.Background(), "drop event trigger "+trigger); err != nil {
					t.Errorf("drop event trigger %s: %v", trigger, err)
				}
			})
			entry := censusOf(t, ctx, conn, []string{row.sql})[0]
			if entry.TableSizeExemption != "" || !refusalSays(entry, aboveTheLimit, "the enabled event triggers "+trigger+" run code of their own on them") {
				t.Fatalf("exemption %q, refusals %q; want a refusal on size that names %s", entry.TableSizeExemption, entry.Refusals, trigger)
			}
		})
	}
}

// fastupdateFixtureSQL is the database of TestTheCensusAdmitsFastupdateExactlyWherePostgresReadsItOff:
// one table with a GIN index, autovacuum off on it, so that no autovacuum moves the index's
// pending list between a write and the reading of it.
const fastupdateFixtureSQL = `
create table words (id int, words tsvector) with (autovacuum_enabled = off);
create index words_gin on words using gin (words);
`

// fastupdateOptions are texts of the option list of ALTER INDEX … SET (…): spellings of fastupdate
// that PostgreSQL reads as off, as a word, a quoted word, a reserved keyword, a string and a
// number, in either case; spellings it reads as on; and spellings it refuses.
var fastupdateOptions = []string{
	"fastupdate = off", "fastupdate = OFF", `fastupdate = "Off"`, "fastupdate = 'off'", "fastupdate = of",
	"fastupdate = f", "fastupdate = fal", "fastupdate = false", "fastupdate = FALSE", "fastupdate = 'False'",
	"fastupdate = n", "fastupdate = no", "fastupdate = 'NO'", "fastupdate = 0", "fastupdate = 00", "fastupdate = -0", "fastupdate = '0'",
	"fastupdate = on", "fastupdate = 'on'", "fastupdate = true", "fastupdate = t", "fastupdate = yes", "fastupdate = 1", "fastupdate",
	"fastupdate = o", "fastupdate = ' off'", "fastupdate = 'offf'", "fastupdate = 'falsee'", "fastupdate = 'nö'", "fastupdate = 0.0",
	"fastupdate = none", "fastupdate = off[]", `"FastUpdate" = off`, "x.fastupdate = off",
}

// The census admits ALTER INDEX … SET (fastupdate = …) exactly where PostgreSQL reads the value as
// off. For each option text the test asks the classifier, as the census asks it, then in a
// transaction it rolls back sets the option, inserts a row and reads how many pending pages
// gin_clean_pending_list moves into the index: none where the index took the row in at once,
// which is what fastupdate off does. A text PostgreSQL refuses is not off. The control is the
// index's own default, fastupdate on, under which the same insert leaves a page pending, so a
// reading of 0 is the option's doing; and at least one text must read as off, so the test cannot
// pass by refusing every text. gin_clean_pending_list moves the list in place, which a rollback
// does not undo, so each text starts from an empty list.
func TestTheCensusAdmitsFastupdateExactlyWherePostgresReadsItOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := fixtureDatabase(t, ctx, "pgmigrate_fastupdate", "fastupdate test", fastupdateFixtureSQL)
	// pendingAfterAnInsert inserts a row in tx and answers the pending pages that
	// gin_clean_pending_list then moves into the index.
	pendingAfterAnInsert := func(t *testing.T, tx pgx.Tx) int {
		t.Helper()
		if _, err := tx.Exec(ctx, "insert into words values (1, 'alpha beta gamma')"); err != nil {
			t.Fatalf("insert a row: %v", err)
		}
		var pages int
		if err := tx.QueryRow(ctx, "select gin_clean_pending_list('words_gin')").Scan(&pages); err != nil {
			t.Fatalf("empty the pending list: %v", err)
		}
		return pages
	}
	// readsOff sets option in a transaction it rolls back and says whether the index then takes a
	// row in at once, false where PostgreSQL refuses the option.
	readsOff := func(t *testing.T, option string) bool {
		t.Helper()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if option != "" {
			var pgErr *pgconn.PgError
			if _, err := tx.Exec(ctx, "alter index words_gin set ("+option+")"); errors.As(err, &pgErr) {
				return false
			} else if err != nil {
				t.Fatalf("set %s: %v", option, err)
			}
		}
		return pendingAfterAnInsert(t, tx) == 0
	}
	if readsOff(t, "") {
		t.Fatal("with fastupdate at its default the insert left nothing pending, so a reading of 0 decides nothing")
	}
	var off int
	for _, option := range fastupdateOptions {
		t.Run(option, func(t *testing.T) {
			sql := "alter index words_gin set (" + option + ")"
			classify, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatalf("begin the classifier's transaction: %v", err)
			}
			classified, err := tableSizeExemption(ctx, classify, classify, sql)
			if rollback := classify.Rollback(ctx); err == nil {
				err = rollback
			}
			if err != nil {
				t.Fatalf("classify: %v", err)
			}
			admitted, isOff := classified.exemption == "alter index", readsOff(t, option)
			if isOff {
				off++
			}
			if admitted != isOff {
				t.Errorf("%s: the census admitted it: %v; PostgreSQL read fastupdate as off: %v", sql, admitted, isOff)
			}
		})
	}
	if off == 0 {
		t.Fatal("PostgreSQL read no option text as off, so the test decided nothing")
	}
}

// premiseTables are the large tables the premise test reads for every row: the census sizes only
// the tables a migration names, but a statement that read a view's base table or a LIKE source
// would hold the migration's locks for the read as well.
var premiseTables = []string{"big", "big2", "big3"}

// tableReading is what the premise test reads of one large table by the OID it took before the
// statement: its relfilenode, nil where the table has no pg_class row any more, and the heap
// blocks the transaction has fetched from it so far.
type tableReading struct {
	relfilenode *uint32
	blocks      int64
}

// String prints a reading for a failure message.
func (r tableReading) String() string {
	if r.relfilenode == nil {
		return fmt.Sprintf("no pg_class row, %d blocks fetched", r.blocks)
	}
	return fmt.Sprintf("relfilenode %d, %d blocks fetched", *r.relfilenode, r.blocks)
}

// premiseRun is one statement as the premise test runs it: the classifier's answer, asked before
// the statement ran, the statement's own error, and each large table's reading before and after
// the statement.
type premiseRun struct {
	exemption     string
	err           error
	before, after map[string]tableReading
}

// runPremise asks the classifier about sql, then runs sql in a savepoint of a transaction that it
// rolls back, reading each large table by its OID before and after. The classifier is asked first,
// in a read-only repeatable-read transaction of its own, as the census asks it, because once a
// CREATE TABLE has run, Catalog read 4 would find the table. pg_stat_get_xact_blocks_fetched
// already holds the blocks of the transaction's earlier reads, and of earlier transactions whose
// counts are not flushed yet, so a reading is the difference between before and after inside one
// transaction.
func runPremise(t *testing.T, ctx context.Context, conn *pgx.Conn, sql string) premiseRun {
	t.Helper()
	var run premiseRun
	classify, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the classifier's transaction: %v", err)
	}
	defer func() { _ = classify.Rollback(ctx) }()
	classified, err := tableSizeExemption(ctx, classify, classify, sql)
	if err != nil {
		t.Fatalf("classify: %v", err)
	}
	run.exemption = classified.exemption
	if err := classify.Rollback(ctx); err != nil {
		t.Fatalf("roll the classifier's transaction back: %v", err)
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	oids := make(map[string]uint32, len(premiseTables))
	for _, table := range premiseTables {
		var oid uint32
		if err := tx.QueryRow(ctx, "select $1::regclass::oid", table).Scan(&oid); err != nil {
			t.Fatalf("take the oid of %s: %v", table, err)
		}
		oids[table] = oid
	}
	run.before = readTables(t, ctx, tx, oids)
	statement, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, run.err = statement.Exec(ctx, sql); run.err != nil {
		err = statement.Rollback(ctx)
	} else {
		err = statement.Commit(ctx)
	}
	if err != nil {
		t.Fatalf("end the savepoint: %v", err)
	}
	run.after = readTables(t, ctx, tx, oids)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	return run
}

// readTables reads each table of oids by its OID: its relfilenode and the heap blocks the
// transaction has fetched from it.
func readTables(t *testing.T, ctx context.Context, tx pgx.Tx, oids map[string]uint32) map[string]tableReading {
	t.Helper()
	readings := make(map[string]tableReading, len(oids))
	for table, oid := range oids {
		var reading tableReading
		if err := tx.QueryRow(ctx, "select (select relfilenode from pg_class where oid = $1::oid), pg_stat_get_xact_blocks_fetched($1::oid)", oid).Scan(&reading.relfilenode, &reading.blocks); err != nil {
			t.Fatalf("read %s by its oid: %v", table, err)
		}
		readings[table] = reading
	}
	return readings
}

// rewrote says whether the statement of run changed the relfilenode of table, which still exists.
func (run premiseRun) rewrote(table string) bool {
	before, after := run.before[table].relfilenode, run.after[table].relfilenode
	return before != nil && after != nil && *before != *after
}

// fetched is how many heap blocks of table the statement of run read.
func (run premiseRun) fetched(table string) int64 {
	return run.after[table].blocks - run.before[table].blocks
}

// The premise of every exemption: each statement the classifier admits reads no heap block of an
// existing table and rewrites none, so the time it holds its lock does not grow with the table.
// It runs on PostgreSQL 18, which production runs, on tables of at least 1,000 heap pages, every
// row of one migration of TestCensusAdmitsEveryCatalogOnlyForm and
// TestCensusStillRefusesEveryFormThatReadsOrRewritesRows, from the same Go values, so the tests
// cannot drift apart. For each row it asks the classifier, then runs the row in a transaction it
// rolls back, and reads each of the three large tables by the OID it took before: its
// relfilenode, which a rewrite changes, and the heap blocks the transaction fetched from it.
// Parallel workers are off, because the counter misses their reads. A statement the classifier
// admits must run, read no block of any of the three tables, and keep the relfilenode of each one
// that still exists, and every admitted row of the census test must be admitted here too, so the
// test cannot pass by refusing everything. A statement the classifier refuses may fail or move a
// reading. The controls show that the reading works: each is refused, and each must move its
// reading, or the test fails.
func TestEveryAdmittedFormReadsAndRewritesNoRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := catalogOnlyDatabase(t, ctx, 40000)
	var version string
	if err := conn.QueryRow(ctx, "show server_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("server_version %s", version)
	if !strings.HasPrefix(version, "18.") {
		t.Fatalf("server_version %s, want PostgreSQL 18, which production runs", version)
	}
	for _, table := range premiseTables {
		var pages int64
		if err := conn.QueryRow(ctx, "select pg_relation_size($1::regclass) / current_setting('block_size')::int", table).Scan(&pages); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s holds %d heap pages", table, pages)
		if pages < 1000 {
			t.Fatalf("%s holds %d heap pages, want at least 1,000", table, pages)
		}
	}
	// Parallel workers are off on every connection a statement runs on, since the counter misses
	// their reads.
	serial := func(t *testing.T, conn *pgx.Conn) {
		t.Helper()
		if _, err := conn.Exec(ctx, "set max_parallel_workers_per_gather = 0; set max_parallel_maintenance_workers = 0"); err != nil {
			t.Fatal(err)
		}
	}
	serial(t, conn)
	// checkAdmitted holds a statement the classifier admits to the premise.
	checkAdmitted := func(t *testing.T, run premiseRun) {
		t.Helper()
		if run.err != nil {
			t.Fatalf("admitted as %q, the statement failed on the populated tables: %v", run.exemption, run.err)
		}
		for _, table := range premiseTables {
			if blocks := run.fetched(table); blocks != 0 {
				t.Errorf("admitted as %q, the statement read %d heap blocks of %s", run.exemption, blocks, table)
			}
			if run.rewrote(table) {
				t.Errorf("admitted as %q, the statement rewrote %s: its relfilenode changed", run.exemption, table)
			}
		}
	}
	t.Run("admitted", func(t *testing.T) {
		for _, row := range admittedRows {
			if len(row.migrations) != 1 {
				continue
			}
			t.Run(row.name, func(t *testing.T) {
				run := runPremise(t, ctx, conn, row.migrations[0])
				if run.exemption != row.kind {
					t.Fatalf("the classifier answered %q, want %q as the census test admits it", run.exemption, row.kind)
				}
				checkAdmitted(t, run)
			})
		}
	})
	// A refused row may fail or move a reading. One the classifier admits is held to the premise
	// like any admitted row, so a classifier that admits a refused form fails here too. A row with
	// a searchPath runs under it in both transactions, the classifier's and the statement's, so
	// the statement resolves its names as the census that refused it did.
	t.Run("refused", func(t *testing.T) {
		for _, row := range refusedRows {
			if len(row.migrations) != 1 {
				continue
			}
			t.Run(row.name, func(t *testing.T) {
				rowConn := underSearchPath(t, ctx, conn, row.searchPath)
				if rowConn != conn {
					serial(t, rowConn)
				}
				if run := runPremise(t, ctx, rowConn, row.migrations[0]); run.exemption != "" {
					checkAdmitted(t, run)
				}
			})
		}
	})
	t.Run("controls", func(t *testing.T) {
		for _, control := range []struct {
			name, sql string
			moved     func(premiseRun) bool
		}{
			{"a volatile default rewrites big", "alter table big add column u uuid default gen_random_uuid()", func(run premiseRun) bool { return run.rewrote("big") }},
			{"a default through a volatile cast rewrites big", "alter table big add column v vol_target default 1", func(run premiseRun) bool { return run.rewrote("big") }},
			{"a check reads big", "alter table big add column c int check (c > 0)", func(run premiseRun) bool { return run.fetched("big") > 0 }},
			// ref is nullable and holds no null, so Postgres scans big for one.
			{"set not null reads big", "alter table big alter column ref set not null", func(run premiseRun) bool { return run.fetched("big") > 0 }},
			// The count reads big3 before the drop removes its pg_class row, and the counter is read
			// by the OID taken before both.
			{"a count before drop table reads big3", "select count(*) from big3; drop table big3;", func(run premiseRun) bool { return run.fetched("big3") > 0 }},
		} {
			t.Run(control.name, func(t *testing.T) {
				run := runPremise(t, ctx, conn, control.sql)
				if run.exemption != "" {
					t.Errorf("the classifier admitted the control as %q", run.exemption)
				}
				if run.err != nil {
					t.Fatalf("the control failed: %v", run.err)
				}
				if !control.moved(run) {
					t.Fatalf("the control did not move its reading: before %+v, after %+v", run.before, run.after)
				}
			})
		}
	})
}
