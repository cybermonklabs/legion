package store

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

var updateContentRowSecurity = flag.Bool("update-content-row-security", false, "Write fixed content row-security migration SQL")

// TestContentRowSecurityMigrationMatchesRegistry compares each generated migration with what the registry renders.
func TestContentRowSecurityMigrationMatchesRegistry(t *testing.T) {
	migrations, err := RowSecurityContentMigrations()
	if err != nil {
		t.Fatal(err)
	}
	rendered := map[string]bool{}
	for _, migration := range migrations {
		path := "migrations/" + migration.Name + ".up.sql"
		rendered[path] = true
		matchContentMigration(t, path, migration.Up)
	}
	requireNoOtherContentFile(t, rendered)
	for _, stage := range []struct {
		name string
		up   func() (string, error)
		down func() (string, error)
	}{
		{"20261229080223_retained_document_revisions", RowSecurityDocumentRevisionsSQL, RowSecurityDocumentRevisionsDownSQL},
		{"20261229080225_issue_sessions_parent", func() (string, error) { return RowSecurityIssueSessionsSQL(beforeOnePlan(RowSecurityClasses)) }, RowSecurityIssueSessionsDownSQL},
		{"20261229080234_session_tuple_marks", func() (string, error) { return RowSecuritySessionTuplesSQL(beforeOnePlan(RowSecurityClasses)) }, func() (string, error) {
			if *updateContentRowSecurity {
				return rowSecuritySessionTuplesDownSQL(os.DirFS("."))
			}
			return RowSecuritySessionTuplesDownSQL()
		}},
		{"20261229080305_error_author_unmarked", RowSecurityErrorAuthorMarkSQL, RowSecurityErrorAuthorMarkDownSQL},
		{"20261230165500_node_changed_event_keys", RowSecurityNodeChangedSQL, RowSecurityNodeChangedDownSQL},
		{"20261231001709_document_blocks_left_to_fill", RowSecurityLeftToFillSQL, RowSecurityLeftToFillDownSQL},
		{"20261231060000_one_plan", RowSecurityOnePlanSQL, RowSecurityOnePlanDownSQL},
		{"20261231093547_role_failed_event_keys", RowSecurityRoleFailedSQL, RowSecurityRoleFailedDownSQL},
		{"20261231231143_primary_key_stamp_read", RowSecurityPrimaryKeyReadSQL, RowSecurityPrimaryKeyReadDownSQL},
	} {
		for _, direction := range []string{"up", "down"} {
			render := stage.up
			if direction == "down" {
				render = stage.down
			}
			sql, err := render()
			if err != nil {
				t.Fatal(err)
			}
			matchContentMigration(t, "migrations/"+stage.name+"."+direction+".sql", sql)
		}
	}
	rooms, err := RowSecurityDocumentRoomsSQL()
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, "migrations/20261229080306_doc_room_state_keys.up.sql", rooms)
	revisions, err := RowSecurityRoleHolderRevisionsSQL()
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, "migrations/20261229080300_role_holder_revision_keys.up.sql", revisions)
	matchCoverageStamps(t)
	matchIssueListStamps(t)
}

func matchContentMigration(t *testing.T, path, rendered string) {
	t.Helper()
	if *updateContentRowSecurity {
		if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	held, err := migrationFiles.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != rendered && !matchesWithoutDroppedTables(t, string(held), rendered) {
		writer, _, _ := strings.Cut(t.Name(), "/")
		t.Errorf("%s differs from its renderer. A migration that main holds is never written again: put the change into a new one. Only a file that no release has can be regenerated, with -run '^%s$' -update-content-row-security", path, writer)
	}
}

// droppedTables matches the name of each table that a migration drops, and the name of its stamp.
var droppedTables = sync.OnceValues(func() (*regexp.Regexp, error) {
	paths, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		return nil, err
	}
	drop := regexp.MustCompile(`(?im)^drop table public\.(\w+);`)
	var names []string
	for _, path := range paths {
		sql, err := migrationFiles.ReadFile(path)
		if err != nil {
			return nil, err
		}
		for _, dropped := range drop.FindAllStringSubmatch(string(sql), -1) {
			if _, stands := RowSecurityClasses[dropped[1]]; !stands {
				names = append(names, dropped[1])
			}
		}
	}
	return regexp.Compile(`\bpublic"?\."?(` + strings.Join(names, "|") + `)(_row_security_stamp)?\b`)
})

