package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// componentDependsKindVersion is the migration that gives each component_depends edge its kind,
// build or runtime, and graph_edges the column dependency_kind.
const componentDependsKindVersion = 20261204023035

// graphEdgesColumnsBefore is graph_edges' column list as 20261126050007 stated it, the newest
// restatement before this one, before dependency_kind.
var graphEdgesColumnsBefore = []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "created_at", "source_seq"}

// seedTwoSourcesWithEdges seeds project CORE with two architecture sources, legion/arch and
// acme/infra, their components and the edges of each, written with three columns as the release
// before the migration writes them (architecture.Importer.project, cmd/dispatch-seed).
func seedTwoSourcesWithEdges(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example');
		insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by) values
			('CORE', 1, 'legion/arch', 'main', 42, '{"kind":"user","id":"alice"}'),
			('CORE', 2, 'acme/infra', 'main', 7, '{"kind":"user","id":"alice"}');
		insert into architecture_snapshots (id, project_key, commit, files) values (500, 'CORE', 'commit-one', '{}');
		insert into components (project_key, id, title, prose, snapshot_id, source_id) values
			('CORE', 'api', 'API', '', 500, 1), ('CORE', 'store', 'Store', '', 500, 1), ('CORE', 'web', 'Web', '', 500, 1),
			('CORE', 'infra', 'Infra', '', 500, 2), ('CORE', 'infra-db', 'Database', '', 500, 2);
		insert into component_depends (project_key, from_id, to_id) values
			('CORE', 'api', 'store'), ('CORE', 'web', 'api'), ('CORE', 'infra', 'infra-db');
	`); err != nil {
		t.Fatalf("seed two sources and their edges: %v", err)
	}
}

// componentDependsState reads every component_depends row as JSON, in key order, without kind,
// and the kinds as `<from>-><to> <kind>`, with "null" for an edge that holds none and "-" for every
// edge where the table has no kind column.
func componentDependsState(t *testing.T, store *Store) (rows string, kinds []string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Pool.QueryRow(ctx, `
		select string_agg((to_jsonb(d) - 'kind')::text, E'\n' order by d.project_key, d.from_id, d.to_id) from component_depends d
	`).Scan(&rows); err != nil {
		t.Fatalf("read component_depends: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `
		select array_agg(d.from_id || '->' || d.to_id || ' ' || coalesce(to_jsonb(d)->>'kind', case when to_jsonb(d) ? 'kind' then 'null' else '-' end)
		                 order by d.project_key, d.from_id, d.to_id)
		from component_depends d
	`).Scan(&kinds); err != nil {
		t.Fatalf("read the kinds of component_depends: %v", err)
	}
	return rows, kinds
}

// relationColumnNames is a relation's columns in the order it declares them.
func relationColumnNames(t *testing.T, store *Store, relation string) []string {
	t.Helper()
	var columns []string
	if err := store.Pool.QueryRow(context.Background(), `
		select array_agg(attname::text order by attnum) from pg_attribute
		where attrelid = $1::regclass and attnum > 0 and not attisdropped
	`, relation).Scan(&columns); err != nil {
		t.Fatalf("read the columns of %s: %v", relation, err)
	}
	return columns
}

// dependsOnKinds reads the depends_on rows of graph_edges as `<from> <to> <dependency_kind>`, with
// "null" for a row whose edge holds no kind.
func dependsOnKinds(t *testing.T, store *Store) []string {
	t.Helper()
	var kinds []string
	if err := store.Pool.QueryRow(context.Background(), `
		select array_agg(from_id || ' ' || to_id || ' ' || coalesce(dependency_kind, 'null') order by from_id, to_id)
		from graph_edges where kind = 'depends_on' and from_kind = 'component'
	`).Scan(&kinds); err != nil {
		t.Fatalf("read the depends_on rows of graph_edges: %v", err)
	}
	return kinds
}

// componentDependsKindDown runs the migration's down file on store's database, as an operator runs
// it by hand.
func componentDependsKindDown(t *testing.T, store *Store) {
	t.Helper()
	down, err := migrationFiles.ReadFile("migrations/20261204023035_component_depends_kind.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(context.Background(), string(down)); err != nil {
		t.Fatalf("run the down migration: %v", err)
	}
}

// On a database at the version before, with two sources and their edges, the census counts
// nothing and the migration keeps every edge, each with a null kind. The release before still
// writes an edge with its three columns, which holds a null kind; the kind is build or runtime,
// and any other is refused. graph_edges gains dependency_kind as its eighth and last column: the
// kind of each depends_on edge, null where the edge holds none.
func TestTheComponentDependsKindMigrationKeepsEveryEdge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, componentDependsKindVersion-1)
	seedTwoSourcesWithEdges(t, store)
	rowsBefore, _ := componentDependsState(t, store)
	if got := censusCount(t, store, componentDependsKindVersion); got != 0 {
		t.Fatalf("census = %d, want 0: the migration adds a nullable column and refuses or rewrites no row", got)
	}
	if err := store.migrate(ctx, migrationsThrough(t, componentDependsKindVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", componentDependsKindVersion, err)
	}
	rowsAfter, kinds := componentDependsState(t, store)
	if rowsAfter != rowsBefore {
		t.Fatalf("the migration changed the edges:\nbefore\n%s\nafter\n%s", rowsBefore, rowsAfter)
	}
	if want := []string{"api->store null", "infra->infra-db null", "web->api null"}; !slices.Equal(kinds, want) {
		t.Fatalf("kinds after the migration = %v, want every edge with a null kind %v", kinds, want)
	}

	// The release before's insert, three columns, and this release's, with each kind.
	if _, err := store.Pool.Exec(ctx, `
		insert into component_depends (project_key, from_id, to_id) values ('CORE', 'web', 'store') on conflict do nothing
	`); err != nil {
		t.Fatalf("insert an edge with three columns, as the release before does: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into component_depends (project_key, from_id, to_id, kind) values ('CORE', 'api', 'web', 'runtime'), ('CORE', 'infra-db', 'infra', 'build')
	`); err != nil {
		t.Fatalf("insert an edge of each kind: %v", err)
	}
	var refusal *pgconn.PgError
	if _, err := store.Pool.Exec(ctx, `
		insert into component_depends (project_key, from_id, to_id, kind) values ('CORE', 'store', 'web', 'other')
	`); !errors.As(err, &refusal) || refusal.Code != "23514" || refusal.ConstraintName != "component_depends_kind_check" {
		t.Fatalf("an edge of kind other: %v, want SQLSTATE 23514 from component_depends_kind_check", err)
	}

	if columns := relationColumnNames(t, store, "graph_edges"); !slices.Equal(columns, append(slices.Clone(graphEdgesColumnsBefore), "dependency_kind")) {
		t.Fatalf("graph_edges declares %v, want %v and dependency_kind last", columns, graphEdgesColumnsBefore)
	}
	want := []string{
		"CORE/api CORE/store null", "CORE/api CORE/web runtime", "CORE/infra CORE/infra-db null",
		"CORE/infra-db CORE/infra build", "CORE/web CORE/api null", "CORE/web CORE/store null",
	}
	if got := dependsOnKinds(t, store); !slices.Equal(got, want) {
		t.Fatalf("graph_edges' depends_on rows = %v\nwant %v", got, want)
	}
}

