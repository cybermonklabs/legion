package store

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestDocumentFreeGraphMigrationHasNoGateAndExactEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	const file = "20261217190002_document_free.up.sql"
	observed := observeGraphMigrations(t, ctx, db, graphMigrationSet(t, "testdata/graph_migration", file))
	o, ok := observed[file]
	if !ok {
		t.Fatal("document-free migration was not observed")
	}
	if err := o.check(); err != nil {
		t.Fatal(err)
	}
	if len(o.identities) != 1 || len(o.locked["graph_document_gates"]) != 0 || len(o.gates) != 0 || o.publications != 0 {
		t.Fatalf("document-free identity=%v gate locks=%v gates=%v publications=%d", o.identities, o.locked["graph_document_gates"], o.gates, o.publications)
	}
	wantNodes := []string{"attribute/graph-probe-value", "supertag/graph-probe-type"}
	wantTuples := []string{
		"attribute/graph-probe-value:title:value/value:true:migration:migration:" + file + ":0:true",
		"supertag/graph-probe-type:title:value/type:true:migration:migration:" + file + ":0:true",
	}
	if !slices.Equal(o.nodes, wantNodes) || !slices.Equal(o.heads, wantNodes) || !slices.Equal(o.tuples, wantTuples) {
		t.Fatalf("document-free effects: nodes=%v heads=%v tuples=%v; want nodes/heads=%v tuples=%v", o.nodes, o.heads, o.tuples, wantNodes, wantTuples)
	}
}

func TestTheMigrationObserverRefusesAJointFilenameSpoof(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	const file = "20261217190002_document_free.up.sql"
	set := graphMigrationSet(t, "testdata/graph_migration", file)
	path := "migrations/" + file
	set[path].Data = []byte(strings.ReplaceAll(string(set[path].Data), file, "another.up.sql"))
	_, err := runObservedGraphMigrations(ctx, db, set)
	if err == nil || !strings.Contains(err.Error(), "runner-supplied filename") {
		t.Fatalf("joint marker/service spoof returned %v, want independent filename refusal", err)
	}
	var identities, nodes, heads int
	var recorded bool
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from graph_transactions), (select count(*) from graph_nodes where id in ('graph-probe-type', 'graph-probe-value')), (select count(*) from graph_node_heads), exists (select from schema_migrations where name = $1)`, file).Scan(&identities, &nodes, &heads, &recorded); err != nil || identities+nodes+heads != 0 || recorded {
		t.Fatalf("spoof left identities=%d nodes=%d heads=%d recorded=%v: %v", identities, nodes, heads, recorded, err)
	}
}

func TestTheMigrationObserverDetectsAnUnexpectedZeroRowWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	// The function body is outside the ordinary named-table reading. Executing its zero-row
	// write still takes ROW EXCLUSIVE. The observer must detect the actual unexpected table.
	if _, err := db.Pool.Exec(ctx, `create table graph_observer_unexpected (id integer primary key); create function graph_observer_hidden_write() returns void language sql as $$ update graph_observer_unexpected set id = 1 where false $$`); err != nil {
		t.Fatal(err)
	}
	const file = "20261217195000_observer_control.up.sql"
	set := graphMigrationSet(t, "testdata/graph_migration", "20261217190001_zero.up.sql")
	delete(set, "migrations/20261217190001_zero.up.sql")
	set["migrations/"+file] = &fstest.MapFile{Data: []byte(`select graph_observer_hidden_write()`)}
	observed, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{
		expectations: map[string]graphMigrationExpectation{
			file: {Name: file, Mode: "transactional"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := observed[file].check(); err == nil || !strings.Contains(err.Error(), "graph_observer_unexpected") {
		t.Fatalf("unexpected zero-row write was not detected: %v", err)
	}
}

// In files below the foundation with no matrix row, the observer admits the locks PostgreSQL takes
// for each form of DDL the reader reads as schema on a graph data table, and each observation's
// check refuses the same locks once its rowless DDL is not read. A new index's own ACCESS
// EXCLUSIVE is the index's, not its table's. A row write, or the removal of an index of a graph
// data table, beside such DDL is refused.
func TestTheObserverAdmitsTheLocksOfAnUnrowedFilesRowlessGraphDDL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := []struct{ name, sql, table, lock string }{
		{"20261201000001_rowless_columns.up.sql", `alter table graph_tuples add column rowless_parties text[]; alter table graph_tuples add column if not exists rowless_target text not null default '';`, "graph_tuples", "AccessExclusiveLock"},
		{"20261201000002_rowless_row_security.up.sql", `alter table graph_nodes enable row level security, force row level security;`, "graph_nodes", "AccessExclusiveLock"},
		{"20261201000003_rowless_policies.up.sql", `create policy rowless_every on graph_nodes using (true) with check (true);
