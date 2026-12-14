package main

//ci:reads .dispatch/architecture/** The migration policy tests load the architecture notes through tables.Load.
//ci:reads packages/envoy/internal/dispatch/store/migrations/** The owner tests migrate a scratch database from Dispatch's shipped migrations, the base its added files run on.

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const testDir = "packages/envoy/internal/dispatch/store/migrations"
const testFile = "20000000000001_plant.up.sql"
const ownershipFixtureSQL = `create table issues (id int, title text, scratch_note text); create table events (id int);`

// loadTestRecords loads this tree's records and owner files. It skips t where no Postgres server is
// given (requireScratch): the owner check runs each judged added migration there.
func loadTestRecords(t *testing.T) *tables.Set {
	t.Helper()
	requireScratch(t)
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

// fixture is one run of the owner check: a base set of shipped migrations, the base's and the head's
// records and owner files, the added files by name, and the files of them admitted unjudged.
type fixture struct {
	base                     []pgmigrate.Migration
	baseRecords, headRecords *tables.Set
	files                    map[string]string
	admitted                 map[string]bool
}

// check runs the fixture's files. A run that cannot be taken fails t.
func (f fixture) check(t *testing.T) addedMigrations {
	t.Helper()
	return checkEach(t, []fixture{f})[0]
}

// checkEach runs each fixture on a scratch database of its own, four at a time, and answers each
// result in order. A run that cannot be taken fails t.
func checkEach(t *testing.T, fixtures []fixture) []addedMigrations {
	t.Helper()
	added := make([][]pgmigrate.Migration, len(fixtures))
	for i, f := range fixtures {
		added[i] = loadTestMigrations(t, f.files)
	}
	results := make([]addedMigrations, len(fixtures))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, f := range fixtures {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			admitted := map[string]bool{}
			for name := range f.admitted {
				admitted[testDir+"/"+name] = true
			}
			results[i] = checkAddedMigrations(t.Context(), testDir, f.base, added[i], f.baseRecords, f.headRecords, treeBaselines, admitted)
		}()
	}
	wg.Wait()
	for i, result := range results {
		if result.err != nil {
			t.Fatalf("fixture %d: the check could not be taken: %v", i, result.err)
		}
	}
	return results
}

// fileRow is a fixture with one added file, testFile: the base's set, the base's and the head's
// records, the file's text, and the words its one refusal holds, or "" where it passes.
type fileRow struct {
	name                     string
	base                     []pgmigrate.Migration
	baseRecords, headRecords *tables.Set
	sql, refusal             string
}

// checkRows runs each row (checkEach) and judges each in a subtest of its name.
func checkRows(t *testing.T, rows []fileRow) {
	t.Helper()
	fixtures := make([]fixture, len(rows))
	for i, row := range rows {
		fixtures[i] = fixture{base: row.base, baseRecords: row.baseRecords, headRecords: row.headRecords, files: map[string]string{testFile: row.sql}}
	}
	results := checkEach(t, fixtures)
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) { judgeFile(t, results[i], row.refusal) })
	}
}

// judgeFile fails t unless result passes testFile, for an empty wantRefusal, or refuses it with a
// refusal that says wantRefusal.
func judgeFile(t *testing.T, result addedMigrations, wantRefusal string) {
	t.Helper()
	if wantRefusal == "" {
		if len(result.refusals) != 0 || len(result.passed) != 1 || result.passed[0] != testDir+"/"+testFile {
			t.Fatalf("passed = %v, refusals = %v, want %s accepted", result.passed, result.refusals, testFile)
		}
	} else if len(result.passed) != 0 || len(result.refusals) != 1 ||
		!strings.Contains(result.refusals[0].Error(), testFile+":") || !strings.Contains(result.refusals[0].Error(), wantRefusal) {
		t.Fatalf("passed = %v, refusals = %v, want a refusal naming %s and saying %q", result.passed, result.refusals, testFile, wantRefusal)
	}
}

// recordSet is a record set of set's owners that names each table of records, by name, under its
// owner, and no other object.
func recordSet(set *tables.Set, records map[string]string) *tables.Set {
	named := &tables.Set{Owners: set.Owners, Records: map[string]tables.Record{}, FunctionOwners: map[string]string{},
		ViewOwners: map[string]string{}, SequenceOwners: map[string]string{}, TypeOwners: map[string]string{}}
	for name, owner := range records {
		named.Records[name] = tables.Record{Table: name, Owner: owner}
	}
	return named
}

func TestAnAddedMigrationNamesAKnownOwner(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_issues.up.sql": "create table issues (title text);"})
	var rows []fileRow
	for _, row := range []struct{ name, sql, refusal string }{
		{"no owner", "alter table issues add column scratch_note text;", "line 1 must be -- owner:"},
		{"unknown owner", "-- owner: not-a-dispatch-owner\nselect 1;", `unknown owner "not-a-dispatch-owner"`},
		{"line 2 after the marker", "-- pgmigrate:non-transactional\r\n-- owner: issues\r\ncreate index concurrently if not exists issues_scratch_idx on issues (title);", ""},
		{"line 1", "-- owner: issues\nalter table public.issues add column scratch_note text;", ""},
		{"line 2 with no marker", "-- summary\n-- owner: issues\nselect 1;", "line 1 must be -- owner:"},
	} {
		rows = append(rows, fileRow{row.name, history, records, records, row.sql, row.refusal})
	}
	checkRows(t, rows)
}

