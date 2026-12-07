package main

//ci:reads .dispatch/architecture/** The migration policy tests load the architecture notes through tables.Load.
//ci:reads packages/envoy/internal/dispatch/store/migrations/** The owner tests read Dispatch's migration history to find the tables behind indexes and sequences.

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const testDir = "packages/envoy/internal/dispatch/store/migrations"
const testFile = "20000000000001_plant.up.sql"
const ownershipFixtureSQL = `create table issues (id int, title text, scratch_note text); create table events (id int);`

func loadTestRecords(t *testing.T) *tables.Set {
	t.Helper()
	set, err := tables.Load(os.DirFS("../../../../../.."))
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func loadTestMigrations(t *testing.T, files map[string]string) []pgmigrate.Migration {
	t.Helper()
	fsys := make(fstest.MapFS, len(files))
	for name, sql := range files {
		fsys[testDir+"/"+name] = &fstest.MapFile{Data: []byte(sql)}
	}
	migrations, err := pgmigrate.Load(fsys, testDir)
	if err != nil {
		t.Fatal(err)
	}
	return migrations
}

func checkTestMigration(t *testing.T, records *tables.Set, sql, wantRefusal string) {
	t.Helper()
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": ownershipFixtureSQL})
	checkTestMigrationWithBase(t, history, records, records, sql, wantRefusal)
}

func checkTestMigrationWithBase(t *testing.T, history []pgmigrate.Migration, base, head *tables.Set, sql, wantRefusal string) {
	t.Helper()
	checkTestMigrationWithHistories(t, history, history, base, head, sql, wantRefusal)
}

func checkTestMigrationWithHistories(t *testing.T, baseHistory, headHistory []pgmigrate.Migration, base, head *tables.Set, sql, wantRefusal string) {
	t.Helper()
	migrations := loadTestMigrations(t, map[string]string{testFile: sql})
	result := checkAddedMigrations(testDir, baseHistory, headHistory, migrations, base, head, nil)
	if wantRefusal == "" {
		if len(result.refusals) != 0 || len(result.paths) != 1 || result.paths[0] != testDir+"/"+testFile {
			t.Fatalf("paths = %v, refusals = %v, want %s accepted", result.paths, result.refusals, testFile)
		}
	} else if len(result.paths) != 0 || len(result.refusals) != 1 ||
		!strings.Contains(result.refusals[0].Error(), testFile+":") || !strings.Contains(result.refusals[0].Error(), wantRefusal) {
		t.Fatalf("paths = %v, refusals = %v, want a refusal naming %s and saying %q", result.paths, result.refusals, testFile, wantRefusal)
	}
}

func TestAnAddedMigrationNamesAKnownOwner(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_issues.up.sql": "create table issues (title text);"})
	for _, row := range []struct{ name, sql, refusal string }{
		{"no owner", "alter table issues add column scratch_note text;", "line 1 must be -- owner:"},
		{"unknown owner", "-- owner: not-a-dispatch-owner\nselect 1;", `unknown owner "not-a-dispatch-owner"`},
		{"line 2 after the marker", "-- pgmigrate:non-transactional\r\n-- owner: issues\r\ncreate index concurrently if not exists issues_scratch_idx on issues (title);", ""},
		{"line 1", "-- owner: issues\nalter table public.issues add column scratch_note text;", ""},
		{"line 2 with no marker", "-- summary\n-- owner: issues\nselect 1;", "line 1 must be -- owner:"},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkTestMigrationWithBase(t, history, records, records, row.sql, row.refusal)
		})
	}
}

func TestAnOlderPullRequestOwnMigrationNeedsNoOwnerOrSquawk(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	const normal = "20000000000002_new.up.sql"
	migrations := loadTestMigrations(t, map[string]string{
		testFile: "create table unrecorded_fixture (id int);",
		normal:   "-- owner: issues\nselect 1;",
	})
	result := checkAddedMigrations(testDir, nil, nil, migrations, records, records, map[string]bool{testDir + "/" + testFile: true})
	if len(result.refusals) != 0 {
		t.Fatalf("added migrations were refused: %v", result.refusals)
	}
	var log strings.Builder
	result.report(&log, 42)
	if want := "edited-migrations: PR #42 admits " + testDir + "/" + testFile + " without an owner line or Squawk\n"; log.String() != want {
		t.Fatalf("admission log = %q, want %q", &log, want)
	}
	added := filepath.Join(t.TempDir(), "added.txt")
	if err := result.write(added, false, &log); err != nil {
		t.Fatal(err)
	}
	paths, err := os.ReadFile(added)
	if want := testDir + "/" + normal + "\n"; err != nil || string(paths) != want {
		t.Fatalf("Squawk paths = %q, %v; want %q", paths, err, want)
	}
}