// The down migration, which an operator runs by hand, gives graph_edges back the definition
// 20261126050007 stated, seven columns, drops component_depends.kind and keeps every edge, and
// deletes the migration's version row, so the next migrate applies it again.
func TestTheComponentDependsKindDownMigrationKeepsEveryEdge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, componentDependsKindVersion)
	seedTwoSourcesWithEdges(t, store)
	if _, err := store.Pool.Exec(ctx, `
		update component_depends set kind = case from_id when 'api' then 'build' when 'web' then 'runtime' end
	`); err != nil {
		t.Fatalf("give the edges kinds: %v", err)
	}
	rowsBefore, _ := componentDependsState(t, store)

	componentDependsKindDown(t, store)
	rowsAfter, kinds := componentDependsState(t, store)
	if rowsAfter != rowsBefore {
		t.Fatalf("the down migration changed the edges:\nbefore\n%s\nafter\n%s", rowsBefore, rowsAfter)
	}
	if want := []string{"api->store -", "infra->infra-db -", "web->api -"}; !slices.Equal(kinds, want) {
		t.Fatalf("component_depends after the down migration = %v, want every edge and no kind column, %v", kinds, want)
	}
	if columns := relationColumnNames(t, store, "graph_edges"); !slices.Equal(columns, graphEdgesColumnsBefore) {
		t.Fatalf("graph_edges declares %v after the down migration, want %v", columns, graphEdgesColumnsBefore)
	}
	previous := openMigratedTestStore(t, componentDependsKindVersion-1)
	var restored, stated string
	if err := store.Pool.QueryRow(ctx, `select pg_get_viewdef('graph_edges'::regclass)`).Scan(&restored); err != nil {
		t.Fatalf("read graph_edges after the down migration: %v", err)
	}
	if err := previous.Pool.QueryRow(ctx, `select pg_get_viewdef('graph_edges'::regclass)`).Scan(&stated); err != nil {
		t.Fatalf("read graph_edges at %d: %v", componentDependsKindVersion-1, err)
	}
	if restored != stated {
		t.Fatalf("graph_edges after the down migration is not the view 20261126050007 stated:\n%s\nwant\n%s", restored, stated)
	}

	var recorded bool
	if err := store.Pool.QueryRow(ctx, `select exists (select 1 from schema_migrations where version = $1)`, componentDependsKindVersion).Scan(&recorded); err != nil {
		t.Fatalf("read whether %d is recorded: %v", componentDependsKindVersion, err)
	}
	if recorded {
		t.Fatalf("schema_migrations still records %d after the down migration", componentDependsKindVersion)
	}
	if err := store.migrate(ctx, migrationsThrough(t, componentDependsKindVersion)); err != nil {
		t.Fatalf("migrate to %d again: %v", componentDependsKindVersion, err)
	}
	if want := []string{"CORE/api CORE/store null", "CORE/infra CORE/infra-db null", "CORE/web CORE/api null"}; !slices.Equal(dependsOnKinds(t, store), want) {
		t.Fatalf("graph_edges' depends_on rows after the migration applied again = %v, want %v", dependsOnKinds(t, store), want)
	}
}