func TestAnOlderPullRequestOwnMigrationNeedsNoOwner(t *testing.T) {
	t.Parallel()
	// The head records what the database holds, so the check reports nothing of the records, and the
	// table the admitted file creates needs no record.
	records := recordSet(loadTestRecords(t), map[string]string{versionTable: "platform"})
	const normal = "20000000000002_new.up.sql"
	result := fixture{baseRecords: records, headRecords: records, admitted: map[string]bool{testFile: true}, files: map[string]string{
		testFile: "create table unrecorded_fixture (id int);",
		normal:   "-- owner: issues\nselect 1;",
	}}.check(t)
	if len(result.refusals) != 0 {
		t.Fatalf("added migrations were refused: %v", result.refusals)
	}
	var log strings.Builder
	result.report(&log, 42)
	if want := "edited-migrations: PR #42 admits " + testDir + "/" + testFile + " without an owner line\n"; log.String() != want {
		t.Fatalf("admission log = %q, want %q", &log, want)
	}
	if want := []string{testDir + "/" + normal}; !slices.Equal(result.passed, want) {
		t.Fatalf("passed = %q, want %q", result.passed, want)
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
			if status := run(t.Context(), args, &stdout, &stderr); status != 2 ||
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
		{"temporary helper of an own write", `create function pg_temp.scratch_helper() returns void language sql as $$ update public.issues set title = title $$; select pg_temp.scratch_helper();`, ""},
		{"temporary helper of a foreign write", `create function pg_temp.scratch_helper() returns void language sql as $$ select public.delivery_changes_drain(1) $$; select pg_temp.scratch_helper();`, `table "delivery_changes", owned by "deploys"`},
		{"unqualified call beside a temporary overload", `create function pg_temp.ask_search_suffix(jsonb, jsonb) returns void language sql as $$ select public.delivery_changes_drain(1) $$; select ask_search_suffix('{"x": 1}'::jsonb, '{}'::jsonb); drop function pg_temp.ask_search_suffix(jsonb, jsonb);`, ""},
		{"catalog function", `select pg_catalog.now();`, ""},
		{"owned function without writes", `select ask_search_suffix('{"x": 1}'::jsonb, '{}'::jsonb);`, ""},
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
		{"drop foreign index", `drop index events_session_actor_created_at_idx;`, ownedOn(`drop index "events_session_actor_created_at_idx"`, "platform", "events")},
		{"rename foreign index", `alter index events_session_actor_created_at_idx rename to events_session_actor_other;`, ownedOn(`rename index "events_session_actor_created_at_idx"`, "platform", "events")},
		{"alter foreign index", `alter index events_session_actor_created_at_idx set (fillfactor = 80);`, ownedOn(`alter index "events_session_actor_created_at_idx"`, "platform", "events")},
		{"comment on foreign index", `comment on index events_session_actor_created_at_idx is 'other';`, ownedOn(`comment on index "events_session_actor_created_at_idx"`, "platform", "events")},
		{"create foreign index", `create index scratch_events_idx on events (type);`, ownedOn(`create index "scratch_events_idx"`, "platform", "events")},
		{"drop foreign function", `drop function public.events_session_title();`, ownedBy(`drop function "events_session_title"`, "agents")},
		{"replace foreign function", `create or replace function events_session_title() returns trigger language plpgsql as $$ begin return new; end $$;`, ownedBy(`create or replace function "events_session_title"`, "agents")},
		{"alter foreign function", `alter function events_session_title() stable;`, ownedBy(`alter function "events_session_title"`, "agents")},
		{"rename foreign function", `alter function events_session_title() rename to scratch;`, ownedBy(`rename function "events_session_title"`, "agents")},
		{"rename own function onto another owner's name", `alter function issues_search() rename to events_session_title;`, ownedBy(`rename function "events_session_title"`, "agents")},
		{"rename own function and call it", `create function scratch() returns int language sql as $$ select 1 $$; alter function scratch() rename to scratch_renamed; select scratch_renamed();`, ""},
		{"move a function onto another owner's name", `create function pg_temp.events_session_title(int) returns int language sql as $$ select 1 $$; alter function pg_temp.events_session_title(int) set schema public;`, ownedBy(`set schema of function "events_session_title"`, "agents")},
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
		{"comment on expression exclusion index", `create table scratch (span int4range, exclude using gist ((span + span) with &&)); comment on index scratch_expr_excl is 'x';`, ""},
		{"unattributed index", `drop index no_migration_creates_this_idx;`, `cannot attribute drop index "no_migration_creates_this_idx" to one owner`},
		{"cannot take another owner's free sequence", `alter sequence merge_window_queue_requests owned by issues.key;`, ownedBy(`alter sequence "merge_window_queue_requests"`, "deploys") + ` (sequence has no OWNED BY column)`},
		{"index name taken in the schema", `create table scratch (id int); create index scratch_idx on issues (key); create index scratch_idx on scratch (id); alter index scratch_idx set (fillfactor = 80);`, `PostgreSQL refused statement 3: relation "scratch_idx" already exists`},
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
		{"drop own function", `drop function issue_search_vector(text, text, text);`, ""},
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
		{"publish owned table", `create publication scratch for table issues; alter publication scratch add table issue_components;`, ""},
		{"publish all tables", `create publication scratch for all tables;`, `cannot attribute publication "scratch" to named tables`},
		{"publish a schema", `create publication scratch for tables in schema public;`, `cannot attribute publication "scratch" to named tables`},
		{"create another owner's schema", `create schema scratch;`, ownedBy(`create schema "scratch"`, "platform")},
		{"drop another owner's extension", `drop extension vector;`, ownedBy(`drop extension "vector"`, "platform")},
		{"alter another owner's event trigger", `alter event trigger scratch disable;`, ownedBy(`alter event trigger "scratch"`, "platform")},
		{"change new type", `create type scratch as enum ('a'); alter type scratch add value 'b'; drop type scratch;`, ""},
		{"change new domain", `create domain scratch as text; alter domain scratch set default 'a'; drop domain scratch;`, `cannot create domain "scratch"`},
		{"create, drop and create a view's name again as a table", `create view scratch as select 1 as id; drop view scratch; create table scratch (id int); insert into scratch values (1);`, ""},
		{"create, drop and create a sequence's name again as a table", `create sequence scratch; drop sequence scratch; create table scratch (id int); insert into scratch values (1);`, ""},
		{"change existing type without an owner", `alter type vector set (storage = extended);`, `cannot attribute alter type "vector" to one owner`},
		{"change existing domain without an owner", `alter domain scratch drop default;`, `cannot alter domain "scratch"`},
		{"create a trigger on a catalog-qualified view", `create trigger scratch instead of insert on dispatch.public.graph_edges for each row execute function issues_search();`, `cannot attribute create trigger "scratch" to one owner (on table "dispatch.public.graph_edges")`},
		{"create a catalog-qualified function", `create or replace function dispatch.public.ask_search_suffix() returns text language sql as $$ select '' $$;`, `cannot attribute create or replace function "dispatch.public.ask_search_suffix" to one owner`},
		{"create a catalog-qualified sequence", `create sequence dispatch.public.merge_window_queue_requests;`, `cannot attribute create sequence "dispatch.public.merge_window_queue_requests" to one owner (sequence has no OWNED BY column)`},
		{"create a catalog-qualified type", `create type dispatch.public.scratch_kind as enum ('a');`, `cannot attribute create type "dispatch.public.scratch_kind" to one owner`},
		{"create and write a catalog-qualified table", `create table if not exists dispatch.public.events (id int); insert into dispatch.public.events values (1);`, `cannot attribute create table "dispatch.public.events" to one owner`},
		{"SELECT INTO a view's name", `select 1 into graph_edges;`, `cannot create table "graph_edges": view "graph_edges" holds the name`},
		{"CREATE TABLE AS a view's name", `create table graph_edges as select 1;`, `cannot create table "graph_edges": view "graph_edges" holds the name`},
		{"change the owner of a column-owned sequence", `alter sequence events_id_seq owner to current_user;`, ownedOn(`alter sequence "events_id_seq"`, "platform", "events")},
		{"session settings", `set local lock_timeout = '2s'; reset lock_timeout;`, ""},
	}
	fileRows := make([]fileRow, 0, len(rows)+1)
	for _, row := range rows {
		fileRows = append(fileRows, fileRow{row.name, history, records, records, "-- owner: issues\n" + row.sql, row.refusal})
	}
	// A catalog-qualified view names no owner, so its refusal asks no owner to rewrite it.
	fileRows = append(fileRows, fileRow{"create a catalog-qualified view", history, records, records,
		"-- owner: issues\ncreate or replace view dispatch.public.graph_edges as select 1 as x;",
		`cannot attribute create or replace view "dispatch.public.graph_edges" to one owner`})
	t.Run("shipped base", func(t *testing.T) { checkRows(t, fileRows) })

	const replaced = "0001_fixture.up.sql"
	const renamed = `create table obsolete (id bigserial); create index retained_index on obsolete (id); alter table obsolete rename to issues;`
	const moved = renamed + `create schema archive; alter table issues set schema archive;`
	const movedView = `create schema archive; create table issues (id int); create materialized view graph_edges as select id from issues; create index graph_edges_idx on graph_edges (id); alter materialized view graph_edges set schema archive;`
	const partitions = `create table issues (id int) partition by range (id); create table events partition of issues for values from (1) to (10);`
	const ownPartitions = `create table issues (id int) partition by range (id); create table issue_links partition of issues for values from (1) to (10);`
	const inheritance = `create table issues (id int); create table events () inherits (issues);`
	const attachment = `create table issues (id int) partition by range (id); create table events (id int); alter table issues attach partition events for values from (1) to (10);`
	const baseIndex = `create table issues (id int); create index fixture_idx on issues (id);`
	var baseRows []fileRow
	for _, row := range []struct {
		name, base, owner, sql, refusal string
	}{
		{"comment on another owner's primary index", "", "platform", `comment on index issues_pkey is 'x';`, ownedOn(`comment on index "issues_pkey"`, "issues", "issues")},
		{"platform sets default privileges", "", "platform", `alter default privileges in schema public grant select on tables to public;`, ""},
		{"platform revokes default privileges with cascade", "", "platform", `alter default privileges in schema public revoke select on tables from public cascade;`, "REVOKE CASCADE has no statically readable targets"},
		{"platform owns schema, extension and event trigger", "", "platform", `create schema scratch; alter schema scratch rename to scratch2; drop schema scratch2; create extension if not exists vector; alter extension vector update; create function scratch() returns event_trigger language plpgsql as $$ begin null; end $$; create event trigger scratch on ddl_command_end execute function scratch(); alter event trigger scratch disable; drop event trigger scratch;`, ""},
		{"owner calls its own volatile schema function", "", "graph", `select priority_members_lock();`, ""},
		// From 20261130131125_pull_request_texts: what the migration creates is its owner's until it drops it.
		{"create, call and drop an unlisted guard function in one file", "", "deploys", `create function attribution_database_refuse() returns void language plpgsql set search_path from current as $guard$
			declare refusal text := attribution_database_refusal();
			begin if refusal is not null then raise exception '%', refusal; end if; end $guard$;
			select attribution_database_refuse();
			drop function attribution_database_refuse();`, ""},
		{"drop index of own renamed table", renamed, "issues", `drop index retained_index;`, ""},
		{"drop index of foreign renamed table", renamed, "platform", `drop index retained_index;`, ownedOn(`drop index "retained_index"`, "issues", "issues")},
		{"comment on index of own moved table", moved, "issues", `comment on index archive.retained_index is 'x';`, ""},
		{"reset sequence of foreign moved table", moved, "platform", `alter sequence archive.obsolete_id_seq restart;`, ownedOn(`alter sequence "archive.obsolete_id_seq"`, "issues", "archive.issues")},
		// The owner files list a view under its public name only: a materialized view moved out of
		// public, and an index on it, keep the owner of the public name, as a moved table does.
		{"comment on index of listed materialized view moved out of public", movedView, "graph", `comment on index archive.graph_edges_idx is 'x';`, ""},
		{"create index on listed materialized view moved out of public", movedView, "graph", `create index on archive.graph_edges (id);`, ""},
		{"create index on another owner's materialized view moved out of public", movedView, "issues", `create index on archive.graph_edges (id);`, `owner "issues" cannot ` + ownedBy(`create index on materialized view "archive.graph_edges"`, "graph")},
		{"refresh listed materialized view moved out of public", movedView, "graph", `refresh materialized view archive.graph_edges;`, ""},
		{"refresh another owner's materialized view moved out of public", movedView, "issues", `refresh materialized view archive.graph_edges;`, `owner "issues" cannot ` + ownedBy(`refresh materialized view "archive.graph_edges"`, "graph")},
		{"comment on listed materialized view moved out of public", movedView, "graph", `comment on materialized view archive.graph_edges is 'x';`, ""},
		{"comment on another owner's materialized view moved out of public", movedView, "issues", `comment on materialized view archive.graph_edges is 'x';`, `owner "issues" cannot ` + ownedBy(`comment on materialized view "archive.graph_edges"`, "graph")},
		// The base drops the table and its index with it: no index holds the name.
		{"dropped table name is reused without changing the old binding", renamed + `drop table issues; create table obsolete (id int);`, "platform", `drop index retained_index;`, `cannot attribute drop index "retained_index" to one owner`},
		{"drop index on own table", baseIndex, "issues", `drop index fixture_idx;`, ""},
		{"index on foreign partition", partitions, "issues", `create index scratch on issues (id);`, ownedOn(`create index "scratch"`, "platform", "events")},
		{"index on partition parent only", partitions, "issues", `create index scratch on only issues (id);`, ""},
		{"truncate foreign partition", partitions, "issues", `truncate issues;`, ownedOn(`truncate table "issues"`, "platform", "events")},
		{"add column reaches foreign partition", partitions, "issues", `alter table issues add column x int;`, `owner "issues" cannot ` + ownedOn(`alter table "issues"`, "platform", "events")},
		{"set not null reaches foreign partition", partitions, "issues", `alter table issues alter column id set not null;`, `owner "issues" cannot ` + ownedOn(`alter table "issues"`, "platform", "events")},
		{"drop table reaches foreign partition", partitions, "issues", `drop table issues;`, `owner "issues" cannot ` + ownedOn(`drop table "issues"`, "platform", "events")},
		{"alter column default on partition parent only", partitions, "issues", `alter table only issues alter column id set default 1;`, ""},
		{"set not null on inheritance parent only", inheritance, "issues", `alter table only issues alter column id set not null;`, ""},
		{"add column reaches foreign inheritance child", inheritance, "issues", `alter table issues add column x int;`, `owner "issues" cannot ` + ownedOn(`alter table "issues"`, "platform", "events")},
		{"add column reaches only own partitions", ownPartitions, "issues", `alter table issues add column x int;`, ""},
		{"set not null reaches only own partitions", ownPartitions, "issues", `alter table issues alter column id set not null;`, ""},
		{"drop table reaches only own partitions", ownPartitions, "issues", `drop table issues;`, ""},
		{"index on attached foreign partition", attachment, "issues", `create index scratch on issues (id);`, ownedOn(`create index "scratch"`, "platform", "events")},
		{"index after detaching foreign partition", attachment + `alter table issues detach partition events;`, "issues", `create index scratch on issues (id);`, ""},
		{"index when partitions cannot be read", `select 1;`, "issues", `create index scratch on issues (id);`, `cannot attribute create index "scratch" to one owner (on table "issues")`},
	} {
		base := history
		if row.base != "" {
			base = loadTestMigrations(t, map[string]string{replaced: row.base})
		}
		baseRows = append(baseRows, fileRow{row.name, base, records, records, "-- owner: " + row.owner + "\n" + row.sql, row.refusal})
	}
	t.Run("fixture bases", func(t *testing.T) { checkRows(t, baseRows) })

	fixtureHistory := loadTestMigrations(t, map[string]string{"0001_listed.up.sql": `
		create schema archive;
		create schema scratch;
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
		create function issues_search() returns trigger language plpgsql as $$ begin return new; end $$;
		create function issues_priority_members_recompute() returns trigger language plpgsql as $$ begin return new; end $$;
		create trigger scratch_existing instead of update on graph_edges for each row execute function issues_search();
		create table graph_rules (x int);
		create rule scratch_existing as on delete to graph_rules do instead nothing;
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
	fixture.Records = maps.Clone(records.Records)
	fixture.Records["graph_rules"] = tables.Record{Table: "graph_rules", Owner: "graph"}
	var listedRows []fileRow
	for _, row := range []struct{ name, owner, sql, change, suffix string }{
		{"replace graph_edges", "graph", `create or replace view graph_edges as select key as name from issues union all select type from events;`, `create or replace view "graph_edges"`, `; the view's owner rewrites it in that migration`},
		{"drop graph_edges", "graph", `drop view graph_edges;`, `drop view "graph_edges"`, ""},
		{"rename graph_edges and comment on the new name", "graph", `alter view graph_edges rename to renamed_edges; comment on view renamed_edges is 'renamed';`, `rename view "graph_edges"`, ""},
		{"rename graph_edges with alter table", "graph", `alter table graph_edges rename to renamed_edges; comment on view renamed_edges is 'renamed';`, `rename view "graph_edges"`, ""},
		{"move graph_edges with alter table", "graph", `alter table graph_edges set schema scratch; comment on view scratch.graph_edges is 'moved';`, `set schema of view "graph_edges"`, ""},
		{"create trigger on graph_edges", "graph", `create trigger scratch instead of insert on graph_edges for each row execute function issues_priority_members_recompute();`, `create trigger "scratch"`, ` (on view "graph_edges")`},
		{"create trigger on graph_edges with an issues function", "graph", `create trigger scratch instead of insert on graph_edges for each row execute function issues_search();`, `create trigger "scratch"`, ` (on view "graph_edges")`},
		{"drop trigger on graph_edges", "graph", `drop trigger scratch_existing on graph_edges;`, `drop trigger "scratch_existing"`, ` (on view "graph_edges")`},
		{"create rule on graph_edges", "graph", `create rule scratch as on insert to graph_edges do instead nothing;`, `create rule "scratch"`, ` (on view "graph_edges")`},
		{"drop rule on graph_edges", "graph", `drop rule if exists scratch on graph_edges;`, `drop rule "scratch"`, ` (on view "graph_edges")`},
		{"enable rule on a table of graph", "graph", `alter table graph_rules enable rule scratch_existing;`, `alter table "graph_rules"`, ""},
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
	} {
		listedRows = append(listedRows,
			fileRow{row.name + " under " + row.owner, fixtureHistory, &fixture, &fixture, "-- owner: " + row.owner + "\n" + row.sql, ""},
			fileRow{row.name + " under issues", fixtureHistory, &fixture, &fixture, "-- owner: issues\n" + row.sql,
				`owner "issues" cannot ` + ownedBy(row.change, row.owner) + row.suffix})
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
			select missing_definition();`, "unresolved SQL function missing_definition"},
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
		// An added migration alters no domain and uses none, whoever owns it: a drop of the owner's
		// domain names it as a type, and another owner's drop is refused by its owner first.
		{"alter domain under graph", `-- owner: graph
			alter domain edge_name set default 'edge';`, `cannot alter domain "edge_name"`},
		{"alter domain under issues", `-- owner: issues
			alter domain edge_name set default 'edge';`, `cannot alter domain "edge_name"`},
		{"drop domain under graph", `-- owner: graph
			drop domain edge_name;`, `cannot use domain "edge_name"`},
		{"drop domain under issues", `-- owner: issues
			drop domain edge_name;`, `owner "issues" cannot ` + ownedBy(`drop domain "edge_name"`, "graph")},
	} {
		listedRows = append(listedRows, fileRow{row.name, fixtureHistory, &fixture, &fixture, row.sql, row.refusal})
	}
	changed := fixture
	changed.ViewOwners = maps.Clone(fixture.ViewOwners)
	changed.ViewOwners["issues_edges"] = "issues"
	renamedOnto := changed
	listedRows = append(listedRows, fileRow{"alter table view rename onto another owner's name", fixtureHistory, &fixture, &renamedOnto,
		"-- owner: graph\nalter table graph_edges rename to issues_edges;", `owner "graph" cannot rename view "issues_edges", owned by "issues"`})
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
		listedRows = append(listedRows,
			fileRow{row.name + " under issues", fixtureHistory, &fixture, &changed, "-- owner: issues\n" + row.sql, ""},
			fileRow{row.name + " under " + row.base, fixtureHistory, &fixture, &changed, "-- owner: " + row.base + "\n" + row.sql,
				`owner "` + row.base + `" cannot ` + ownedBy(row.change, "issues") + row.suffix})
	}
	// The head hands graph_edges over from graph's owner file to a table record of issues, but the
	// base still holds graph's view graph_edges, which keeps the mark of the base's owner file: a
	// statement on the name reads that view, whatever kind of relation the statement names. The
	// hand-over to issues happens in a later added file, whose create table judges the new table by
	// the records (TestALaterAddedFileCreatesATableOfAViewNameAnEarlierOneFrees).
	handOver := fixture
	handOver.ViewOwners = maps.Clone(fixture.ViewOwners)
	delete(handOver.ViewOwners, "graph_edges")
	handOver.Records = maps.Clone(fixture.Records)
	handOver.Records["graph_edges"] = tables.Record{Table: "graph_edges", Owner: "issues"}
	type ownedRow struct{ name, sql, owner, other, change, suffix string }
	owned := func(base []pgmigrate.Migration, baseRecords, headRecords *tables.Set, row ownedRow) []fileRow {
		return []fileRow{
			{row.name + " under " + row.owner, base, baseRecords, headRecords, "-- owner: " + row.owner + "\n" + row.sql, ""},
			{row.name + " under " + row.other, base, baseRecords, headRecords, "-- owner: " + row.other + "\n" + row.sql,
				`owner "` + row.other + `" cannot ` + ownedBy(row.change, row.owner) + row.suffix},
		}
	}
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
		listedRows = append(listedRows, owned(fixtureHistory, &fixture, &handOver, row)...)
	}
	for _, owner := range []string{"graph", "issues"} {
		listedRows = append(listedRows, fileRow{"write a handed-over name under " + owner, fixtureHistory, &fixture, &handOver,
			"-- owner: " + owner + "\ninsert into graph_edges values ('x');", `cannot attribute write or alter view "graph_edges" to one owner: it is not a table`})
	}
	// The base holds graph's materialized view graph_edges and its index graph_edges_idx, and the
	// head records a table graph_edges of issues. The materialized view has the owner that the base's
	// view list gives it, and so has each index on it, whether the base holds the index or the file
	// creates it.
	viewIndexHistory := loadTestMigrations(t, map[string]string{"0001_listed.up.sql": `create table issues (key text); create materialized view graph_edges as select key from issues; create index graph_edges_idx on graph_edges (key);`})
	for _, row := range []ownedRow{
		{"comment on the index of a materialized view the head converts to another owner's table", `comment on index graph_edges_idx is 'x';`, "graph", "issues", `comment on index "graph_edges_idx"`, ` (on materialized view "graph_edges")`},
		{"create an index on a materialized view the head converts to another owner's table, and comment on it", `create index foo on graph_edges (key); comment on index foo is 'x';`, "graph", "issues", `create index "foo"`, ` (on materialized view "graph_edges")`},
		{"create an index on a materialized view the head converts to another owner's table, and drop it", `create index foo on graph_edges (key); drop index foo;`, "graph", "issues", `create index "foo"`, ` (on materialized view "graph_edges")`},
		{"alter the index of a materialized view the head converts to another owner's table", `alter index graph_edges_idx set (fillfactor = 80);`, "graph", "issues", `alter index "graph_edges_idx"`, ` (on materialized view "graph_edges")`},
		{"drop the index of a materialized view the head converts to another owner's table", `drop index graph_edges_idx;`, "graph", "issues", `drop index "graph_edges_idx"`, ` (on materialized view "graph_edges")`},
		{"reindex the index of a materialized view the head converts to another owner's table", `reindex index graph_edges_idx;`, "graph", "issues", `reindex index "graph_edges_idx"`, ` (on materialized view "graph_edges")`},
	} {
		listedRows = append(listedRows, owned(viewIndexHistory, &fixture, &handOver, row)...)
	}
	// The other way round: the base holds graph_edges as a table, which only the base records, under
	// issues, and the head's owner file lists a view of that name under graph. The table keeps the
	// base record's owner: graph changes it under no rule, and PostgreSQL renames no table as a view.
	tableHistory := loadTestMigrations(t, map[string]string{"0001_listed.up.sql": `create schema archive; create table issues (key text); create table graph_edges (name text);`})
	for _, row := range []struct{ name, owner, sql, refusal string }{
		{"rename a view that a base record names under graph", "graph", `alter view graph_edges rename to old_graph_edges;`, `owner "graph" cannot write or alter table "graph_edges", owned by "issues"`},
		{"rename a view that a base record names under issues", "issues", `alter view graph_edges rename to old_graph_edges;`, `PostgreSQL refused statement 1: "graph_edges" is not a view`},
		{"move a relation that a base record names under graph", "graph", `alter table graph_edges set schema archive;`, `owner "graph" cannot write or alter table "graph_edges", owned by "issues"`},
		{"move a relation that a base record names under issues", "issues", `alter table graph_edges set schema archive;`, ""},
		{"drop a view that a base record names as a table under graph", "graph", `drop view graph_edges;`, `owner "graph" cannot drop table "graph_edges", owned by "issues"`},
		{"drop a view that a base record names as a table under issues", "issues", `drop view graph_edges;`, `PostgreSQL refused statement 1: "graph_edges" is not a view`},
		{"drop a table that a base record names under graph", "graph", `drop table graph_edges;`, `owner "graph" cannot write or alter table "graph_edges", owned by "issues"`},
		{"drop a table that a base record names under issues", "issues", `drop table graph_edges;`, ""},
	} {
		listedRows = append(listedRows, fileRow{row.name, tableHistory, &handOver, &fixture, "-- owner: " + row.owner + "\n" + row.sql, row.refusal})
	}
	// The base moves graph's materialized view graph_rollup, table graph_t and view graph_edges out of
	// public, and each keeps the owner of its name. A create … if not exists or a create or replace of
	// one of them creates nothing new: it is a change of graph's relation.
	movedOut := fixture
	movedOut.Records = maps.Clone(fixture.Records)
	movedOut.Records["graph_t"] = tables.Record{Table: "graph_t", Owner: "graph"}
	movedOutHistory := loadTestMigrations(t, map[string]string{"0001_listed.up.sql": `create schema archive;
		create table issues (key text);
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
		listedRows = append(listedRows, owned(movedOutHistory, &movedOut, &movedOut, row)...)
	}
	t.Run("listed objects", func(t *testing.T) { checkRows(t, listedRows) })
}

// Every rule that judges a relation, or an object on one, reads the relation's owner through one
// read of the scratch database: its mark. Each statement kind runs on each shape of relation under
// each owner, and its verdict must agree with the mark that the database reads for that shape: under
// that owner, no refusal names another owner; under any other owner, the verdict is a refusal that
// names that owner, or the refusal that owner gets where it names no owner. A shape that no record
// names is refused alike under every owner, naming none. A rule that read an owner from the records
// by its name, not from the database, would give some shape another owner: a relation the head hands
// over to another kind, a relation outside public whose name a relation of public holds, or a child
// that the file creates outside public under a name a record of public gives another owner.
func TestEveryStatementReadsTheOwnerOfARelationThroughOneLookup(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_shapes.up.sql": `
		create schema archive;
		create schema scratch;
		create function scratch_trigger_function() returns trigger language plpgsql as $$ begin return new; end $$;
		create table issues (key text);
		create view graph_edges as select key as name from issues;
		create materialized view handed_matview as select key from issues;
		create table head_t (x int);
		create table base_t (x int);
		create table graph_pub (x int);
		create table graph_t (x int);
		create materialized view graph_rollup as select key from issues;
		create table listed_t (x int);
		create index handed_matview_idx on handed_matview (key);
		create index head_t_idx on head_t (x);
		create index base_t_idx on base_t (x);
		create index graph_pub_idx on graph_pub (x);
		create index graph_t_idx on graph_t (x);
		create index graph_rollup_idx on graph_rollup (key);
		create index listed_t_idx on listed_t (x);
		alter table graph_t set schema archive;
		alter materialized view graph_rollup set schema archive;
		create table handed_t (x int);
		create index handed_t_idx on handed_t (x);
		create sequence graph_seq;
		create table graph_src (id serial);
		create table shared_t (x int);
		create table archive.shared_t (x int);
		create index shared_t_idx on archive.shared_t (x);
		create sequence shared_seq;
		create sequence archive.shared_seq;
		create table graph_parent (x int);
		create table graph_parted (x int) partition by range (x);
	`})
	base, head := *records, *records
	base.Records, head.Records = maps.Clone(records.Records), maps.Clone(records.Records)
	base.ViewOwners, head.ViewOwners = maps.Clone(records.ViewOwners), maps.Clone(records.ViewOwners)
	base.SequenceOwners, head.SequenceOwners = maps.Clone(records.SequenceOwners), maps.Clone(records.SequenceOwners)
	for _, set := range []*tables.Set{&base, &head} {
		for table, owner := range map[string]string{"graph_pub": "graph", "graph_t": "graph", "graph_src": "graph", "shared_t": "graph",
			"graph_parent": "graph", "graph_parted": "graph", "listed_child": "deploys", "listed_part": "deploys"} {
			set.Records[table] = tables.Record{Table: table, Owner: owner}
		}
		set.ViewOwners["graph_rollup"] = "graph"
		set.ViewOwners["listed_t"] = "graph"
		set.SequenceOwners["graph_seq"] = "graph"
		set.SequenceOwners["shared_seq"] = "graph"
	}
	// The head hands graph's view graph_edges and materialized view handed_matview over to tables of
	// issues, and issues' table handed_t over to a view of graph; only the head records head_t, and
	// only the base records base_t.
	base.ViewOwners["handed_matview"] = "graph"
	delete(head.ViewOwners, "graph_edges")
	head.Records["graph_edges"] = tables.Record{Table: "graph_edges", Owner: "issues"}
	head.Records["handed_matview"] = tables.Record{Table: "handed_matview", Owner: "issues"}
	base.Records["handed_t"] = tables.Record{Table: "handed_t", Owner: "issues"}
	head.ViewOwners["handed_t"] = "graph"
	head.Records["head_t"] = tables.Record{Table: "head_t", Owner: "deploys"}
	base.Records["base_t"] = tables.Record{Table: "base_t", Owner: "issues"}
	shapes := []struct {
		name, relation, kind, index, prefix string
		created                             bool // The prefix creates the relation, under the file's owner.
		parent                              bool // The prefix creates a child of the relation, under the file's owner.
	}{
		{name: "a view handed over to a table", relation: "graph_edges", kind: "view"},
		{name: "a materialized view handed over to a table", relation: "handed_matview", kind: "materialized view", index: "handed_matview_idx"},
		{name: "a table handed over to a view", relation: "handed_t", kind: "table", index: "handed_t_idx"},
		{name: "a relation created in the file", relation: "scratch_t", kind: "table", prefix: "create table scratch_t (x int);", created: true},
		{name: "a relation that only a head declaration names", relation: "head_t", kind: "table", index: "head_t_idx"},
		{name: "a relation that only a base declaration names", relation: "base_t", kind: "table", index: "base_t_idx"},
		{name: "IF NOT EXISTS over an existing relation in public", relation: "graph_pub", kind: "table", index: "graph_pub_idx", prefix: "create table if not exists graph_pub (x int);"},
		{name: "IF NOT EXISTS over an existing relation outside public", relation: "archive.graph_t", kind: "table", index: "archive.graph_t_idx", prefix: "create table if not exists archive.graph_t (x int);"},
		{name: "a relation that the base moved out of public", relation: "archive.graph_rollup", kind: "materialized view", index: "archive.graph_rollup_idx"},
		// A table that only a view list names has no owner: the list names a view.
		{name: "a table that only a view list names", relation: "listed_t", kind: "table", index: "listed_t_idx"},
		// A relation outside public whose name a relation of public holds has no owner: the record
		// names the one of public.
		{name: "a table whose name a table of public holds", relation: "archive.shared_t", kind: "table", index: "archive.shared_t_idx"},
		{name: "a sequence no column owns", relation: "graph_seq", kind: "sequence"},
		{name: "a sequence a column owns", relation: "graph_src_id_seq", kind: "sequence"},
		{name: "a sequence whose name a sequence of public holds", relation: "archive.shared_seq", kind: "sequence"},
		// The file creates the child outside public, so it is the file's, though a record of deploys
		// names a table of public by the child's name.
		{name: "a table whose inheritance child the file creates outside public", relation: "graph_parent", kind: "table", parent: true,
			prefix: "create table archive.listed_child () inherits (graph_parent);"},
		{name: "a table whose partition the file creates outside public", relation: "graph_parted", kind: "table", parent: true,
			prefix: "create table archive.listed_part partition of graph_parted for values from (1) to (10);"},
	}
	// Each statement kind runs on the shapes of each family it names: a relation (a table, a view or a
	// materialized view), a materialized view alone, a sequence, or a parent (a table with a child),
	// where it reaches the child. A statement that names {index} runs where the shape has one.
	const relationShape, matviewShape, sequenceShape, parentShape = "relation", "materialized view", "sequence", "parent"
	statements := []struct {
		name, sql string
		on        []string
	}{
		{"insert", "insert into {rel} values (1);", []string{relationShape, parentShape, sequenceShape}},
		{"update", "update {rel} set x = 1;", []string{relationShape, parentShape}},
		{"delete", "delete from {rel};", []string{relationShape, parentShape}},
		{"truncate", "truncate {rel};", []string{relationShape, parentShape}},
		{"add a column", "alter table {rel} add column scratch_column int;", []string{relationShape, parentShape}},
		{"rename", "alter table {rel} rename to scratch_renamed;", []string{relationShape, sequenceShape}},
		{"set schema", "alter table {rel} set schema scratch;", []string{relationShape, sequenceShape}},
		{"comment", "comment on {kind} {rel} is 'x';", []string{relationShape, sequenceShape}},
		{"grant", "grant select on {rel} to public;", []string{relationShape, sequenceShape}},
		{"create an index and comment on it", "create index scratch_idx on {rel} (x); comment on index {schema}scratch_idx is 'x';", []string{relationShape, parentShape}},
		{"create an index and drop it", "create index scratch_idx on {rel} (x); drop index {schema}scratch_idx;", []string{relationShape}},
		{"comment on its shipped index", "comment on index {index} is 'x';", []string{relationShape}},
		{"create a trigger", "create trigger scratch_trigger after insert on {rel} for each row execute function scratch_trigger_function();", []string{relationShape}},
		{"create a policy", "create policy scratch_policy on {rel} using (true);", []string{relationShape}},
		{"create a rule", "create rule scratch_rule as on insert to {rel} do instead nothing;", []string{relationShape}},
		{"create statistics", "create statistics scratch_statistics on x, y from {rel};", []string{relationShape}},
		{"reindex", "reindex table {rel};", []string{relationShape}},
		{"cluster", "cluster {rel};", []string{relationShape}},
		{"drop", "drop {kind} {rel};", []string{relationShape, parentShape, sequenceShape}},
		{"refresh", "refresh materialized view {rel};", []string{matviewShape}},
		{"create if not exists", "{create if not exists};", []string{relationShape, sequenceShape}},
		{"alter a sequence", "alter sequence {rel} restart;", []string{sequenceShape}},
		{"setval", "select setval('{rel}', 1);", []string{sequenceShape}},
		{"nextval", "select nextval('{rel}');", []string{sequenceShape}},
		{"rename a sequence", "alter sequence {rel} rename to scratch_renamed_seq;", []string{sequenceShape}},
		{"move a sequence", "alter sequence {rel} set schema scratch;", []string{sequenceShape}},
		{"own a sequence by a column", "create table scratch_owner (x int); alter sequence {rel} owned by scratch_owner.x;", []string{sequenceShape}},
		{"free a sequence", "alter sequence {rel} owned by none;", []string{sequenceShape}},
	}
	owners := []string{"graph", "issues", "deploys"}
	// An ownership refusal names the owner of what the statement changes.
	ownerRefusal := regexp.MustCompile(`^owner "[^"]+" cannot .*?, owned by "([^"]+)"`)
	// The owner of each shape that the base's database marks, read through the rules' one read.
	marked := map[string]string{}
	func() {
		ctx := context.Background()
		template, err := scratch.template(ctx, history)
		if err != nil {
			t.Fatal(err)
		}
		run, err := scratch.newRun(ctx, template, owners)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := run.close(); err != nil {
				t.Error(err)
			}
		}()
		if err := run.markBase(ctx, &base, &head); err != nil {
			t.Fatal(err)
		}
		s, err := run.openSession(ctx, false, "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.finish(false) }()
		for _, shape := range shapes {
			name := relation{name: shape.relation}
			if schema, relname, ok := strings.Cut(shape.relation, "."); ok {
				name = relation{schema: schema, name: relname}
			}
			o, err := s.relation(name, 0)
			if err != nil {
				t.Fatal(err)
			}
			if o.owner != unowned {
				marked[shape.relation] = o.owner
			}
		}
	}()
	type verdictKey struct{ shape, statement, owner string }
	var keys []verdictKey
	var fixtures []fixture
	kinds := map[string][]string{}
	for _, shape := range shapes {
		schema := ""
		if s, _, ok := strings.Cut(shape.relation, "."); ok {
			schema = s + "."
		}
		createIfNotExists := "create table if not exists {rel} (x int)"
		switch shape.kind {
		case "materialized view":
			createIfNotExists = "create materialized view if not exists {rel} as select 1"
		case "sequence":
			createIfNotExists = "create sequence if not exists {rel}"
		}
		families := []string{relationShape}
		switch {
		case shape.kind == "sequence":
			families = []string{sequenceShape}
		case shape.parent:
			families = []string{parentShape}
		case shape.kind == "materialized view":
			families = append(families, matviewShape)
		}
		// {create if not exists} holds a {rel}, so it is filled first.
		fill := func(sql string) string {
			sql = strings.ReplaceAll(sql, "{create if not exists}", createIfNotExists)
			return strings.NewReplacer("{rel}", shape.relation, "{kind}", shape.kind, "{schema}", schema, "{index}", shape.index).Replace(sql)
		}
		for _, statement := range statements {
			if !slices.ContainsFunc(families, func(family string) bool { return slices.Contains(statement.on, family) }) ||
				strings.Contains(statement.sql, "{index}") && shape.index == "" {
				continue
			}
			kinds[shape.name] = append(kinds[shape.name], statement.name)
			for _, owner := range owners {
				keys = append(keys, verdictKey{shape.name, statement.name, owner})
				fixtures = append(fixtures, fixture{base: history, baseRecords: &base, headRecords: &head,
					files: map[string]string{testFile: "-- owner: " + owner + "\n" + shape.prefix + "\n" + fill(statement.sql)}})
			}
		}
	}
	verdicts := map[verdictKey]string{}
	for i, result := range checkEach(t, fixtures) {
		if len(result.refusals) == 1 {
			_, verdicts[keys[i]], _ = strings.Cut(result.refusals[0].Error(), ": ")
		} else if len(result.passed) != 1 {
			t.Fatalf("%v: passed = %v, refusals = %v, want one verdict", keys[i], result.passed, result.refusals)
		}
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			passes := 0
			for _, kind := range kinds[shape.name] {
				verdict := func(owner string) string { return verdicts[verdictKey{shape.name, kind, owner}] }
				for _, owner := range owners {
					got, want := verdict(owner), marked[shape.relation]
					if shape.created {
						want = owner
					}
					switch {
					case want == "":
						if first := verdict(owners[0]); got == "" || ownerRefusal.MatchString(got) || got != first {
							t.Errorf("%s under %s: got %q; the shape has no owner, so every owner must get one refusal that names none (%s gets %q)", kind, owner, got, owners[0], first)
						}
					case owner == want && got == "":
						passes++
					case owner == want:
						if match := ownerRefusal.FindStringSubmatch(got); match != nil {
							t.Errorf("%s under %s, the shape's owner: refused naming %q: %s", kind, owner, match[1], got)
						}
					default:
						if match := ownerRefusal.FindStringSubmatch(got); match != nil && match[1] == want {
							continue
						}
						if same := verdict(want); same != "" && !ownerRefusal.MatchString(same) && !strings.HasPrefix(same, "PostgreSQL refused") && got == same {
							continue
						}
						t.Errorf("%s under %s: got %q, want a refusal naming %q, the shape's owner, or the refusal %q that %s gets", kind, owner, got, want, verdict(want), want)
					}
				}
			}
			if marked[shape.relation] != "" && passes == 0 {
				t.Errorf("no statement passes under the shape's owner")
			}
			t.Logf("%d statement kinds under %d owners; %d verdicts pass under the shape's owner", len(kinds[shape.name]), len(owners), passes)
		})
	}
}

// judgeFiles fails t unless result passes each file of want whose words are "" and refuses each other
// file of want with a refusal that says its words, and gives no verdict on any other file.
func judgeFiles(t *testing.T, result addedMigrations, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for _, file := range append(append([]string(nil), result.passed...), result.admitted...) {
		got[filepath.Base(file)] = ""
	}
	for _, refusal := range result.refusals {
		file, message, _ := strings.Cut(refusal.Error(), ": ")
		got[filepath.Base(file)] = message
	}
	for name, words := range want {
		message, ok := got[name]
		if !ok || (message == "") != (words == "") || !strings.Contains(message, words) {
			t.Errorf("%s: got %q (reported: %t), want %q", name, message, ok, words)
		}
	}
	if len(got) != len(want) {
		t.Errorf("verdicts = %q, want verdicts on %d files", got, len(want))
	}
}

// filesRow is a fixture of added files, by name, with what judgeFiles wants of each.
type filesRow struct {
	name  string
	files map[string]string
	want  map[string]string
}

// checkFiles runs each row on base, baseRecords and headRecords (checkEach), and judges each in a
// subtest of its name.
func checkFiles(t *testing.T, base []pgmigrate.Migration, baseRecords, headRecords *tables.Set, rows []filesRow) {
	t.Helper()
	fixtures := make([]fixture, len(rows))
	for i, row := range rows {
		fixtures[i] = fixture{base: base, baseRecords: baseRecords, headRecords: headRecords, files: row.files}
	}
	results := checkEach(t, fixtures)
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) { judgeFiles(t, results[i], row.want) })
	}
}

// A body a file stores calls a function its own file defines after it, or an earlier added file
// defined: the end of the file reads the function's body in the scratch database. A function that a
// later added file defines has a body the check cannot read when the file runs, so a stored call of
// it is refused. A body the file drops with its function runs nothing after the file, so a call it
// makes of a function the file dropped too passes; while the body stays, as the body of its own
// function or of another that holds the same text, the call is refused.
func TestStoredBodyCallsUseRoutineDefinitionsInMigrationOrder(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	records.FunctionOwners["fixture_caller"] = "issues"
	records.FunctionOwners["fixture_callee"] = "issues"
	records.FunctionOwners["fixture_twin"] = "issues"
	history := loadTestMigrations(t, map[string]string{"0001_fixtures.up.sql": `
		create table issues (id int);
		create sequence merge_window_queue_requests;
		create sequence fixture_seq owned by issues.id;
	`})
	const callerBody = `
			begin return fixture_callee(); end `
	const caller = `-- owner: issues
		create function fixture_caller() returns bigint language plpgsql as $$` + callerBody + `$$;`
	const twin = `
		create function fixture_twin() returns bigint language plpgsql as $$` + callerBody + `$$;`
	const dropped = "unresolved SQL function fixture_callee"
	const callee = `-- owner: issues
		create function fixture_callee() returns bigint language sql as $$
			select nextval('fixture_seq') $$;`
	const second = "20000000000002_second.up.sql"
	const undefined = "cannot read the effects of function fixture_callee: an added migration of this pull request defines it"
	const foreign = `owner "issues" cannot nextval on sequence "merge_window_queue_requests", owned by "deploys"`
	checkFiles(t, history, records, records, []filesRow{
		{"recursive call", map[string]string{testFile: `-- owner: issues
			create function fixture_caller(n int) returns bigint language plpgsql as $$
				begin
					if n = 0 then return nextval('fixture_seq'); end if;
					return fixture_caller(n-1);
				end $$;`}, map[string]string{testFile: ""}},
		{"call to a definition later in the same file", map[string]string{testFile: caller + "\n" + callee}, map[string]string{testFile: ""}},
		{"call to a definition later in the same file that advances a foreign sequence", map[string]string{testFile: caller + `
			create function fixture_callee() returns bigint language sql as $$
				select nextval('merge_window_queue_requests') $$;`}, map[string]string{testFile: foreign}},
		{"call to a definition in an earlier added file", map[string]string{testFile: callee, second: caller}, map[string]string{testFile: "", second: ""}},
		{"call before the added file with the definition", map[string]string{testFile: caller, second: callee}, map[string]string{testFile: undefined, second: ""}},
		{"call of a definition the file drops with the calling body", map[string]string{testFile: caller + "\n" + callee + `
			drop function fixture_caller(); drop function fixture_callee();`}, map[string]string{testFile: ""}},
		{"call of a definition the file drops while the calling body stays", map[string]string{testFile: caller + "\n" + callee + `
			drop function fixture_callee();`}, map[string]string{testFile: dropped}},
		{"call of a dropped definition in a body another function holds too", map[string]string{testFile: caller + twin + "\n" + callee + `
			drop function fixture_caller(); drop function fixture_callee();`}, map[string]string{testFile: dropped}},
	})
	t.Run("call to an earlier added function that advances a foreign sequence", func(t *testing.T) {
		set := *records
		set.FunctionOwners = maps.Clone(records.FunctionOwners)
		set.FunctionOwners["fixture_callee"] = "deploys"
		judgeFiles(t, fixture{base: history, baseRecords: &set, headRecords: &set, files: map[string]string{testFile: `-- owner: deploys
			create function fixture_callee() returns bigint language sql as $$
				select nextval('merge_window_queue_requests') $$;`, second: caller}}.check(t),
			map[string]string{testFile: "", second: foreign + `; put it in a migration of its own whose ` + "`-- owner:`" + ` line names deploys (sequence has no OWNED BY column) (through function fixture_callee)`})
	})
	t.Run("call to a definition in an earlier admitted file", func(t *testing.T) {
		result := fixture{base: history, baseRecords: records, headRecords: records, admitted: map[string]bool{testFile: true},
			files: map[string]string{testFile: callee, second: caller}}.check(t)
		if len(result.admitted) != 1 {
			t.Errorf("admitted = %v, want %s", result.admitted, testFile)
		}
		judgeFiles(t, result, map[string]string{testFile: "", second: ""})
	})
}

// A call reads the body that the function has in the scratch database when the call runs: the
// shipped one, or the one an earlier added file or the calling file gave it before the call.
func TestACallReadsTheBodyThatRunsWhenItRuns(t *testing.T) {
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
	const foreign = `owner "issues" cannot nextval on sequence "merge_window_queue_requests", owned by "deploys"`
	through := func(function string) string {
		return foreign + "; put it in a migration of its own whose `-- owner:` line names deploys (sequence has no OWNED BY column) (through function " + function + ")"
	}
	checkFiles(t, history, records, records, []filesRow{
		{"a later file calls a shipped function that an earlier file replaces",
			map[string]string{testFile: "-- owner: deploys\n" + loud, second: "-- owner: issues\nselect fixture_quiet();"},
			map[string]string{testFile: "", second: through("fixture_quiet")}},
		{"the replacing file calls the function after the replace and a later file calls it too",
			map[string]string{testFile: "-- owner: deploys\n" + loud + "select fixture_quiet();", second: "-- owner: issues\nselect fixture_quiet();"},
			map[string]string{testFile: "", second: through("fixture_quiet")}},
		{"an earlier file calls a shipped function that a later file replaces",
			map[string]string{testFile: "-- owner: issues\nselect fixture_quiet();", second: "-- owner: deploys\n" + loud},
			map[string]string{testFile: "", second: ""}},
		{"a later file calls a shipped function whose shipped body calls one that an earlier file replaces",
			map[string]string{testFile: "-- owner: deploys\n" + loud, second: "-- owner: issues\nselect fixture_wrapper();"},
			map[string]string{testFile: "", second: through("fixture_wrapper")}},
		{"a later file calls a shipped function that an earlier file replaces in a DO block",
			map[string]string{testFile: "-- owner: deploys\ndo $do$ begin " + loud + " end $do$;", second: "-- owner: issues\nselect fixture_quiet();"},
			map[string]string{testFile: "", second: through("fixture_quiet")}},
		{"a later file defines one overload of a new name that an earlier file defines another overload of, and calls the name",
			map[string]string{
				testFile: "-- owner: deploys\ncreate function scratch_fn() returns bigint language sql as $$ select nextval('merge_window_queue_requests') $$;",
				second:   "-- owner: issues\ncreate function scratch_fn(int) returns bigint language sql as $$ select 1::bigint $$;\nselect scratch_fn();"},
			map[string]string{testFile: "", second: through("scratch_fn")}},
		{"a call reads the shipped body of a function that no added file defines",
			map[string]string{testFile: "-- owner: issues\nselect fixture_loud();"}, map[string]string{testFile: through("fixture_loud")}},
		{"a call after its own file replaces the function reads the new body",
			map[string]string{testFile: "-- owner: issues\n" + quiet + "select fixture_loud();"}, map[string]string{testFile: ""}},
		{"a call before its own file replaces the function",
			map[string]string{testFile: "-- owner: issues\nselect fixture_loud();\n" + quiet}, map[string]string{testFile: through("fixture_loud")}},
	})
}

// File A of a pull request creates a free sequence that the head's owner file lists, and file B
// changes it: the sequence keeps the mark of the owner file's owner.
func TestALaterAddedFileChangesAFreeSequenceAnEarlierOneCreates(t *testing.T) {
	t.Parallel()
	base := loadTestRecords(t)
	head := *base
	head.SequenceOwners = maps.Clone(base.SequenceOwners)
	head.SequenceOwners["new_free_seq"] = "deploys"
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": ownershipFixtureSQL})
	const second = "20000000000002_second.up.sql"
	var rows []filesRow
	for _, row := range []struct{ name, owner, sql, refusal string }{
		{"setval under the listed owner", "deploys", `select setval('new_free_seq', 1);`, ""},
		{"restart under the listed owner", "deploys", `alter sequence new_free_seq restart;`, ""},
		{"setval under another owner", "issues", `select setval('new_free_seq', 1);`,
			`owner "issues" cannot setval on sequence "new_free_seq", owned by "deploys"`},
		{"restart under another owner", "issues", `alter sequence new_free_seq restart;`,
			`owner "issues" cannot alter sequence "new_free_seq", owned by "deploys"`},
	} {
		rows = append(rows, filesRow{row.name,
			map[string]string{testFile: "-- owner: deploys\ncreate sequence new_free_seq;", second: "-- owner: " + row.owner + "\n" + row.sql},
			map[string]string{testFile: "", second: row.refusal}})
	}
	checkFiles(t, history, base, &head, rows)
}

// File A of a pull request, under graph, drops, renames or moves graph's view graph_edges, and file B
// creates a table graph_edges, which the head records under issues while graph's head owner file no
// longer lists the view. File A changes graph's view, and file B's create judges the new table,
// whose owner the head's record names. PostgreSQL creates no table where the view still holds the
// name.
func TestALaterAddedFileCreatesATableOfAViewNameAnEarlierOneFrees(t *testing.T) {
	t.Parallel()
	base := loadTestRecords(t)
	head := *base
	head.ViewOwners = maps.Clone(base.ViewOwners)
	delete(head.ViewOwners, "graph_edges")
	head.Records = maps.Clone(base.Records)
	head.Records["graph_edges"] = tables.Record{Table: "graph_edges", Owner: "issues"}
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create schema archive; create table issues (key text); create view graph_edges as select key as name from issues;`})
	const second = "20000000000002_second.up.sql"
	var rows []filesRow
	for _, row := range []struct{ name, first, owner, refusal string }{
		{"after a drop of the view", `drop view graph_edges;`, "issues", ""},
		{"after a rename of the view", `alter view graph_edges rename to old_graph_edges;`, "issues", ""},
		{"after a move of the view", `alter view graph_edges set schema archive;`, "issues", ""},
		{"under the view's owner", `drop view graph_edges;`, "graph", `owner "graph" cannot create table "graph_edges", owned by "issues"`},
		{"with no earlier file", "", "issues", `cannot create table "graph_edges": view "graph_edges" holds the name`},
	} {
		files := map[string]string{second: "-- owner: " + row.owner + "\ncreate table graph_edges (id int); insert into graph_edges values (1);"}
		want := map[string]string{second: row.refusal}
		if row.first != "" {
			files[testFile], want[testFile] = "-- owner: graph\n"+row.first, ""
		}
		rows = append(rows, filesRow{row.name, files, want})
	}
	checkFiles(t, history, base, &head, rows)
}

