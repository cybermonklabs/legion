package store

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

var updateContentRowSecurity = flag.Bool("update-content-row-security", false, "Write fixed content row-security migration SQL")
var updateJoinedRowSecurity = flag.Bool("update-joined-row-security", false, "Write the joined row-security migrations, and no migration below them")
var updateRepositoryRowSecurity = flag.Bool("update-repository-row-security", false, "Write the row-security migrations of repositories' rows, and no migration below them")
var updateRepositoryEventSecurity = flag.Bool("update-repository-event-security", false, "Write the row-security migrations of the events that copy repositories' rows, and no migration below them")

func TestJoinedRowSecurityMigrationsMatchTheRegistry(t *testing.T) {
	migrations, err := RowSecurityJoinedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	landed, err := LandedCommitsMigration()
	if err != nil {
		t.Fatal(err)
	}
	requireRenderedMigrations(t, append(migrations, ItemValueLockMigration(), landed), *updateJoinedRowSecurity, "-update-joined-row-security")
}

func TestRepositoryRowSecurityMigrationsMatchTheRegistry(t *testing.T) {
	requireRenderedMigrations(t, RowSecurityRepositoryRowMigrations(), *updateRepositoryRowSecurity, "-update-repository-row-security")
}

func TestRepositoryEventSecurityMigrationsMatchTheRegistry(t *testing.T) {
	requireRenderedMigrations(t, RowSecurityRepositoryEventMigrations(), *updateRepositoryEventSecurity, "-update-repository-event-security")
}