func TestAdmissionRefusesInvalidAndUnreadablePathLists(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	invalid := filepath.Join(dir, "invalid.txt")
	if err := os.WriteFile(invalid, []byte(testDir+"/"+testFile+"\n\n../outside.sql\n"), 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing.txt")
	for _, row := range []struct{ file, diagnostic string }{
		{invalid, invalid + `: not a repository-relative file: "../outside.sql"`},
		{missing, "open " + missing + ": "},
	} {
		t.Run(filepath.Base(row.file), func(t *testing.T) {
			var stdout, stderr strings.Builder
			args := []string{"--base", "base", "--admit-pr", "42", "--admit-files", row.file}
			if status := run(args, &stdout, &stderr); status != 2 ||
				!strings.HasPrefix(stderr.String(), "edited-migrations: read PR #42 files: "+row.diagnostic) {
				t.Fatalf("status = %d, stderr = %q", status, stderr.String())
			}
		})
	}
}

func TestAnAddedMigrationWritesOnlyItsOwnersTables(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history, err := pgmigrate.Load(os.DirFS("../../../../../.."), testDir)
	if err != nil {
		t.Fatal(err)
	}
	ownedBy := func(object, owner string) string {
		return fmt.Sprintf("%s, owned by %q; put it in a migration of its own whose `-- owner:` line names %s", object, owner, owner)
	}
	ownedOn := func(object, owner, table string) string {
		return ownedBy(object, owner) + fmt.Sprintf(" (on table %q)", table)
	}
	rows := []struct{ name, sql, refusal string }{
		{"foreign write", `update public.events set payload = null;`, `table "events", owned by "platform"`},
		{"foreign alter", `alter table events add column scratch_note text;`, `table "events", owned by "platform"`},
		{"foreign drop", `drop table if exists public.events;`, `table "events", owned by "platform"`},
		{"foreign writable CTE", `with deleted as (delete from events returning *) select * from deleted;`, `table "events", owned by "platform"`},
		{"own write and foreign read", `update issues set title = 'x' where exists (select from events);`, ""},
		{"created table", `create table scratch (id int); insert into public.scratch values (1);`, ""},
		{"IF NOT EXISTS keeps the owner", `create table if not exists events (id int);`, `table "events", owned by "platform"`},
		// CREATE … IF NOT EXISTS of a name that a relation holds leaves that relation and is judged as a change of it.
		{"IF NOT EXISTS sequence over a foreign table, then add a column", `create sequence if not exists events; alter table events add column x int;`, `owner "issues" cannot create if not exists table "events", owned by "platform"`},
		{"IF NOT EXISTS sequence over a foreign table, then rename it", `create sequence if not exists events; alter table events rename to scratch_events;`, `owner "issues" cannot create if not exists table "events", owned by "platform"`},
		{"IF NOT EXISTS sequence over a foreign table, then drop a column", `create sequence if not exists events; alter table events drop column type;`, `owner "issues" cannot create if not exists table "events", owned by "platform"`},
		{"IF NOT EXISTS sequence over a foreign table, then grant on it", `create sequence if not exists events; grant select on events to public;`, `owner "issues" cannot create if not exists table "events", owned by "platform"`},
		{"IF NOT EXISTS sequence over a foreign table, then comment on it", `create sequence if not exists events; comment on table events is 'x';`, `owner "issues" cannot create if not exists table "events", owned by "platform"`},
		{"IF NOT EXISTS sequence over a foreign table, then index it", `create sequence if not exists events; create index on events (type);`, `owner "issues" cannot create if not exists table "events", owned by "platform"`},
		{"IF NOT EXISTS materialized view over a foreign table", `create materialized view if not exists events as select 1 as id; alter table events add column x int;`, `owner "issues" cannot create if not exists table "events", owned by "platform"`},
		{"IF NOT EXISTS table over a foreign index", `create table if not exists events_person_words_destinations (id int);`, ownedOn(`create if not exists index "events_person_words_destinations"`, "platform", "events")},
		{"IF NOT EXISTS over an own table remembers no sequence", `create sequence if not exists issues; select nextval('issues');`, `cannot attribute nextval on sequence "issues" to one owner`},
		{"view of a foreign table's name", `create view events as select 1 as id;`, `cannot create view "events": table "events" holds the name`},
		{"other schema", `update other.issues set title = 'x';`, `table "other.issues" has no owner record`},
		{"truncate cascade", `truncate table issues cascade;`, "TRUNCATE CASCADE"},
		{"unqualified function write", `select delivery_changes_drain(1);`, `owner "issues" cannot write or alter table "delivery_changes", owned by "deploys"`},
		{"public function write", `select public.delivery_changes_drain(1);`, `table "delivery_changes", owned by "deploys"`},
		{"PL/pgSQL expression", `do $$ begin if delivery_changes_drain(1) = 0 then null; end if; end $$;`, `table "delivery_changes", owned by "deploys"`},
		{"PL/pgSQL assignment", `do $$ declare n int; begin n := delivery_changes_drain(1); end $$;`, `table "delivery_changes", owned by "deploys"`},
		{"unknown function", `select unknown_writer();`, "unresolved SQL function unknown_writer"},
		{"function in another schema", `select other.delivery_changes_drain(1);`, "unresolved SQL function other.delivery_changes_drain"},
		{"catalog function", `select pg_catalog.now();`, ""},
		{"owned function without writes", `select ask_search_suffix('x');`, ""},
		{"DO with dynamic EXECUTE", `do $$ declare q text := current_setting('app.sql'); begin execute q; end $$;`, "EXECUTE uses a non-constant string"},
		{"DO with static foreign write", `do $$ begin delete from events; end $$;`, `table "events", owned by "platform"`},
		{"DO with static own write", `do $$ begin update issues set title = 'x'; end $$;`, ""},
		{"DO can create an index on an owned table", `do $$ begin create index scratch_idx on issues (key); end $$;`, ""},
		{"function with static foreign write", `create function scratch() returns void language sql as $$ delete from events; $$;`, `table "events", owned by "platform"`},
		{"function with constant own EXECUTE", `create function scratch() returns void language plpgsql as $$ begin execute 'insert into issues (key) values ($1)' using 'X-1'; end $$;`, ""},
		{"function with constant foreign EXECUTE", `create function scratch() returns void language plpgsql as $$ begin execute 'insert into events (type) values (''created'')'; end $$;`, `table "events", owned by "platform"`},
		{"function with non-constant EXECUTE", `create function scratch(q text) returns void language plpgsql as $$ begin execute q; end $$;`, "EXECUTE uses a non-constant string"},
		{"function cannot create an index even on an owned table", `create function scratch() returns void language plpgsql as $$ begin create index scratch_idx on issues (key); end $$;`, "statement kind IndexStmt has no rule in a stored body"},
		{"function cannot call an unread procedure", `create function scratch() returns void language plpgsql as $$ begin call p(); end $$;`, "statement kind CallStmt has no rule in a stored body"},
		{"foreign write in USING", `do $$ begin execute 'select $1' using delivery_changes_drain(1); end $$;`, `table "delivery_changes", owned by "deploys"`},
		{"FOR EXECUTE with a constant query", `do $$ declare r record; begin for r in execute 'select 1' loop update issues set title = 'x'; end loop; end $$;`, ""},
		{"RETURN QUERY EXECUTE with a foreign write", `create function scratch() returns setof text language plpgsql as $$ begin return query execute 'delete from events returning type'; end $$;`, `table "events", owned by "platform"`},
		{"OPEN FOR EXECUTE with a non-constant query", `do $$ declare c refcursor; q text := current_setting('app.sql'); begin open c for execute q; end $$;`, "EXECUTE uses a non-constant string"},
		{"replacement trigger function", `create or replace function issues_search() returns trigger language plpgsql as $$ begin new.search := to_tsvector(new.title); return new; end $$;`, ""},
		{"drop foreign index", `drop index events_unpublished_ready;`, ownedOn(`drop index "events_unpublished_ready"`, "platform", "events")},
		{"rename foreign index", `alter index events_unpublished_ready rename to events_unpublished_other;`, ownedOn(`rename index "events_unpublished_ready"`, "platform", "events")},
		{"alter foreign index", `alter index events_unpublished_ready set (fillfactor = 80);`, ownedOn(`alter index "events_unpublished_ready"`, "platform", "events")},
		{"comment on foreign index", `comment on index events_unpublished_ready is 'other';`, ownedOn(`comment on index "events_unpublished_ready"`, "platform", "events")},
		{"create foreign index", `create index scratch_events_idx on events (type);`, ownedOn(`create index "scratch_events_idx"`, "platform", "events")},
		{"drop foreign function", `drop function public.events_session_title();`, ownedBy(`drop function "events_session_title"`, "agents")},
		{"replace foreign function", `create or replace function events_session_title() returns trigger language plpgsql as $$ begin return new; end $$;`, ownedBy(`create or replace function "events_session_title"`, "agents")},
		{"alter foreign function", `alter function events_session_title() stable;`, ownedBy(`alter function "events_session_title"`, "agents")},
		{"rename foreign function", `alter function events_session_title() rename to scratch;`, ownedBy(`rename function "events_session_title"`, "agents")},
		{"rename own function onto another owner's name", `alter function issues_search() rename to events_session_title;`, ownedBy(`rename function "events_session_title"`, "agents")},
		{"rename own function and call it", `create function scratch() returns int language sql as $$ select 1 $$; alter function scratch() rename to scratch_renamed; select scratch_renamed();`, ""},
		{"move a function onto another owner's name", `create function archive.events_session_title(int) returns int language sql as $$ select 1 $$; alter function archive.events_session_title(int) set schema public;`, ownedBy(`set schema of function "events_session_title"`, "agents")},
		{"drop each overload of a created function", `create function scratch_guard(int) returns int language sql as $$ select 1 $$; create function scratch_guard(text) returns int language sql as $$ select 2 $$; drop function scratch_guard(int), scratch_guard(text);`, ""},
		{"rename one overload of a created function and drop the other", `create function scratch_guard(int) returns int language sql as $$ select 1 $$; create function scratch_guard(text) returns int language sql as $$ select 2 $$; alter function scratch_guard(int) rename to scratch_guard_int; drop function scratch_guard(text), scratch_guard_int(int);`, ""},
		{"grant on foreign table", `grant all on events to public;`, ownedBy(`grant on table "events"`, "platform")},
		{"grant in schema", `grant select on all tables in schema public to public;`, `cannot attribute grant on all objects in schema "public" to one owner`},
		{"revoke on own table", `revoke select on issues from public;`, ""},
		{"revoke cascade on own table", `revoke select on issues from public cascade;`, "REVOKE CASCADE has no statically readable targets"},
		{"revoke on foreign sequence", `revoke usage on sequence public.events_id_seq from public;`, ownedOn(`revoke on sequence "events_id_seq"`, "platform", "events")},
		{"restart foreign sequence", `alter sequence events_id_seq restart with 1;`, ownedOn(`alter sequence "events_id_seq"`, "platform", "events")},
		{"setval on foreign sequence", `select pg_catalog.setval('public.events_id_seq'::regclass, 1);`, ownedOn(`setval on sequence "events_id_seq"`, "platform", "events")},
		{"create foreign sequence", `create sequence scratch_events_id_seq owned by events.id;`, ownedOn(`create sequence "scratch_events_id_seq"`, "platform", "events")},
		{"rename foreign sequence", `alter sequence events_id_seq rename to old_events_id_seq;`, ownedOn(`rename sequence "events_id_seq"`, "platform", "events")},
		{"drop foreign sequence", `drop sequence events_id_seq;`, ownedOn(`drop sequence "events_id_seq"`, "platform", "events")},
		{"comment on foreign sequence", `comment on sequence events_id_seq is 'other';`, ownedOn(`comment on sequence "events_id_seq"`, "platform", "events")},
		{"nextval on foreign sequence", `select nextval('events_id_seq');`, ownedOn(`nextval on sequence "events_id_seq"`, "platform", "events")},
		{"nextval default on foreign sequence", `alter table issues add column scratch bigint default nextval('events_id_seq');`, ownedOn(`nextval on sequence "events_id_seq"`, "platform", "events")},
		{"nextval on own sequence", `create table scratch (id bigserial); select nextval('scratch_id_seq');`, ""},
		{"nextval with unreadable target", `select nextval(current_setting('app.sequence'));`, "cannot attribute nextval sequence argument to one owner"},
		{"clean foreign GIN pending list", `select gin_clean_pending_list('events_person_words_destinations');`, ownedOn(`gin_clean_pending_list on index "events_person_words_destinations"`, "platform", "events")},
		{"clean own GIN pending list", `select gin_clean_pending_list('issues_search');`, ""},
		{"clean GIN pending list with unreadable target", `select gin_clean_pending_list(current_setting('app.index')::regclass);`, "cannot attribute gin_clean_pending_list index argument to one owner"},
		{"create statistics on foreign table", `create statistics scratch on id, type from events;`, ownedOn(`create statistics "scratch"`, "platform", "events")},
		{"create statistics on own table", `create statistics scratch on key, title from issues;`, ""},
		{"create statistics with unreadable target", `create statistics scratch on key, title from other.issues;`, `cannot attribute create statistics "scratch" to one owner (on table "other.issues")`},
		{"default grant", `alter default privileges in schema public grant select on tables to public;`, ownedBy(`alter default privileges "default privileges"`, "platform")},
		{"default revoke", `alter default privileges in schema public revoke usage on sequences from public;`, ownedBy(`alter default privileges "default privileges"`, "platform")},
		{"create foreign policy", `create policy scratch on events using (true);`, ownedBy(`create policy "scratch"`, "platform") + ` (on table "events")`},
		{"alter foreign policy", `alter policy scratch on events using (true);`, ownedBy(`alter policy "scratch"`, "platform") + ` (on table "events")`},
		{"drop foreign policy", `drop policy scratch on events;`, ownedBy(`drop policy "scratch"`, "platform") + ` (on table "events")`},
		{"enable foreign row-level security", `alter table events enable row level security;`, ownedBy(`alter row-level security on table "events"`, "platform")},
		{"force foreign row-level security", `alter table events force row level security;`, ownedBy(`alter row-level security on table "events"`, "platform")},
		{"drop foreign trigger", `drop trigger events_notify on events;`, ownedBy(`drop trigger "events_notify"`, "platform") + ` (on table "events")`},
		{"create foreign trigger", `create trigger scratch after insert on events execute function events_session_title();`, ownedBy(`create trigger "scratch"`, "platform") + ` (on table "events")`},
		{"replace foreign trigger with owned function", `create or replace trigger events_notify after insert on events for each row execute function issues_search();`, ownedOn(`create or replace trigger "events_notify"`, "platform", "events")},
		{"replace trigger created in this file", `create trigger scratch after insert on events for each row execute function issues_search(); create or replace trigger scratch after insert on events for each row execute function issues_search();`, ""},
		{"drop trigger created in this file", `create trigger scratch after insert on events for each row execute function issues_search(); drop trigger scratch on events;`, ""},
		{"comment on own primary index", `comment on index issues_pkey is 'x';`, ""},
		{"comment on renamed constraint index", `alter table issues rename constraint issues_pkey to renamed_issues_pkey; comment on index renamed_issues_pkey is 'x';`, ""},
		{"comment on explicit constraint index", `alter table issues add constraint scratch_unique unique (title); comment on index scratch_unique is 'x';`, ""},
		{"comment on primary index named by equivalent unique", `create table scratch (id int primary key, constraint scratch_named unique (id)); comment on index scratch_named is 'x';`, ""},
		{"comment on discarded default primary name", `create table scratch (id int primary key, constraint scratch_named unique (id)); comment on index scratch_pkey is 'x';`, `cannot attribute comment on index "scratch_pkey" to one owner`},
		{"comment on default index with included columns", `create table scratch (payload int, id int, unique (id) include (payload)); comment on index scratch_id_payload_key is 'x';`, ""},
		{"comment on numbered default index", `create table scratch (id int); create index scratch_id_key on scratch (id); alter table scratch add unique (id); comment on index scratch_id_key1 is 'x';`, ""},
		{"comment on truncated default index", `create table scratch_1234567890123456789012345678901234567890 (field_123456789012345678901234567890 int unique); comment on index scratch_123456789012345678901_field_12345678901234567890123_key is 'x';`, ""},
		{"comment on exclusion index", `create table scratch (span int4range, exclude using gist (span with &&)); comment on index scratch_span_excl is 'x';`, ""},
		{"comment on unreadable exclusion index", `create table scratch (span int4range, exclude using gist ((span + span) with &&)); comment on index scratch_expr_excl is 'x';`, `cannot attribute comment on index "scratch_expr_excl" to one owner`},
		{"unattributed index", `drop index no_migration_creates_this_idx;`, `cannot attribute drop index "no_migration_creates_this_idx" to one owner`},
		{"cannot take another owner's free sequence", `alter sequence merge_window_queue_requests owned by issues.key;`, ownedBy(`alter sequence "merge_window_queue_requests"`, "deploys") + ` (sequence has no OWNED BY column)`},
		{"ambiguous index", `create table scratch (id int); create index scratch_idx on issues (key); create index scratch_idx on scratch (id); alter index scratch_idx set (fillfactor = 80);`, `cannot attribute alter index "scratch_idx" to one owner`},
		{"own policy", `create policy scratch on issues using (true); alter policy scratch on issues using (false); drop policy scratch on issues;`, ""},
		{"drop own index", `drop index public.issues_search;`, ""},
		{"rename own index", `alter index issues_search rename to issues_search_old; comment on index issues_search_old is 'old';`, ""},
		{"drop locally created index", `create index scratch_idx on issues (key); drop index scratch_idx;`, ""},
		{"restart own serial", `create table scratch (id bigserial); alter sequence scratch_id_seq restart with 1;`, ""},
		{"restart own named identity", `create table scratch (id bigint generated always as identity (sequence name scratch_custom_seq)); alter sequence scratch_custom_seq restart with 1;`, ""},
		{"alter owned sequence", `create sequence scratch_seq owned by issues.key; alter sequence scratch_seq restart with 1;`, ""},
		{"create and use a free sequence", `create sequence scratch_seq; alter table issues add column scratch bigint default nextval('scratch_seq');`, ""},
		{"foreign OWNED BY column", `create sequence scratch_seq owned by events.id;`, ownedOn(`create sequence "scratch_seq"`, "platform", "events") + ` (OWNED BY column)`},
		{"create trigger with owned function", `create trigger scratch after insert on events execute function issues_search();`, ""},
		{"create trigger with new function", `create function scratch() returns trigger language plpgsql as $$ begin return new; end $$; create trigger scratch after insert on events execute function scratch();`, ""},
		{"drop trigger with owned function", `drop trigger artifact_versions_issues_search on artifact_versions;`, ""},
		{"drop own function", `drop function issues_search();`, ""},
		{"drop own function cascade", `drop function issues_search() cascade;`, "CASCADE"},
		{"unruled statement", `create foreign data wrapper scratch no handler;`, "statement kind CreateFdwStmt has no rule"},
		{"unruled ALTER TABLE subtype", `alter foreign table issues options (add sample 'value');`, "ALTER TABLE subtype AT_GenericOptions has no rule"},
		{"unruled statement in DO", `do $$ begin execute 'create foreign data wrapper scratch no handler'; end $$;`, "statement kind CreateFdwStmt has no rule"},
		{"SQL SELECT INTO creates a table in a stored body", `create function scratch() returns void language sql as $$ select 1 into scratch; $$;`, "SELECT INTO has no rule in a stored body"},
		{"PLpgSQL SELECT INTO assigns a variable", `create function scratch() returns int language plpgsql as $$ declare value int; begin select 1 into value; return value; end $$;`, ""},
		{"top-level SELECT INTO creates a table", `select 1 into scratch; comment on table scratch is 'fixture';`, ""},
		{"volatile builtin with no rule", `select pg_terminate_backend(1);`, "volatile built-in pg_catalog.pg_terminate_backend has no rule"},
		{"unruled volatile call in a function argument default", `create function scratch(flag boolean default pg_terminate_backend(1)) returns boolean language sql as $$ select flag $$;`, "volatile built-in pg_catalog.pg_terminate_backend has no rule"},
		{"immutable builtin", `select lower('x');`, ""},
		{"write-free volatile builtin", `select gen_random_uuid();`, ""},
		{"write-free transaction advisory lock", `select pg_advisory_xact_lock(1);`, ""},
		{"write-free notify", `select pg_notify('dispatch_events', 'x');`, ""},
		{"session advisory lock has no write-free reason", `select pg_advisory_lock(1);`, "volatile built-in pg_catalog.pg_advisory_lock has no rule"},
		{"create table with write-free defaults", `create table scratch (id uuid default gen_random_uuid(), at timestamptz default clock_timestamp());`, ""},
		{"add columns with write-free defaults", `alter table issues add column scratch_id uuid default gen_random_uuid(), add column scratch_at timestamptz default clock_timestamp();`, ""},
		{"default calling foreign writing schema function", `alter table issues add column scratch bigint default delivery_changes_drain(1);`, `table "delivery_changes", owned by "deploys"`},
		{"another owner's read-only function", `select ask_search_suffix('{}'::jsonb, '{}'::jsonb);`, ""},
		{"drop another table's inheritance parent", `alter table issues no inherit events;`, `table "events", owned by "platform"`},
		{"publish owned table", `create publication scratch for table issues; alter publication scratch add table issues;`, ""},
		{"publish all tables", `create publication scratch for all tables;`, `cannot attribute publication "scratch" to named tables`},
		{"publish a schema", `create publication scratch for tables in schema public;`, `cannot attribute publication "scratch" to named tables`},
		{"create another owner's schema", `create schema scratch;`, ownedBy(`create schema "scratch"`, "platform")},
		{"drop another owner's extension", `drop extension vector;`, ownedBy(`drop extension "vector"`, "platform")},
		{"alter another owner's event trigger", `alter event trigger scratch disable;`, ownedBy(`alter event trigger "scratch"`, "platform")},
		{"change new type", `create type scratch as enum ('a'); alter type scratch add value 'b'; drop type scratch;`, ""},
		{"change new domain", `create domain scratch as text; alter domain scratch set default 'a'; drop domain scratch;`, ""},
		{"create, drop and create a view's name again as a table", `create view scratch as select 1 as id; drop view scratch; create table scratch (id int); insert into scratch values (1);`, ""},
		{"create, drop and create a sequence's name again as a table", `create sequence scratch; drop sequence scratch; create table scratch (id int); insert into scratch values (1);`, ""},
		{"change existing type without an owner", `alter type vector set (storage = extended);`, `cannot attribute alter type "vector" to one owner`},
		{"change existing domain without an owner", `alter domain scratch drop default;`, `cannot attribute alter domain "scratch" to one owner`},
		{"create a trigger on a catalog-qualified view", `create trigger scratch instead of insert on dispatch.public.graph_edges for each row execute function issues_search();`, `cannot attribute create trigger "scratch" to one owner (on table "dispatch.public.graph_edges")`},
		{"create a catalog-qualified function", `create or replace function dispatch.public.ask_search_suffix() returns text language sql as $$ select '' $$;`, `cannot attribute create or replace function "dispatch.public.ask_search_suffix" to one owner`},
		{"create a catalog-qualified sequence", `create sequence dispatch.public.merge_window_queue_requests;`, `cannot attribute create sequence "dispatch.public.merge_window_queue_requests" to one owner (sequence has no OWNED BY column)`},
		{"create a catalog-qualified type", `create type dispatch.public.scratch_kind as enum ('a');`, `cannot attribute create type "dispatch.public.scratch_kind" to one owner`},
		{"create and write a catalog-qualified table", `create table if not exists dispatch.public.events (id int); insert into dispatch.public.events values (1);`, `cannot attribute create table "dispatch.public.events" to one owner`},
		{"SELECT INTO a view's name", `select 1 into graph_edges;`, `cannot create table "graph_edges": view "graph_edges" holds the name`},
		{"CREATE TABLE AS a view's name", `create table graph_edges as select 1;`, `cannot create table "graph_edges": view "graph_edges" holds the name`},
		{"change the owner of a column-owned sequence", `alter sequence events_id_seq owner to current_user;`, `cannot attribute alter sequence "events_id_seq" to one owner`},
		{"session settings", `set local lock_timeout = '2s'; reset lock_timeout;`, ""},
	}
	// Check all the added files together so the command parses the history once.
	files := make(map[string]string, len(rows))
	names := make([]string, len(rows))
	for i, row := range rows {
		names[i] = fmt.Sprintf("%d_plant.up.sql", 20000000000001+i)
		files[names[i]] = "-- owner: issues\n" + row.sql
	}
	result := checkAddedMigrations(testDir, history, history, loadTestMigrations(t, files), records, records, nil)
	outcomes := make(map[string]string, len(rows))
	for _, file := range result.paths {
		outcomes[file] = ""
	}
	for _, refusal := range result.refusals {
		file, message, ok := strings.Cut(refusal.Error(), ": ")
		if _, duplicate := outcomes[file]; !ok || duplicate {
			t.Fatalf("unexpected refusal: %v", refusal)
		}
		outcomes[file] = message
	}
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			file := testDir + "/" + names[i]
			got, ok := outcomes[file]
			if !ok || (got == "") != (row.refusal == "") || !strings.Contains(got, row.refusal) {
				t.Fatalf("%s: got %q (reported: %t), want %q", file, got, ok, row.refusal)
			}
		})
	}
	// A catalog-qualified view names no owner, so its refusal asks no owner to rewrite it.
	t.Run("create a catalog-qualified view", func(t *testing.T) {
		migrations := loadTestMigrations(t, map[string]string{testFile: "-- owner: issues\ncreate or replace view dispatch.public.graph_edges as select 1 as x;"})
		result := checkAddedMigrations(testDir, history, history, migrations, records, records, nil)
		want := testDir + "/" + testFile + `: cannot attribute create or replace view "dispatch.public.graph_edges" to one owner`
		if len(result.paths) != 0 || len(result.refusals) != 1 || result.refusals[0].Error() != want {
			t.Fatalf("paths = %v, refusals = %v, want only %q", result.paths, result.refusals, want)
		}
	})

	const replaced = "0001_fixture.up.sql"
	const renamed = `create table obsolete (id bigserial); create index retained_index on obsolete (id); alter table obsolete rename to issues;`
	const moved = renamed + `alter table issues set schema archive;`
	const movedView = `create table issues (id int); create materialized view graph_edges as select id from issues; create index graph_edges_idx on graph_edges (id); alter materialized view graph_edges set schema archive;`
	const partitions = `create table issues (id int) partition by range (id); create table events partition of issues for values from (1) to (10);`
	const ownPartitions = `create table issues (id int) partition by range (id); create table issue_links partition of issues for values from (1) to (10);`
	const inheritance = `create table issues (id int); create table events () inherits (issues);`
	const attachment = `create table issues (id int) partition by range (id); create table events (id int); alter table issues attach partition events for values from (1) to (10);`
	const baseIndex = `create table issues (id int); create index fixture_idx on issues (id);`
	const foreignIndex = `create table events (id int); create index fixture_idx on events (id);`
	for _, row := range []struct {
		name, base, head, owner, sql, refusal string
	}{
		{"comment on another owner's primary index", "", "", "platform", `comment on index issues_pkey is 'x';`, ownedOn(`comment on index "issues_pkey"`, "issues", "issues")},
		{"platform sets default privileges", "", "", "platform", `alter default privileges in schema public grant select on tables to public;`, ""},
		{"platform revokes default privileges with cascade", "", "", "platform", `alter default privileges in schema public revoke select on tables from public cascade;`, "REVOKE CASCADE has no statically readable targets"},
		{"platform owns schema, extension and event trigger", "", "", "platform", `create schema scratch; alter schema scratch rename to scratch2; drop schema scratch2; create extension if not exists vector; alter extension vector update; create function scratch() returns event_trigger language plpgsql as $$ begin null; end $$; create event trigger scratch on ddl_command_end execute function scratch(); alter event trigger scratch disable; drop event trigger scratch;`, ""},
		{"owner calls its own volatile schema function", "", "", "graph", `select priority_members_lock();`, ""},
		// From 20261130131125_pull_request_texts: what the migration creates is its owner's until it drops it.
		{"create, call and drop an unlisted guard function in one file", "", "", "deploys", `create function attribution_database_refuse() returns void language plpgsql set search_path from current as $guard$
			declare refusal text := attribution_database_refusal();
			begin if refusal is not null then raise exception '%', refusal; end if; end $guard$;
			select attribution_database_refuse();
			drop function attribution_database_refuse();`, ""},
		{"drop index of own renamed table", renamed, renamed, "issues", `drop index retained_index;`, ""},
		{"drop index of foreign renamed table", renamed, renamed, "platform", `drop index retained_index;`, ownedOn(`drop index "retained_index"`, "issues", "issues")},
		{"comment on index of own moved table", moved, moved, "issues", `comment on index archive.retained_index is 'x';`, ""},
		{"reset sequence of foreign moved table", moved, moved, "platform", `alter sequence archive.obsolete_id_seq restart;`, ownedOn(`alter sequence "archive.obsolete_id_seq"`, "issues", "archive.issues")},
		// The owner files list a view under its public name only: a materialized view moved out of
		// public, and an index on it, keep the owner of the public name, as a moved table does.
		{"comment on index of listed materialized view moved out of public", movedView, movedView, "graph", `comment on index archive.graph_edges_idx is 'x';`, ""},
		{"create index on listed materialized view moved out of public", movedView, movedView, "graph", `create index on archive.graph_edges (id);`, ""},
		{"create index on another owner's materialized view moved out of public", movedView, movedView, "issues", `create index on archive.graph_edges (id);`, `owner "issues" cannot ` + ownedBy(`create index on materialized view "archive.graph_edges"`, "graph")},
		{"refresh listed materialized view moved out of public", movedView, movedView, "graph", `refresh materialized view archive.graph_edges;`, ""},
		{"refresh another owner's materialized view moved out of public", movedView, movedView, "issues", `refresh materialized view archive.graph_edges;`, `owner "issues" cannot ` + ownedBy(`refresh materialized view "archive.graph_edges"`, "graph")},
		{"comment on listed materialized view moved out of public", movedView, movedView, "graph", `comment on materialized view archive.graph_edges is 'x';`, ""},
		{"comment on another owner's materialized view moved out of public", movedView, movedView, "issues", `comment on materialized view archive.graph_edges is 'x';`, `owner "issues" cannot ` + ownedBy(`comment on materialized view "archive.graph_edges"`, "graph")},
		{"dropped table name is reused without changing the old binding", renamed + `drop table issues; create table obsolete (id int);`, renamed + `drop table issues; create table obsolete (id int);`, "platform", `drop index retained_index;`, ownedOn(`drop index "retained_index"`, "issues", "issues")},
		{"index ownership differs between histories", baseIndex, foreignIndex, "issues", `drop index fixture_idx;`, `cannot attribute drop index "fixture_idx" to one owner: base and head bindings disagree (base table "issues", owner "issues"; head table "events", owner "platform")`},
		{"index agrees across a replaced migration", baseIndex, baseIndex + `select 1;`, "issues", `drop index fixture_idx;`, ""},
		{"index missing in one history", baseIndex, `create table issues (id int);`, "issues", `drop index fixture_idx;`, `cannot attribute drop index "fixture_idx" to one owner: base and head bindings disagree`},
		{"index on foreign partition", partitions, partitions, "issues", `create index scratch on issues (id);`, ownedOn(`create index "scratch"`, "platform", "events")},
		{"index on partition parent only", partitions, partitions, "issues", `create index scratch on only issues (id);`, ""},
		{"truncate foreign partition", partitions, partitions, "issues", `truncate issues;`, ownedOn(`truncate table "issues"`, "platform", "events")},
		{"add column reaches foreign partition", partitions, partitions, "issues", `alter table issues add column x int;`, `owner "issues" cannot ` + ownedOn(`alter table "issues"`, "platform", "events")},
		{"set not null reaches foreign partition", partitions, partitions, "issues", `alter table issues alter column id set not null;`, `owner "issues" cannot ` + ownedOn(`alter table "issues"`, "platform", "events")},
		{"drop table reaches foreign partition", partitions, partitions, "issues", `drop table issues;`, `owner "issues" cannot ` + ownedOn(`drop table "issues"`, "platform", "events")},
		{"alter column default on partition parent only", partitions, partitions, "issues", `alter table only issues alter column id set default 1;`, ""},
		{"set not null on inheritance parent only", inheritance, inheritance, "issues", `alter table only issues alter column id set not null;`, ""},
		{"add column reaches foreign inheritance child", inheritance, inheritance, "issues", `alter table issues add column x int;`, `owner "issues" cannot ` + ownedOn(`alter table "issues"`, "platform", "events")},
		{"add column reaches only own partitions", ownPartitions, ownPartitions, "issues", `alter table issues add column x int;`, ""},
		{"set not null reaches only own partitions", ownPartitions, ownPartitions, "issues", `alter table issues alter column id set not null;`, ""},
		{"drop table reaches only own partitions", ownPartitions, ownPartitions, "issues", `drop table issues;`, ""},
		{"index on attached foreign partition", attachment, attachment, "issues", `create index scratch on issues (id);`, ownedOn(`create index "scratch"`, "platform", "events")},
		{"index after detaching foreign partition", attachment + `alter table issues detach partition events;`, attachment + `alter table issues detach partition events;`, "issues", `create index scratch on issues (id);`, ""},
		{"index when partitions cannot be read", `select 1;`, `select 1;`, "issues", `create index scratch on issues (id);`, `cannot read partitions of table "issues"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			before, after := history, history
			if row.base != "" {
				before = loadTestMigrations(t, map[string]string{replaced: row.base})
				after = loadTestMigrations(t, map[string]string{replaced: row.head})
			}
			checkTestMigrationWithHistories(t, before, after, records, records, "-- owner: "+row.owner+"\n"+row.sql, row.refusal)
		})
	}

	fixtureHistory := loadTestMigrations(t, map[string]string{"0001_listed.up.sql": `
		create table issues (key text);
		create table events (type text);
		create table pull_request_window_facts (id bigint);
		create view graph_edges as select key as name from issues;
		create materialized view graph_rollup as select key from issues;
		create sequence merge_window_queue_requests;
		create function bump_request() returns bigint language sql as
			$$ select nextval('merge_window_queue_requests') $$;
		create function reset_request() returns bigint language sql as
			$$ select setval('merge_window_queue_requests', 1) $$;
		create function request_through_helper() returns bigint language sql as
			$$ select bump_request() $$;
		create type edge_kind as enum ('first');
		create domain edge_name as text;
	`})
	fixture := *records
	fixture.ViewOwners = maps.Clone(records.ViewOwners)
	fixture.ViewOwners["graph_rollup"] = "graph"
	fixture.TypeOwners = map[string]string{"edge_kind": "graph", "edge_name": "graph"}
	fixture.FunctionOwners = maps.Clone(records.FunctionOwners)
	for _, name := range []string{"bump_request", "reset_request", "request_through_helper", "missing_definition"} {
		fixture.FunctionOwners[name] = "deploys"
	}
	for _, row := range []struct{ name, owner, sql, change, suffix string }{
		{"replace graph_edges", "graph", `create or replace view graph_edges as select key as name from issues union all select type from events;`, `create or replace view "graph_edges"`, `; the view's owner rewrites it in that migration`},
		{"drop graph_edges", "graph", `drop view graph_edges;`, `drop view "graph_edges"`, ""},
		{"rename graph_edges and comment on the new name", "graph", `alter view graph_edges rename to renamed_edges; comment on view renamed_edges is 'renamed';`, `rename view "graph_edges"`, ""},
		{"rename graph_edges with alter table", "graph", `alter table graph_edges rename to renamed_edges; comment on view renamed_edges is 'renamed';`, `rename view "graph_edges"`, ""},
		{"move graph_edges with alter table", "graph", `alter table graph_edges set schema scratch; comment on view scratch.graph_edges is 'moved';`, `set schema of view "graph_edges"`, ""},
		{"create trigger on graph_edges", "graph", `create trigger scratch instead of insert on graph_edges for each row execute function issues_priority_members_recompute();`, `create trigger "scratch"`, ` (on view "graph_edges")`},
		{"create trigger on graph_edges with an issues function", "graph", `create trigger scratch instead of insert on graph_edges for each row execute function issues_search();`, `create trigger "scratch"`, ` (on view "graph_edges")`},
		{"drop trigger on graph_edges", "graph", `drop trigger scratch on graph_edges;`, `drop trigger "scratch"`, ` (on view "graph_edges")`},
		{"create rule on graph_edges", "graph", `create rule scratch as on insert to graph_edges do instead nothing;`, `create rule "scratch"`, ` (on view "graph_edges")`},
		{"drop rule on graph_edges", "graph", `drop rule if exists scratch on graph_edges;`, `drop rule "scratch"`, ` (on view "graph_edges")`},
		{"enable rule on graph_edges", "graph", `alter table graph_edges enable rule scratch;`, `alter view "graph_edges"`, ""},
		{"create index on graph_rollup", "graph", `create index scratch on graph_rollup (key);`, `create index "scratch"`, ` (on materialized view "graph_rollup")`},
		{"set view option", "graph", `alter view graph_edges set (security_invoker = true);`, `alter view "graph_edges"`, ""},
		{"reset view option", "graph", `alter view graph_edges reset (security_invoker);`, `alter view "graph_edges"`, ""},
		{"comment on view", "graph", `comment on view graph_edges is 'edges';`, `comment on view "graph_edges"`, ""},
		{"grant on view", "graph", `grant select on table graph_edges to public;`, `grant on view "graph_edges"`, ""},
		{"refresh materialized view", "graph", `refresh materialized view graph_rollup;`, `refresh materialized view "graph_rollup"`, ""},
		{"drop materialized view", "graph", `drop materialized view graph_rollup;`, `drop materialized view "graph_rollup"`, ""},
		{"advance free sequence", "deploys", `select nextval('merge_window_queue_requests');`, `nextval on sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"setval on free sequence", "deploys", `select setval('merge_window_queue_requests', 1);`, `setval on sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"call a function advancing a free sequence", "deploys", `select bump_request();`, `nextval on sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column) (through function bump_request)`},
		{"call a function resetting a free sequence", "deploys", `select reset_request();`, `setval on sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column) (through function reset_request)`},
		{"call a function reaching a free sequence through a helper", "deploys", `select request_through_helper();`, `nextval on sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column) (through function request_through_helper)`},
		{"alter free sequence", "deploys", `alter sequence merge_window_queue_requests restart with 1;`, `alter sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"rename free sequence and use the new name", "deploys", `alter sequence merge_window_queue_requests rename to renamed_seq; select nextval('renamed_seq');`, `rename sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"rename free sequence with alter table and use the new name", "deploys", `alter table merge_window_queue_requests rename to renamed_seq; select nextval('renamed_seq');`, `rename sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"move free sequence with alter table and use the new name", "deploys", `alter table merge_window_queue_requests set schema scratch; select nextval('scratch.merge_window_queue_requests');`, `set schema of sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"change free sequence owner with alter table", "deploys", `alter table merge_window_queue_requests owner to current_user;`, `alter sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"change free sequence owner", "deploys", `alter sequence merge_window_queue_requests owner to current_user;`, `alter sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"set free sequence unlogged", "deploys", `alter sequence merge_window_queue_requests set unlogged;`, `alter sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"drop free sequence", "deploys", `drop sequence merge_window_queue_requests;`, `drop sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"grant on free sequence", "deploys", `grant usage on sequence merge_window_queue_requests to public;`, `grant on sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"comment on free sequence", "deploys", `comment on sequence merge_window_queue_requests is 'requests';`, `comment on sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"alter type from base", "graph", `alter type edge_kind add value 'second';`, `alter type "edge_kind"`, ""},
		{"rename type and change the new name", "graph", `alter type edge_kind rename to renamed_kind; alter type renamed_kind add value 'second';`, `rename type "edge_kind"`, ""},
		{"drop type", "graph", `drop type edge_kind;`, `drop type "edge_kind"`, ""},
		{"comment on type", "graph", `comment on type edge_kind is 'kinds';`, `comment on type "edge_kind"`, ""},
		{"alter domain", "graph", `alter domain edge_name set default 'edge';`, `alter domain "edge_name"`, ""},
		{"drop domain", "graph", `drop domain edge_name;`, `drop domain "edge_name"`, ""},
	} {
		t.Run(row.name+" under "+row.owner, func(t *testing.T) {
			checkTestMigrationWithBase(t, fixtureHistory, &fixture, &fixture, "-- owner: "+row.owner+"\n"+row.sql, "")
		})
		t.Run(row.name+" under issues", func(t *testing.T) {
			checkTestMigrationWithBase(t, fixtureHistory, &fixture, &fixture, "-- owner: issues\n"+row.sql,
				`owner "issues" cannot `+ownedBy(row.change, row.owner)+row.suffix)
		})
	}
	for _, row := range []struct{ name, sql, refusal string }{
		{"nextval default on own free sequence", `-- owner: deploys
			alter table pull_request_window_facts add column scratch bigint default nextval('merge_window_queue_requests');`, ""},
		{"setval default on own free sequence", `-- owner: deploys
			alter table pull_request_window_facts add column scratch bigint default setval('merge_window_queue_requests', 1);`, ""},
		{"nextval default on foreign free sequence", `-- owner: issues
			alter table issues add column scratch bigint default nextval('merge_window_queue_requests');`,
			`owner "issues" cannot ` + ownedBy(`nextval on sequence "merge_window_queue_requests"`, "deploys") + ` (sequence has no OWNED BY column)`},
		{"setval default on foreign free sequence", `-- owner: issues
			alter table issues add column scratch bigint default setval('merge_window_queue_requests', 1);`,
			`owner "issues" cannot ` + ownedBy(`setval on sequence "merge_window_queue_requests"`, "deploys") + ` (sequence has no OWNED BY column)`},
		{"create and refresh materialized view", `-- owner: issues
			create materialized view scratch as select key from issues; refresh materialized view scratch;`, ""},
		{"create and call a function advancing an owned free sequence", `-- owner: deploys
			create function own_bump() returns bigint language sql as $$ select nextval('merge_window_queue_requests') $$;
			select own_bump();`, ""},
		{"registered function without a readable definition", `-- owner: deploys
			select missing_definition();`, "cannot read sequence effects of function missing_definition: no definition in the migration history"},
		{"insert into a view", `-- owner: graph
			insert into graph_edges values ('x');`, `cannot attribute write or alter view "graph_edges" to one owner: it is not a table`},
		{"update a view", `-- owner: graph
			update graph_edges set name = 'x';`, `cannot attribute write or alter view "graph_edges" to one owner: it is not a table`},
		{"delete from a view", `-- owner: graph
			delete from graph_edges;`, `cannot attribute write or alter view "graph_edges" to one owner: it is not a table`},
		{"truncate a view", `-- owner: graph
			truncate graph_edges;`, `cannot attribute write or alter view "graph_edges" to one owner: it is not a table`},
		{"merge into a view", `-- owner: graph
			merge into graph_edges using issues on false when not matched then do nothing;`, `cannot attribute write or alter view "graph_edges" to one owner: it is not a table`},
		{"copy into a view", `-- owner: graph
			copy graph_edges from stdin;`, `cannot attribute write or alter view "graph_edges" to one owner: it is not a table`},
		{"insert into a materialized view", `-- owner: graph
			insert into graph_rollup values ('x');`, `cannot attribute write or alter materialized view "graph_rollup" to one owner: it is not a table`},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkTestMigrationWithBase(t, fixtureHistory, &fixture, &fixture, row.sql, row.refusal)
		})
	}
	changed := fixture
	changed.ViewOwners = maps.Clone(fixture.ViewOwners)
	changed.ViewOwners["issues_edges"] = "issues"
	t.Run("alter table view rename onto another owner's name", func(t *testing.T) {
		checkTestMigrationWithBase(t, fixtureHistory, &fixture, &changed,
			"-- owner: graph\nalter table graph_edges rename to issues_edges;",
			`owner "graph" cannot rename view "issues_edges", owned by "issues"`)
	})
	// The head's lists win over the base's: a change of owner is a change of a record or an owner
	// file, which the reviewer reads.
	changed.ViewOwners = map[string]string{"graph_edges": "issues", "graph_rollup": "graph"}
	changed.SequenceOwners = map[string]string{"merge_window_queue_requests": "issues"}
	changed.TypeOwners = map[string]string{"edge_kind": "issues", "edge_name": "graph"}
	for _, row := range []struct{ name, sql, base, change, suffix string }{
		{"view owner changed at the head", `comment on view graph_edges is 'edges';`, "graph", `comment on view "graph_edges"`, ""},
		{"sequence owner changed at the head", `select setval('merge_window_queue_requests', 1);`, "deploys", `setval on sequence "merge_window_queue_requests"`, ` (sequence has no OWNED BY column)`},
		{"type owner changed at the head", `alter type edge_kind add value 'second';`, "graph", `alter type "edge_kind"`, ""},
	} {
		t.Run(row.name+" under issues", func(t *testing.T) {
			checkTestMigrationWithBase(t, fixtureHistory, &fixture, &changed, "-- owner: issues\n"+row.sql, "")
		})
		t.Run(row.name+" under "+row.base, func(t *testing.T) {
			checkTestMigrationWithBase(t, fixtureHistory, &fixture, &changed, "-- owner: "+row.base+"\n"+row.sql,
				`owner "`+row.base+`" cannot `+ownedBy(row.change, "issues")+row.suffix)
		})
	}
	// The head hands graph_edges over from graph's owner file to a table record of issues, but the
	// shipped history still holds graph's view graph_edges. A statement on the name reads that
	// relation, graph's view, whatever kind of relation the statement names. The hand-over to issues
	// happens in a later added file, whose plain create table judges the new table by the records
	// (TestALaterAddedFileCreatesATableOfAViewNameAnEarlierOneFrees).
	handOver := fixture
	handOver.ViewOwners = maps.Clone(fixture.ViewOwners)
	delete(handOver.ViewOwners, "graph_edges")
	handOver.Records = maps.Clone(fixture.Records)
	handOver.Records["graph_edges"] = tables.Record{Table: "graph_edges", Owner: "issues"}
	type ownedRow struct{ name, sql, owner, other, change, suffix string }
	for _, row := range []ownedRow{
		{"comment on a handed-over view", `comment on view graph_edges is 'edges';`, "graph", "issues", `comment on view "graph_edges"`, ""},
		{"set a handed-over view's option", `alter view graph_edges set (security_barrier = true);`, "graph", "issues", `alter view "graph_edges"`, ""},
		{"replace a handed-over view", `create or replace view graph_edges as select key as name from issues;`, "graph", "issues", `create or replace view "graph_edges"`, `; the view's owner rewrites it in that migration`},
		{"drop a handed-over view", `drop view graph_edges;`, "graph", "issues", `drop view "graph_edges"`, ""},
		{"rename a handed-over view", `alter view graph_edges rename to old_graph_edges;`, "graph", "issues", `rename view "graph_edges"`, ""},
		{"move a handed-over view", `alter view graph_edges set schema archive;`, "graph", "issues", `set schema of view "graph_edges"`, ""},
		{"create a trigger on a handed-over name", `create trigger scratch instead of insert on graph_edges for each row execute function issues_search();`, "graph", "issues", `create trigger "scratch"`, ` (on view "graph_edges")`},
		{"grant on a handed-over name", `grant select on graph_edges to public;`, "graph", "issues", `grant on view "graph_edges"`, ""},
	} {
		t.Run(row.name+" under "+row.owner, func(t *testing.T) {
			checkTestMigrationWithBase(t, fixtureHistory, &fixture, &handOver, "-- owner: "+row.owner+"\n"+row.sql, "")
		})
		t.Run(row.name+" under "+row.other, func(t *testing.T) {
			checkTestMigrationWithBase(t, fixtureHistory, &fixture, &handOver, "-- owner: "+row.other+"\n"+row.sql,
				`owner "`+row.other+`" cannot `+ownedBy(row.change, row.owner)+row.suffix)
		})
	}
	for _, owner := range []string{"graph", "issues"} {
		t.Run("write a handed-over name under "+owner, func(t *testing.T) {
			checkTestMigrationWithBase(t, fixtureHistory, &fixture, &handOver, "-- owner: "+owner+"\ninsert into graph_edges values ('x');",
				`cannot attribute write or alter view "graph_edges" to one owner: it is not a table`)
		})
	}
	// The history holds graph's materialized view graph_edges and its index graph_edges_idx, and the
	// head records a table graph_edges of issues. The materialized view has the owner that the base's
	// view list gives it, and so has each index on it, whether the history holds the index or the file
	// creates it: an index that a file creates and then changes is judged under that one owner.
	viewIndexHistory := loadTestMigrations(t, map[string]string{"0001_listed.up.sql": `create table issues (key text); create materialized view graph_edges as select key from issues; create index graph_edges_idx on graph_edges (key);`})
	for _, row := range []ownedRow{
		{"comment on the index of a materialized view the head converts to another owner's table", `comment on index graph_edges_idx is 'x';`, "graph", "issues", `comment on index "graph_edges_idx"`, ` (on materialized view "graph_edges")`},
		{"create an index on a materialized view the head converts to another owner's table, and comment on it", `create index foo on graph_edges (key); comment on index foo is 'x';`, "graph", "issues", `create index "foo"`, ` (on materialized view "graph_edges")`},
		{"create an index on a materialized view the head converts to another owner's table, and drop it", `create index foo on graph_edges (key); drop index foo;`, "graph", "issues", `create index "foo"`, ` (on materialized view "graph_edges")`},
	} {
		t.Run(row.name+" under "+row.owner, func(t *testing.T) {
			checkTestMigrationWithBase(t, viewIndexHistory, &fixture, &handOver, "-- owner: "+row.owner+"\n"+row.sql, "")
		})
		t.Run(row.name+" under "+row.other, func(t *testing.T) {
			checkTestMigrationWithBase(t, viewIndexHistory, &fixture, &handOver, "-- owner: "+row.other+"\n"+row.sql,
				`owner "`+row.other+`" cannot `+ownedBy(row.change, row.owner)+row.suffix)
		})
	}
	// The other way round: the base history holds graph_edges as a table, which only the base records,
	// under issues, and the head history holds a view of that name, which only the head's owner file
	// lists, under graph. The two histories give the relation two owners, so a statement on it is
	// refused under each owner.
	tableHistory := loadTestMigrations(t, map[string]string{"0001_listed.up.sql": `create table issues (key text); create table graph_edges (name text);`})
	for _, row := range []struct{ name, sql, refusal string }{
		{"rename a view that a base record names", `alter view graph_edges rename to old_graph_edges;`,
			`cannot attribute rename view "graph_edges" to one owner: the base and head histories disagree (base: table owned by "issues"; head: view owned by "graph")`},
		{"move a relation that a base record names", `alter table graph_edges set schema archive;`,
			`cannot attribute set schema of view "graph_edges" to one owner: the base and head histories disagree (base: table owned by "issues"; head: view owned by "graph")`},
	} {
		for _, owner := range []string{"graph", "issues"} {
			t.Run(row.name+" under "+owner, func(t *testing.T) {
				checkTestMigrationWithHistories(t, tableHistory, fixtureHistory, &handOver, &fixture, "-- owner: "+owner+"\n"+row.sql, row.refusal)
			})
		}
	}
	// The shipped history moves graph's materialized view graph_rollup, table graph_t and view
	// graph_edges out of public, and each keeps the owner of its public name. A create … if not exists
	// or a create or replace of one of them creates nothing new: it is a change of graph's relation,
	// which stays graph's for the statements after it in the file.
	movedOut := fixture
	movedOut.Records = maps.Clone(fixture.Records)
	movedOut.Records["graph_t"] = tables.Record{Table: "graph_t", Owner: "graph"}
	movedOutHistory := loadTestMigrations(t, map[string]string{"0001_listed.up.sql": `create table issues (key text);
		create materialized view graph_rollup as select key from issues;
		create table graph_t (x int);
		create view graph_edges as select key as name from issues;
		alter materialized view graph_rollup set schema archive;
		alter table graph_t set schema archive;
		alter view graph_edges set schema archive;`})
	for _, row := range []ownedRow{
		{"create a moved materialized view if not exists and drop it", `create materialized view if not exists archive.graph_rollup as select 1; drop materialized view archive.graph_rollup;`, "graph", "issues", `create if not exists materialized view "archive.graph_rollup"`, ""},
		{"create a moved table if not exists and drop it", `create table if not exists archive.graph_t (x int); drop table archive.graph_t;`, "graph", "issues", `create if not exists table "archive.graph_t"`, ""},
		{"create a moved table if not exists and write it", `create table if not exists archive.graph_t (x int); insert into archive.graph_t values (1);`, "graph", "issues", `create if not exists table "archive.graph_t"`, ""},
		{"drop a moved materialized view", `drop materialized view archive.graph_rollup;`, "graph", "issues", `drop materialized view "archive.graph_rollup"`, ""},
		{"drop a moved table", `drop table archive.graph_t;`, "graph", "issues", `write or alter table "archive.graph_t"`, ""},
		{"replace a moved view", `create or replace view archive.graph_edges as select key as name from issues;`, "graph", "issues", `create or replace view "archive.graph_edges"`, `; the view's owner rewrites it in that migration`},
	} {
		t.Run(row.name+" under "+row.owner, func(t *testing.T) {
			checkTestMigrationWithBase(t, movedOutHistory, &movedOut, &movedOut, "-- owner: "+row.owner+"\n"+row.sql, "")
		})
		t.Run(row.name+" under "+row.other, func(t *testing.T) {
			checkTestMigrationWithBase(t, movedOutHistory, &movedOut, &movedOut, "-- owner: "+row.other+"\n"+row.sql,
				`owner "`+row.other+`" cannot `+ownedBy(row.change, row.owner)+row.suffix)
		})
	}
}