// matchesWithoutDroppedTables says whether a migration is its renderer's text but for the statements that name a table which
// a later migration drops: the registry has that table no more, and the file stays as it ran.
func matchesWithoutDroppedTables(t *testing.T, held, rendered string) bool {
	t.Helper()
	dropped, err := droppedTables()
	if err != nil {
		t.Fatal(err)
	}
	head := func(statement string) string {
		first, _, _ := strings.Cut(statement, "\n")
		return first
	}
	heads := map[string]bool{}
	written := slices.DeleteFunc(pgmigrate.Statements(held), func(statement string) bool {
		names := dropped.MatchString(statement)
		heads[head(statement)] = heads[head(statement)] || names
		return names
	})
	made := slices.DeleteFunc(pgmigrate.Statements(rendered), func(statement string) bool { return heads[head(statement)] })
	return slices.Equal(written, made)
}

func TestAMigrationMatchesItsRendererButForADroppedTable(t *testing.T) {
	t.Parallel()
	const held = "alter table public.repo_projects add a text;\nalter table public.issues add a text;\ncreate function public.f() as $$\nupdate public.repo_projects set a = '';\nupdate public.issues set a = '';\n$$;\n"
	const rendered = "alter table public.issues add a text;\ncreate function public.f() as $$\nupdate public.issues set a = '';\n$$;\n"
	for _, test := range []struct {
		name, held, rendered string
		want                 bool
	}{
		{"the registry has the table no more", held, rendered, true},
		{"another statement changed", held, strings.Replace(rendered, "issues add a", "issues add b", 1), false},
		{"another statement is gone", held, strings.Replace(rendered, "alter table public.issues add a text;\n", "", 1), false},
		{"the renderer writes one more", held, rendered + "alter table public.issues add b text;\n", false},
		{"no dropped table", rendered, strings.Replace(rendered, "set a", "set b", 1), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := matchesWithoutDroppedTables(t, test.held, test.rendered); got != test.want {
				t.Errorf("matches = %t, want %t", got, test.want)
			}
		})
	}
}