func requireRenderedMigrations(t *testing.T, migrations []RowSecurityMigration, update bool, argument string) {
	t.Helper()
	for _, migration := range migrations {
		for direction, rendered := range map[string]string{"up": migration.Up, "down": migration.Down} {
			path := "migrations/" + migration.Name + "." + direction + ".sql"
			if update {
				if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			held, err := migrationFiles.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(held) != rendered {
				t.Errorf("%s differs from its renderer; write it with -run '^%s$' %s", path, t.Name(), argument)
			}
		}
	}
}

func TestTheMigrationsLeaveTheJoinedRegistrysObjects(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	defined := func() map[string]string {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `
			select p.oid::regprocedure::text, concat_ws(' ', pg_get_functiondef(p.oid), p.proacl::text)
			from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind = 'f'
			union all
			select t.tgname || ' on ' || t.tgrelid::regclass::text, pg_get_triggerdef(t.oid) || ' ' || t.tgenabled::text
			from pg_trigger t where not t.tgisinternal`)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string]string{}
		var name, definition string
		if _, err := pgx.ForEachRow(rows, []any{&name, &definition}, func() error {
			held[name] = definition
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	installed, _, err := installedObjects(migrationFiles, "3")
	if err != nil {
		t.Fatal(err)
	}
	names, texts, err := registryObjects()
	if err != nil {
		t.Fatal(err)
	}
	var registry strings.Builder
	for _, name := range names {
		registry.WriteString(texts[name] + installed[name].altered)
	}
	migrated := defined()
	changeRow(t, database, registry.String())
	for name, definition := range defined() {
		if migrated[name] != definition {
			t.Errorf("the migrations leave another %s than the registry's", name)
		}
	}
}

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
	policies, err := RowSecurityPolicyMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range policies {
		path := "migrations/" + migration.Name + ".up.sql"
		rendered[path] = true
		matchContentMigration(t, path, migration.Up)
	}
	requireNoOtherContentFile(t, rendered)
	matchContentMigration(t, "migrations/20261229080405_search_records_policies.up.sql", RowSecuritySearchPoliciesSQL())
	for _, stage := range []struct {
		name string
		up   func() (string, error)
		down func() (string, error)
	}{
		{"20261229080223_retained_document_revisions", RowSecurityDocumentRevisionsSQL, RowSecurityDocumentRevisionsDownSQL},
		{"20261230220010_graph_source_locks", func() (string, error) { return RowSecurityGraphLocksSQL(RowSecurityClasses) }, func() (string, error) {
			return "drop function " + graphSourceLockIdentity + ";\n", nil
		}},
		{"20261229080225_issue_sessions_parent", func() (string, error) { return RowSecurityIssueSessionsSQL(contentFinalRegistry()) }, RowSecurityIssueSessionsDownSQL},
		{"20261229080234_session_tuple_marks", func() (string, error) { return RowSecuritySessionTuplesSQL(contentFinalRegistry()) }, func() (string, error) {
			if *updateContentRowSecurity {
				return rowSecuritySessionTuplesDownSQL(os.DirFS("."))
			}
			return RowSecuritySessionTuplesDownSQL()
		}},
		{"20261229080305_error_author_unmarked", RowSecurityErrorAuthorMarkSQL, RowSecurityErrorAuthorMarkDownSQL},
		{"20261229080307_check_result_supersession_keys", RowSecuritySupersessionsSQL, RowSecuritySupersessionsDownSQL},
		{"20261229080525_missing_issue_names", func() (string, error) { return RowSecurityIssueNamesSQL(RowSecurityClasses) }, func() (string, error) {
			return RowSecurityIssueNamesDownSQL(RowSecurityClasses)
		}},
		{"20261229080519_content_key_lookups", func() (string, error) { return RowSecurityKeyLookupSQL(RowSecurityClasses) }, func() (string, error) {
			return RowSecurityKeyLookupDownSQL(), nil
		}},
		{"20261230165500_node_changed_event_keys", RowSecurityNodeChangedSQL, RowSecurityNodeChangedDownSQL},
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
	matchOtherPolicies(t)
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
	if string(held) != rendered {
		writer, _, _ := strings.Cut(t.Name(), "/")
		t.Errorf("%s differs from its renderer. A migration that main holds is never written again: put the change into a new one. Only a file that no release has can be regenerated, with -run '^%s$' -update-content-row-security", path, writer)
	}
}

func requireNoOtherContentFile(t *testing.T, rendered map[string]bool) {
	t.Helper()
	var files fs.FS = migrationFiles
	if *updateContentRowSecurity {
		files = os.DirFS(".")
	}
	var held []string
	for _, step := range []string{contentStampsAlone.Step, contentPolicies.Step} {
		found, err := fs.Glob(files, "migrations/*_"+step+"*.up.sql")
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, found...)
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
	stamp, err := contentFinalRegistry().stampSQL("search_coverage_issues")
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
		stamp, err := RowSecurityClasses.stampSQL(table)
		if err != nil {
			t.Fatal(err)
		}
		written += stamp
	}
	matchContentMigration(t, path, triggersAtOnce(written))
}

// otherPoliciesTables are the tables whose policies came after the busy ones and those of content_policy_other.
var otherPoliciesTables = []string{
	"duty_lease_generations",
	"issue_folds",
	"issue_last_event",
	"issues_never_appended",
	"outbox_role_undelivered_notes",
	"search_builtin_ranking",
	"workflow_run_launch_seals",
	"workflow_run_launches",
	"workflow_run_reports",
}

func matchOtherPolicies(t *testing.T) {
	t.Helper()
	for path, tables := range map[string][]string{
		"migrations/20261229080524_other_policies.up.sql":               otherPoliciesTables,
		"migrations/20261230225800_file_text_search_owed_closed.up.sql": {"file_text_search_owed"},
	} {
		var policies strings.Builder
		for _, table := range tables {
			policy, err := rowSecurityPolicySQL(RowSecurityClasses, table)
			if err != nil {
				t.Fatal(err)
			}
			policies.WriteString(policy)
		}
		matchContentMigration(t, path, RowSecurityClasses.readsStopped(contentPolicies.Wait, tables, policies.String()))
	}
}

// TestContentMigrationColumnsPrecedeStampers: a stamp reads the columns of other tables too, so each of them has to be there
// before the first stamp is.
// TestEveryStagesColumnsPrecedeTheJoinedStamps: the joined stage alone installs the stamps of the repositories' rows, and
// each reads the columns of every one of them.
func TestEveryStagesColumnsPrecedeTheJoinedStamps(t *testing.T) {
	t.Parallel()
	const stamp = "_row_security_stamp() returns trigger"
	repositories, err := RowSecurityRepositoryColumnMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for stage, migrations := range map[string][]RowSecurityMigration{
		"repository columns": repositories, "repository events": RowSecurityRepositoryEventMigrations(),
	} {
		columns := false
		for _, migration := range migrations {
			adds := strings.Contains(migration.Up, "add column ")
			if adds && migration.Name >= joinedFunctions {
				t.Errorf("%s adds a protection column after a stamper can read it", migration.Name)
			}
			if strings.Contains(migration.Up, stamp) {
				t.Errorf("%s installs a stamper before the joined stage", migration.Name)
			}
			columns = columns || adds
		}
		if !columns {
			t.Errorf("control: the %s stage adds no column", stage)
		}
	}
	joined, err := RowSecurityJoinedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(joined) == 0 || joined[0].Name != joinedFunctions || !strings.Contains(joined[0].Up, stamp) {
		t.Errorf("control: the joined stage installs no stamper")
	}
}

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

const viewerFunctionTables = `create table public.projects (key text primary key, visibility text not null default 'public');
	create table public.project_privacy_preparations (project_key text, revision integer, state text);
	`

func TestContentMigrationSkipsOnlyRetirableRelations(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	changeRow(t, database, `create table public.retention_parent (id text);
		create table public.required_content (id text)`)
	classes := RowSecurityList{
		"retention_parent": {Class: RowSecurityServer},
		"retired_content":  {Class: RowSecurityServer, Retirable: true, PartitionOf: "retention_parent"},
		"required_content": {Class: RowSecurityServer},
	}
	for _, name := range []string{"retired_content", "required_content"} {
		sql, err := rowSecurityPolicySQL(classes, name)
		if err != nil {
			t.Fatal(err)
		}
		if name == "required_content" {
			changeRow(t, database, "drop table public.required_content")
		}
		_, err = database.Pool.Exec(ctx, sql)
		if name == "retired_content" && err != nil {
			t.Fatalf("retired partition prevents rollout: %v", err)
		}
		if name == "required_content" && !ReadSQLState(err).Is("42P01") {
			t.Fatalf("missing required table = %v, want SQLSTATE 42P01", err)
		}
	}
	changeRow(t, database, viewerFunctionTables)
	for _, name := range []string{"20261225163000_request_roles.up.sql", "20261225163001_viewer_functions.up.sql"} {
		body, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, string(body))
	}
	changeRow(t, database, "create table public.retired_content (id text)")
	present, err := rowSecurityPolicySQL(classes, "retired_content")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, present)
	var enabled bool
	if err := database.Pool.QueryRow(ctx, `select relrowsecurity and exists (select from pg_policy where polrelid = pg_class.oid)
		from pg_class where oid = 'public.retired_content'::regclass`).Scan(&enabled); err != nil || !enabled {
		t.Fatalf("present retirable relation enabled with policies = %t (%v), want true", enabled, err)
	}
	changeRow(t, database, "drop table public.retired_content")
	changeRow(t, database, "drop table public.retention_parent")
	sql, err := rowSecurityPolicySQL(classes, "retired_content")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, sql); !ReadSQLState(err).Is("42P01") {
		t.Fatalf("retired partition without its required parent = %v, want SQLSTATE 42P01", err)
	}
}

