package main

//ci:reads .dispatch/architecture/** The migration policy tests load the architecture notes through tables.Load.

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const testDir = "packages/envoy/internal/dispatch/store/migrations"
const testFile = "20000000000001_plant.up.sql"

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
	checkTestMigrationWithBase(t, records.Records, records, sql, wantRefusal)
}

func checkTestMigrationWithBase(t *testing.T, base map[string]tables.Record, head *tables.Set, sql, wantRefusal string) {
	t.Helper()
	migrations := loadTestMigrations(t, map[string]string{testFile: sql})
	result := checkAddedMigrations(testDir, migrations, base, head, nil)
	if wantRefusal == "" {
		if len(result.refusals) != 0 || len(result.paths) != 1 || result.paths[0] != testDir+"/"+testFile {
			t.Fatalf("added migration = %+v, want %s accepted", result, testFile)
		}
	} else if len(result.paths) != 0 || len(result.refusals) != 1 ||
		!strings.Contains(result.refusals[0].Error(), testFile+":") || !strings.Contains(result.refusals[0].Error(), wantRefusal) {
		t.Fatalf("added migration = %+v, want a refusal naming %s and saying %q", result, testFile, wantRefusal)
	}
}

func TestAnAddedMigrationNamesAKnownOwner(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	for _, row := range []struct{ name, sql, refusal string }{
		{"no owner", "alter table issues add column scratch_note text;", "line 1 must be -- owner:"},
		{"unknown owner", "-- owner: not-a-dispatch-owner\nselect 1;", `unknown owner "not-a-dispatch-owner"`},
		{"line 2 after the marker", "-- pgmigrate:non-transactional\r\n-- owner: issues\r\ncreate index concurrently if not exists issues_scratch_idx on issues (title);", ""},
		{"line 1", "-- owner: issues\nalter table public.issues add column scratch_note text;", ""},
		{"line 2 with no marker", "-- summary\n-- owner: issues\nselect 1;", "line 1 must be -- owner:"},
	} {
		t.Run(row.name, func(t *testing.T) { checkTestMigration(t, records, row.sql, row.refusal) })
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
	result := checkAddedMigrations(testDir, migrations, records.Records, records, map[string]bool{testDir + "/" + testFile: true})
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

func TestAnAddedMigrationWritesOnlyItsOwnersTables(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	for _, row := range []struct{ name, sql, refusal string }{
		{"foreign write", `update public.events set payload = null;`, `table "events", owned by "platform"`},
		{"foreign alter", `alter table events add column scratch_note text;`, `table "events", owned by "platform"`},
		{"foreign drop", `drop table if exists public.events;`, `table "events", owned by "platform"`},
		{"foreign writable CTE", `with deleted as (delete from events returning *) select * from deleted;`, `table "events", owned by "platform"`},
		{"own write and foreign read", `update issues set title = 'x' where exists (select from events);`, ""},
		{"created table", `create table scratch (id int); insert into public.scratch values (1);`, ""},
		{"IF NOT EXISTS keeps the owner", `create table if not exists events (id int);`, `table "events", owned by "platform"`},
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
		{"DO with dynamic EXECUTE", `do $$ declare q text := current_setting('app.sql'); begin execute q; end $$;`, "dynamic EXECUTE"},
		{"DO with static foreign write", `do $$ begin delete from events; end $$;`, `table "events", owned by "platform"`},
		{"DO with static own write", `do $$ begin update issues set title = 'x'; end $$;`, ""},
		{"function with static foreign write", `create function scratch() returns void language sql as $$ delete from events; $$;`, `table "events", owned by "platform"`},
		{"replacement trigger function", `create or replace function issues_search() returns trigger language plpgsql as $$ begin new.search := to_tsvector(new.title); return new; end $$;`, ""},
	} {
		t.Run(row.name, func(t *testing.T) { checkTestMigration(t, records, "-- owner: issues\n"+row.sql, row.refusal) })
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
	for _, row := range []struct{ name, sql, refusal string }{
		{"drop own", "drop table public.issues;", ""},
		{"drop foreign", "drop table public.events;", `owner "issues" cannot write or alter table "events", owned by "platform"`},
		{"rename own", "alter table issues rename to renamed_issues;", ""},
		{"rename foreign source", "alter table events rename to renamed_issues;", `owner "issues" cannot write or alter table "events", owned by "platform"`},
		{"rename foreign destination", "alter table issues rename to renamed_events;", `owner "issues" cannot write or alter table "renamed_events", owned by "platform"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkTestMigrationWithBase(t, base.Records, &head, "-- owner: issues\n"+row.sql, row.refusal)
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
	base := loadTestMigrations(t, map[string]string{"0001_old.up.sql": "select 1;"})
	head := loadTestMigrations(t, map[string]string{
		"0001_renamed.up.sql": "select 2;", // Same version: the replaces check judges it, not the added-file policy.
		first:                 "-- owner: issues\n" + part("legion-envoy-v35.69.0") + part("legion-envoy-v30.11.0"),
		second:                "-- owner: issues\n" + part("legion-envoy-v35.69.0"),
	})
	records := loadTestRecords(t)
	result := checkAddedMigrations(testDir, migrationsAddedTo(base, head), records.Records, records, nil)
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