alter policy rowless_every on graph_nodes rename to rowless_all;
drop policy rowless_all on graph_nodes;
create policy rowless_reader on graph_tuples for select using (true);`, "graph_nodes", "AccessExclusiveLock"},
		{"20261201000004_rowless_trigger.up.sql", `alter table graph_nodes add column rowless_owner text;
create function rowless_keys() returns trigger language plpgsql as $$ begin new.rowless_owner := coalesce(new.rowless_owner, 'deployment'); return new; end $$;
create trigger rowless_keys before insert on graph_nodes for each row execute function rowless_keys();`, "graph_nodes", "ShareRowExclusiveLock"},
		{"20261201000005_rowless_index.up.sql", `create index rowless_graph_nodes_owner on graph_nodes (rowless_owner);`, "graph_nodes", "ShareLock"},
		{"20261201000006_rowless_concurrent_index.up.sql", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists rowless_graph_tuples_target on graph_tuples (rowless_target);", "graph_tuples", "IndexTarget"},
	}
	db := openTestStore(t)
	set := migrationsThrough(t, latestVersion)
	for _, file := range files {
		set["migrations/"+file.name] = &fstest.MapFile{Data: []byte(file.sql)}
	}
	observed, err := runObservedGraphMigrations(ctx, db, set)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		o, ok := observed[file.name]
		if !ok || !o.graphSafetyOnly || !slices.Contains(o.locked[file.table], file.lock) {
			t.Errorf("%s: observed=%v unrowed=%v locks=%v; want an unrowed observation holding %s on %s", file.name, ok, o.graphSafetyOnly, o.locked, file.lock, file.table)
			continue
		}
		t.Logf("%s locks=%v rowless DDL locks=%v", file.name, o.locked, o.schemaLocks)
		if err := o.check(); err != nil {
			t.Error(err)
		}
		o.schemaLocks = nil
		if err := o.check(); err == nil || !strings.Contains(err.Error(), "graph/protocol table "+file.table) {
			t.Errorf("%s with its rowless DDL not read: err=%v; want a refusal naming %s", file.name, err, file.table)
		}
	}
	// The index files are the controls of the removal below: the new index's own ACCESS EXCLUSIVE
	// is no lock on graph_nodes, and the index the file added is read after it and refused nowhere.
	index := observed["20261201000005_rowless_index.up.sql"]
	if slices.Contains(index.locked["graph_nodes"], "AccessExclusiveLock") || !slices.ContainsFunc(index.otherLocks, func(lock graphObserverLock) bool {
		return lock.Relation == "public.rowless_graph_nodes_owner" && lock.Mode == "AccessExclusiveLock"
	}) {
		t.Errorf("a new index's ACCESS EXCLUSIVE: graph_nodes locks=%v other locks=%v; want it on public.rowless_graph_nodes_owner alone", index.locked["graph_nodes"], index.otherLocks)
	}
	if index.graphIndexesAfter["rowless_graph_nodes_owner"] != "graph_nodes" || index.graphIndexes["graph_nodes_pkey"] != "graph_nodes" {
		t.Errorf("graph indexes before=%v after=%v; want graph_nodes_pkey before and rowless_graph_nodes_owner after", index.graphIndexes, index.graphIndexesAfter)
	}
	t.Run("a row write beside rowless DDL", func(t *testing.T) {
		db := openTestStore(t)
		const file = "20261201000007_rowless_and_a_write.up.sql"
		set := migrationsThrough(t, latestVersion)
		set["migrations/"+file] = &fstest.MapFile{Data: []byte(`alter table graph_nodes enable row level security; update graph_nodes set state = state where false;`)}
		observed, err := runObservedGraphMigrations(ctx, db, set)
		if err != nil {
			t.Fatal(err)
		}
		if err := observed[file].check(); err == nil || !strings.Contains(err.Error(), "RowExclusiveLock") {
			t.Fatalf("a row write beside rowless DDL: err=%v; want a refusal of RowExclusiveLock on graph_nodes", err)
		}
	})
	t.Run("an index of a graph table removed beside rowless DDL", func(t *testing.T) {
		db := openTestStore(t)
		const file = "20261201000008_rowless_and_a_removed_index.up.sql"
		set := migrationsThrough(t, latestVersion)
		set["migrations/"+file] = &fstest.MapFile{Data: []byte(`do $$ begin if false then create index graph_tuples_unused on graph_tuples (seq); end if; end $$;
