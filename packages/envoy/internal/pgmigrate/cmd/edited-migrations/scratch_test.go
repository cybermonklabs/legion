package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	pgquery "github.com/wasilibs/go-pgquery"
)

// TestMain points the owner check at the server DISPATCH_TEST_DATABASE_URL names, as storetest's
// tests are, reads this tree's functions baseline (treeBaselines), and closes the server's
// connections once the tests end.
func TestMain(m *testing.M) {
	if url := os.Getenv(storetest.DatabaseURLEnv); url != "" {
		scratch.configure(url)
	}
	baseline, err := readTreeFunctionBaseline()
	if err != nil {
		fmt.Fprintf(os.Stderr, "read the functions baseline: %v\n", err)
		os.Exit(2)
	}
	treeBaselines = functionBaselines{base: baseline, head: baseline}
	os.Exit(storetest.Run(func() int {
		defer scratch.close()
		return m.Run()
	}))
}

// requireScratch skips t where no Postgres server is given.
func requireScratch(t testing.TB) {
	t.Helper()
	if scratch.url == "" {
		t.Skip(storetest.DatabaseURLEnv + " must name a Postgres server whose role is a superuser: the owner check runs added migrations there")
	}
}

// adminQuery answers one integer that query reads on the scratch server's postgres database.
func adminQuery(t *testing.T, query string, args ...any) int {
	t.Helper()
	admin, err := scratch.databaseURL("postgres")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var n int
	if err := conn.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A run that adds a judged Dispatch migration needs a Postgres server, and says so where it has
// none; a run whose added migrations are all admitted needs none. The test swaps the package's
// server, so it runs alone.
func TestTheCheckNeedsAServerOnlyForAJudgedFile(t *testing.T) {
	records := loadTestRecords(t)
	saved := scratch
	scratch = &scratchServer{}
	defer func() { scratch = saved }()
	judged := checkAddedMigrations(t.Context(), testDir, nil, loadTestMigrations(t, map[string]string{testFile: "-- owner: issues\nselect 1;"}), records, records, treeBaselines, nil)
	if judged.err == nil || !strings.Contains(judged.err.Error(), "pass --postgres <url>") {
		t.Errorf("err = %v, want one naming --postgres", judged.err)
	}
	admitted := checkAddedMigrations(t.Context(), testDir, nil, loadTestMigrations(t, map[string]string{testFile: "create table scratch (id int);"}), records, records, treeBaselines,
		map[string]bool{testDir + "/" + testFile: true})
	if admitted.err != nil || len(admitted.admitted) != 1 || len(admitted.refusals) != 0 {
		t.Errorf("admitted = %v, refusals = %v, err = %v, want the file admitted with no server", admitted.admitted, admitted.refusals, admitted.err)
	}
}

// A run's database copy and roles end with the run: after a pass, a refusal by a rule, a refusal by
// PostgreSQL and a refused admitted file. The test counts the server's runs, so it runs alone.
func TestARunLeavesNoDatabaseOrRole(t *testing.T) {
	records := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": ownershipFixtureSQL})
	const databases = `select count(*)::int from pg_catalog.pg_database where starts_with(datname, 'em_run_')`
	const roles = `select count(*)::int from pg_catalog.pg_roles where rolname ~ '^em_[0-9a-f]{8}_'`
	before := [2]int{adminQuery(t, databases), adminQuery(t, roles)}
	const second = "20000000000002_second.up.sql"
	for _, files := range []map[string]string{
		{testFile: "-- owner: issues\nalter table issues add column scratch int;"},
		{testFile: "-- owner: issues\nalter table events add column scratch int;"},
		{testFile: "-- owner: issues\nalter table issues add column id int;"},
		{testFile: "alter table no_such_table add column id int;", second: "-- owner: issues\nselect 1;"},
	} {
		fixture{base: history, baseRecords: records, headRecords: records, files: files, admitted: map[string]bool{testFile: !strings.HasPrefix(files[testFile], "--")}}.check(t)
	}
	if after := [2]int{adminQuery(t, databases), adminQuery(t, roles)}; after != before {
		t.Errorf("run databases and roles = %v after the runs, %v before", after, before)
	}
}

// A template is named by the digest of its set and built once: a set that extends it is built from
// it, and the first set's template stays.
func TestATemplateIsBuiltOnceForItsSet(t *testing.T) {
	requireScratch(t)
	ctx := context.Background()
	first := loadTestMigrations(t, map[string]string{"0001_a.up.sql": "create table template_a (id int);"})
	both := loadTestMigrations(t, map[string]string{"0001_a.up.sql": "create table template_a (id int);", "0002_b.up.sql": "create table template_b (id int);"})
	name, err := scratch.template(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	again, err := scratch.template(ctx, first)
	if err != nil || again != name {
		t.Fatalf("template again = %q, %v; want %q", again, err, name)
	}
	extended, err := scratch.template(ctx, both)
	if err != nil {
		t.Fatal(err)
	}
	if extended == name || adminQuery(t, "select count(*)::int from pg_catalog.pg_database where datname = any ($1)", []string{name, extended}) != 2 {
		t.Fatalf("templates %s and %s are not both on the server", name, extended)
	}
	run, err := scratch.newRun(ctx, extended, []string{"issues"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := run.close(); err != nil {
			t.Error(err)
		}
	}()
	conn, err := pgx.Connect(ctx, run.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var tables, versions int
	if err := conn.QueryRow(ctx, `select (select count(*)::int from pg_catalog.pg_class where relname in ('template_a', 'template_b')),
		(select count(*)::int from schema_migrations)`).Scan(&tables, &versions); err != nil {
		t.Fatal(err)
	}
	if tables != 2 || versions != 2 {
		t.Errorf("the extended template holds %d of its 2 tables and records %d of its 2 versions", tables, versions)
	}
}

// The backstop reads the definition catalogs before and after a statement and refuses each change
// to another owner's object that no rule attributed to the file's owner: here statements that no
// rule judged, run straight on a file's session.
func TestTheBackstopRefusesAChangeNoRuleAttributes(t *testing.T) {
	records := loadTestRecords(t)
	ctx := context.Background()
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": ownershipFixtureSQL +
		" create function issues_search() returns trigger language plpgsql as $$ begin return new; end $$;"})
	template, err := scratch.template(ctx, history)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, sql string
		attribute bool
		refusal   string
	}{
		{"own column", "alter table issues add column scratch int", false, ""},
		{"another owner's column", "alter table events add column scratch int", false, `column scratch of table events (pg_attribute `},
		{"a comment on another owner's table", "comment on table events is 'x'", false, `table events (pg_description `},
		{"a trigger on another owner's table", "create trigger scratch after insert on events execute function issues_search()", false, `trigger scratch on table events (pg_trigger `},
		{"a trigger a rule attributes", "create trigger scratch after insert on events execute function issues_search()", true, ""},
		{"a schema", "create schema scratch", false, `schema scratch (pg_namespace `},
	} {
		t.Run(row.name, func(t *testing.T) {
			run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := run.close(); err != nil {
					t.Error(err)
				}
			}()
			if err := run.markBase(ctx, records, records); err != nil {
				t.Fatal(err)
			}
			s, err := run.openSession(ctx, false, "")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.finish(false) }()
			before, err := s.snapshot()
			if err != nil {
				t.Fatal(err)
			}
			for _, catalog := range []string{"pg_namespace", "pg_class", "pg_attribute", "pg_constraint", "pg_proc", "pg_type"} {
				if !hasRowOf(before, catalog) {
					t.Errorf("the snapshot reads no row of %s", catalog)
				}
			}
			if err := s.exec(row.sql); err != nil {
				t.Fatal(err)
			}
			after, err := s.snapshot()
			if err != nil {
				t.Fatal(err)
			}
			attributed := map[string]bool{}
			if row.attribute {
				events, err := s.relation(relation{name: "events"}, 0)
				if err != nil {
					t.Fatal(err)
				}
				attributed[triggerKey(events.oid, "scratch")] = true
			}
			err = s.backstop(1, changes(before, after), "issues", attributed)
			switch {
			case row.refusal == "" && err != nil:
				t.Fatalf("backstop: %v", err)
			case row.refusal != "" && (err == nil || !strings.Contains(err.Error(), row.refusal)):
				t.Fatalf("backstop = %v, want a refusal naming %q", err, row.refusal)
			}
		})
	}
}

func hasRowOf(snap snapshot, catalog string) bool {
	for key := range snap {
		if strings.HasPrefix(key, catalog+" ") {
			return true
		}
	}
	return false
}

