package store

import (
	"context"
	"crypto/sha256"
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
var groupServerRowSecurityOutput = flag.String("group-server-row-security-output", "", "Write the server-only session-group conversion SQL beside canonical stage generation")

// TestContentRowSecurityMigrationMatchesRegistry compares each generated migration with what the registry renders.
func TestContentRowSecurityMigrationMatchesRegistry(t *testing.T) {
	migrations, err := RowSecurityContentMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if *groupServerRowSecurityOutput != "" {
		if !*updateContentRowSecurity {
			t.Fatal("group conversion output requires the canonical update-content-row-security run")
		}
		for _, name := range []string{"delivery_session_groups", "delivery_session_group_members"} {
			table, found := RowSecurityClasses[name]
			if !found || table.Class != RowSecurityServer || len(table.Parents) != 0 || table.Owner != "" || table.Source {
				t.Fatalf("%s is not the canonical server-only group class", name)
			}
		}
		sql, err := RowSecuritySQL(RowSecurityClasses, []string{"delivery_session_group_members"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(*groupServerRowSecurityOutput, []byte(sql), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("group conversion %s sha256:%x", *groupServerRowSecurityOutput, sha256.Sum256([]byte(sql)))
	}
	live, err := RowSecurityLiveMigrations()
	if err != nil {
		t.Fatal(err)
	}
	migrations = append(migrations, live...)
	graph, err := RowSecurityGraphMigrations()
	if err != nil {
		t.Fatal(err)
	}
	migrations = append(migrations, graph...)
	initialGraph, err := RowSecurityGraphKeyMigrations()
	if err != nil {
		t.Fatal(err)
	}
	migrations = append(migrations, initialGraph...)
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
		{"20261226000502_retained_document_revisions", RowSecurityDocumentRevisionsSQL, RowSecurityDocumentRevisionsDownSQL},
		{"20261226000504_issue_sessions_parent", func() (string, error) { return RowSecurityIssueSessionsSQL(RowSecurityClasses) }, RowSecurityIssueSessionsDownSQL},
		{"20261227043000_session_tuple_marks", func() (string, error) { return RowSecuritySessionTuplesSQL(RowSecurityClasses) }, func() (string, error) {
			if *updateContentRowSecurity {
				return rowSecuritySessionTuplesDownSQL(os.DirFS("."))
			}
			return RowSecuritySessionTuplesDownSQL()
		}},
		{"20261227064932_graph_source_locks", func() (string, error) { return RowSecurityGraphLocksSQL(RowSecurityClasses) }, func() (string, error) {
			return "drop function " + graphSourceLockIdentity + ";\n", nil
		}},
		{"20261227140000_content_key_lookups", func() (string, error) { return RowSecurityKeyLookupSQL(RowSecurityClasses) }, func() (string, error) {
			return RowSecurityKeyLookupDownSQL(), nil
		}},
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
	matchCoverageStamps(t)
	matchIssueListStamps(t)
	matchIssueListPolicies(t)
	searchPolicies, err := RowSecuritySearchPoliciesSQL()
	if err != nil {
		t.Fatal(err)
	}
	const searchPath = "migrations/20261225192310_search_records_row_security.up.sql"
	search := heldMigration(t, searchPath)
	start := strings.Index(search, "alter table public.search_records enable row level security;")
	if start == -1 {
		start = strings.Index(search, `alter table "public"."search_records" enable row level security;`)
	}
	if start == -1 {
		t.Fatal("specialized search migration has no policy boundary")
	}
	wanted := search[:start] + searchPolicies
	if *updateContentRowSecurity {
		if err := os.WriteFile(searchPath, []byte(wanted), 0o644); err != nil {
			t.Fatal(err)
		}
	} else if search != wanted {
		t.Fatal("fixed search-record policies differ from the canonical renderer; render them with -update-content-row-security")
	}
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
		t.Errorf("%s differs from its renderer; regenerate with -run '^%s$' -update-content-row-security", path, writer)
	}
}

// requireNoOtherContentFile finds a file of a content stage that the registry no longer renders, such as the one of a table
// that left busy_tables.txt.
func requireNoOtherContentFile(t *testing.T, rendered map[string]bool) {
	t.Helper()
	var files fs.FS = migrationFiles
	if *updateContentRowSecurity {
		files = os.DirFS(".")
	}
	for _, step := range []string{contentColumns.Step, contentStampsAlone.Step, contentPolicies.Step, "content_reader_columns"} {
		held, err := fs.Glob(files, "migrations/*_"+step+"*.up.sql")
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range held {
			if rendered[path] {
				continue
			}
			if !*updateContentRowSecurity {
				t.Errorf("%s has no renderer; remove it with -run '^%s$' -update-content-row-security", path, t.Name())
			} else if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// referenceCountTables are read by the kept counts of references (refs.QueueAskBacklinkCounts).
var referenceCountTables = []string{
	"artifacts", "ask_block_refs", "ask_blocks", "block_refs", "comment_block_refs", "comment_blocks",
	"document_blocks", "graph_nodes", "graph_tuples", "message_block_refs", "message_blocks", "refs",
}

// TestTheReferencesAreCountedAgainAfterTheLastNewColumn: the worker keeps no count that it took from other columns.
func TestTheReferencesAreCountedAgainAfterTheLastNewColumn(t *testing.T) {
	t.Parallel()
	const first, past = 20261225192430, 20261225193554
	before := migrationBefore(t, first)
	database := openMigratedTestStore(t, before)
	columns := `select count(*) from pg_catalog.pg_attribute where attnum > 0
		and attrelid = any(array(select to_regclass('public.' || name) from unnest(array[` + QuoteLiterals(referenceCountTables) + `]) name))`
	read := func(statement string) (count int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), statement).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	changed, pending := "", 0
	for _, migration := range shippedMigrations(t) {
		if migration.Version <= before || migration.Version >= past {
			continue
		}
		held := read(columns)
		migrateAbove(t, database, before, migration.Version)
		before = migration.Version
		if read(columns) != held {
			changed, pending = migration.Name, read(`select coalesce(max(id), 0) from backlink_pending`)
		}
	}
	if changed == "" {
		t.Fatal("no migration adds a column to a counted table, so nothing was compared")
	}
	if read(fmt.Sprintf(`select count(*) from backlink_pending where kind = 'everything' and id > %d`, pending)) == 0 {
		t.Errorf("%s adds the last new column to a counted table, and no later file has the references counted again", changed)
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
	const path = "migrations/20261226000503_retained_search_maintenance.up.sql"
	written, _, found := strings.Cut(heldMigration(t, path), "create or replace function public.search_coverage_issues_row_security_stamp()")
	if !found {
		t.Fatalf("%s has no coverage stamper", path)
	}
	stamp, err := RowSecurityClasses.stampSQL("search_coverage_issues")
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, path, written+stamp)
}

func matchIssueListStamps(t *testing.T) {
	t.Helper()
	const path = "migrations/20261227153100_issue_list_and_run_security.up.sql"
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

func matchIssueListPolicies(t *testing.T) {
	t.Helper()
	for name, tables := range map[string][]string{
		"20261227153101_issue_folds_policy":           {"issue_folds"},
		"20261227153102_issue_last_event_policy":      {"issue_last_event"},
		"20261227153103_issues_never_appended_policy": {"issues_never_appended"},
		"20261227153104_workflow_run_policies":        {"workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports"},
	} {
		path := "migrations/" + name + ".up.sql"
		header, _, found := strings.Cut(heldMigration(t, path), "set local lock_timeout")
		if !found {
			t.Fatalf("%s bounds no lock", path)
		}
		var policies strings.Builder
		for _, table := range tables {
			policy, err := rowSecurityPolicySQL(RowSecurityClasses, table)
			if err != nil {
				t.Fatal(err)
			}
			policies.WriteString(policy)
		}
		matchContentMigration(t, path, header+RowSecurityClasses.readsStopped(contentPolicies.Wait, tables, policies.String()))
	}
}

func TestContentMigrationColumnsPrecedeStampers(t *testing.T) {
	migrations, err := RowSecurityContentMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var columns, stampers bool
	for _, migration := range migrations {
		adds := strings.Contains(migration.Up, " add column ")
		stamps := strings.Contains(migration.Up, "_row_security_stamp() returns trigger")
		if adds && stampers {
			t.Fatalf("%s adds a protection column after a stamper can read it", migration.Name)
		}
		columns = columns || adds
		if stamps && !columns {
			t.Fatalf("%s installs a stamper before any protection columns", migration.Name)
		}
		stampers = stampers || stamps
	}
	if !columns || !stampers {
		t.Fatalf("rendered columns=%t stampers=%t, want both stages", columns, stampers)
	}
}

func TestLiveMigrationColumnsPrecedeStampers(t *testing.T) {
	migrations, err := RowSecurityLiveMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var columns, stampers bool
	for _, migration := range migrations {
		adds := strings.Contains(migration.Up, " add column ")
		stamps := strings.Contains(migration.Up, "_row_security_stamp() returns trigger")
		if adds && stampers {
			t.Fatalf("%s adds a live-source column after a stamper can read it", migration.Name)
		}
		columns = columns || adds
		if stamps && !columns {
			t.Fatalf("%s installs a stamper before any live-source columns", migration.Name)
		}
		stampers = stampers || stamps
	}
	if !columns || !stampers {
		t.Fatalf("rendered live columns=%t stampers=%t, want both stages", columns, stampers)
	}
}

func TestGraphMigrationColumnsPrecedeStampers(t *testing.T) {
	migrations, err := RowSecurityGraphMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var columns, stampers bool
	for _, migration := range migrations {
		adds := strings.Contains(migration.Up, " add column ")
		stamps := strings.Contains(migration.Up, "_row_security_stamp() returns trigger")
		if adds && stampers {
			t.Fatalf("%s adds a graph column after a stamper can read it", migration.Name)
		}
		columns = columns || adds
		if stamps && !columns {
			t.Fatalf("%s installs a stamper before any graph columns", migration.Name)
		}
		stampers = stampers || stamps
	}
	if !columns || !stampers {
		t.Fatalf("rendered graph columns=%t stampers=%t, want both stages", columns, stampers)
	}
}

func TestGraphKeyMigrationPrefixesPreserveEarlierWriters(t *testing.T) {
	database := openMigratedTestStore(t, 20261225192310)
	for _, migration := range shippedMigrations(t) {
		if migration.Version <= 20261225192310 || migration.Version > 20261225192327 {
			continue
		}
		t.Run(migration.Name, func(t *testing.T) {
			if err := database.applyMigration(t.Context(), shippedMigrations(t), migration); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('note', gen_random_uuid()::text, 'note', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`)
		})
	}
}

func TestGraphKeyMigrationMatchesRegistry(t *testing.T) {
	migrations, err := RowSecurityGraphKeyMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		held, err := migrationFiles.ReadFile("migrations/" + migration.Name + ".up.sql")
		if err != nil {
			t.Fatal(err)
		}
		if string(held) != migration.Up {
			t.Errorf("%s differs from its graph key renderer", migration.Name)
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
	database := openMigratedTestStore(t, 20261225192310)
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
		if migration.Version <= 20261225192310 || migration.Version > 20261225194000 {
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
}

func TestContentRowSecurityDownFilesRestoreTheirPredecessors(t *testing.T) {
	migrations := shippedMigrations(t)
	ladder := newDownFileLadder(t, migrations)
	for index, migration := range migrations {
		if migration.Version < 20261226000502 || migration.Version > 20261226000504 || migration.DownName == "" {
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
	rendered, err := RowSecurityContentMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var columns, policy RowSecurityMigration
	for _, migration := range rendered {
		switch {
		case strings.HasSuffix(migration.Name, "_columns_comments"):
			columns = migration
		case strings.HasSuffix(migration.Name, "_policy_comments"):
			policy = migration
		}
	}
	if columns.Name == "" || policy.Name == "" {
		t.Fatal("comments has no isolated column and policy migrations")
	}
	for _, migration := range []RowSecurityMigration{columns, policy} {
		t.Run(migration.Name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			database := openEmptyTestStore(t)
			seed := fstest.MapFS{"migrations/0001_comments.up.sql": {Data: []byte(viewerFunctionTables +
				"create table public.comments (id text primary key); insert into comments values ('kept');")}}
			for _, name := range []string{"20261225163000_request_roles.up.sql", "20261225163001_viewer_functions.up.sql"} {
				body, err := migrationFiles.ReadFile("migrations/" + name)
				if err != nil {
					t.Fatal(err)
				}
				seed["migrations/"+name] = &fstest.MapFile{Data: body}
			}
			if err := database.migrate(ctx, seed); err != nil {
				t.Fatal(err)
			}
			if migration.Name == policy.Name {
				changeRow(t, database, columns.Up)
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