drop index graph_tuples_once;`)}
		observed, err := runObservedGraphMigrations(ctx, db, set)
		if err != nil {
			t.Fatal(err)
		}
		o := observed[file]
		t.Logf("%s locks=%v rowless DDL locks=%v indexes before=%v after=%v", file, o.locked, o.schemaLocks, o.graphIndexes, o.graphIndexesAfter)
		if o.graphIndexes["graph_tuples_once"] != "graph_tuples" {
			t.Fatalf("the observer read no index graph_tuples_once of graph_tuples before the file: %v", o.graphIndexes)
		}
		if err := o.check(); err == nil || !strings.Contains(err.Error(), "removes index graph_tuples_once of graph table graph_tuples") {
			t.Fatalf("an index of graph_tuples removed beside rowless DDL: err=%v; want a refusal naming graph_tuples_once", err)
		}
		// Each refusal stands alone: the removal where graph_tuples' ACCESS EXCLUSIVE is admitted,
		// as the index form once admitted it, and that ACCESS EXCLUSIVE where the index is kept;
		// with both, nothing else is refused.
		admitted, kept := o, o
		admitted.schemaLocks = map[string][]string{"graph_tuples": append(slices.Clone(o.schemaLocks["graph_tuples"]), "AccessExclusiveLock")}
		kept.graphIndexesAfter = o.graphIndexes
		if err := admitted.check(); err == nil || !strings.Contains(err.Error(), "removes index graph_tuples_once") {
			t.Errorf("the removal with graph_tuples' ACCESS EXCLUSIVE admitted: err=%v; want a refusal naming graph_tuples_once", err)
		}
		if err := kept.check(); err == nil || !strings.Contains(err.Error(), "graph/protocol table graph_tuples") {
			t.Errorf("DROP INDEX's ACCESS EXCLUSIVE with the index kept: err=%v; want a refusal naming graph_tuples", err)
		}
		both := kept
		both.schemaLocks = admitted.schemaLocks
		if err := both.check(); err != nil {
			t.Errorf("with the index kept and graph_tuples' ACCESS EXCLUSIVE admitted: %v; want no other refusal", err)
		}
	})
}

func TestTheDocumentFreeObserverDetectsAnUnconditionalGateLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	var body string
	if err := db.Pool.QueryRow(ctx, `select prosrc from pg_proc where oid = 'public.graph_tx_open(jsonb,text[],text[],text[],text[])'::regprocedure`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	const guard = "if pg_catalog.cardinality(documents) > 0 then"
	if strings.Count(body, guard) != 1 {
		t.Fatal("installed open has no unique empty-document guard to mutate")
	}
	body = strings.Replace(body, guard, "if pg_catalog.cardinality(documents) >= 0 then", 1)
	if _, err := db.Pool.Exec(ctx, `create or replace function public.graph_tx_open(writer jsonb, documents text[], modes text[], node_kinds text[], node_ids text[]) returns uuid language plpgsql volatile as $control$`+body+`$control$`); err != nil {
		t.Fatal(err)
	}
	const file = "20261217190002_document_free.up.sql"
	observed := observeGraphMigrations(t, ctx, db, graphMigrationSet(t, "testdata/graph_migration", file))
	o, ok := observed[file]
	if !ok || len(o.locked["graph_document_gates"]) == 0 {
		t.Fatalf("the open without its guard did not expose a gate lock: observed=%v locks=%v", ok, o.locked)
	}
	if err := o.check(); err == nil || !strings.Contains(err.Error(), "graph_document_gates") {
		t.Fatalf("unconditional gate lock was not detected: %v", err)
	}
}

// TestEveryEmbeddedGraphMigrationIsObserved verifies I1/O1: the observer visits every embedded
// .up.sql file and runner fixture exactly once across both runner paths, invents no protocol
// identity for pre-foundation or foundation files, cleans up its recorder, and fails on a skip.
func TestEveryEmbeddedGraphMigrationIsObserved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openEmptyTestStore(t)
	set := graphMigrationSet(t, "testdata/graph_migration")
	observed := observeGraphMigrations(t, ctx, db, set)
	if err := checkObservedVisits(set, observed); err != nil {
		t.Fatal(err)
	}
	assertObserverRecorderAbsent(t, ctx, db)
	// Embedded directory listing is read directly from migrationFiles, independent of pgmigrate.Load.
	embedded, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range embedded {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		o, ok := observed[entry.Name()]
		if !ok || o.visits != 1 {
			t.Fatalf("embedded migrations/%s visits=%d, want 1", entry.Name(), o.visits)
		}
		if !o.requiresIdentity && (len(o.identities) != 0 || o.marker != "") {
			t.Errorf("embedded migrations/%s invented identity=%v marker=%q", entry.Name(), o.identities, o.marker)
		}
	}
	// Skipped-visit controls: omitting either a transactional or non-transactional embedded file,
	// or skipping a visit inside the observer hook, must fail the inventory naming that file.
	for _, skipped := range []string{
		graphProtocolFoundationFile,
		"20261206010103_issues_in_flight.up.sql",
		"20261217190002_document_free.up.sql",
	} {
		clone := maps.Clone(observed)
		delete(clone, skipped)
		if err := checkObservedVisits(set, clone); err == nil || !strings.Contains(err.Error(), skipped) {
			t.Fatalf("skipped-visit control for %s returned %v, want missing visit error", skipped, err)
		}
	}
	t.Run("runner_skip_visit_control", func(t *testing.T) {
		const file = "20261217190002_document_free.up.sql"
		fresh := openTestStore(t)
		all := graphMigrationSet(t, "testdata/graph_migration", file)
		subset := fstest.MapFS{"migrations/" + file: all["migrations/"+file]}
		got, err := runObservedGraphMigrationsWith(ctx, fresh, subset, graphObserverOptions{skipVisit: file})
		if err != nil {
			t.Fatal(err)
		}
		if _, present := got[file]; present {
			t.Fatalf("skipVisit control still recorded %s", file)
		}
		if err := checkObservedVisits(subset, got); err == nil || !strings.Contains(err.Error(), file) {
			t.Fatalf("runner skipped-visit control returned %v, want %s named", err, file)
		}
	})
}

// TestGraphMigrationIdentityMatchesTheRunnersFilename proves O2: after pgmigrate.Record and before
// commit, a protocol writer's identity, marker, xid and version row match the runner's filename
// and the file's bytes, with all five required fault controls.
func TestGraphMigrationIdentityMatchesTheRunnersFilename(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const file = "20261217190002_document_free.up.sql"
	t.Run("exact_identity_and_version_row", func(t *testing.T) {
		db := openTestStore(t)
		observed := observeGraphMigrations(t, ctx, db, graphMigrationSet(t, "testdata/graph_migration", file))
		o, ok := observed[file]
		if !ok {
			t.Fatal("fixture was not observed")
		}
		if err := o.checkIdentity(); err != nil {
			t.Fatal(err)
		}
		if o.version.Name != file || o.marker != file || len(o.identities) != 1 || o.identities[0].Service != "migration:"+file {
			t.Fatalf("unexpected identity observation: version=%+v marker=%q identities=%+v", o.version, o.marker, o.identities)
		}
	})
	t.Run("joint_marker_and_service_spoof", func(t *testing.T) {
		db := openTestStore(t)
		set := graphMigrationSet(t, "testdata/graph_migration", file)
		set["migrations/"+file].Data = []byte(strings.ReplaceAll(string(set["migrations/"+file].Data), file, "another.up.sql"))
		_, err := runObservedGraphMigrations(ctx, db, set)
		if err == nil || !strings.Contains(err.Error(), "runner-supplied filename") {
			t.Fatalf("joint spoof returned %v, want runner-supplied filename refusal", err)
		}
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, file).Scan(&recorded); err != nil || recorded {
			t.Fatalf("joint spoof committed version row=%v: %v", recorded, err)
		}
	})
	t.Run("fixture_renamed_after_sql_written", func(t *testing.T) {
		db := openTestStore(t)
		const renamed = "20261217190099_renamed_after_sql.up.sql"
		data, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration/"+file)
		if err != nil {
			t.Fatal(err)
		}
		set := graphMigrationSet(t, "testdata/graph_migration", file)
		delete(set, "migrations/"+file)
		set["migrations/"+renamed] = &fstest.MapFile{Data: data}
		_, err = runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{
			expectations: map[string]graphMigrationExpectation{
				renamed: {Name: renamed, Mode: "transactional", Operations: []string{"open", "nodes", "append", "seal", "close"}, DeclaredDocuments: 0},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "runner-supplied filename") {
			t.Fatalf("renamed fixture returned %v, want runner-supplied filename refusal", err)
		}
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, renamed).Scan(&recorded); err != nil || recorded {
			t.Fatalf("renamed fixture committed version row=%v: %v", recorded, err)
		}
	})
	for _, row := range []struct{ name, fixture string }{
		{"missing_marker", "20261217191001_refuse_missing_marker.up.sql"},
		{"mismatched_marker_and_service", "20261217191002_refuse_wrong_marker.up.sql"},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := openTestStore(t)
			_, err := runObservedGraphMigrationsWith(ctx, db, graphMigrationSet(t, "testdata/graph_migration_census", row.fixture), graphObserverOptions{
				expectations: map[string]graphMigrationExpectation{
					row.fixture: {Name: row.fixture, Mode: "transactional", Operations: []string{"open", "seal", "close"}},
				},
			})
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "GX005" {
				t.Fatalf("%s returned %v, want GX005", row.name, err)
			}
			var recorded bool
			if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, row.fixture).Scan(&recorded); err != nil || recorded {
				t.Fatalf("%s committed version row=%v: %v", row.name, recorded, err)
			}
		})
	}
	for _, column := range []string{"checksum", "applied_checksum"} {
		t.Run("version_row_"+column+"_mismatch", func(t *testing.T) {
			db := openTestStore(t)
			db.afterMigrationRecord = func(ctx context.Context, m pgmigrate.Migration, conn *pgx.Conn) error {
				if m.Name == file {
					_, err := conn.Exec(ctx, "update schema_migrations set "+pgx.Identifier{column}.Sanitize()+" = repeat('0', 64) where version = $1::bigint", m.Version)
					return err
				}
				return nil
			}
			_, err := runObservedGraphMigrations(ctx, db, graphMigrationSet(t, "testdata/graph_migration", file))
			if err == nil || !strings.Contains(err.Error(), "want runner filename/checksum/xid") {
				t.Fatalf("tampered version checksum returned %v, want checksum mismatch refusal", err)
			}
			var recorded bool
			if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, file).Scan(&recorded); err != nil || recorded {
				t.Fatalf("tampered version checksum committed version row=%v: %v", recorded, err)
			}
		})
	}
}

// TestMigrationObserverSharedRecorderAndNonTransactionalControls proves the shared event-time
// recording schema, same-backend transactional cleanup, selective cleanup of only this test's
// recorder objects, non-transactional target/trigger controls, missing-matrix refusal and
// transactional trigger/foreign-key/DO-body side-effect controls.
func TestMigrationObserverSharedRecorderAndNonTransactionalControls(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const (
		txIndexFile   = "20261217196001_observer_tx_index.up.sql"
		concIndexFile = "20261217196002_observer_conc_index.up.sql"
	)
	setupIndexTables := func(t *testing.T, db *Store) (fstest.MapFS, map[string]graphMigrationExpectation) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `
			create schema graph_observer_unrelated;
			create table graph_observer_unrelated.keep (id integer primary key);
			create table observer_tx_index_table (id integer primary key, v text);
			create table observer_conc_index_table (id integer primary key, v text)`); err != nil {
			t.Fatal(err)
		}
		set := migrationsThrough(t, latestVersion)
		set["migrations/"+txIndexFile] = &fstest.MapFile{Data: []byte(`create index observer_tx_index_v on observer_tx_index_table (v);`)}
		set["migrations/"+concIndexFile] = &fstest.MapFile{Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists observer_conc_index_v on observer_conc_index_table (v);")}
		exp := map[string]graphMigrationExpectation{
			txIndexFile: {
				Name: txIndexFile, Mode: "transactional",
				Allowed: []string{"observer_tx_index_table"}, Required: []string{"observer_tx_index_table"}, First: []string{"observer_tx_index_table"},
			},
			concIndexFile: {
				Name: concIndexFile, Mode: "nontransactional",
				Allowed: []string{"observer_conc_index_table"}, Required: []string{"observer_conc_index_table"}, Target: "observer_conc_index_table",
			},
		}
		return set, exp
	}
	t.Run("same_backend_transactional_then_concurrent_index_cleanup", func(t *testing.T) {
		db := openTestStoreWithPool(t, poolOf(1))
		set, exp := setupIndexTables(t, db)
		observed, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp})
		if err != nil {
			t.Fatal(err)
		}
		if observed[txIndexFile].backend != observed[concIndexFile].backend {
			t.Fatalf("subcase did not reuse one backend: tx=%d conc=%d", observed[txIndexFile].backend, observed[concIndexFile].backend)
		}
		if err := observed[txIndexFile].check(); err != nil {
			t.Fatal(err)
		}
		if err := observed[concIndexFile].check(); err != nil {
			t.Fatal(err)
		}
		if got := observed[concIndexFile].locked; len(got) != 1 || !slices.Equal(got["observer_conc_index_table"], []string{"IndexTarget"}) {
			t.Fatalf("concurrent index evidence=%v, want exact target observer_conc_index_table=[IndexTarget]", got)
		}
		assertObserverRecorderAbsent(t, ctx, db)
		var unrelatedKept bool
		if err := db.Pool.QueryRow(ctx, `select to_regclass('graph_observer_unrelated.keep') is not null`).Scan(&unrelatedKept); err != nil || !unrelatedKept {
			t.Fatalf("observer cleanup affected unrelated schema: kept=%v: %v", unrelatedKept, err)
		}
	})
	t.Run("omit_transactional_cleanup_fails_on_unexpected_target", func(t *testing.T) {
		db := openTestStoreWithPool(t, poolOf(1))
		set, exp := setupIndexTables(t, db)
		_, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp, omitTransactionalCleanup: true})
		if err == nil || !strings.Contains(err.Error(), "locks observer_tx_index_table above ACCESS SHARE") {
			t.Fatalf("omitted transactional cleanup returned %v, want unexpected target observer_tx_index_table", err)
		}
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, concIndexFile).Scan(&recorded); err != nil || recorded {
			t.Fatalf("failed concurrent index observation still recorded version=%v: %v", recorded, err)
		}
		assertObserverRecorderAbsent(t, ctx, db)
	})
	t.Run("unexpected_nontransactional_target_fails", func(t *testing.T) {
		db := openTestStore(t)
		set, exp := setupIndexTables(t, db)
		delete(set, "migrations/"+txIndexFile)
		set["migrations/"+concIndexFile] = &fstest.MapFile{Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists observer_conc_index_v on observer_tx_index_table (v);")}
		_, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp})
		if err == nil || !strings.Contains(err.Error(), "locks observer_tx_index_table above ACCESS SHARE") {
			t.Fatalf("unexpected concurrent target returned %v, want target mismatch", err)
		}
		assertObserverRecorderAbsent(t, ctx, db)
	})
	t.Run("removed_nontransactional_target_fails", func(t *testing.T) {
		db := openTestStore(t)
		set, exp := setupIndexTables(t, db)
		delete(set, "migrations/"+txIndexFile)
		exp[concIndexFile] = graphMigrationExpectation{
			Name: concIndexFile, Mode: "nontransactional", Target: "observer_conc_index_table",
		}
		_, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp})
		if err == nil || !strings.Contains(err.Error(), "locks observer_conc_index_table above ACCESS SHARE") {
			t.Fatalf("removed concurrent target from allowed set returned %v, want refusal naming observer_conc_index_table", err)
		}
		assertObserverRecorderAbsent(t, ctx, db)
	})
	t.Run("omitted_ddl_command_end_trigger_fails_visit_inventory", func(t *testing.T) {
		db := openTestStore(t)
		set, exp := setupIndexTables(t, db)
		delete(set, "migrations/"+txIndexFile)
		observed, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{expectations: exp, omitIndexTrigger: true})
		if err == nil || !strings.Contains(err.Error(), "no event-time evidence for expected index target") {
			t.Fatalf("omitted ddl_command_end trigger returned %v, want missing target evidence refusal", err)
		}
		if _, visited := observed[concIndexFile]; visited {
			t.Fatalf("omitted ddl_command_end trigger still counted %s as visited", concIndexFile)
		}
		pending := fstest.MapFS{"migrations/" + concIndexFile: set["migrations/"+concIndexFile]}
		if visitErr := checkObservedVisits(pending, observed); visitErr == nil || !strings.Contains(visitErr.Error(), concIndexFile) {
			t.Fatalf("visit inventory after omitted trigger returned %v, want %s named", visitErr, concIndexFile)
		}
		assertObserverRecorderAbsent(t, ctx, db)
	})
	t.Run("missing_matrix_row_refuses_before_running", func(t *testing.T) {
		db := openTestStore(t)
		const unlisted = "20261217196099_unlisted_matrix.up.sql"
		set := migrationsThrough(t, latestVersion)
		set["migrations/"+unlisted] = &fstest.MapFile{Data: []byte(`select 1;`)}
		_, err := runObservedGraphMigrations(ctx, db, set)
		if err == nil || !strings.Contains(err.Error(), unlisted+" has no independent matrix row") {
			t.Fatalf("missing matrix row returned %v, want inventory refusal naming %s", err, unlisted)
		}
		var recorded bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from schema_migrations where name = $1)`, unlisted).Scan(&recorded); err != nil || recorded {
			t.Fatalf("missing-matrix refusal still ran migration=%v: %v", recorded, err)
		}
	})
	t.Run("omitted_trigger_fk_and_do_body_tables_fail", func(t *testing.T) {
		for _, arm := range []struct {
			name, sql, want string
			allowed         []string
		}{
			{
				name:    "omitted_trigger_table",
				sql:     `insert into observer_side_src (id, parent_id) values (1, 1);`,
				allowed: []string{"observer_side_src", "observer_side_parent"},
				want:    "observer_side_trigger_target",
			},
			{
				name:    "omitted_foreign_key_table",
				sql:     `insert into observer_side_src (id, parent_id) values (1, 1);`,
				allowed: []string{"observer_side_src", "observer_side_trigger_target"},
				want:    "observer_side_parent",
			},
			{
				name:    "omitted_do_body_nongraph_table",
				sql:     `do $$ begin update observer_side_do_target set id = 1 where false; end $$;`,
				allowed: nil,
				want:    "observer_side_do_target",
			},
		} {
			t.Run(arm.name, func(t *testing.T) {
				db := openTestStore(t)
				if _, err := db.Pool.Exec(ctx, `
					create table observer_side_parent (id integer primary key);
					insert into observer_side_parent values (1);
					create table observer_side_trigger_target (id integer primary key);
					create table observer_side_do_target (id integer primary key);
					create table observer_side_src (id integer primary key, parent_id integer not null references observer_side_parent (id));
					create function observer_side_trig() returns trigger language plpgsql as $$
					begin insert into observer_side_trigger_target values (new.id); return new; end $$;
					create trigger observer_side_trig after insert on observer_side_src for each row execute function observer_side_trig()`); err != nil {
					t.Fatal(err)
				}
				const controlFile = "20261217196050_observer_side_control.up.sql"
				set := migrationsThrough(t, latestVersion)
				set["migrations/"+controlFile] = &fstest.MapFile{Data: []byte(arm.sql)}
				observed, err := runObservedGraphMigrationsWith(ctx, db, set, graphObserverOptions{
					expectations: map[string]graphMigrationExpectation{
						controlFile: {Name: controlFile, Mode: "transactional", Allowed: arm.allowed},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := observed[controlFile].check(); err == nil || !strings.Contains(err.Error(), arm.want) {
					t.Fatalf("%s returned %v, want unexpected lock naming %s", arm.name, err, arm.want)
				}
			})
		}
	})
}