// Every rule that judges a relation, or an object on one, reads the relation's owner through
// relationAt. Each statement kind runs on each shape of relation under each owner, and its verdict
// must agree with what relationAt reads for that shape: under the owner it reads, no refusal names
// another owner, and a refusal that names none comes alike under every owner; under any other owner,
// the verdict is that same refusal, or a refusal that names the owner it reads. A shape that
// relationAt gives no owner is refused alike under every owner.
func TestEveryStatementReadsTheOwnerOfARelationThroughOneLookup(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_shapes.up.sql": `
		create table issues (key text);
		create view graph_edges as select key as name from issues;
		create materialized view handed_matview as select key from issues;
		create table head_t (x int);
		create table base_t (x int);
		create table graph_pub (x int);
		create table graph_t (x int);
		create materialized view graph_rollup as select key from issues;
		create table listed_t (x int);
		create index graph_edges_idx on graph_edges (key);
		create index handed_matview_idx on handed_matview (key);
		create index head_t_idx on head_t (x);
		create index base_t_idx on base_t (x);
		create index graph_pub_idx on graph_pub (x);
		create index graph_t_idx on graph_t (x);
		create index graph_rollup_idx on graph_rollup (key);
		create index listed_t_idx on listed_t (x);
		alter table graph_t set schema archive;
		alter materialized view graph_rollup set schema archive;
	`})
	base, head := *records, *records
	base.Records, head.Records = maps.Clone(records.Records), maps.Clone(records.Records)
	base.ViewOwners, head.ViewOwners = maps.Clone(records.ViewOwners), maps.Clone(records.ViewOwners)
	for _, set := range []*tables.Set{&base, &head} {
		set.Records["graph_pub"] = tables.Record{Table: "graph_pub", Owner: "graph"}
		set.Records["graph_t"] = tables.Record{Table: "graph_t", Owner: "graph"}
		set.ViewOwners["graph_rollup"] = "graph"
		set.ViewOwners["listed_t"] = "graph"
	}
	// The head hands graph's view graph_edges and materialized view handed_matview over to tables of
	// issues; only the head records head_t, and only the base records base_t.
	base.ViewOwners["handed_matview"] = "graph"
	delete(head.ViewOwners, "graph_edges")
	head.Records["graph_edges"] = tables.Record{Table: "graph_edges", Owner: "issues"}
	head.Records["handed_matview"] = tables.Record{Table: "handed_matview", Owner: "issues"}
	head.Records["head_t"] = tables.Record{Table: "head_t", Owner: "deploys"}
	base.Records["base_t"] = tables.Record{Table: "base_t", Owner: "issues"}
	shapes := []struct {
		name, relation, kind, index, prefix string
		created                             bool // The prefix creates the relation, under the file's owner.
	}{
		{name: "a view handed over to a table", relation: "graph_edges", kind: "view", index: "graph_edges_idx"},
		{name: "a materialized view handed over to a table", relation: "handed_matview", kind: "materialized view", index: "handed_matview_idx"},
		{name: "a relation created in the file", relation: "scratch_t", kind: "table", prefix: "create table scratch_t (x int);", created: true},
		{name: "a relation that only a head declaration names", relation: "head_t", kind: "table", index: "head_t_idx"},
		{name: "a relation that only a base declaration names", relation: "base_t", kind: "table", index: "base_t_idx"},
		{name: "IF NOT EXISTS over an existing relation in public", relation: "graph_pub", kind: "table", index: "graph_pub_idx", prefix: "create table if not exists graph_pub (x int);"},
		{name: "IF NOT EXISTS over an existing relation outside public", relation: "archive.graph_t", kind: "table", index: "archive.graph_t_idx", prefix: "create table if not exists archive.graph_t (x int);"},
		{name: "a relation that the history moved out of public", relation: "archive.graph_rollup", kind: "materialized view", index: "archive.graph_rollup_idx"},
		// relationAt gives no owner to a table that the history holds and only a view list names, and a
		// rule that read the index's table by the view list would give it one.
		{name: "a table that only a view list names", relation: "listed_t", kind: "table", index: "listed_t_idx"},
	}
	statements := []struct{ name, sql string }{
		{"insert", "insert into {rel} values (1);"},
		{"update", "update {rel} set x = 1;"},
		{"delete", "delete from {rel};"},
		{"truncate", "truncate {rel};"},
		{"add a column", "alter table {rel} add column scratch_column int;"},
		{"rename", "alter table {rel} rename to scratch_renamed;"},
		{"set schema", "alter table {rel} set schema scratch;"},
		{"comment", "comment on {kind} {rel} is 'x';"},
		{"grant", "grant select on {rel} to public;"},
		{"create an index and comment on it", "create index scratch_idx on {rel} (x); comment on index {schema}scratch_idx is 'x';"},
		{"create an index and drop it", "create index scratch_idx on {rel} (x); drop index {schema}scratch_idx;"},
		{"comment on its shipped index", "comment on index {index} is 'x';"},
		{"create a trigger", "create trigger scratch_trigger after insert on {rel} for each row execute function scratch_trigger_function();"},
		{"create a policy", "create policy scratch_policy on {rel} using (true);"},
		{"create a rule", "create rule scratch_rule as on insert to {rel} do instead nothing;"},
		{"create statistics", "create statistics scratch_statistics on x, y from {rel};"},
		{"reindex", "reindex table {rel};"},
		{"cluster", "cluster {rel};"},
		{"drop", "drop {kind} {rel};"},
		{"refresh", "refresh materialized view {rel};"},
		{"create if not exists", "{create if not exists};"},
	}
	owners := []string{"graph", "issues", "deploys"}
	// An ownership refusal names the owner of what the statement changes.
	ownerRefusal := regexp.MustCompile(`^owner "[^"]+" cannot .*?, owned by "([^"]+)"`)
	histories, err := readObjectHistories(history, history, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			name := relation{schema: "public", name: shape.relation}
			schema := ""
			if s, n, ok := strings.Cut(shape.relation, "."); ok {
				name, schema = relation{schema: s, name: n}, s+"."
			}
			// The owner that relationAt reads for the shape, in a file of each owner.
			expected := make(map[string]string, len(owners))
			for _, owner := range owners {
				state := &ownership{owner: owner, baseSet: &base, headSet: &head, history: histories.clone()}
				if shape.created {
					state.remember(pg.ObjectType_OBJECT_TABLE, name)
					if err := applyMigration(pgmigrate.Migration{Name: "prefix", SQL: shape.prefix}, state.history.base, state.history.head); err != nil {
						t.Fatal(err)
					}
				}
				expected[owner] = state.relationAt(name).owner
			}
			createIfNotExists := "create table if not exists {rel} (x int)"
			if shape.kind == "materialized view" {
				createIfNotExists = "create materialized view if not exists {rel} as select 1"
			}
			// {create if not exists} holds a {rel}, so it is filled first.
			fill := func(sql string) string {
				sql = strings.ReplaceAll(sql, "{create if not exists}", createIfNotExists)
				return strings.NewReplacer("{rel}", shape.relation, "{kind}", shape.kind, "{schema}", schema, "{index}", shape.index).Replace(sql)
			}
			var kinds []string
			files := make(map[string]string)
			names := make(map[[2]string]string)
			for _, statement := range statements {
				if statement.name == "refresh" && shape.kind != "materialized view" || statement.name == "comment on its shipped index" && shape.index == "" {
					continue
				}
				kinds = append(kinds, statement.name)
				for _, owner := range owners {
					file := fmt.Sprintf("%d_shape.up.sql", 20000000000001+len(files))
					files[file] = "-- owner: " + owner + "\n" + shape.prefix + "\n" + fill(statement.sql)
					names[[2]string{statement.name, owner}] = testDir + "/" + file
				}
			}
			result := checkAddedMigrations(testDir, history, history, loadTestMigrations(t, files), &base, &head, nil)
			verdicts := make(map[string]string, len(files))
			for _, file := range result.paths {
				verdicts[file] = ""
			}
			for _, refusal := range result.refusals {
				file, message, _ := strings.Cut(refusal.Error(), ": ")
				verdicts[file] = message
			}
			passes := 0
			for _, kind := range kinds {
				verdict := func(owner string) string {
					file := names[[2]string{kind, owner}]
					got, ok := verdicts[file]
					if !ok {
						t.Fatalf("%s under %s: %s has no verdict", kind, owner, file)
					}
					return got
				}
				for _, owner := range owners {
					got, want := verdict(owner), expected[owner]
					switch {
					case want == "":
						if first := verdict(owners[0]); got == "" || ownerRefusal.MatchString(got) || got != first {
							t.Errorf("%s under %s: got %q; relationAt reads no owner, so every owner must get one refusal that names none (%s gets %q)", kind, owner, got, owners[0], first)
						}
					case owner == want && got == "":
						passes++
					case owner == want:
						if match := ownerRefusal.FindStringSubmatch(got); match != nil {
							t.Errorf("%s under %s, the owner that relationAt reads: refused naming %q: %s", kind, owner, match[1], got)
							continue
						}
						for _, other := range owners {
							if verdict(other) != got {
								t.Errorf("%s under %s, the owner that relationAt reads: refused with %q, which %s does not get (%q)", kind, owner, got, other, verdict(other))
							}
						}
					default:
						if match := ownerRefusal.FindStringSubmatch(got); match != nil && match[1] == want {
							continue
						}
						if same := verdict(want); same != "" && !ownerRefusal.MatchString(same) && got == same {
							continue
						}
						t.Errorf("%s under %s: got %q, want a refusal naming %q, the owner that relationAt reads, or the refusal %q that %s gets", kind, owner, got, want, verdict(want), want)
					}
				}
			}
			if expected[owners[0]] != "" && passes == 0 {
				t.Errorf("no statement passes under the owner that relationAt reads")
			}
			t.Logf("%d statement kinds under %d owners; %d verdicts pass under the owner that relationAt reads", len(kinds), len(owners), passes)
		})
	}
}

func TestStoredBodyCallsUseRoutineDefinitionsInMigrationOrder(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	records.FunctionOwners["fixture_caller"] = "issues"
	records.FunctionOwners["fixture_callee"] = "issues"
	history := loadTestMigrations(t, map[string]string{"0001_fixtures.up.sql": `
		create table issues (id int);
		create sequence merge_window_queue_requests;
		create sequence fixture_seq owned by issues.id;
	`})
	const caller = `-- owner: issues
		create function fixture_caller() returns bigint language plpgsql as $$
			begin return fixture_callee(); end $$;`
	const callee = `-- owner: issues
		create function fixture_callee() returns bigint language sql as $$
			select nextval('fixture_seq') $$;`
	t.Run("recursive call", func(t *testing.T) {
		checkTestMigrationWithBase(t, history, records, records, `-- owner: issues
			create function fixture_caller(n int) returns bigint language plpgsql as $$
				begin
					if n = 0 then return nextval('fixture_seq'); end if;
					return fixture_caller(n-1);
				end $$;`, "")
	})
	t.Run("call to a definition later in the same file", func(t *testing.T) {
		checkTestMigrationWithBase(t, history, records, records, caller+"\n"+callee, "")
	})
	t.Run("call to a definition later in the same file that advances a foreign sequence", func(t *testing.T) {
		checkTestMigrationWithBase(t, history, records, records, caller+`
			create function fixture_callee() returns bigint language sql as $$
				select nextval('merge_window_queue_requests') $$;`,
			`owner "issues" cannot nextval on sequence "merge_window_queue_requests", owned by "deploys"`)
	})
	// No added file reads another's definitions: a call to a function that another added file of the
	// pull request defines reaches a body the check cannot read, so the call is refused.
	const second = "20000000000002_second.up.sql"
	const undefined = "cannot read the effects of function fixture_callee: an added migration of this pull request defines it"
	for _, row := range []struct{ name, first, second, refusedFile string }{
		{"call to a definition in an earlier added file", callee, caller, second},
		{"call before the added file with the definition", caller, callee, testFile},
		{"call to an earlier added function that advances a foreign sequence", `-- owner: deploys
			create function fixture_callee() returns bigint language sql as $$
				select nextval('merge_window_queue_requests') $$;`, caller, second},
	} {
		t.Run(row.name, func(t *testing.T) {
			set := *records
			set.FunctionOwners = maps.Clone(records.FunctionOwners)
			if strings.HasPrefix(row.first, "-- owner: deploys") {
				set.FunctionOwners["fixture_callee"] = "deploys"
			}
			migrations := loadTestMigrations(t, map[string]string{testFile: row.first, second: row.second})
			head := append(append([]pgmigrate.Migration(nil), history...), migrations...)
			result := checkAddedMigrations(testDir, history, head, migrations, &set, &set, nil)
			want := testDir + "/" + row.refusedFile + ": "
			if len(result.paths) != 1 || len(result.refusals) != 1 ||
				!strings.HasPrefix(result.refusals[0].Error(), want) || !strings.Contains(result.refusals[0].Error(), undefined) {
				t.Fatalf("paths = %v, refusals = %v, want one refusal of %s saying %q", result.paths, result.refusals, row.refusedFile, undefined)
			}
		})
	}
	t.Run("call to a definition in an earlier admitted file", func(t *testing.T) {
		migrations := loadTestMigrations(t, map[string]string{testFile: callee, second: caller})
		head := append(append([]pgmigrate.Migration(nil), history...), migrations...)
		result := checkAddedMigrations(testDir, history, head, migrations, records, records, map[string]bool{testDir + "/" + testFile: true})
		if len(result.admitted) != 1 || len(result.paths) != 0 || len(result.refusals) != 1 ||
			!strings.HasPrefix(result.refusals[0].Error(), testDir+"/"+second+": ") || !strings.Contains(result.refusals[0].Error(), undefined) {
			t.Fatalf("admitted = %v, paths = %v, refusals = %v, want the second file refused saying %q", result.admitted, result.paths, result.refusals, undefined)
		}
	})
}

// A call reads the body that the shipped migrations give a function, or the one that its own file
// gave it before the call. A function that an added file of the pull request defines, and that the
// calling file has not defined before the call, may have a body the check cannot read: another added
// file may run first and give it one.
func TestACallReadsNoBodyThatAnotherAddedFileMayGive(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	records.FunctionOwners["fixture_quiet"] = "deploys"
	records.FunctionOwners["fixture_loud"] = "issues"
	records.FunctionOwners["fixture_wrapper"] = "issues"
	history := loadTestMigrations(t, map[string]string{"0001_fixtures.up.sql": `
		create sequence merge_window_queue_requests;
		create function fixture_quiet() returns bigint language sql as $$ select 1::bigint $$;
		create function fixture_loud() returns bigint language sql as $$ select nextval('merge_window_queue_requests') $$;
		create function fixture_wrapper() returns bigint language sql as $$ select fixture_quiet() $$;
	`})
	// loud makes fixture_quiet advance deploys' free sequence; quiet makes fixture_loud stop advancing it.
	const loud = "create or replace function fixture_quiet() returns bigint language sql as $$ select nextval('merge_window_queue_requests') $$;\n"
	const quiet = "create or replace function fixture_loud() returns bigint language sql as $$ select 1::bigint $$;\n"
	const second = "20000000000002_second.up.sql"
	unreadable := func(function string) string {
		return "cannot read the effects of function " + function + ": an added migration of this pull request defines it"
	}
	for _, row := range []struct{ name, first, second, refusedFile, refusal string }{
		{"a later file calls a shipped function that an earlier file replaces",
			"-- owner: deploys\n" + loud, "-- owner: issues\nselect fixture_quiet();", second, unreadable("fixture_quiet")},
		{"the replacing file calls the function after the replace and a later file calls it too",
			"-- owner: deploys\n" + loud + "select fixture_quiet();", "-- owner: issues\nselect fixture_quiet();", second, unreadable("fixture_quiet")},
		{"an earlier file calls a shipped function that a later file replaces",
			"-- owner: issues\nselect fixture_quiet();", "-- owner: deploys\n" + loud, testFile, unreadable("fixture_quiet")},
		{"a later file calls a shipped function whose shipped body calls one that an earlier file replaces",
			"-- owner: deploys\n" + loud, "-- owner: issues\nselect fixture_wrapper();", second,
			unreadable("fixture_quiet") + " (through function fixture_wrapper)"},
		{"a later file calls a shipped function that an earlier file replaces in a DO block",
			"-- owner: deploys\ndo $do$ begin " + loud + " end $do$;", "-- owner: issues\nselect fixture_quiet();", second, unreadable("fixture_quiet")},
		{"a later file defines one overload of a new name that an earlier file defines another overload of, and calls the name",
			"-- owner: deploys\ncreate function scratch_fn() returns bigint language sql as $$ select nextval('merge_window_queue_requests') $$;",
			"-- owner: issues\ncreate function scratch_fn(int) returns bigint language sql as $$ select 1::bigint $$;\nselect scratch_fn();", second, unreadable("scratch_fn")},
		{"a call reads the shipped body of a function that no added file defines",
			"-- owner: issues\nselect fixture_loud();", "", testFile,
			`owner "issues" cannot nextval on sequence "merge_window_queue_requests", owned by "deploys"`},
		{"a call after its own file replaces the function reads the new body",
			"-- owner: issues\n" + quiet + "select fixture_loud();", "", "", ""},
		{"a call before its own file replaces the function",
			"-- owner: issues\nselect fixture_loud();\n" + quiet, "", testFile, unreadable("fixture_loud")},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := map[string]string{testFile: row.first}
			if row.second != "" {
				files[second] = row.second
			}
			migrations := loadTestMigrations(t, files)
			head := append(append([]pgmigrate.Migration(nil), history...), migrations...)
			result := checkAddedMigrations(testDir, history, head, migrations, records, records, nil)
			if row.refusedFile == "" {
				if len(result.paths) != len(migrations) || len(result.refusals) != 0 {
					t.Fatalf("paths = %v, refusals = %v, want every file accepted", result.paths, result.refusals)
				}
				return
			}
			if len(result.paths) != len(migrations)-1 || len(result.refusals) != 1 ||
				!strings.HasPrefix(result.refusals[0].Error(), testDir+"/"+row.refusedFile+": ") || !strings.Contains(result.refusals[0].Error(), row.refusal) {
				t.Fatalf("paths = %v, refusals = %v, want one refusal of %s saying %q", result.paths, result.refusals, row.refusedFile, row.refusal)
			}
		})
	}
}

// File A of a pull request creates a free sequence that the head's owner file lists, and file B
// changes it. The history holds no added file, so file B reads the sequence's owner from the list.
func TestALaterAddedFileChangesAFreeSequenceAnEarlierOneCreates(t *testing.T) {
	t.Parallel()
	base := loadTestRecords(t)
	head := *base
	head.SequenceOwners = maps.Clone(base.SequenceOwners)
	head.SequenceOwners["new_free_seq"] = "deploys"
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": ownershipFixtureSQL})
	const second = "20000000000002_second.up.sql"
	for _, row := range []struct{ name, owner, sql, refusal string }{
		{"setval under the listed owner", "deploys", `select setval('new_free_seq', 1);`, ""},
		{"restart under the listed owner", "deploys", `alter sequence new_free_seq restart;`, ""},
		{"setval under another owner", "issues", `select setval('new_free_seq', 1);`,
			`owner "issues" cannot setval on sequence "new_free_seq", owned by "deploys"`},
		{"restart under another owner", "issues", `alter sequence new_free_seq restart;`,
			`owner "issues" cannot alter sequence "new_free_seq", owned by "deploys"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			migrations := loadTestMigrations(t, map[string]string{
				testFile: "-- owner: deploys\ncreate sequence new_free_seq;",
				second:   "-- owner: " + row.owner + "\n" + row.sql,
			})
			headHistory := append(append([]pgmigrate.Migration(nil), history...), migrations...)
			result := checkAddedMigrations(testDir, history, headHistory, migrations, base, &head, nil)
			if row.refusal == "" {
				if len(result.paths) != 2 || len(result.refusals) != 0 {
					t.Fatalf("paths = %v, refusals = %v, want both files accepted", result.paths, result.refusals)
				}
				return
			}
			if len(result.paths) != 1 || len(result.refusals) != 1 ||
				!strings.HasPrefix(result.refusals[0].Error(), testDir+"/"+second+": ") || !strings.Contains(result.refusals[0].Error(), row.refusal) {
				t.Fatalf("paths = %v, refusals = %v, want one refusal of %s saying %q", result.paths, result.refusals, second, row.refusal)
			}
		})
	}
}