func requireNoOtherContentFile(t *testing.T, rendered map[string]bool) {
	t.Helper()
	var files fs.FS = migrationFiles
	if *updateContentRowSecurity {
		files = os.DirFS(".")
	}
	held, err := fs.Glob(files, "migrations/*_"+contentStampsAlone.Step+"*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range held {
		if rendered[path] {
			continue
		}
		if !*updateContentRowSecurity {
			t.Errorf("%s has no renderer. A migration that main holds stays: keep its renderer. Only a file that no release has can be removed, with -run '^%s$' -update-content-row-security", path, t.Name())
		} else if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func heldMigration(t *testing.T, path string) string {
	t.Helper()
	read := migrationFiles.ReadFile
	if *updateContentRowSecurity {
		read = os.ReadFile
	}
	held, err := read(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(held)
}

func matchCoverageStamps(t *testing.T) {
	t.Helper()
	const path = "migrations/20261229080224_retained_search_maintenance.up.sql"
	written, _, found := strings.Cut(heldMigration(t, path), "create or replace function public.search_coverage_issues_row_security_stamp()")
	if !found {
		t.Fatalf("%s has no coverage stamper", path)
	}
	stamp, err := beforeOnePlan(RowSecurityClasses).stampSQL("search_coverage_issues")
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, path, written+stamp)
}

func matchIssueListStamps(t *testing.T) {
	t.Helper()
	const path = "migrations/20261229080235_issue_list_and_run_security.up.sql"
	written, _, found := strings.Cut(heldMigration(t, path), "create or replace function public.issues_never_appended_row_security_stamp()")
	if !found {
		t.Fatalf("%s has no stamp of issues_never_appended", path)
	}
	written, _, _ = strings.Cut(written, "lock table ")
	for _, table := range []string{"issues_never_appended", "workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports"} {
		stamp, err := beforeOnePlan(RowSecurityClasses).stampSQL(table)
		if err != nil {
			t.Fatal(err)
		}
		written += stamp
	}
	matchContentMigration(t, path, triggersAtOnce(written))
}

// TestContentMigrationColumnsPrecedeStampers: a stamp reads the columns of other tables too, so each of them has to be there
// before the first stamp is.
func TestContentMigrationColumnsPrecedeStampers(t *testing.T) {
	migrations, err := RowSecurityContentMigrations()
	if err != nil {
		t.Fatal(err)
	}
	first := slices.IndexFunc(migrations, func(migration RowSecurityMigration) bool {
		return strings.Contains(migration.Up, "_row_security_stamp() returns trigger")
	})
	if first < 0 {
		t.Fatal("no rendered file has a stamper")
	}
	columns, err := fs.Glob(migrationFiles, "migrations/*_content_columns_*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("no file adds the protection columns")
	}
	for _, path := range columns {
		if stamps := "migrations/" + migrations[first].Name; path > stamps {
			t.Errorf("%s adds a protection column after %s, whose stampers can read it", path, stamps)
		}
	}
}

// TestTheReleaseBeforeWritesAfterEachFileOfTheStamps: its servers write while the files are applied, and they name no
// key. From the file with the triggers on, a new row and a changed older one get the project of their issue.
func TestTheReleaseBeforeWritesAfterEachFileOfTheStamps(t *testing.T) {
	const first, triggers = 20261229080204, 20261229080211
	last := migrationBefore(t, first)
	database := openMigratedTestStore(t, last)
	seedContentProjects(t, database)
	write := func(body string) {
		changeRow(t, database, `insert into messages (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', $1)`, body)
		changeRow(t, database, `insert into comments (issue_key, author, body) values ('KEYCASE-2', '{"kind":"user","id":"dave"}', $1)`, body)
	}
	keys := func(body string) string {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(m.project_key, 'none') || ' ' || coalesce(c.project_key, 'none')
			from messages m join comments c using (body) where body = $1`, body).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	write("older")
	for _, migration := range shippedMigrations(t) {
		if migration.Version < first {
			continue
		}
		migrateAbove(t, database, last, migration.Version)
		last = migration.Version
		write(migration.Name)
		changeRow(t, database, `update messages set edited_at = now() where body = 'older'`)
		changeRow(t, database, `update comments set edited_at = now() where body = 'older'`)
		want := "none none"
		if migration.Version >= triggers {
			want = "SEEDA SEEDB"
		}
		for _, body := range []string{migration.Name, "older"} {
			if held := keys(body); held != want {
				t.Errorf("after %s the message and the comment %q hold %s, want %s", migration.Name, body, held, want)
			}
		}
	}
}

func TestContentRowSecurityDownFilesRestoreTheirPredecessors(t *testing.T) {
	migrations := shippedMigrations(t)
	ladder := newDownFileLadder(t, migrations)
	for index, migration := range migrations {
		if migration.Version < 20261229080223 || migration.Version > 20261229080225 || migration.DownName == "" {
			continue
		}
		t.Run(fmt.Sprint(migration.Version), func(t *testing.T) {
			ran, failures := checkDownFiles(t, t.Context(), migrations, ladder, index, index+1)
			if len(ran) != 1 {
				t.Errorf("ran %v, want %s", ran, migration.DownName)
			}
			for _, failure := range failures {
				t.Error(failure)
			}
		})
	}
}

// TestAContentFileOfOneTableHoldsNoOtherWhileItWaits: a file that waits for a reader of its table must stop nobody at
// another table meanwhile.
func TestAContentFileOfOneTableHoldsNoOtherWhileItWaits(t *testing.T) {
	const comments = "20261229080039_content_columns_comments"
	columns := RowSecurityMigration{Name: comments, Up: heldMigration(t, "migrations/"+comments+".up.sql")}
	for _, migration := range []RowSecurityMigration{columns} {
		t.Run(migration.Name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			database := openEmptyTestStore(t)
			seed := fstest.MapFS{"migrations/0001_comments.up.sql": {Data: []byte(
				"create table public.comments (id text primary key); insert into comments values ('kept');")}}
			if err := database.migrate(ctx, seed); err != nil {
				t.Fatal(err)
			}
			reader, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Rollback(context.WithoutCancel(ctx))
			if _, err := reader.Exec(ctx, "select from public.comments"); err != nil {
				t.Fatal(err)
			}
			seed["migrations/"+migration.Name+".up.sql"] = &fstest.MapFile{Data: []byte(migration.Up)}
			done := make(chan struct{})
			var migrated error
			go func() {
				defer close(done)
				migrated = database.migrate(ctx, seed)
			}()
			defer func() { cancel(); <-done }()
			testwait.Until(t, "the migration to wait for the reader", func() (bool, bool) {
				select {
				case <-done:
					t.Fatalf("the migration did not wait for the reader: %v", migrated)
				default:
				}
				var waits bool
				var held []string
				if err := database.Pool.QueryRow(ctx, `with here as (
						select * from pg_locks where locktype = 'relation' and database = (select oid from pg_database where datname = current_database())
					), waiting as (
						select pid from here where relation = 'public.comments'::regclass and mode = 'AccessExclusiveLock' and not granted
					)
					select exists (select from waiting), array(select here.relation::regclass || ' ' || here.mode from here join waiting using (pid)
						where here.granted and here.mode in ('ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'))`).Scan(&waits, &held); err != nil {
					t.Fatal(err)
				}
				if len(held) != 0 {
					t.Fatalf("the migration holds %v while it waits", held)
				}
				return waits, waits
			})
			if err := reader.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the migration to finish after the reader", done)
			if migrated != nil {
				t.Fatal(migrated)
			}
		})
	}
}
