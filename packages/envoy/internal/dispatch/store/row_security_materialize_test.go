package store

import (
	"context"
	"crypto/sha256"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

var updateContentRowSecurity = flag.Bool("update-content-row-security", false, "Write fixed content row-security migration SQL")
var groupServerRowSecurityOutput = flag.String("group-server-row-security-output", "", "Write the server-only session-group conversion SQL beside canonical stage generation")
var updateJoinedRowSecurity = flag.Bool("update-joined-row-security", false, "Write the joined row-security migrations, and no migration below them")
var updateRepositoryRowSecurity = flag.Bool("update-repository-row-security", false, "Write the row-security migrations of repositories' rows, and no migration below them")
var updateRepositoryEventSecurity = flag.Bool("update-repository-event-security", false, "Write the row-security migrations of the events that copy repositories' rows, and no migration below them")
var updateMainTableSecurity = flag.Bool("update-main-table-security", false, "Write the row-security migrations of the issue lists, the workflow runs and the built-in search, and no migration below them")

func TestJoinedRowSecurityMigrationsMatchTheRegistry(t *testing.T) {
	migrations, err := RowSecurityJoinedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	requireRenderedMigrations(t, migrations, *updateJoinedRowSecurity, "-update-joined-row-security")
}

func TestRepositoryRowSecurityMigrationsMatchTheRegistry(t *testing.T) {
	migrations, err := RowSecurityRepositoryRowMigrations()
	if err != nil {
		t.Fatal(err)
	}
	requireRenderedMigrations(t, migrations, *updateRepositoryRowSecurity, "-update-repository-row-security")
}

func TestRepositoryEventSecurityMigrationsMatchTheRegistry(t *testing.T) {
	migrations, err := RowSecurityRepositoryEventMigrations()
	if err != nil {
		t.Fatal(err)
	}
	requireRenderedMigrations(t, migrations, *updateRepositoryEventSecurity, "-update-repository-event-security")
}

func TestMainTableSecurityMigrationsMatchTheRegistry(t *testing.T) {
	migrations, err := RowSecurityMainTableMigrations()
	if err != nil {
		t.Fatal(err)
	}
	requireRenderedMigrations(t, migrations, *updateMainTableSecurity, "-update-main-table-security")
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
	names, texts, err := joinedObjects(RowSecurityClasses)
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

var joinedRegistryObjects = sync.OnceValues(func() (map[string]string, error) {
	_, texts, err := joinedObjects(RowSecurityClasses)
	return texts, err
})

// requireStageMigration holds a stage's file to its renderer. A database may have run the file, so where the renderer has
// changed a function since, the file stays and a later migration must leave the registry's text of that function.
func requireStageMigration(t *testing.T, path, held, rendered string) {
	t.Helper()
	if held == rendered {
		return
	}
	heldAround, _, heldTexts := createdObjects(held)
	around, _, texts := createdObjects(rendered)
	if heldAround != around {
		t.Errorf("%s differs from its renderer outside its functions and triggers", path)
	}
	registry, err := joinedRegistryObjects()
	if err != nil {
		t.Fatal(err)
	}
	installed, _, err := installedObjects(migrationFiles, "3")
	if err != nil {
		t.Fatal(err)
	}
	names := slices.Collect(maps.Keys(texts))
	for name := range heldTexts {
		if _, found := texts[name]; !found {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		if want, found := registry[name]; heldTexts[name] != texts[name] && found && installed[name].text != want {
			t.Errorf("%s holds another %s than its renderer, and no later migration installs the registry's", path, name)
		}
	}
}

// requireJoinedInstall holds the last migration that creates each function of up to its text, and the joined migration's
// rollback to down.
func requireJoinedInstall(t *testing.T, up, down string) {
	t.Helper()
	installed, _, err := installedObjects(migrationFiles, "3")
	if err != nil {
		t.Fatal(err)
	}
	_, names, texts := createdObjects(up)
	for _, name := range names {
		if installed[name].text != texts[name] {
			t.Errorf("the migrations do not leave the registry's %s", name)
		}
	}
	rollback, err := migrationFiles.ReadFile("migrations/" + joinedRowSecurity + ".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range strings.SplitAfter(down, "\n") {
		if !strings.Contains(string(rollback), statement) {
			t.Errorf("the joined rollback lacks %q", statement)
		}
	}
}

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
	const writerPath = "migrations/20261225193554_content_writer_keys.up.sql"
	writer, err := migrationFiles.ReadFile(writerPath)
	if err != nil {
		t.Fatal(err)
	}
	writerEnd := "grant execute on function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) to dispatch_app;\n"
	end := strings.Index(string(writer), writerEnd)
	if end < 0 {
		t.Fatal("writer helper migration has no title helper privilege boundary")
	}
	matchContentMigration(t, writerPath, string(writer[:end+len(writerEnd)]))
	for _, migration := range migrations {
		path := "migrations/" + migration.Name + ".up.sql"
		matchContentMigration(t, path, migration.Up)
	}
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
	matchRetainedSearchMigrations(t)
	searchPolicies, err := RowSecuritySearchPoliciesSQL()
	if err != nil {
		t.Fatal(err)
	}
	const searchPath = "migrations/20261225192310_search_records_row_security.up.sql"
	var search []byte
	if *updateContentRowSecurity {
		search, err = os.ReadFile(searchPath)
	} else {
		search, err = migrationFiles.ReadFile(searchPath)
	}
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(search), "alter table public.search_records enable row level security;")
	if start == -1 {
		start = strings.Index(string(search), `alter table "public"."search_records" enable row level security;`)
	}
	if start == -1 {
		t.Fatal("specialized search migration has no policy boundary")
	}
	wanted := string(search[:start]) + searchPolicies
	if *updateContentRowSecurity {
		if err := os.WriteFile(searchPath, []byte(wanted), 0o644); err != nil {
			t.Fatal(err)
		}
	} else if string(search) != wanted {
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
	requireStageMigration(t, path, string(held), rendered)
}

func matchRetainedSearchMigrations(t *testing.T) {
	t.Helper()
	marksPath := "migrations/20261226000501_retained_comment_marks.up.sql"
	marks, err := migrationFiles.ReadFile(marksPath)
	if err != nil {
		t.Fatal(err)
	}
	sql := string(marks)
	for _, name := range []string{"comment_list_marks", "comment_watermarks"} {
		sql = removeGenericUnfilledTrigger(sql, name)
	}
	matchContentMigration(t, marksPath, sql)
	for _, direction := range []string{"up", "down"} {
		path := "migrations/20261226000503_retained_search_maintenance." + direction + ".sql"
		held, err := migrationFiles.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sql := string(held)
		classes := RowSecurityClasses
		if direction == "up" {
			sql = removeGenericUnfilledTrigger(sql, "search_term_queue")
		}
		if direction == "down" {
			classes = cloneRowSecurityClasses(liveMigrationRegistry)
			stamp, err := classes.stampSQL("search_term_queue")
			if err != nil {
				t.Fatal(err)
			}
			sql = replaceContentMigrationBlock(t, sql, "create or replace function public.search_term_queue_row_security_stamp()", "alter table public.search_term_queue enable trigger zz_row_security_stamp;", stamp)
		}
		stamp, err := classes.stampSQL("search_coverage_issues")
		if err != nil {
			t.Fatal(err)
		}
		start := strings.Index(sql, "create or replace function public.search_coverage_issues_row_security_stamp()")
		if start < 0 {
			t.Fatalf("%s has no coverage stamper", path)
		}
		sql = sql[:start] + stamp
		matchContentMigration(t, path, sql)
	}
}

func replaceContentMigrationBlock(t *testing.T, sql, first, last, replacement string) string {
	t.Helper()
	start := strings.Index(sql, first)
	if start < 0 {
		t.Fatalf("migration has no %s", first)
	}
	end := strings.Index(sql[start:], last)
	if end < 0 {
		t.Fatalf("migration has no %s after %s", last, first)
	}
	return sql[:start] + replacement + sql[start+end:]
}

func removeGenericUnfilledTrigger(sql, name string) string {
	drop := "drop trigger if exists zz_row_security_stamp_unfilled on public." + name + ";\n"
	removed := strings.ReplaceAll(sql, drop, "")
	boundary := "create or replace trigger zz_row_security_stamp before insert or update on public." + name
	return strings.Replace(removed, boundary, drop+boundary, 1)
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

func TestGraphAndLiveStageLocksKeepHeldTablesAlone(t *testing.T) {
	database := openMigratedTestStore(t, 20261225192310)
	held := map[string]bool{}
	for _, name := range []string{
		"graph_nodes", "artifacts", "comments", "messages", "message_blocks", "asks", "document_blocks",
		"issues", "artifact_versions", "graph_tuples", "document_block_texts", "ask_block_texts",
		"comment_block_texts", "projects", "document_search", "embeddings", "refs", "block_refs",
		"ask_block_refs", "comment_block_refs", "message_block_refs", "comment_blocks", "ask_blocks",
		"events", "issue_components", "issue_links", "components", "issue_component_members",
	} {
		held[name] = true
	}
	existingControl := map[string]bool{"graph_nodes": true, "graph_tuples": true}
	control, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer control.Rollback(context.WithoutCancel(t.Context()))
	if _, err := control.Exec(t.Context(), "alter table public.graph_nodes add column held_lock_control text; select from public.graph_tuples limit 0", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	if got := heldRelationLockErrors(readRowSecurityStageLocks(t, control), existingControl, held); !slices.Equal(got, []string{"graph_nodes"}) {
		t.Fatalf("real multi-table DDL control violations = %v, want [graph_nodes]", got)
	}
	if err := control.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, migration := range shippedMigrations(t) {
		if migration.Version <= 20261225192310 || migration.Version > 20261225225141 {
			continue
		}
		t.Run(migration.Name, func(t *testing.T) {
			existing := map[string]bool{}
			for name := range readCatalogRelations(t, database) {
				if name != "schema_migrations" {
					existing[name] = true
				}
			}
			if migration.NonTransactional {
				if err := database.applyMigration(t.Context(), shippedMigrations(t), migration); err != nil {
					t.Fatal(err)
				}
				return
			}
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(t.Context()))
			if _, err := tx.Exec(t.Context(), migration.SQL); err != nil {
				t.Fatal(err)
			}
			locks := readRowSecurityStageLocks(t, tx)
			for _, name := range heldRelationLockErrors(locks, existing, held) {
				t.Errorf("%s locks held table %s exclusively beside another existing relation: %v", migration.Name, name, locks)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func readRowSecurityStageLocks(t *testing.T, tx pgx.Tx) map[string][]string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select distinct c.relname, l.mode
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and c.relnamespace = 'public'::regnamespace
		and c.relkind in ('r', 'p', 'v')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	locks := map[string][]string{}
	for rows.Next() {
		var name, mode string
		if err := rows.Scan(&name, &mode); err != nil {
			t.Fatal(err)
		}
		locks[name] = append(locks[name], mode)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return locks
}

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
		if migration.Version <= 20261225192310 || migration.Version > 20261225193641 {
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

func TestContentTableMigrationsDoNotQueueBehindAReader(t *testing.T) {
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
			seed := fstest.MapFS{"migrations/0001_comments.up.sql": {Data: []byte(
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
			fake := underLocking(database, 0)
			pause := fake.Now().Add(retryPause(1))
			done := make(chan struct{})
			var migrated error
			go func() {
				defer close(done)
				migrated = database.migrate(ctx, seed)
			}()
			defer func() { cancel(); <-done }()
			testwait.Until(t, "isolated content migration to retry without queuing", func() (bool, bool) {
				var queued bool
				if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks
					where database = (select oid from pg_database where datname = current_database())
					and relation = 'public.comments'::regclass and mode = 'AccessExclusiveLock' and not granted)`).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				if queued {
					t.Fatal("isolated content migration queued an exclusive lock behind a reader")
				}
				select {
				case <-done:
					t.Fatalf("migration stopped instead of retrying: %v", migrated)
				default:
				}
				armed := slices.ContainsFunc(fake.Armed(), pause.Equal)
				return armed, armed
			})
			var kept string
			if err := database.Pool.QueryRow(ctx, "select id from public.comments").Scan(&kept); err != nil || kept != "kept" {
				t.Fatalf("read during retry = %q (%v), want kept", kept, err)
			}
			if err := reader.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			fake.Advance(retryPause(1))
			testwait.Receive(t, "isolated content migration to finish after the reader", done)
			if migrated != nil {
				t.Fatal(migrated)
			}
		})
	}
}