func TestContentMigrationBoundariesKeepOlderWritesAndNeverBroadenReads(t *testing.T) {
	database := openMigratedTestStore(t, 20261229080301)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ('e7000000-0000-4000-8000-000000000001', 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'original text')`)
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ('e7000000-0000-4000-8000-000000000002', 'KEYCASE-2', '{"kind":"user","id":"dave"}', 'original text')`)
	viewers := []Viewer{{}, {Open: true, Person: "carol"}, {Person: "carol", Sees: []string{"SEEDA"}}}
	previous := make([][]string, len(viewers))
	read := func(viewer Viewer) []string {
		t.Helper()
		var visible []string
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), "set local role dispatch_app"); err != nil {
				return err
			}
			if err := SetViewer(t.Context(), tx, viewer); err != nil {
				return err
			}
			return tx.QueryRow(t.Context(), `select array(
				select 'message' from messages where id = 'e7000000-0000-4000-8000-000000000001'
				union all select 'comment' from comments where id = 'e7000000-0000-4000-8000-000000000002'
				order by 1)`).Scan(&visible)
		}); err != nil {
			t.Fatal(err)
		}
		return visible
	}
	for index, viewer := range viewers {
		previous[index] = read(viewer)
	}
	for _, migration := range shippedMigrations(t) {
		if migration.Version <= 20261229080301 || migration.Version > 20261229080502 {
			continue
		}
		t.Run(migration.Name, func(t *testing.T) {
			if err := database.applyMigration(t.Context(), shippedMigrations(t), migration); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `insert into messages (issue_key, author, body)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'older writer')`)
			changeRow(t, database, `insert into comments (issue_key, author, body)
				values ('KEYCASE-2', '{"kind":"user","id":"dave"}', 'older writer')`)
			changeRow(t, database, `update messages set body = body || ' updated'
				where id = 'e7000000-0000-4000-8000-000000000001'`)
			changeRow(t, database, `update comments set body = body || ' updated'
				where id = 'e7000000-0000-4000-8000-000000000002'`)
			for index, viewer := range viewers {
				visible := read(viewer)
				for _, row := range visible {
					if !slices.Contains(previous[index], row) {
						t.Errorf("viewer %+v gained %s across %s", viewer, row, migration.Name)
					}
				}
				previous[index] = visible
			}
		})
	}
	if limited := previous[2]; !slices.Equal(limited, []string{"message"}) {
		t.Errorf("after the last policy file the limited member of SEEDA reads %q, want the message of SEEDA alone", limited)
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