// After the last file, the head's records and owner files match the database in both directions,
// and each object's mark is its record's owner. An admitted file's tables need no record.
func TestTheHeadRecordsMatchTheDatabaseAfterTheLastFile(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	base := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": "create table issues (id int);"})
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues"})
	withScratch := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "scratch": "issues"})
	withGhost := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "ghost": "issues"})
	withView := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues"})
	withView.ViewOwners["scratch_view"] = "issues"
	for _, row := range []struct {
		name     string
		head     *tables.Set
		files    map[string]string
		admitted map[string]bool
		records  []string
	}{
		{"the records match", records, map[string]string{testFile: "-- owner: issues\nselect 1;"}, nil, nil},
		{"a new table and its record", withScratch, map[string]string{testFile: "-- owner: issues\ncreate table scratch (id int);"}, nil, nil},
		{"a new table and no record", records, map[string]string{testFile: "-- owner: issues\ncreate table scratch (id int);"}, nil,
			[]string{"tables without records: scratch"}},
		{"a record and no table", withGhost, map[string]string{testFile: "-- owner: issues\nselect 1;"}, nil,
			[]string{"records without tables: ghost"}},
		{"a new view and its owner file", withView, map[string]string{testFile: "-- owner: issues\ncreate view scratch_view as select id from issues;"}, nil, nil},
		{"a new view and no owner file", records, map[string]string{testFile: "-- owner: issues\ncreate view scratch_view as select id from issues;"}, nil,
			[]string{"views without owner files: scratch_view"}},
		{"an admitted file's table", records, map[string]string{testFile: "create table scratch (id int);"}, map[string]bool{testFile: true}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			result := fixture{base: base, baseRecords: records, headRecords: row.head, files: row.files, admitted: row.admitted}.check(t)
			if len(result.refusals) != 0 {
				t.Fatalf("refusals = %v", result.refusals)
			}
			var got []string
			for _, err := range result.records {
				got = append(got, err.Error())
			}
			if strings.Join(got, "\n") != strings.Join(row.records, "\n") {
				t.Fatalf("records = %q, want %q", got, row.records)
			}
		})
	}
	t.Run("a mark that is not its record's owner", func(t *testing.T) {
		ctx := context.Background()
		template, err := scratch.template(ctx, base)
		if err != nil {
			t.Fatal(err)
		}
		run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(all.Owners)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := run.close(); err != nil {
				t.Error(err)
			}
		}()
		if err := run.markBase(ctx, records, records); err != nil {
			t.Fatal(err)
		}
		moved := recordSet(all, map[string]string{versionTable: "platform", "issues": "deploys"})
		got, err := run.checkRecords(ctx, moved, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := `table "issues" is marked "issues", and its entry names "deploys"`; len(got) != 1 || got[0].Error() != want {
			t.Fatalf("records = %v, want %q", got, want)
		}
	})
	t.Run("extension overloads", func(t *testing.T) {
		vectorBase := loadTestMigrations(t, map[string]string{"0001_vector.up.sql": `
			create extension if not exists vector;
			create table issues (id int);`})
		withCosineIssues := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues"})
		withCosineIssues.FunctionOwners["cosine_distance"] = "issues"
		withCosineDeploys := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues"})
		withCosineDeploys.FunctionOwners["cosine_distance"] = "deploys"

		t.Run("issues overload alongside vector passes", func(t *testing.T) {
			result := fixture{
				base:        vectorBase,
				baseRecords: records,
				headRecords: withCosineIssues,
				files: map[string]string{
					testFile: "-- owner: issues\ncreate function cosine_distance(int, int) returns int language sql as $$ select $1 + $2 $$;",
				},
			}.check(t)
			if len(result.refusals) != 0 || len(result.records) != 0 {
				t.Fatalf("refusals = %v, records = %v, want none", result.refusals, result.records)
			}
		})

		t.Run("foreign or incorrectly marked user overload still fails", func(t *testing.T) {
			ctx := context.Background()
			overloadBase := loadTestMigrations(t, map[string]string{"0001_vector_overload.up.sql": `
				create extension if not exists vector;
				create table issues (id int);
				create function cosine_distance(int, int) returns int language sql as $$ select $1 + $2 $$;`})
			template, err := scratch.template(ctx, overloadBase)
			if err != nil {
				t.Fatal(err)
			}
			run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(all.Owners)))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := run.close(); err != nil {
					t.Error(err)
				}
			}()
			if err := run.markBase(ctx, withCosineIssues, withCosineIssues); err != nil {
				t.Fatal(err)
			}
			got, err := run.checkRecords(ctx, withCosineDeploys, nil)
			if err != nil {
				t.Fatal(err)
			}
			if want := `function "cosine_distance" is marked "issues", and its entry names "deploys"`; len(got) != 1 || got[0].Error() != want {
				t.Fatalf("misowned user overload: records = %v, want %q", got, want)
			}
			// Add a second user overload owned by graph alongside issues' overload and vector's.
			conn, err := pgx.Connect(ctx, run.url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			if _, err := conn.Exec(ctx, `create function public.cosine_distance(text, text) returns text language sql as $$ select $1 || $2 $$;
				alter function public.cosine_distance(text, text) owner to `+pgx.Identifier{run.roles["graph"]}.Sanitize()); err != nil {
				t.Fatal(err)
			}
			got, err = run.checkRecords(ctx, withCosineIssues, nil)
			if err != nil {
				t.Fatal(err)
			}
			if want := `function "cosine_distance" is marked "graph", and its entry names "issues"`; len(got) != 1 || got[0].Error() != want {
				t.Fatalf("foreign user overload: records = %v, want %q", got, want)
			}
		})
	})
}

// An owner change does not run, so the mark stays the record's; an ALTER TABLE that holds one among
// other subcommands runs the others without it.
func TestAnOwnerChangeKeepsTheMark(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	base := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": "create table issues (id int);"})
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues"})
	for _, sql := range []string{
		"alter table issues owner to current_user;",
		"alter table issues owner to current_user, add column scratch int;",
	} {
		result := fixture{base: base, baseRecords: records, headRecords: records, files: map[string]string{testFile: "-- owner: issues\n" + sql}}.check(t)
		if len(result.refusals) != 0 || len(result.records) != 0 {
			t.Errorf("%s: refusals = %v, records = %v", sql, result.refusals, result.records)
		}
	}
}

// writingTriggerSetup creates issues_touch, a trigger function of issues whose body writes issues'
// own table. A file that creates it before issues_trig gives it the lower OID, so the check reads it
// first of the owner's trigger functions (triggerFunctions), and a refusal of issues_trig's body
// names issues_trig, not issues_touch.
const writingTriggerSetup = `create table public.issues_touch_src (id bigint);
	create function public.issues_touch() returns trigger language plpgsql as $$ begin update public.issues set id = id; return new; end $$;
	create trigger issues_touch after insert on public.issues_touch_src for each row execute function public.issues_touch();
	`

// triggerFunctionRefusal is the refusal of issues_trig's body, which deletes from events: the check
// reads the body as it resolves after the file, where no temporary table holds the name.
const triggerFunctionRefusal = `cannot write or alter table "events", owned by "platform"; put it in a migration of its own whose ` +
	"`-- owner:`" + ` line names platform`