// File A of a pull request, under graph, drops, renames or moves graph's view graph_edges, and file B
// creates a table graph_edges, which the head records under issues while graph's head owner file no
// longer lists the view. File A reads the view that the shipped history holds, whose owner only the
// base's owner file names. File B's plain create judges the new table, whose owner the head's record
// names, and its write reads the table that it created. Neither file reads the other, so file B
// passes with no earlier file too.
func TestALaterAddedFileCreatesATableOfAViewNameAnEarlierOneFrees(t *testing.T) {
	t.Parallel()
	base := loadTestRecords(t)
	head := *base
	head.ViewOwners = maps.Clone(base.ViewOwners)
	delete(head.ViewOwners, "graph_edges")
	head.Records = maps.Clone(base.Records)
	head.Records["graph_edges"] = tables.Record{Table: "graph_edges", Owner: "issues"}
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (key text); create view graph_edges as select key as name from issues;`})
	const second = "20000000000002_second.up.sql"
	for _, row := range []struct{ name, first, owner, refusal string }{
		{"after a drop of the view", `drop view graph_edges;`, "issues", ""},
		{"after a rename of the view", `alter view graph_edges rename to old_graph_edges;`, "issues", ""},
		{"after a move of the view", `alter view graph_edges set schema archive;`, "issues", ""},
		{"under the view's owner", `drop view graph_edges;`, "graph", `owner "graph" cannot create table "graph_edges", owned by "issues"`},
		{"with no earlier file", "", "issues", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := map[string]string{second: "-- owner: " + row.owner + "\ncreate table graph_edges (id int); insert into graph_edges values (1);"}
			if row.first != "" {
				files[testFile] = "-- owner: graph\n" + row.first
			}
			migrations := loadTestMigrations(t, files)
			headHistory := append(append([]pgmigrate.Migration(nil), history...), migrations...)
			result := checkAddedMigrations(testDir, history, headHistory, migrations, base, &head, nil)
			if row.refusal == "" {
				if len(result.paths) != len(migrations) || len(result.refusals) != 0 {
					t.Fatalf("paths = %v, refusals = %v, want every file accepted", result.paths, result.refusals)
				}
				return
			}
			if len(result.paths) != len(migrations)-1 || len(result.refusals) != 1 ||
				!strings.HasPrefix(result.refusals[0].Error(), testDir+"/"+second+": ") || !strings.Contains(result.refusals[0].Error(), row.refusal) {
				t.Fatalf("paths = %v, refusals = %v, want one refusal of %s saying %q", result.paths, result.refusals, second, row.refusal)
			}
		})
	}
}

// Nothing that one added file does reaches the judgment of another: each reads the owners that the
// head's records and owner files name, else the base's.
func TestEachAddedFileIsJudgedAlone(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (key text); create view graph_edges as select key as name from issues;`})
	const second = "20000000000002_second.up.sql"
	for _, row := range []struct{ name, first, second, refusal string }{
		{"another owner re-creates a view that an earlier file drops",
			"-- owner: graph\ndrop view graph_edges;",
			"-- owner: issues\ncreate view graph_edges as select key as name from issues;",
			`owner "issues" cannot create view "graph_edges", owned by "graph"`},
		{"the view's owner re-creates a view that an earlier file drops",
			"-- owner: graph\ndrop view graph_edges;",
			"-- owner: graph\ncreate view graph_edges as select key as name from issues;", ""},
		{"a later file drops a view that an earlier file creates and no owner file lists",
			"-- owner: issues\ncreate view scratch_edges as select key from issues;",
			"-- owner: issues\ndrop view scratch_edges;",
			`cannot attribute drop view "scratch_edges" to one owner`},
	} {
		t.Run(row.name, func(t *testing.T) {
			migrations := loadTestMigrations(t, map[string]string{testFile: row.first, second: row.second})
			headHistory := append(append([]pgmigrate.Migration(nil), history...), migrations...)
			result := checkAddedMigrations(testDir, history, headHistory, migrations, records, records, nil)
			if row.refusal == "" {
				if len(result.paths) != 2 || len(result.refusals) != 0 {
					t.Fatalf("paths = %v, refusals = %v, want both files accepted", result.paths, result.refusals)
				}
				return
			}
			if len(result.paths) != 1 || len(result.refusals) != 1 ||
				!strings.HasPrefix(result.refusals[0].Error(), testDir+"/"+second+": ") || !strings.Contains(result.refusals[0].Error(), row.refusal) {
				t.Fatalf("paths = %v, refusals = %v, want one refusal of %s saying %q", result.paths, result.refusals, second, row.refusal)
			}
		})
	}
}