// A later added file sees what an earlier one made, with its mark: a view an earlier file drops, a
// view it creates under its owner.
func TestALaterAddedFileSeesWhatAnEarlierOneMade(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (key text); create view graph_edges as select key as name from issues;`})
	const second = "20000000000002_second.up.sql"
	checkFiles(t, history, records, records, []filesRow{
		{"another owner re-creates a view that an earlier file drops",
			map[string]string{testFile: "-- owner: graph\ndrop view graph_edges;", second: "-- owner: issues\ncreate view graph_edges as select key as name from issues;"},
			map[string]string{testFile: "", second: `owner "issues" cannot create view "graph_edges", owned by "graph"`}},
		{"the view's owner re-creates a view that an earlier file drops",
			map[string]string{testFile: "-- owner: graph\ndrop view graph_edges;", second: "-- owner: graph\ncreate view graph_edges as select key as name from issues;"},
			map[string]string{testFile: "", second: ""}},
		{"a later file drops a view that an earlier file creates and no owner file lists",
			map[string]string{testFile: "-- owner: issues\ncreate view scratch_edges as select key from issues;", second: "-- owner: issues\ndrop view scratch_edges;"},
			map[string]string{testFile: "", second: ""}},
		{"another owner drops a view that an earlier file creates",
			map[string]string{testFile: "-- owner: issues\ncreate view scratch_edges as select key from issues;", second: "-- owner: graph\ndrop view scratch_edges;"},
			map[string]string{testFile: "", second: `owner "graph" cannot drop view "scratch_edges", owned by "issues"`}},
	})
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
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": ownershipFixtureSQL + `
		create function issues_search() returns trigger language plpgsql as $$ begin return new; end $$;
		create function events_session_title() returns trigger language plpgsql as $$ begin return new; end $$;
		create function issues_open_notify() returns trigger language plpgsql as $$ begin return new; end $$;`})
	var rows []fileRow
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
		rows = append(rows, fileRow{row.name, history, base, &head, "-- owner: issues\n" + row.sql, row.refusal})
	}
	checkRows(t, rows)
}

func TestAContractRuleNeedsAContractLine(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": ownershipFixtureSQL})
	var rows []fileRow
	for _, row := range []struct{ rule, sql string }{
		{"ban-drop-column", "alter table issues drop column scratch_note;"},
		{"ban-drop-table", "drop table issues;"},
		{"renaming-column", "alter table issues rename column title to title_v1;"},
		{"renaming-table", "alter table issues rename to scratch_issues;"},
		{"changing-column-type", "alter table issues alter column title type varchar(100);"},
	} {
		ignore := "-- squawk-ignore " + row.rule + "\n"
		rows = append(rows,
			fileRow{row.rule + " without a contract line", history, records, records, "-- owner: issues\n" + ignore + row.sql, "immediately before the -- squawk-ignore for " + row.rule},
			fileRow{row.rule + " with a contract line", history, records, records, "-- owner: issues\n-- contract: legion-envoy-v30.11.0\n" + ignore + row.sql, ""})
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
		rows = append(rows, fileRow{row.name, history, records, records, "-- owner: issues\n" + row.sql, row.refusal})
	}
	checkRows(t, rows)
}

func TestContractTagsPrintsEachDistinctTagOnce(t *testing.T) {
	t.Parallel()
	// Each file's drop runs on the database the one before it left: the column goes once.
	part := func(tag string) string {
		return "-- contract: " + tag + "\n-- squawk-ignore ban-drop-column\nalter table issues drop column if exists scratch_note;\n"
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
	result := checkAddedMigrations(t.Context(), testDir, base, migrationsAddedTo(base, head), records, records, treeBaselines, nil)
	if result.err != nil || len(result.refusals) != 0 {
		t.Fatalf("added migrations were refused: %v, %v", result.err, result.refusals)
	}
	var stdout strings.Builder
	if err := result.printTags(&stdout); err != nil {
		t.Fatal(err)
	}
	if want := "legion-envoy-v30.11.0\nlegion-envoy-v35.69.0\n"; stdout.String() != want {
		t.Fatalf("printed tags = %q, want %q", stdout.String(), want)
	}
}

func TestAContractTagBelowTheFloorIsRefused(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": ownershipFixtureSQL})
	var rows []fileRow
	for _, row := range []struct{ tag, refusal string }{
		{"legion-envoy-v30.10.99", "below legion-envoy-v30.11.0"},
		{"legion-envoy-v29.100.0", "below legion-envoy-v30.11.0"},
		{"legion-envoy-v30.11.0-rc.1", "must name a legion-envoy-v<major>.<minor>.<patch> release tag"},
		{"legion-envoy-v31.0.0", ""},
	} {
		rows = append(rows, fileRow{row.tag, history, records, records,
			"-- owner: issues\n-- contract: " + row.tag + "\n-- squawk-ignore ban-drop-column\nalter table issues drop column scratch_note;", row.refusal})
	}
	checkRows(t, rows)
}