// A body's names resolve before it runs, under the search_path in effect where PostgreSQL resolves
// them: a called function's own search_path among them. A body that changes search_path, or renames,
// moves or drops a relation that another of its commands names, itself or through a body it calls,
// is refused under every owner, since the check cannot read it, and so is one command, of a body or
// of the file, that changes search_path and calls a function that takes its caller's. A body with a
// command that changes a function or a trigger and another that writes rows or calls a function
// whose body the catalog holds is refused too: the check reads the bodies that the write fires and
// the call reaches before the change. A body that two callers reach under two search_paths is read
// under each. The same commands as statements of the file are read one at a time, each under the
// settings and names the earlier ones left, and pass under the owner of what they change.
func TestABodyResolvesItsNamesWhereTheyRun(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `
		create schema archive;
		create table issues (id int);
		create table events (id int);
		create table archive.archive_rows (id int);
		create function archive_rows_clear() returns void language sql set search_path = archive as $$ delete from archive_rows $$;`})
	// archive_rows resolves only under the function's own search_path, archive.
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform", "archive_rows": "issues"})
	records.FunctionOwners["archive_rows_clear"] = "issues"
	platformRows := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform", "archive_rows": "platform"})
	platformRows.FunctionOwners["archive_rows_clear"] = "issues"
	swap := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (id int); create table issue_links (id int); create table events (id int);`})
	const ownSwap = "alter table issues rename to swap; alter table issue_links rename to issues; alter table swap rename to issue_links; delete from issues;"
	checkRows(t, []fileRow{
		{"a block that sets search_path before a write", history, records, records,
			"-- owner: issues\ndo $$ begin set local search_path = archive; delete from issues; end $$;", "it changes search_path and runs another command"},
		{"a block that swaps two tables' names before a write", history, records, records,
			"-- owner: issues\ndo $$ begin alter table issues rename to swap; alter table events rename to issues; alter table swap rename to events; delete from issues; end $$;",
			"which another of its commands names"},
		{"a block that drops a table it checks for", history, records, records,
			"-- owner: issues\ndo $$ begin if exists (select from pg_catalog.pg_class where relname = 'issues') then drop table issues; end if; end $$;", ""},
		{"a block that defines and calls a function", history, records, records,
			"-- owner: issues\ndo $$ begin create function scratch_fn() returns int language sql as 'select 1'; perform scratch_fn(); end $$;",
			"the body defines it before it calls it"},
		{"a called function's write resolves under its search_path", history, records, records,
			"-- owner: issues\nselect archive_rows_clear();", ""},
		{"a called function's write under its search_path reaches another owner's table", history, platformRows, platformRows,
			"-- owner: issues\nselect archive_rows_clear();", `owner "issues" cannot write or alter table "archive_rows", owned by "platform"`},
		{"statements that set search_path before a write", history, records, records,
			"-- owner: issues\nset local search_path = archive, public; delete from archive_rows;", ""},
		{"statements that set search_path before a write to another owner's table", history, platformRows, platformRows,
			"-- owner: issues\nset local search_path = archive, public; delete from archive_rows;", `owner "issues" cannot write or alter table "archive_rows", owned by "platform"`},
		{"a block that swaps two of the owner's tables' names before a write", swap, all, all,
			"-- owner: issues\ndo $$ begin " + ownSwap + " end $$;", "which another of its commands names"},
		{"statements that swap two of the owner's tables' names before a write", swap, all, all, "-- owner: issues\n" + ownSwap, ""},
		{"statements that swap the owner's table's name with another owner's", swap, all, all,
			"-- owner: issues\nalter table issues rename to swap; alter table events rename to issues; alter table swap rename to events; delete from issues;",
			`owner "issues" cannot write or alter table "events", owned by "platform"`},
		{"a block that creates if not exists and writes an existing table", history, records, records,
			"-- owner: issues\ndo $$ begin create table if not exists issues (id int); insert into issues values (1); end $$;", ""},
		{"statements that create and write a table", history, records, records,
			"-- owner: issues\ncreate table scratch (id int); insert into scratch values (1);", ""},
	})

	t.Run("a block that creates and writes a table", func(t *testing.T) {
		result := fixture{
			base:        history,
			baseRecords: records,
			headRecords: records,
			files: map[string]string{
				testFile: "-- owner: issues\ndo $$ begin create table scratch (id int); insert into scratch values (1); end $$;",
			},
		}.check(t)
		if len(result.refusals) != 1 {
			t.Fatalf("refusals = %v, want 1 refusal", result.refusals)
		}
		got := result.refusals[0].Error()
		want := `table "scratch" does not exist when the check reads the body: it reads each name of a body before the body's statements run`
		if !strings.Contains(got, want) {
			t.Errorf("refusal = %q, want it to contain %q", got, want)
		}
		if strings.Contains(got, "not created by this migration") {
			t.Errorf("refusal = %q, must not falsely claim the migration does not create the table", got)
		}
	})
	// Use the existing scratchRun.judge seam so the run stays open for a read after refusal.
	// Non-transactional files make the sentinel proof independent of transaction rollback.
	ctx := context.Background()
	template, err := scratch.template(ctx, history)
	if err != nil {
		t.Fatal(err)
	}
	const (
		pathRefusal = "it changes search_path and runs another command"
		callRefusal = "it changes search_path and calls function"
		changePath  = `create function public.issues_change_path() returns text language sql as $$ select pg_catalog.set_config('search_path', 'public, pg_temp', false) $$;`
		clearEvents = `create function public.issues_clear_events() returns text language sql as $$ delete from events returning ''::text $$;`
		// The function of the temporary schema lives in the file's session alone, so its body keeps the
		// names it has there, the temporary table among them.
		clearEventsHere = `create function pg_temp.issues_clear_events() returns text language sql as $$ delete from events returning ''::text $$;`
		// issues_trig deletes from events, which the file's temporary table holds until the file drops
		// it: PostgreSQL resolves the name each time a write of issues_trig_src fires the trigger.
		triggerFunctionSetup = `create table public.issues_trig_src (id bigint);
			create function public.issues_trig() returns trigger language plpgsql as $$ begin delete from events; return new; end $$;`
		triggerSetup = writingTriggerSetup + triggerFunctionSetup + `
			create trigger issues_trig after insert on public.issues_trig_src for each row execute function public.issues_trig();`
		triggerOwnPathSetup = writingTriggerSetup + `create table public.issues_trig_src (id bigint);
			create function public.issues_trig() returns trigger language plpgsql set search_path = public as $$ begin delete from events; return new; end $$;
			create trigger issues_trig after insert on public.issues_trig_src for each row execute function public.issues_trig();`
		// issues_trig names no relation until a block replaces its body.
		quietTriggerSetup = `create table public.issues_trig_src (id bigint);
			create function public.issues_trig() returns trigger language plpgsql as $$ begin return new; end $$;
			create trigger issues_trig after insert on public.issues_trig_src for each row execute function public.issues_trig();`
		triggerRefusal = `cannot write or alter table "events"`
		routineRefusal = " and another of its commands writes rows or calls a function, and the check reads the body before it runs"
	)
	for _, row := range []struct {
		name, sql string
		refusal   string // Text the refusal holds, or "" where the file passes.
	}{
		{"qualified set_config", `do $$ begin perform pg_catalog.set_config('search_path', 'public, pg_temp', false); delete from events; end $$;`, pathRefusal},
		{"case-varied set_config", `do $$ begin perform set_config('SEARCH_PATH', 'public, pg_temp', false); delete from events; end $$;`, pathRefusal},
		{"quoted SET", `do $$ begin set "SEARCH_PATH" = public, pg_temp; delete from events; end $$;`, pathRefusal},
		{"SQL helper", `create function set_path() returns text language sql as $$ select set_config('search_path', 'public, pg_temp', false) $$;
			do $$ begin perform set_path(); delete from events; end $$;`, pathRefusal},
		{"PLpgSQL helper", `create function set_path() returns void language plpgsql as $$ begin set search_path = public, pg_temp; end $$;
			do $$ begin perform set_path(); delete from events; end $$;`, pathRefusal},
		{"RESET search_path", `do $$ begin reset search_path; delete from events; end $$;`, pathRefusal},
		{"RESET ALL", `do $$ begin reset all; delete from events; end $$;`, pathRefusal},
		{"constant EXECUTE", `do $$ begin execute 'set search_path = public, pg_temp'; delete from events; end $$;`, pathRefusal},
		{"transitive helper", `create function set_path() returns text language sql as $$ select pg_catalog.set_config('search_path', 'public, pg_temp', false) $$;
			create function set_path_again() returns text language sql as $$ select set_path() $$;
			do $$ begin perform set_path_again(); delete from events; end $$;`, pathRefusal},
		{"unqualified set_config control", `do $$ begin perform set_config('search_path', 'public, pg_temp', false); delete from events; end $$;`, pathRefusal},
		{"upper-case SET", `do $$ begin SET SEARCH_PATH = public, pg_temp; delete from events; end $$;`, pathRefusal},
		{"quoted SET LOCAL", `do $$ begin SET LOCAL "SEARCH_PATH" = public, pg_temp; delete from events; end $$;`, pathRefusal},
		{"quoted RESET", `do $$ begin RESET "SEARCH_PATH"; delete from events; end $$;`, pathRefusal},
		{"nonconstant set_config setting", `do $$ begin perform pg_catalog.set_config(lower('SEARCH_PATH'), 'public, pg_temp', false); delete from events; end $$;`, pathRefusal},
		{"session change overrides function-local path", `create function set_path() returns text language sql set search_path = public, pg_temp as $$ select set_config('search_path', 'public, pg_temp', false) $$;
			do $$ begin perform set_path(); delete from events; end $$;`, pathRefusal},
		{"SET overrides function-local path", `create function set_path() returns void language plpgsql set search_path = public, pg_temp as $$ begin set search_path = public, pg_temp; end $$;
			do $$ begin perform set_path(); delete from events; end $$;`, pathRefusal},
		{"local helper without function scope", `create function set_path() returns text language sql as $$ select set_config('search_path', 'public, pg_temp', true) $$;
			do $$ begin perform set_path(); delete from events; end $$;`, pathRefusal},
		{"one command of a block that changes search_path and calls a body", changePath + clearEventsHere + `
			do $$ begin perform public.issues_change_path() || pg_temp.issues_clear_events(); end $$;`, callRefusal},
		{"one statement that changes search_path and calls a body", changePath + clearEventsHere + `
			select public.issues_change_path() || pg_temp.issues_clear_events();`, callRefusal},
		{"one statement that calls set_config and a body", clearEventsHere + `
			select pg_catalog.set_config('search_path', 'public, pg_temp', false), pg_temp.issues_clear_events();`, callRefusal},
		{"one body reached under two functions' search_paths", clearEvents + `
			create function public.issues_fn_temp() returns text language sql set search_path = pg_temp as $$ select public.issues_clear_events() $$;
			create function public.issues_fn_pub() returns text language sql set search_path = public, pg_temp as $$ select public.issues_clear_events() $$;
			select public.issues_fn_temp(), public.issues_fn_pub();`, `cannot write or alter table "events"`},
		{"a drop before a call whose body names the dropped relation", clearEventsHere + `
			do $$ begin drop table pg_temp.events; perform pg_temp.issues_clear_events(); end $$;`, "which another of its commands names"},
		{"a write fires a trigger that names a dropped temporary table", triggerSetup + `
			drop table pg_temp.events;
			insert into public.issues_trig_src values (1);`, triggerRefusal},
		{"a trigger function with its own search_path still reads the temporary table first", triggerOwnPathSetup + `
			drop table pg_temp.events;
			insert into public.issues_trig_src values (1);`, triggerRefusal},
		{"a block drops the temporary table and writes a table with a trigger that names it", triggerSetup + `
			do $$ begin drop table pg_temp.events; insert into public.issues_trig_src values (1); end $$;`, triggerRefusal},
		{"a block drops the temporary table and calls a function whose write fires a trigger that names it", triggerSetup + `
			create function public.issues_fire() returns void language sql as $$ insert into public.issues_trig_src values (1) $$;
			do $$ begin drop table pg_temp.events; perform public.issues_fire(); end $$;`, triggerRefusal},
		{"a call whose body writes a table with a trigger that names a dropped temporary table", triggerSetup + `
			create function public.issues_fire() returns void language sql as $$ insert into public.issues_trig_src values (1) $$;
			drop table pg_temp.events;
			select public.issues_fire();`, triggerRefusal},
		{"a truncate fires a trigger that names a dropped temporary table", triggerSetup + `
			drop table pg_temp.events;
			truncate public.issues_trig_src;`, triggerRefusal},
		{"a cascade fires a trigger that names a dropped temporary table", writingTriggerSetup + `create table public.issues_trig_src (id bigint primary key);
			create table public.issues_trig_child (id bigint, src bigint references public.issues_trig_src (id) on delete cascade);
			create function public.issues_trig() returns trigger language plpgsql as $$ begin delete from events; return old; end $$;
			create trigger issues_trig after delete on public.issues_trig_child for each row execute function public.issues_trig();
			insert into public.issues_trig_src values (1);
			insert into public.issues_trig_child values (1, 1);
			drop table pg_temp.events;
			delete from public.issues_trig_src;`, triggerRefusal},
		{"a block creates a trigger, writes the table it fires on and drops it", triggerFunctionSetup + `
			do $$ begin create trigger issues_trig after insert on public.issues_trig_src for each row execute function public.issues_trig(); drop table pg_temp.events; insert into public.issues_trig_src values (1); drop trigger issues_trig on public.issues_trig_src; end $$;`,
			triggerRefusal},
		{"a block enables a disabled trigger, writes the table it fires on and disables it", triggerSetup + `
			alter table public.issues_trig_src disable trigger issues_trig;
			do $$ begin alter table public.issues_trig_src enable trigger issues_trig; drop table pg_temp.events; insert into public.issues_trig_src values (1); alter table public.issues_trig_src disable trigger issues_trig; end $$;`,
			triggerRefusal},
		{"a block replaces a trigger's function, writes the table it fires on and replaces it back", quietTriggerSetup + `
			do $$ begin create or replace function public.issues_trig() returns trigger language plpgsql as 'begin delete from events; return new; end'; drop table pg_temp.events; insert into public.issues_trig_src values (1); create or replace function public.issues_trig() returns trigger language plpgsql as 'begin return new; end'; end $$;`,
			"it changes function issues_trig" + routineRefusal},
		{"a block replaces a function and calls a stored function whose body calls it", `create function public.issues_helper() returns text language sql as $$ select null::text $$;
			create function public.issues_call_helper() returns text language sql as $$ select public.issues_helper() $$;
			do $$ begin create or replace function public.issues_helper() returns text language sql as 'delete from events returning null::text'; drop table pg_temp.events; perform public.issues_call_helper(); end $$;`,
			"it changes function issues_helper" + routineRefusal},
		{"a block creates a function and calls only a built-in", `do $$ begin create function public.issues_noop() returns int language sql as 'select 1'; perform pg_catalog.length('x'); end $$;`, ""},
		{"a trigger that names the temporary table, which stays, is refused: it runs after the file", triggerSetup + `
			insert into public.issues_trig_src values (1);`, triggerRefusal},
		{"a trigger with its own search_path that names the temporary table, which stays, is refused: it runs after the file", triggerOwnPathSetup + `
			insert into public.issues_trig_src values (1);`, triggerRefusal},
		{"top-level SET control", `set search_path = public, pg_temp; delete from issues;`, ""},
		{"top-level set_config control", `select pg_catalog.set_config('search_path', 'public, pg_temp', false); delete from issues;`, ""},
		{"set_config that extends search_path alone", `select set_config('search_path', pg_catalog.current_setting('search_path') || ', archive', false);`, ""},
		{"set_config beside a function with its own search_path", `create function clear_archive() returns void language sql set search_path = archive as $$ delete from archive_rows $$;
			select pg_catalog.set_config('search_path', 'public, pg_temp', false), clear_archive();`, ""},
		{"function-local path", `create function clear_archive() returns void language sql SET "SEARCH_PATH" = archive as $$ delete from archive_rows $$;
			do $$ begin perform clear_archive(); delete from events; end $$;`, ""},
		{"function-local effect stays scoped", `create function set_path() returns text language sql set search_path = public, pg_temp as $$ select set_config('search_path', 'public, pg_temp', true) $$;
			do $$ begin perform set_path(); delete from events; end $$;`, ""},
		{"SET LOCAL stays in function scope", `create function set_path() returns void language plpgsql set search_path = public, pg_temp as $$ begin set local search_path = public, pg_temp; end $$;
			do $$ begin perform set_path(); delete from events; end $$;`, ""},
		{"helper changes another setting", `create function set_timeout() returns text language sql as $$ select set_config('statement_timeout', '0', false) $$;
			do $$ begin perform set_timeout(); delete from events; end $$;`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, sentinel := range []bool{false, true} {
				name := "empty"
				if sentinel {
					name = "sentinels"
				}
				t.Run(name, func(t *testing.T) {
					run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
					if err != nil {
						t.Fatal(err)
					}
					defer func() {
						if err := run.close(); err != nil {
							t.Error(err)
						}
					}()
					if err := run.markBase(ctx, records, records); err != nil {
						t.Fatal(err)
					}
					var want []int32
					if sentinel {
						// This earlier added file is judged and admitted under events' owner.
						if err := judgeNonTransactional(t, ctx, run, records, "20000000000000_sentinels.up.sql", "-- owner: platform\ninsert into public.events values (41), (42);"); err != nil {
							t.Fatalf("earlier platform file: %v", err)
						}
						want = []int32{41, 42}
					}
					err = judgeNonTransactional(t, ctx, run, records, testFile, "-- owner: issues\ncreate temp table events (id int);\n"+row.sql)
					if row.refusal != "" {
						if err == nil || !strings.Contains(err.Error(), row.refusal) {
							t.Errorf("refusal = %v, want %q", err, row.refusal)
						}
					} else if err != nil {
						t.Errorf("valid body refused: %v", err)
					}
					if err != nil && strings.Contains(err.Error(), "issues_touch") {
						t.Errorf("refusal = %v, which names issues_touch: its body writes only the owner's table", err)
					}
					conn, err := pgx.Connect(ctx, run.url)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close(ctx)
					var got []int32
					if err := conn.QueryRow(ctx, "select array_agg(id order by id) from public.events").Scan(&got); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) {
						t.Errorf("public.events after the check = %v, want unchanged sentinel rows %v", got, want)
					}
				})
			}
		})
	}
}