func TestDropsAndRenamesUseTheRecordsOnEachSide(t *testing.T) {
	t.Parallel()
	base := loadTestRecords(t)
	head := *base
	head.Records = maps.Clone(base.Records)
	delete(head.Records, "issues")
	delete(head.Records, "events")
	head.Records["renamed_issues"] = tables.Record{Table: "renamed_issues", Owner: "issues"}
	head.Records["renamed_events"] = tables.Record{Table: "renamed_events", Owner: "platform"}
	head.FunctionOwners = maps.Clone(base.FunctionOwners)
	delete(head.FunctionOwners, "issues_search")
	head.FunctionOwners["events_session_title"] = "issues"
	head.FunctionOwners["issues_open_notify"] = "agents"
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": ownershipFixtureSQL})
	for _, row := range []struct{ name, sql, refusal string }{
		{"drop own", "drop table public.issues;", ""},
		{"drop foreign", "drop table public.events;", `owner "issues" cannot write or alter table "events", owned by "platform"`},
		{"rename own", "alter table issues rename to renamed_issues;", ""},
		{"rename foreign source", "alter table events rename to renamed_issues;", `owner "issues" cannot write or alter table "events", owned by "platform"`},
		{"rename foreign destination", "alter table issues rename to renamed_events;", `owner "issues" cannot rename table "renamed_events", owned by "platform"`},
		{"drop own function removed from head", "drop function issues_search();", ""},
		{"replace a function that the head gives the migration's owner", "create or replace function events_session_title() returns trigger language plpgsql as $$ begin return new; end $$;", ""},
		{"replace a function that the head gives another owner", "create or replace function issues_open_notify() returns trigger language plpgsql as $$ begin return new; end $$;", `function "issues_open_notify", owned by "agents"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkTestMigrationWithBase(t, history, base, &head, "-- owner: issues\n"+row.sql, row.refusal)
		})
	}
}

func TestAContractRuleNeedsAContractLine(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	for _, row := range []struct{ rule, sql string }{
		{"ban-drop-column", "alter table issues drop column scratch_note;"},
		{"ban-drop-table", "drop table issues;"},
		{"renaming-column", "alter table issues rename column title to title_v1;"},
		{"renaming-table", "alter table issues rename to scratch_issues;"},
		{"changing-column-type", "alter table issues alter column title type varchar(100);"},
	} {
		t.Run(row.rule, func(t *testing.T) {
			ignore := "-- squawk-ignore " + row.rule + "\n"
			checkTestMigration(t, records, "-- owner: issues\n"+ignore+row.sql, "immediately before the -- squawk-ignore for "+row.rule)
			checkTestMigration(t, records, "-- owner: issues\n-- contract: legion-envoy-v30.11.0\n"+ignore+row.sql, "")
		})
	}
	for _, row := range []struct{ name, sql, refusal string }{
		{"file ignore", "-- squawk-ignore-file\nselect 1;", "squawk-ignore-file is not allowed"},
		{"file ignore in block comment", "/* squawk-ignore-file ban-drop-table */\nselect 1;", "squawk-ignore-file is not allowed"},
		{"contract ignore in block comment", "/* squawk-ignore ban-drop-column */\nselect 1;", "immediately before the -- squawk-ignore"},
		{"multiple rules and a trailing comment", "-- squawk-ignore ban-drop-database, ban-drop-column -- why\nselect 1;", "for ban-drop-column"},
		{"not adjacent", "-- contract: legion-envoy-v30.11.0\n\n-- squawk-ignore ban-drop-column\nselect 1;", "immediately before the -- squawk-ignore"},
		{"not a comment", "select $$\n-- contract: legion-envoy-v30.11.0\n-- squawk-ignore-file\n$$;", ""},
		{"transaction mode override", "-- squawk-disable-assume-in-transaction\nselect 1;", "only the pgmigrate:non-transactional header"},
	} {
		t.Run(row.name, func(t *testing.T) { checkTestMigration(t, records, "-- owner: issues\n"+row.sql, row.refusal) })
	}
}

func TestContractTagsPrintsEachDistinctTagOnce(t *testing.T) {
	t.Parallel()
	part := func(tag string) string {
		return "-- contract: " + tag + "\n-- squawk-ignore ban-drop-column\nalter table issues drop column scratch_note;\n"
	}
	const first = "20000000000001_added.up.sql"
	const second = "20000000000002_added.up.sql"
	base := loadTestMigrations(t, map[string]string{"0001_old.up.sql": ownershipFixtureSQL + "select 1;"})
	head := loadTestMigrations(t, map[string]string{
		"0001_renamed.up.sql": ownershipFixtureSQL + "select 2;", // Same version: the replaces check judges it.
		first:                 "-- owner: issues\n" + part("legion-envoy-v35.69.0") + part("legion-envoy-v30.11.0"),
		second:                "-- owner: issues\n" + part("legion-envoy-v35.69.0"),
	})
	records := loadTestRecords(t)
	result := checkAddedMigrations(testDir, base, head, migrationsAddedTo(base, head), records, records, nil)
	if len(result.refusals) != 0 {
		t.Fatalf("added migrations were refused: %v", result.refusals)
	}
	var stdout strings.Builder
	file := filepath.Join(t.TempDir(), "added.txt")
	if err := result.write(file, true, &stdout); err != nil {
		t.Fatal(err)
	}
	if want := "legion-envoy-v30.11.0\nlegion-envoy-v35.69.0\n"; stdout.String() != want {
		t.Fatalf("printed tags = %q, want %q", stdout.String(), want)
	}
	paths, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if want := testDir + "/" + first + "\n" + testDir + "/" + second + "\n"; string(paths) != want {
		t.Fatalf("written paths = %q, want %q", paths, want)
	}
}

func TestAContractTagBelowTheFloorIsRefused(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	for _, row := range []struct{ tag, refusal string }{
		{"legion-envoy-v30.10.99", "below legion-envoy-v30.11.0"},
		{"legion-envoy-v29.100.0", "below legion-envoy-v30.11.0"},
		{"legion-envoy-v30.11.0-rc.1", "must name a legion-envoy-v<major>.<minor>.<patch> release tag"},
		{"legion-envoy-v31.0.0", ""},
	} {
		t.Run(row.tag, func(t *testing.T) {
			checkTestMigration(t, records, "-- owner: issues\n-- contract: "+row.tag+"\n-- squawk-ignore ban-drop-column\nalter table issues drop column scratch_note;", row.refusal)
		})
	}
}