// judgeNonTransactional runs sql as a non-transactional added file through scratchRun.judge so the
// caller can inspect the private scratch database or host marker files before run.close().
func judgeNonTransactional(t *testing.T, ctx context.Context, run *scratchRun, records *tables.Set, name, sql string) error {
	t.Helper()
	return judgeOnRun(t, ctx, run, records, name, "-- pgmigrate:non-transactional\n"+sql, true)
}

// judgeOnRun runs sql, the whole text of an added file, through scratchRun.judge in the transaction
// mode of its first line (nonTransactional says which).
func judgeOnRun(t *testing.T, ctx context.Context, run *scratchRun, records *tables.Set, name, sql string, nonTransactional bool) error {
	t.Helper()
	migration := pgmigrate.Migration{Name: name, SQL: sql, NonTransactional: nonTransactional}
	parsed, err := pgquery.Parse(migration.SQL)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := ownerLine(migration, records)
	if err != nil {
		t.Fatal(err)
	}
	return run.judge(ctx, addedFile{path: testDir + "/" + name, migration: migration, owner: owner, parsed: parsed}, func(s *session) fileRules {
		return &writeReader{owner: owner, baseSet: records, headSet: records, catalog: s, functions: treeBaselines, report: ruleError}
	})
}

// A constraint trigger that is deferrable and initially deferred runs at the commit of the file's
// transaction, after every statement was judged, and PostgreSQL resolves the names of its body
// then, as the file left them: the temporary table the file drops after its last write is gone, and
// the name reaches the table of another owner. The file is refused, naming the trigger's function,
// and its transaction rolls back, so the rows of another owner stay.
func TestACommitTimeTriggerResolvesItsNamesAtCommit(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	history := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (id int); create table events (id int);`})
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform"})
	ctx := context.Background()
	template, err := scratch.template(ctx, history)
	if err != nil {
		t.Fatal(err)
	}
	const setup = `create temp table events (id int);
		` + writingTriggerSetup + `create table public.issues_trig_src (id bigint);
		create function public.issues_trig() returns trigger language plpgsql as $$ begin delete from events; return new; end $$;
		create constraint trigger issues_trig after insert on public.issues_trig_src deferrable initially deferred for each row execute function public.issues_trig();
		insert into public.issues_trig_src values (1);`
	for _, row := range []struct {
		name, sql string
		refusal   string // Text the refusal holds, or "" where the file passes.
	}{
		{"the file drops the temporary table before its commit", setup + `
			drop table pg_temp.events;`, triggerFunctionRefusal},
		{"the file keeps the temporary table", setup, triggerFunctionRefusal},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, sentinel := range []bool{false, true} {
				name := "empty"
				if sentinel {
					name = "sentinels"
				}
				t.Run(name, func(t *testing.T) {
					run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
					if err != nil {
						t.Fatal(err)
					}
					defer func() {
						if err := run.close(); err != nil {
							t.Error(err)
						}
					}()
					if err := run.markBase(ctx, records, records); err != nil {
						t.Fatal(err)
					}
					var want []int32
					if sentinel {
						if err := judgeNonTransactional(t, ctx, run, records, "20000000000000_sentinels.up.sql", "-- owner: platform\ninsert into public.events values (41), (42);"); err != nil {
							t.Fatalf("earlier platform file: %v", err)
						}
						want = []int32{41, 42}
					}
					err = judgeOnRun(t, ctx, run, records, testFile, "-- owner: issues\n"+row.sql, false)
					if row.refusal != "" {
						if err == nil || !strings.Contains(err.Error(), row.refusal) {
							t.Errorf("refusal = %v, want %q", err, row.refusal)
						}
					} else if err != nil {
						t.Errorf("valid file refused: %v", err)
					}
					if err != nil && strings.Contains(err.Error(), "issues_touch") {
						t.Errorf("refusal = %v, which names issues_touch: its body writes only the owner's table", err)
					}
					conn, err := pgx.Connect(ctx, run.url)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close(ctx)
					var got []int32
					if err := conn.QueryRow(ctx, "select array_agg(id order by id) from public.events").Scan(&got); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) {
						t.Errorf("public.events after the check = %v, want unchanged sentinel rows %v", got, want)
					}
				})
			}
		})
	}
}

// COPY ... PROGRAM must fail before the program executes, in either direction, in constant EXECUTE,
// and through called-function bodies, while non-PROGRAM COPY keeps its existing rules; a COPY TO a
// server file fails in PostgreSQL, since the owner's role may write no server file.
func TestCopyProgramIsRefusedBeforeExecution(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	base := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `
		create table issues (id int);
		create table events (id int);`})
	records := recordSet(all, map[string]string{versionTable: "platform", "issues": "issues", "events": "platform"})
	ctx := context.Background()
	template, err := scratch.template(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	markerDir := t.TempDir()
	for i, row := range []struct {
		name     string
		admitted string
		sql      func(marker string) string
		refusal  string
	}{
		{
			name:    "COPY TO PROGRAM",
			sql:     func(m string) string { return fmt.Sprintf(`copy issues to program 'touch %s';`, m) },
			refusal: "COPY PROGRAM is not allowed",
		},
		{
			name:    "COPY FROM PROGRAM",
			sql:     func(m string) string { return fmt.Sprintf(`copy issues from program 'touch %s';`, m) },
			refusal: "COPY PROGRAM is not allowed",
		},
		{
			name:    "COPY query TO PROGRAM",
			sql:     func(m string) string { return fmt.Sprintf(`copy (select 1) to program 'touch %s';`, m) },
			refusal: "COPY PROGRAM is not allowed",
		},
		{
			name:    "DO block COPY TO PROGRAM",
			sql:     func(m string) string { return fmt.Sprintf(`do $$ begin copy issues to program 'touch %s'; end $$;`, m) },
			refusal: "COPY PROGRAM is not allowed",
		},
		{
			name: "DO block constant EXECUTE COPY TO PROGRAM",
			sql: func(m string) string {
				return fmt.Sprintf(`do $$ begin execute 'copy issues to program ''touch %s'''; end $$;`, m)
			},
			refusal: "COPY PROGRAM is not allowed",
		},
		{
			name: "DO block constant EXECUTE COPY FROM PROGRAM",
			sql: func(m string) string {
				return fmt.Sprintf(`do $$ begin execute 'copy issues from program ''touch %s'''; end $$;`, m)
			},
			refusal: "COPY PROGRAM is not allowed",
		},
		{
			name:     "called function COPY TO PROGRAM",
			admitted: `create function run_copy() returns void language plpgsql as $$ begin copy issues to program 'touch %s'; end $$;`,
			sql:      func(string) string { return `select run_copy();` },
			refusal:  "COPY PROGRAM is not allowed",
		},
		{
			name:     "called function constant EXECUTE COPY FROM PROGRAM",
			admitted: `create function run_copy() returns void language plpgsql as $$ begin execute 'copy issues from program ''touch %s'''; end $$;`,
			sql:      func(string) string { return `do $$ begin perform run_copy(); end $$;` },
			refusal:  "COPY PROGRAM is not allowed",
		},
		{
			name: "stored function COPY TO PROGRAM",
			sql: func(m string) string {
				return fmt.Sprintf(`create function run_copy() returns void language plpgsql as $$ begin copy issues to program 'touch %s'; end $$;`, m)
			},
			refusal: "COPY PROGRAM is not allowed",
		},
		{
			name:    "non-PROGRAM COPY TO a server file, which the owner's role may not write",
			sql:     func(string) string { return `copy issues to '/dev/null';` },
			refusal: "permission denied to COPY to a file",
		},
		{
			name:    "non-PROGRAM COPY FROM positive control",
			sql:     func(string) string { return `copy issues from '/dev/null';` },
			refusal: "",
		},
		{
			name:    "non-PROGRAM COPY FROM foreign table keeps ownership refusal",
			sql:     func(string) string { return `copy events from '/dev/null';` },
			refusal: `owner "issues" cannot write or alter table "events", owned by "platform"`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := run.close(); err != nil {
					t.Error(err)
				}
			}()
			if err := run.markBase(ctx, records, records); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(markerDir, fmt.Sprintf("marker-%d", i))
			if row.admitted != "" {
				admittedMigration := pgmigrate.Migration{
					Name: "20000000000000_admitted.up.sql",
					SQL:  fmt.Sprintf(row.admitted, marker),
				}
				if err := run.runAdmitted(ctx, admittedMigration, records, map[ownerObject]bool{}); err != nil {
					t.Fatalf("admitted setup failed: %v", err)
				}
			}
			err = judgeNonTransactional(t, ctx, run, records, testFile, "-- owner: issues\n"+row.sql(marker))
			switch {
			case row.refusal == "" && err != nil:
				t.Errorf("valid COPY refused: %v", err)
			case row.refusal != "" && (err == nil || !strings.Contains(err.Error(), row.refusal)):
				t.Errorf("refusal = %v, want %q", err, row.refusal)
			}
			if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("marker file %s stat = %v, want os.ErrNotExist (program must never run)", marker, statErr)
			}
		})
	}
}

// A write reaches each table its rows reach: an update, a delete, or a merge that updates or deletes
// reaches each inheritance child of a table it names without ONLY, and an insert each partition.
func TestAWriteReachesEachTableItsRowsReach(t *testing.T) {
	t.Parallel()
	records := loadTestRecords(t)
	inheritance := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (id int); create table events () inherits (issues);`})
	partitions := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (id int) partition by range (id); create table events partition of issues for values from (1) to (10);`})
	ownInheritance := loadTestMigrations(t, map[string]string{"0001_tables.up.sql": `create table issues (id int); create table issue_links () inherits (issues);`})
	reach := `owner "issues" cannot write table "issues", owned by "platform"; put it in a migration of its own whose ` + "`-- owner:`" + ` line names platform (on table "events")`
	checkRows(t, []fileRow{
		{"update reaches an inheritance child", inheritance, records, records, "-- owner: issues\nupdate issues set id = 1;", reach},
		{"update of the parent only", inheritance, records, records, "-- owner: issues\nupdate only issues set id = 1;", ""},
		{"delete reaches an inheritance child", inheritance, records, records, "-- owner: issues\ndelete from issues;", reach},
		{"merge that updates reaches an inheritance child", inheritance, records, records,
			"-- owner: issues\nmerge into issues using (select 1 as id) s on issues.id = s.id when matched then update set id = 2;", reach},
		{"merge that only inserts into an inheritance parent", inheritance, records, records,
			"-- owner: issues\nmerge into issues using (select 1 as id) s on issues.id = s.id when not matched then insert values (s.id);", ""},
		{"merge that deletes reaches an inheritance child", inheritance, records, records,
			"-- owner: issues\nmerge into issues using (select 1 as id) s on issues.id = s.id when matched then delete;", reach},
		{"merge that updates the inheritance parent only", inheritance, records, records,
			"-- owner: issues\nmerge into only issues using (select 1 as id) s on issues.id = s.id when matched then update set id = 2;", ""},
		{"merge that updates reaches the owner's own inheritance child", ownInheritance, records, records,
			"-- owner: issues\nmerge into issues using (select 1 as id) s on issues.id = s.id when matched then update set id = 2;", ""},
		{"insert into an inheritance parent", inheritance, records, records, "-- owner: issues\ninsert into issues values (1);", ""},
		{"insert reaches a partition", partitions, records, records, "-- owner: issues\ninsert into issues values (1);", reach},
	})
}

// holdBuildLock takes the server-wide template build lock on a separate connection to postgres
// and returns the holder connection and its backend PID.
func holdBuildLock(t *testing.T, serverURL string) (*pgx.Conn, int32) {
	t.Helper()
	tmp := &scratchServer{url: serverURL}
	admin, err := tmp.databaseURL("postgres")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "select pg_advisory_unlock(hashtext($1), 0)", buildClass)
		_ = conn.Close(context.Background())
	})
	if _, err := conn.Exec(ctx, "select pg_advisory_lock(hashtext($1), 0)", buildClass); err != nil {
		t.Fatalf("acquire template build lock for test holder: %v", err)
	}
	return conn, int32(conn.PgConn().PID())
}

// pidHoldsTemplateLock reports whether backend pid currently holds the shared advisory lock for
// templateName on the postgres database.
func pidHoldsTemplateLock(t *testing.T, conn *pgx.Conn, pid int32, template string) bool {
	t.Helper()
	var held bool
	if err := conn.QueryRow(context.Background(), `select exists (
		select 1 from pg_catalog.pg_locks
		where pid = $1
			and locktype = 'advisory'
			and mode = 'ShareLock'
			and granted
			and objsubid = 2
			and classid = ((hashtext($2)::bigint + 4294967296) % 4294967296)::oid
			and objid = ((hashtext($3)::bigint + 4294967296) % 4294967296)::oid
	)`, pid, holdClass, template).Scan(&held); err != nil {
		t.Fatalf("read pg_locks for template hold %s on pid %d: %v", template, pid, err)
	}
	return held
}

// dropTestTemplates removes temporary template databases created by a build-lock test after its
// scratchServer has closed.
func dropTestTemplates(t *testing.T, serverURL string, names ...string) {
	t.Helper()
	tmp := &scratchServer{url: serverURL}
	admin, err := tmp.databaseURL("postgres")
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return
	}
	defer conn.Close(ctx)
	for _, name := range names {
		if name == "" {
			continue
		}
		_, _ = conn.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)")
	}
}

func uniqueTemplatePair(t *testing.T) (prefix, next []pgmigrate.Migration) {
	t.Helper()
	tag, err := randomHex(6)
	if err != nil {
		t.Fatal(err)
	}
	pSQL := "create table em_lock_prefix_" + tag + " (id int);"
	nSQL := "create table em_lock_next_" + tag + " (id int);"
	prefix = loadTestMigrations(t, map[string]string{"0001_prefix.up.sql": pSQL})
	next = loadTestMigrations(t, map[string]string{"0001_prefix.up.sql": pSQL, "0002_next.up.sql": nSQL})
	return prefix, next
}

func TestBuildLockWaitBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		deadline time.Duration // time left at now; 0 means no deadline
		canceled bool
		limit    time.Duration
		want     time.Duration
		wantErr  error
	}{
		{name: "no deadline uses standalone 10m cap", limit: 0, want: 10 * time.Minute},
		{name: "deadline longer than 10m uses 10m cap", deadline: 15 * time.Minute, limit: buildLockTimeoutCap, want: 10 * time.Minute},
		{name: "deadline equal to 10m uses 10m", deadline: 10 * time.Minute, limit: buildLockTimeoutCap, want: 10 * time.Minute},
		{name: "shorter caller deadline wins and truncates to ms", deadline: 3*time.Minute + 750*time.Microsecond, limit: buildLockTimeoutCap, want: 3 * time.Minute},
		{name: "sub-millisecond remaining clamps to 1ms", deadline: 500 * time.Microsecond, limit: buildLockTimeoutCap, want: time.Millisecond},
		{name: "expired deadline returns DeadlineExceeded", deadline: -time.Millisecond, limit: buildLockTimeoutCap, wantErr: context.DeadlineExceeded},
		{name: "canceled context returns Canceled", canceled: true, limit: buildLockTimeoutCap, wantErr: context.Canceled},
	} {
		t.Run(row.name, func(t *testing.T) {
			// The context's own deadline is a day away, so its Err stays nil whatever the
			// clock reads; now is chosen to leave row.deadline of it.
			deadline := time.Now().Add(24 * time.Hour)
			now := deadline.Add(-row.deadline)
			ctx := context.Background()
			var cancel context.CancelFunc
			if row.deadline != 0 {
				ctx, cancel = context.WithDeadline(ctx, deadline)
				defer cancel()
			}
			if row.canceled {
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			got, err := buildLockWait(ctx, now, row.limit)
			if row.wantErr != nil {
				if !errors.Is(err, row.wantErr) {
					t.Fatalf("err = %v, want %v", err, row.wantErr)
				}
				return
			}
			if err != nil || got != row.want {
				t.Fatalf("buildLockWait = (%v, %v), want (%v, nil)", got, err, row.want)
			}
		})
	}
}

// Holds the server-wide template build lock, so this test runs alone.
func TestTemplateBuildLockTimesOutUnderShortCallerDeadline(t *testing.T) {
	requireScratch(t)
	prefix, next := uniqueTemplatePair(t)
	srv := &scratchServer{url: scratch.url}
	var prefixName, nextName string
	t.Cleanup(func() {
		srv.close()
		dropTestTemplates(t, scratch.url, nextName, prefixName)
	})
	var err error
	if prefixName, err = srv.template(context.Background(), prefix); err != nil {
		t.Fatal(err)
	}
	waiterPID := int32(srv.hold.PgConn().PID())
	holder, holderPID := holdBuildLock(t, scratch.url)

	const deadline = 2 * time.Second
	waitCtx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	finished := make(chan struct{})
	var waitErr error
	go func() {
		defer close(finished)
		_, waitErr = srv.template(waitCtx, next)
	}()

	// A machine that stalls the poll past the whole wait ends the poll too: the error below then
	// says whether it was the lock that timed out, so a slow day cannot fail the test.
	testwait.Until(t, "exact waiter backend to queue behind build-lock holder in pg_locks, or its wait to end", func() (bool, bool) {
		select {
		case <-finished:
			return true, true
		default:
		}
		var queued bool
		if err := holder.QueryRow(context.Background(), `select exists (
			select 1 from pg_catalog.pg_stat_activity
			where pid = $1
				and `+lockwaittest.WaitingOn("advisory")+`
				and $2 = any(pg_catalog.pg_blocking_pids(pid))
		)`, waiterPID, holderPID).Scan(&queued); err != nil {
			t.Fatalf("read pg_locks for waiter pid %d: %v", waiterPID, err)
		}
		return queued, queued
	})

	testwait.Receive(t, "template build-lock wait to time out under the short caller deadline", finished)
	err = waitErr
	if err == nil {
		t.Fatal("template succeeded while the build lock was held")
	}
	var pgErr *pgconn.PgError
	if !(errors.As(err, &pgErr) && pgErr.Code == "55P03") && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want SQLSTATE 55P03 or context.DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "template build lock") || !strings.Contains(err.Error(), "lock_timeout ") || strings.Contains(err.Error(), "10m0s") {
		t.Errorf("diagnostic = %q, want it to name the template build lock and its caller-bounded lock_timeout (not 10m0s)", err)
	}
}

// Holds the server-wide template build lock, so this test runs alone.
func TestTemplateBuildLockServerTimeoutPreservesConnectionHoldsAndPreviousSetting(t *testing.T) {
	requireScratch(t)
	prefix, next := uniqueTemplatePair(t)
	const shortBound = time.Second
	srv := &scratchServer{url: scratch.url, buildLockTimeout: shortBound}
	var prefixName, nextName string
	t.Cleanup(func() {
		srv.close()
		dropTestTemplates(t, scratch.url, nextName, prefixName)
	})
	var err error
	if prefixName, err = srv.template(context.Background(), prefix); err != nil {
		t.Fatal(err)
	}
	pidBefore := int32(srv.hold.PgConn().PID())
	if _, err := srv.hold.Exec(context.Background(), "select pg_catalog.set_config('lock_timeout', '37s', false)"); err != nil {
		t.Fatalf("set non-default previous lock_timeout: %v", err)
	}
	holder, holderPID := holdBuildLock(t, scratch.url)
	if !pidHoldsTemplateLock(t, holder, pidBefore, prefixName) {
		t.Fatalf("control: pid %d does not hold shared advisory lock on %s before wait", pidBefore, prefixName)
	}

	finished := make(chan struct{})
	var waitErr error
	go func() {
		defer close(finished)
		_, waitErr = srv.template(context.Background(), next)
	}()

	// A machine that stalls the poll past the whole wait ends the poll too: the error below then
	// says whether it was the lock that timed out, so a slow day cannot fail the test.
	testwait.Until(t, "exact waiter backend to queue behind build-lock holder in pg_locks, or its wait to end", func() (bool, bool) {
		select {
		case <-finished:
			return true, true
		default:
		}
		var queued bool
		if err := holder.QueryRow(context.Background(), `select exists (
			select 1 from pg_catalog.pg_stat_activity
			where pid = $1
				and `+lockwaittest.WaitingOn("advisory")+`
				and $2 = any(pg_catalog.pg_blocking_pids(pid))
		)`, pidBefore, holderPID).Scan(&queued); err != nil {
			t.Fatalf("read pg_locks for waiter pid %d: %v", pidBefore, err)
		}
		return queued, queued
	})

	testwait.Receive(t, "template build-lock wait to time out via server-side lock_timeout", finished)
	err = waitErr
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("err = %v, want PostgreSQL lock timeout (SQLSTATE 55P03)", err)
	}
	if !strings.Contains(err.Error(), "template build lock") || !strings.Contains(err.Error(), shortBound.String()) {
		t.Errorf("diagnostic = %q, want it to name template build lock and %s", err, shortBound)
	}
	if srv.hold == nil || srv.hold.IsClosed() {
		t.Fatal("ordinary server-side lock_timeout closed s.hold")
	}
	if gotPID := int32(srv.hold.PgConn().PID()); gotPID != pidBefore {
		t.Errorf("hold connection PID changed from %d to %d", pidBefore, gotPID)
	}
	if !srv.held[prefixName] || !pidHoldsTemplateLock(t, holder, pidBefore, prefixName) {
		t.Errorf("existing template hold on %s was lost after server-side lock_timeout (s.held=%v)", prefixName, srv.held)
	}
	var restored string
	if err := srv.hold.QueryRow(context.Background(), "select pg_catalog.current_setting('lock_timeout')").Scan(&restored); err != nil {
		t.Fatalf("read restored lock_timeout: %v", err)
	}
	if restored != "37s" {
		t.Errorf("lock_timeout after timeout = %q, want previous setting %q", restored, "37s")
	}

	// Once the holder releases, the same connection builds the extended template cleanly.
	if _, err := holder.Exec(context.Background(), "select pg_advisory_unlock(hashtext($1), 0)", buildClass); err != nil {
		t.Fatal(err)
	}
	if nextName, err = srv.template(context.Background(), next); err != nil {
		t.Fatalf("template after holder release: %v", err)
	}
	if gotPID := int32(srv.hold.PgConn().PID()); gotPID != pidBefore {
		t.Errorf("hold connection PID after recovery = %d, want same PID %d", gotPID, pidBefore)
	}
}

// Holds the server-wide template build lock, so this test runs alone.
func TestTemplateBuildLockCancellationInvalidatesClosedHoldsAndReacquires(t *testing.T) {
	requireScratch(t)
	prefix, next := uniqueTemplatePair(t)
	srv := &scratchServer{url: scratch.url}
	var prefixName, nextName string
	t.Cleanup(func() {
		srv.close()
		dropTestTemplates(t, scratch.url, nextName, prefixName)
	})
	var err error
	if prefixName, err = srv.template(context.Background(), prefix); err != nil {
		t.Fatal(err)
	}
	pidBefore := int32(srv.hold.PgConn().PID())
	holder, holderPID := holdBuildLock(t, scratch.url)
	if !pidHoldsTemplateLock(t, holder, pidBefore, prefixName) {
		t.Fatalf("control: pid %d does not hold shared advisory lock on %s before cancellation", pidBefore, prefixName)
	}

	waitCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := srv.template(waitCtx, next)
		done <- err
	}()

	testwait.Until(t, "exact waiter backend to queue behind build-lock holder in pg_locks", func() (bool, bool) {
		select {
		case err := <-done:
			t.Fatalf("template returned before queueing on the build lock: %v", err)
		default:
		}
		var queued bool
		if err := holder.QueryRow(context.Background(), `select exists (
			select 1 from pg_catalog.pg_stat_activity
			where pid = $1
				and `+lockwaittest.WaitingOn("advisory")+`
				and $2 = any(pg_catalog.pg_blocking_pids(pid))
		)`, pidBefore, holderPID).Scan(&queued); err != nil {
			t.Fatalf("read pg_locks for waiter pid %d: %v", pidBefore, err)
		}
		return queued, queued
	})

	cancel()
	err = testwait.Receive(t, "template build-lock wait to stop on caller cancellation", done)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !strings.Contains(err.Error(), "template build lock") || !strings.Contains(err.Error(), "10m0s") {
		t.Errorf("diagnostic = %q, want it to name template build lock and 10m0s", err)
	}
	if srv.hold == nil {
		if len(srv.held) != 0 {
			t.Errorf("srv.held = %v after closed hold connection, want empty", srv.held)
		}
	} else if srv.hold.IsClosed() {
		t.Fatal("closed s.hold was not invalidated")
	}

	if _, err := holder.Exec(context.Background(), "select pg_advisory_unlock(hashtext($1), 0)", buildClass); err != nil {
		t.Fatal(err)
	}
	if again, err := srv.template(context.Background(), prefix); err != nil || again != prefixName {
		t.Fatalf("reacquire prefix template = (%q, %v), want (%q, nil)", again, err, prefixName)
	}
	if nextName, err = srv.template(context.Background(), next); err != nil {
		t.Fatalf("build next template after release: %v", err)
	}
	if srv.hold == nil || srv.hold.IsClosed() {
		t.Fatal("s.hold is not open after recovery")
	}
	pidAfter := int32(srv.hold.PgConn().PID())
	for _, tmpl := range []string{prefixName, nextName} {
		if !srv.held[tmpl] || !pidHoldsTemplateLock(t, holder, pidAfter, tmpl) {
			t.Errorf("recovered connection pid %d does not hold valid advisory lock on %s (s.held=%v)", pidAfter, tmpl, srv.held)
		}
	}
}

// symlinkTreeExcept links sibling entries of src into dst along the directory chain of excludeRel
// so a temporary git repository can hold its own migration files while tables.Load reads the
// workspace's architecture notes and module paths.
func symlinkTreeExcept(t *testing.T, dst, src, excludeRel string) {
	t.Helper()
	parts := strings.Split(filepath.ToSlash(excludeRel), "/")
	curDst, curSrc := dst, src
	for i, part := range parts {
		entries, err := os.ReadDir(curSrc)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if name == ".git" || name == ".jj" || name == part {
				continue
			}
			if err := os.Symlink(filepath.Join(curSrc, name), filepath.Join(curDst, name)); err != nil {
				t.Fatal(err)
			}
		}
		curDst = filepath.Join(curDst, part)
		curSrc = filepath.Join(curSrc, part)
		if err := os.MkdirAll(curDst, 0o755); err != nil {
			t.Fatal(err)
		}
		if i == len(parts)-1 {
			return
		}
	}
}

func runIsolatedGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// Holds the server-wide template build lock, swaps scratch, and changes cwd, so this test runs alone.
func TestCommandCancellationStopsWaitingForTemplateBuildLock(t *testing.T) {
	requireScratch(t)
	realRoot, err := filepath.Abs("../../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	symlinkTreeExcept(t, repo, realRoot, testDir)
	tag, err := randomHex(6)
	if err != nil {
		t.Fatal(err)
	}
	migrationsDir := filepath.Join(repo, filepath.FromSlash(testDir))
	baseSQL := "create table em_cmd_cancel_" + tag + " (id int);"
	if err := os.WriteFile(filepath.Join(migrationsDir, "0001_init.up.sql"), []byte(baseSQL), 0o600); err != nil {
		t.Fatal(err)
	}
	runIsolatedGit(t, repo, "init", "-q")
	runIsolatedGit(t, repo, "add", testDir+"/0001_init.up.sql")
	runIsolatedGit(t, repo, "commit", "-q", "-m", "base")
	if err := os.WriteFile(filepath.Join(migrationsDir, "0002_added.up.sql"), []byte("-- owner: issues\nselect 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	saved := scratch
	scratch = &scratchServer{}
	t.Cleanup(func() {
		scratch.close()
		scratch = saved
	})
	holder, holderPID := holdBuildLock(t, saved.url)

	app := "em_cmd_cancel_" + tag
	parsedURL, err := url.Parse(saved.url)
	if err != nil {
		t.Fatal(err)
	}
	q := parsedURL.Query()
	q.Set("application_name", app)
	parsedURL.RawQuery = q.Encode()

	t.Chdir(repo)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr strings.Builder
	done := make(chan int, 1)
	go func() {
		done <- run(runCtx, []string{"--base", "HEAD", "--postgres", parsedURL.String()}, &stdout, &stderr)
	}()

	testwait.Until(t, "real command backend to queue behind build-lock holder in pg_locks", func() (bool, bool) {
		select {
		case status := <-done:
			t.Fatalf("run returned status %d before queueing on the build lock; stderr=%q", status, stderr.String())
		default:
		}
		var queued bool
		if err := holder.QueryRow(context.Background(), `select exists (
			select 1 from pg_catalog.pg_stat_activity
			where application_name = $1
				and `+lockwaittest.WaitingOn("advisory")+`
				and $2 = any(pg_catalog.pg_blocking_pids(pid))
		)`, app, holderPID).Scan(&queued); err != nil {
			t.Fatalf("read pg_locks for command backend %s: %v", app, err)
		}
		return queued, queued
	})

	cancel()
	status := testwait.Receive(t, "run to stop after command context cancellation", done)
	if status != 2 {
		t.Fatalf("status = %d, want 2; stderr=%q", status, stderr.String())
	}
	if !strings.Contains(stderr.String(), "template build lock") || !strings.Contains(stderr.String(), "context canceled") {
		t.Errorf("stderr = %q, want it to name template build lock and context canceled", stderr.String())
	}
	if scratch.hold != nil || len(scratch.held) != 0 {
		t.Errorf("scratch hold state not invalidated after cancellation: hold=%v held=%v", scratch.hold, scratch.held)
	}
}

func TestSessionCreateTargetAndConsolidatedOwnerLookup(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	t.Run("ownerKind lookup and entries", func(t *testing.T) {
		set := recordSet(all, map[string]string{"issues": "issues", "items_remote": "graph"})
		set.ViewOwners["graph_rollup"] = "graph"
		set.SequenceOwners["free_seq"] = "deploys"
		set.TypeOwners["edge_name"] = "graph"
		set.FunctionOwners["graph_proc"] = "graph"
		set.FunctionOwners["graph_agg"] = "graph"
		for _, row := range []struct {
			kind      pg.ObjectType
			wantKind  ownerKind
			name      string
			wantOwner string
		}{
			{pg.ObjectType_OBJECT_TABLE, ownerTable, "issues", "issues"},
			{pg.ObjectType_OBJECT_FOREIGN_TABLE, ownerTable, "items_remote", "graph"},
			{pg.ObjectType_OBJECT_VIEW, ownerView, "graph_rollup", "graph"},
			{pg.ObjectType_OBJECT_MATVIEW, ownerView, "graph_rollup", "graph"},
			{sequenceObject, ownerSequence, "free_seq", "deploys"},
			{pg.ObjectType_OBJECT_TYPE, ownerType, "edge_name", "graph"},
			{pg.ObjectType_OBJECT_DOMAIN, ownerType, "edge_name", "graph"},
			{pg.ObjectType_OBJECT_FUNCTION, ownerFunction, "graph_proc", "graph"},
			{pg.ObjectType_OBJECT_PROCEDURE, ownerFunction, "graph_proc", "graph"},
			{pg.ObjectType_OBJECT_ROUTINE, ownerFunction, "graph_proc", "graph"},
			{indexObject, "", "issues", ""},
		} {
			gotKind := ownerKindOf(row.kind)
			if gotKind != row.wantKind {
				t.Errorf("ownerKindOf(%s) = %q, want %q", row.kind, gotKind, row.wantKind)
			}
			if got := gotKind.owner(set, row.name); got != row.wantOwner {
				t.Errorf("%q.owner(set, %q) = %q, want %q", gotKind, row.name, got, row.wantOwner)
			}
			if got := gotKind.owner(nil, row.name); got != "" {
				t.Errorf("%q.owner(nil, %q) = %q, want empty", gotKind, row.name, got)
			}
		}
		gotTables := maps.Collect(ownerTable.entries(set))
		if gotTables["issues"] != "issues" || gotTables["items_remote"] != "graph" || len(gotTables) != 2 {
			t.Errorf("ownerTable.entries = %v", gotTables)
		}
		gotFuncs := maps.Collect(ownerFunction.entries(set))
		if gotFuncs["graph_proc"] != "graph" || gotFuncs["graph_agg"] != "graph" || len(gotFuncs) != 2 {
			t.Errorf("ownerFunction.entries = %v", gotFuncs)
		}
	})

	t.Run("createTarget and catalog predicates on scratch session", func(t *testing.T) {
		ctx := context.Background()
		base := loadTestMigrations(t, map[string]string{"0001_objects.up.sql": `
			create extension if not exists postgres_fdw;
			create extension if not exists btree_gin;
			create schema archive;
			create schema "MixedCase";
			create table issues (id int);
			create table archive.moved_t (id int);
			create table "MixedCase"."MyTable" (id int);
			create server remote_srv foreign data wrapper postgres_fdw;
			alter extension postgres_fdw add server remote_srv;
			create foreign table items_remote (id int) server remote_srv options (table_name 'issues');
			create materialized view graph_rollup as select id from issues;
			create domain edge_name as text;
			create procedure graph_proc(int) language sql as $$ select 1 $$;
			create aggregate graph_agg(int) (sfunc = int4pl, stype = int, initcond = '0');
			create sequence free_seq;
			create table graph_src (id serial, a int, b int);
			create index graph_src_ab_idx on graph_src (a, b);
		`})
		records := recordSet(all, map[string]string{
			versionTable:   "platform",
			"issues":       "issues",
			"moved_t":      "issues",
			"MyTable":      "graph",
			"items_remote": "graph",
			"graph_src":    "graph",
		})
		records.ViewOwners["graph_rollup"] = "graph"
		records.TypeOwners["edge_name"] = "graph"
		records.FunctionOwners["graph_proc"] = "graph"
		records.FunctionOwners["graph_agg"] = "graph"
		records.SequenceOwners["free_seq"] = "deploys"

		template, err := scratch.template(ctx, base)
		if err != nil {
			t.Fatal(err)
		}
		run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := run.close(); err != nil {
				t.Error(err)
			}
		}()
		if err := run.markBase(ctx, records, records); err != nil {
			t.Fatal(err)
		}

		s, err := run.openSession(ctx, false, "issues")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.finish(false) }()

		// Verify markable objects exclude column-owned sequences and extension members while
		// marking foreign tables, materialized views, domains, procedures, aggregates, and free sequences.
		objects, err := s.markable(nil)
		if err != nil {
			t.Fatal(err)
		}
		byKey := map[ownerObject]string{}
		for _, o := range objects {
			byKey[ownerObject{o.registry(), o.name}] = run.owner(o.owner)
		}
		for key, want := range map[ownerObject]string{
			{ownerTable, "items_remote"}:  "graph",
			{ownerView, "graph_rollup"}:   "graph",
			{ownerType, "edge_name"}:      "graph",
			{ownerFunction, "graph_proc"}: "graph",
			{ownerFunction, "graph_agg"}:  "graph",
			{ownerSequence, "free_seq"}:   "deploys",
		} {
			if got := byKey[key]; got != want {
				t.Errorf("markable[%+v] owner = %q, want %q", key, got, want)
			}
		}
		if _, present := byKey[ownerObject{ownerSequence, "graph_src_id_seq"}]; present {
			t.Errorf("column-owned sequence graph_src_id_seq must be excluded from markable")
		}
		// An extension's members are left out as well: btree_gin installs its functions in public.
		var extensionFunctions int
		if err := s.q().QueryRow(ctx, "select pg_catalog.count(*) from pg_catalog.pg_proc where proname = 'gin_extract_value_int2'").Scan(&extensionFunctions); err != nil || extensionFunctions == 0 {
			t.Fatalf("control: functions named gin_extract_value_int2 = %d, %v; want btree_gin's installed", extensionFunctions, err)
		}
		if _, present := byKey[ownerObject{ownerFunction, "gin_extract_value_int2"}]; present {
			t.Errorf("extension member gin_extract_value_int2 must be excluded from markable")
		}

		// Verify consolidated relationColumns distinguishes owned sequences, free sequences, and multi-column indexes.
		ownedSeq, err := s.relation(relation{name: "graph_src_id_seq"}, sequenceObject)
		if err != nil || ownedSeq.table == nil || ownedSeq.table.name.name != "graph_src" || ownedSeq.owner != "graph" {
			t.Errorf("owned sequence = %+v, %v; want table graph_src owned by graph", ownedSeq, err)
		}
		freeSeq, err := s.relation(relation{name: "free_seq"}, sequenceObject)
		if err != nil || !freeSeq.freeSequence() || freeSeq.owner != "deploys" {
			t.Errorf("free sequence = %+v, %v; want freeSequence owned by deploys", freeSeq, err)
		}
		idx, err := s.relation(relation{name: "graph_src_ab_idx"}, indexObject)
		if err != nil || idx.kind != indexObject || idx.table == nil || idx.table.name.name != "graph_src" || idx.owner != "graph" {
			t.Errorf("multi-column index = %+v, %v; want index on graph_src owned by graph", idx, err)
		}

		// Unqualified target uses current_schema(), temporary target uses pg_my_temp_schema().
		schema, held, err := s.createTarget(relation{name: "issues"}, false)
		if err != nil || schema != "public" || !held.found() || held.owner != "issues" {
			t.Errorf("unqualified public createTarget = (%q, %+v, %v)", schema, held, err)
		}
		schema, held, err = s.createTarget(relation{name: "temp_existing"}, true)
		if err != nil || schema != "pg_temp" || held.found() {
			t.Errorf("temp createTarget before temp schema = (%q, %+v, %v)", schema, held, err)
		}
		if err := s.exec("create temp table temp_existing (id int)"); err != nil {
			t.Fatal(err)
		}
		schema, held, err = s.createTarget(relation{name: "temp_existing"}, true)
		if err != nil || !strings.HasPrefix(schema, "pg_temp_") || !held.found() {
			t.Errorf("temp createTarget after temp table = (%q, %+v, %v)", schema, held, err)
		}
		schema, held, err = s.createTarget(relation{schema: "pg_temp", name: "temp_existing"}, false)
		if err != nil || !strings.HasPrefix(schema, "pg_temp_") || !held.found() {
			t.Errorf("pg_temp-qualified createTarget = (%q, %+v, %v)", schema, held, err)
		}

		// Explicit schemas (including quoted mixed-case) resolve directly without depending on current_schema().
		if err := s.exec("set local search_path = ''"); err != nil {
			t.Fatal(err)
		}
		schema, held, err = s.createTarget(relation{schema: "archive", name: "moved_t"}, false)
		if err != nil || schema != "archive" || !held.found() || held.owner != "issues" {
			t.Errorf("named archive createTarget with empty search_path = (%q, %+v, %v)", schema, held, err)
		}
		schema, held, err = s.createTarget(relation{schema: "MixedCase", name: "MyTable"}, false)
		if err != nil || schema != "MixedCase" || !held.found() || held.owner != "graph" {
			t.Errorf("quoted MixedCase createTarget = (%q, %+v, %v)", schema, held, err)
		}
		schema, held, err = s.createTarget(relation{schema: "MixedCase", name: "Absent"}, false)
		if err != nil || schema != "MixedCase" || held.found() {
			t.Errorf("absent MixedCase createTarget = (%q, %+v, %v)", schema, held, err)
		}
	})
}

// The read of a function's own search_path runs in the migration's session, so the catalog
// functions it calls are named as pg_catalog's: a function of public called starts_with, which a
// migration's path can put ahead of pg_catalog, must not stand in for the catalog's, or a body would
// be read under the session's path where the function sets its own.
func TestARoutineReadIgnoresAFunctionPutAheadOfPgCatalog(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	base := loadTestMigrations(t, map[string]string{"0001_shadow.up.sql": `
		create schema archive;
		create function public.starts_with(text, text) returns boolean language sql as $$ select false $$;
		create function public.own_path() returns int language sql set search_path = archive as $$ select 1 $$;`})
	records := recordSet(all, map[string]string{versionTable: "platform"})
	records.FunctionOwners["starts_with"] = "graph"
	records.FunctionOwners["own_path"] = "graph"
	ctx := context.Background()
	template, err := scratch.template(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := run.close(); err != nil {
			t.Error(err)
		}
	}()
	if err := run.markBase(ctx, records, records); err != nil {
		t.Fatal(err)
	}
	s, err := run.openSession(ctx, false, "graph")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.finish(false) }()
	if err := s.exec("set local search_path = public, pg_catalog"); err != nil {
		t.Fatal(err)
	}
	routines, err := s.functions(sqltree.FunctionName{Name: "own_path"})
	if err != nil || len(routines) != 1 || routines[0].searchPath != "archive" {
		t.Fatalf("own_path read with public ahead of pg_catalog = %+v, %v; want one routine whose search_path is %q", routines, err, "archive")
	}
}

// The trigger functions of an owner are the functions it owns that an enabled trigger on any table
// runs, each once: a disabled trigger's function, a function no trigger runs, another owner's
// function, and the triggers PostgreSQL makes for a foreign key are not among them.
func TestTriggerFunctionsAreTheOwnersFunctionsOfEnabledTriggers(t *testing.T) {
	t.Parallel()
	all := loadTestRecords(t)
	base := loadTestMigrations(t, map[string]string{"0001_triggers.up.sql": `
		create table items (id int primary key);
		create table item_children (id int, item int references items (id));
		create function items_fn() returns trigger language plpgsql as $$ begin return new; end $$;
		create function items_off_fn() returns trigger language plpgsql as $$ begin return new; end $$;
		create function items_other_fn() returns trigger language plpgsql as $$ begin return new; end $$;
		create function items_unused_fn() returns trigger language plpgsql as $$ begin return new; end $$;
		create trigger items_trg after insert on items for each row execute function items_fn();
		create constraint trigger items_ctrg after insert on item_children deferrable initially deferred for each row execute function items_fn();
		create trigger items_off after insert on items for each row execute function items_off_fn();
		alter table items disable trigger items_off;
		create trigger items_other after insert on items for each row execute function items_other_fn();`})
	records := recordSet(all, map[string]string{versionTable: "platform", "items": "issues", "item_children": "issues"})
	records.FunctionOwners["items_fn"] = "issues"
	records.FunctionOwners["items_off_fn"] = "issues"
	records.FunctionOwners["items_other_fn"] = "graph"
	records.FunctionOwners["items_unused_fn"] = "issues"
	ctx := context.Background()
	template, err := scratch.template(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	run, err := scratch.newRun(ctx, template, slices.Collect(maps.Keys(records.Owners)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := run.close(); err != nil {
			t.Error(err)
		}
	}()
	if err := run.markBase(ctx, records, records); err != nil {
		t.Fatal(err)
	}
	s, err := run.openSession(ctx, false, "issues")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.finish(false) }()
	for owner, want := range map[string][]string{
		"issues":   {"items_fn"},
		"graph":    {"items_other_fn"},
		"platform": nil,
	} {
		functions, err := s.triggerFunctions(owner)
		if err != nil {
			t.Fatalf("triggerFunctions(%q): %v", owner, err)
		}
		var got []string
		for _, r := range functions {
			got = append(got, r.name.name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("triggerFunctions(%q) = %v, want %v", owner, got, want)
		}
	}
	if err := s.exec("alter table items enable trigger items_off"); err != nil {
		t.Fatal(err)
	}
	functions, err := s.triggerFunctions("issues")
	if err != nil || len(functions) != 2 || functions[0].name.name != "items_fn" || functions[1].name.name != "items_off_fn" {
		t.Errorf("triggerFunctions(issues) after the trigger is enabled = %+v, %v; want items_fn and items_off_fn", functions, err)
	}
}
