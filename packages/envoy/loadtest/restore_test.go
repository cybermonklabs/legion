package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var restoreTestMasks = map[string]string{
	"agent_read_tokens.token_hash":     `sha256(convert_to('dispatch-copy:' || id::text, 'UTF8'))`,
	"agent_tokens.token_hash":          `sha256(convert_to('dispatch-copy:' || id::text, 'UTF8'))`,
	"github_connections.access_token":  `case when state = 'connected' then 'gh1:dispatch-copy' end`,
	"github_connections.refresh_token": `case when state = 'connected' and refresh_expires_at is not null then 'gh1:dispatch-copy' end`,
	"people.refresh_token":             `case when confirmed_at is null then null else 'dispatch-copy' end`,
}

const restoreTestSecret = "gh1:production-secret"

type restoreTestDump struct {
	dir    string
	source *store.Store
	srcDSN string
}

func restoreTestServer(t *testing.T) (string, url.URL) {
	t.Helper()
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL must be set to run the restore's Postgres tests")
	}
	admin = testdb.WithConnectDeadline(t, admin)
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal("DISPATCH_TEST_DATABASE_URL does not parse")
	}
	return admin, *u
}

func restoreTestTarget(t *testing.T) string {
	t.Helper()
	admin, _ := restoreTestServer(t)
	return testdb.DatabaseOn(t, admin, "", "restore_test")
}

func writeRestoreTestDump(t *testing.T, snapshot time.Time) restoreTestDump {
	t.Helper()
	ctx := context.Background()
	source := storetest.Open(t)
	writeSmallCopySource(t, source, "RST", 3)
	for _, stmt := range []string{
		`insert into people (email, confirmed_at, refresh_token) values ('confirmed@restore.invalid', now(), '` + restoreTestSecret + `'), ('pending@restore.invalid', null, null)`,
		`insert into agent_tokens (owner, name, token_hash, prefix) values ('confirmed@restore.invalid', 'laptop', convert_to('` + restoreTestSecret + `', 'UTF8'), 'dsp_1')`,
		`insert into agent_read_tokens (owner, name, token_hash, prefix, scopes) values ('confirmed@restore.invalid', 'reader', convert_to('` + restoreTestSecret + `', 'UTF8'), 'dsr_1', '{read}')`,
		`insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, refresh_token, refresh_expires_at) values
			('https://issuer.invalid', 'connected-with-refresh', 'connected', 1, 'one', '` + restoreTestSecret + `', '` + restoreTestSecret + `', now() + interval '1 day'),
			('https://issuer.invalid', 'connected-no-refresh', 'connected', 2, 'two', '` + restoreTestSecret + `', null, null),
			('https://issuer.invalid', 'unlinked', 'unlinked', null, null, '` + restoreTestSecret + `', '` + restoreTestSecret + `', null)`,
		`insert into session_titles (session_id, title, titled_at) values ('rst-titled', 'A restored session of the fixture dump', now())`,
	} {
		if _, err := source.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed the source: %v", err)
		}
	}
	var name string
	if err := source.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	_, server := restoreTestServer(t)
	srcDSN := testdb.DatabaseURL(server, name)
	src, err := newRestoreTarget(srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logger := newLogger("restore-test")
	var masked, exclude, include []string
	for _, col := range restoreMaskedColumns {
		table, _, _ := strings.Cut(col, ".")
		if !slices.Contains(masked, table) {
			masked = append(masked, table)
			exclude = append(exclude, "--exclude-table=public."+table)
			include = append(include, "--table=public."+table)
		}
	}
	args := append([]string{"--format=custom", "--file=" + filepath.Join(dir, "dispatch.pgdump")}, exclude...)
	if err := src.run(ctx, logger, "pg_dump", args...); err != nil {
		t.Fatal(err)
	}
	for _, section := range []string{"pre-data", "post-data"} {
		args := append([]string{"--schema-only", "--section=" + section, "--file=" + filepath.Join(dir, "masked-"+section+".sql")}, include...)
		if err := src.run(ctx, logger, "pg_dump", args...); err != nil {
			t.Fatal(err)
		}
	}
	load := []dumpLoadStep{{Part: "masked-pre-data.sql"}, {Part: "dispatch.pgdump", Section: "pre-data"}, {Part: "dispatch.pgdump", Section: "data"}}
	if err := os.Mkdir(filepath.Join(dir, "masked-rows"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, table := range masked {
		cols, exprs := restoreTestMaskedSelect(t, source, table)
		var rows bytes.Buffer
		conn, err := source.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Conn().PgConn().CopyTo(ctx, &rows, "copy (select "+strings.Join(exprs, ", ")+" from public."+table+") to stdout")
		conn.Release()
		if err != nil {
			t.Fatalf("copy the masked rows of %s: %v", table, err)
		}
		part := "masked-rows/" + table + ".copy"
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(part)), rows.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		load = append(load, dumpLoadStep{Part: part, Table: table, Columns: cols})
	}
	load = append(load, dumpLoadStep{Part: "masked-post-data.sql"}, dumpLoadStep{Part: "dispatch.pgdump", Section: "post-data"})
	var lastMigration string
	if err := source.Pool.QueryRow(ctx, `select max(version)::text from schema_migrations`).Scan(&lastMigration); err != nil {
		t.Fatal(err)
	}
	writeRestoreTestPartsManifest(t, dir, snapshot, lastMigration, load)
	return restoreTestDump{dir: dir, source: source, srcDSN: srcDSN}
}

func writeRestoreTestPartsManifest(t *testing.T, dir string, snapshot time.Time, lastMigration string, load []dumpLoadStep) {
	t.Helper()
	var parts []map[string]any
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		sum := sha256.Sum256(raw)
		parts = append(parts, map[string]any{"name": filepath.ToSlash(rel), "sha256": hex.EncodeToString(sum[:]), "bytes": len(raw)})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{
		"format":         1,
		"snapshot_time":  snapshot.UTC().Format(time.RFC3339Nano),
		"started_at":     snapshot.Add(-time.Minute).UTC().Format(time.RFC3339),
		"finished_at":    snapshot.Add(time.Minute).UTC().Format(time.RFC3339),
		"source":         map[string]any{"instance": "restore-test", "database": "dispatch", "server_version": "18"},
		"release":        map[string]any{"image": "ghcr.io/example/envoy@sha256:" + strings.Repeat("0", 64), "last_migration": lastMigration},
		"masked_columns": restoreMaskedColumns,
		"parts":          parts,
		"load":           load,
	}
	writeRestoreTestManifest(t, dir, manifest)
}

func restoreTestMaskedSelect(t *testing.T, source *store.Store, table string) (cols, exprs []string) {
	t.Helper()
	rows, err := source.Pool.Query(context.Background(), `select column_name from information_schema.columns
		where table_schema = 'public' and table_name = $1 order by ordinal_position`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
		if mask, ok := restoreTestMasks[table+"."+c]; ok {
			exprs = append(exprs, mask+" as "+c)
		} else {
			exprs = append(exprs, c)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return cols, exprs
}

func writeRestoreTestManifest(t *testing.T, dir string, manifest map[string]any) {
	t.Helper()
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, restoreManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readRestoreTestManifest(t *testing.T, dir string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, restoreManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func restoreTestTableDigests(t *testing.T, dsn string, maskedRead bool) map[string]string {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open %s: %v", dsn[strings.LastIndex(dsn, "/"):], err)
	}
	defer database.Pool.Close()
	rows, err := database.Pool.Query(ctx, `select c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind = 'r' order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	out := map[string]string{}
	for _, table := range tables {
		from := "public." + table
		if maskedRead && slices.ContainsFunc(restoreMaskedColumns, func(c string) bool { return strings.HasPrefix(c, table+".") }) {
			_, exprs := restoreTestMaskedSelect(t, database, table)
			from = "(select " + strings.Join(exprs, ", ") + " from public." + table + ")"
		}
		var count int64
		var digest string
		if err := database.Pool.QueryRow(ctx, `select count(*), md5(coalesce(string_agg(r::text, E'\n' order by r::text), '')) from `+from+` r`).Scan(&count, &digest); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		out[table] = fmt.Sprintf("%d rows %s", count, digest)
	}
	return out
}

func restoreTestPublicTables(t *testing.T, dsn string) int {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Pool.Close()
	var n int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pg_tables where schemaname = 'public'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestTheRestoreLoadsADumpOfASeedWithItsMaskedColumnsByTheirRules restores a seed's dump into an
// empty database, the restore starting 24 hours after the dump's snapshot: every table holds the
// source's rows, a masked column its rule's value and no seeded credential, and the database
// records the dump as the copy's source, with the restore's start as the start of the copy's build
// and the server versions of the dump's source and of the copy, which are one server here.
func TestTheRestoreLoadsADumpOfASeedWithItsMaskedColumnsByTheirRules(t *testing.T) {
	t.Parallel()
	snapshot := time.Now().Add(-25 * time.Hour).UTC()
	start := snapshot.Add(24 * time.Hour)
	dump := writeRestoreTestDump(t, snapshot)
	target := restoreTestTarget(t)
	src, err := restoreDump(context.Background(), target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: start, Jobs: 2}, newLogger("restore"))
	if err != nil {
		t.Fatalf("restoreDump: %v", err)
	}
	want := restoreTestTableDigests(t, dump.srcDSN, true)
	got := restoreTestTableDigests(t, target, false)
	if len(got) != len(want) {
		t.Errorf("the restored database holds %d tables, the source %d", len(got), len(want))
	}
	for table, w := range want {
		if got[table] != w {
			t.Errorf("table %s: restored %q, want the source's (masked) %q", table, got[table], w)
		}
	}
	ctx := context.Background()
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Pool.Close()
	var leaks int
	if err := restored.Pool.QueryRow(ctx, `select
		(select count(*) from people where refresh_token = $1) +
		(select count(*) from github_connections where access_token = $1 or refresh_token = $1) +
		(select count(*) from agent_tokens where token_hash = convert_to($1, 'UTF8')) +
		(select count(*) from agent_read_tokens where token_hash = convert_to($1, 'UTF8'))`, restoreTestSecret).Scan(&leaks); err != nil {
		t.Fatal(err)
	}
	if leaks != 0 {
		t.Errorf("the restored database holds %d seeded credentials", leaks)
	}
	recorded, ok, err := readRestoreSource(ctx, restored.Pool)
	if err != nil || !ok {
		t.Fatalf("read the restore's source record: ok %t, %v", ok, err)
	}
	raw, err := os.ReadFile(filepath.Join(dump.dir, restoreManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if recorded.Kind != copySourceDump || !recorded.SnapshotTime.Equal(snapshot) || recorded.DumpPrefix != "dumps/test/" ||
		recorded.ManifestSHA256 != hex.EncodeToString(sum[:]) || recorded.ReleaseLastMigration == "" || recorded.RestoredAt == nil ||
		!recorded.BuildStartedAt.Equal(start) {
		t.Errorf("the source record is %+v; want kind dump, snapshot %s, the manifest's SHA-256 and last migration, and the build's start %s", recorded, snapshot, start)
	}
	if recorded.SnapshotTime != src.SnapshotTime || recorded.ManifestSHA256 != src.ManifestSHA256 {
		t.Errorf("the recorded source %+v is not the one restoreDump returned %+v", recorded, src)
	}
	var server, dumped, copied string
	if err := restored.Pool.QueryRow(ctx, `select current_setting('server_version'),
		coalesce(record->>'dump_server_version', ''), coalesce(record->>'copy_server_version', '')
		from `+restoreSourceSchema+`.source`).Scan(&server, &dumped, &copied); err != nil {
		t.Fatal(err)
	}
	if dumped != server || copied != server {
		t.Errorf("the source record names the dump's server version %q and the copy's %q; want the test server's %q for both", dumped, copied, server)
	}
}

// TestTheRestoreCreatesTheDumpsExtensionsInADatabaseThatHoldsNone restores a seed's dump into a
// database made from template0, which holds no extension, as a server whose template1 holds none
// of Dispatch's would make it: the restore creates the dump's vector, pg_textsearch and btree_gin
// before the masked tables' structure, and every table holds the source's rows. vector and
// pg_textsearch are not trusted extensions, so only a superuser creates them, and the test skips
// where its login is not one.
func TestTheRestoreCreatesTheDumpsExtensionsInADatabaseThatHoldsNone(t *testing.T) {
	t.Parallel()
	admin, _ := restoreTestServer(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	var superuser bool
	err = conn.QueryRow(ctx, `select rolsuper from pg_roles where rolname = current_user`).Scan(&superuser)
	_ = conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !superuser {
		t.Skip("the test's login is no superuser, so it cannot create vector or pg_textsearch, which are not trusted")
	}
	dump := writeRestoreTestDump(t, time.Now().Add(-time.Hour).UTC())
	target := testdb.DatabaseOn(t, admin, "template0", "restore_test")
	if _, err := restoreDump(ctx, target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: time.Now().UTC(), Jobs: 2}, newLogger("restore")); err != nil {
		t.Fatalf("restoreDump into a database with no extension: %v", err)
	}
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Pool.Close()
	var extensions []string
	if err := restored.Pool.QueryRow(ctx, `select coalesce(array_agg(extname::text order by extname), '{}') from pg_extension
		where extname in ('btree_gin', 'pg_textsearch', 'vector')`).Scan(&extensions); err != nil {
		t.Fatal(err)
	}
	if want := []string{"btree_gin", "pg_textsearch", "vector"}; !slices.Equal(extensions, want) {
		t.Errorf("the restored database holds the extensions %v; want %v", extensions, want)
	}
	want := restoreTestTableDigests(t, dump.srcDSN, true)
	got := restoreTestTableDigests(t, target, false)
	for table, w := range want {
		if got[table] != w {
			t.Errorf("table %s: restored %q, want the source's (masked) %q", table, got[table], w)
		}
	}
}

// TestTheRestoreBuildsABM25IndexWhereNoParallelWorkerCanLaunch restores, with --jobs 2, the dump of
// a table of 100,000 rows with a bm25 index into a database whose max_parallel_workers is 0, where
// no parallel worker can launch. The table's parallel_workers storage parameter makes the planner
// give each build of its indexes parallel workers, and pg_textsearch builds a bm25 index with them
// where the table's reltuples is 100,000 or more, as the statistics the dump carries (pg_dump
// --statistics) set it before the index builds. The restore builds the index; the same restore
// without restorePGOptions fails, pg_textsearch answering "parallel index build: could not launch
// any workers".
//
//nolint:paralleltest // it replaces the package variable restorePGOptions.
func TestTheRestoreBuildsABM25IndexWhereNoParallelWorkerCanLaunch(t *testing.T) {
	admin, _ := restoreTestServer(t)
	ctx := context.Background()
	srcDSN := testdb.DatabaseOn(t, admin, "", "restore_test")
	src, err := pgx.Connect(ctx, srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`create extension if not exists pg_textsearch`,
		`create table bm25_items (id integer, body text) with (parallel_workers = 2)`,
		`insert into bm25_items select g, 'word' || (g % 97) from generate_series(1, 100000) g`,
		`analyze bm25_items`,
		`set max_parallel_maintenance_workers = 0`,
		`create index bm25_items_body on bm25_items using bm25 (body) with (text_config = 'english')`,
	} {
		if _, err := src.Exec(ctx, stmt); err != nil {
			_ = src.Close(ctx)
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := src.Close(ctx); err != nil {
		t.Fatal(err)
	}
	dumper, err := newRestoreTarget(srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := dumper.run(ctx, newLogger("restore-test"), "pg_dump", "--format=custom", "--statistics", "--file="+filepath.Join(dir, "bm25.pgdump")); err != nil {
		t.Fatal(err)
	}
	writeRestoreTestPartsManifest(t, dir, restoreRecentSnapshot(), "0", []dumpLoadStep{
		{Part: "bm25.pgdump", Section: "pre-data"}, {Part: "bm25.pgdump", Section: "data"}, {Part: "bm25.pgdump", Section: "post-data"},
	})
	restore := func(t *testing.T) (string, string, error) {
		t.Helper()
		target := restoreTestTarget(t)
		conn, err := pgx.Connect(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, "alter database "+pgx.Identifier{conn.Config().Database}.Sanitize()+" set max_parallel_workers = 0")
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		_, err = restoreDump(ctx, target, restoreOptions{Dir: dir, DumpPrefix: "dumps/test/", Start: time.Now().UTC(), Jobs: 2}, newLogger("restore", &out))
		return target, out.String(), err
	}
	t.Run("restorePGOptions", func(t *testing.T) {
		target, logged, err := restore(t)
		if err != nil {
			t.Fatalf("restoreDump: %v; it logged:\n%s", err, logged)
		}
		conn, err := pgx.Connect(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		var rows int64
		var valid bool
		if err := conn.QueryRow(ctx, `select (select count(*) from bm25_items),
			(select indisvalid from pg_index where indexrelid = 'bm25_items_body'::regclass)`).Scan(&rows, &valid); err != nil {
			t.Fatal(err)
		}
		if rows != 100000 || !valid {
			t.Errorf("the restored table holds %d rows, and its bm25 index is valid: %t; want 100000 rows and a valid index", rows, valid)
		}
	})
	t.Run("no restorePGOptions", func(t *testing.T) {
		was := restorePGOptions
		restorePGOptions = ""
		t.Cleanup(func() { restorePGOptions = was })
		_, logged, err := restore(t)
		const step, refusal = "load step 2 (bm25.pgdump --section=post-data)", "parallel index build: could not launch any workers"
		if err == nil || !strings.Contains(err.Error(), step) || !strings.Contains(logged, refusal) {
			t.Errorf("without restorePGOptions the restore answered %v, logging:\n%s\nwant a failure of %s, pg_restore logging %q", err, logged, step, refusal)
		}
	})
}

// missingExtensions, which the restore reads before it creates or loads anything, names the
// extension the target's server does not offer and none of those it offers.
func TestTheRestoreNamesAnExtensionTheTargetsServerDoesNotOffer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, restoreTestTarget(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	missing, err := missingExtensions(ctx, conn, []string{"btree_gin", "no_such_extension", "vector"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(missing, []string{"no_such_extension"}) {
		t.Errorf("the server offers no extension %v; want only no_such_extension", missing)
	}
}

func restoreRefusal(t *testing.T, snapshot, start time.Time, change func(dir string, manifest map[string]any), want ...string) {
	t.Helper()
	dump := writeRestoreTestDump(t, snapshot)
	manifest := readRestoreTestManifest(t, dump.dir)
	change(dump.dir, manifest)
	writeRestoreTestManifest(t, dump.dir, manifest)
	target := restoreTestTarget(t)
	_, err := restoreDump(context.Background(), target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: start, Jobs: 2}, newLogger("restore"))
	if err == nil {
		t.Fatal("restoreDump loaded the dump; want a refusal")
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the refusal %q does not say %q", err, w)
		}
	}
	if n := restoreTestPublicTables(t, target); n != 0 {
		t.Errorf("the refused restore left %d tables in the target; it must load nothing", n)
	}
}

func restoreRecentSnapshot() time.Time { return time.Now().Add(-time.Hour).UTC() }

func TestTheRestoreRefusesAManifestThatLacksAField(t *testing.T) {
	t.Parallel()
	restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(_ string, m map[string]any) {
		delete(m["release"].(map[string]any), "last_migration")
	}, "lacks release.last_migration")
}

func TestTheRestoreRefusesOtherMaskedColumnsThanTheDecisions(t *testing.T) {
	t.Parallel()
	restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(_ string, m map[string]any) {
		m["masked_columns"] = []string{"agent_read_tokens.token_hash", "agent_tokens.token_hash", "github_connections.access_token", "github_connections.refresh_token"}
	}, "masked columns", "people.refresh_token")
}

var restoreTestTableMasks = map[string][]string{
	"passkey_links":      {"passkey_links.token_sha256"},
	"push_subscriptions": {"push_deliveries.endpoint", "push_subscriptions.auth", "push_subscriptions.endpoint", "push_subscriptions.p256dh"},
}

func TestTheRestoreRefusesATablesMaskedColumnsWithoutItsTable(t *testing.T) {
	t.Parallel()
	for table, columns := range restoreTestTableMasks {
		t.Run(table, func(t *testing.T) {
			restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(_ string, m map[string]any) {
				m["masked_columns"] = append(slices.Clone(restoreMaskedColumns), columns...)
			}, "masked columns", columns[0])
		})
	}
}

// TestTheRestoreWantsATablesMaskedColumnsExactlyWhenTheDumpHoldsItsRows: a dump that holds a
// masked table's rows and names each of its masked columns is taken, and one that leaves one out,
// or names them without the rows, is refused.
func TestTheRestoreWantsATablesMaskedColumnsExactlyWhenTheDumpHoldsItsRows(t *testing.T) {
	t.Parallel()
	for table, columns := range restoreTestTableMasks {
		held := []dumpLoadStep{{Part: "masked-rows/" + table + ".copy", Table: table}}
		named := append(slices.Clone(restoreMaskedColumns), columns...)
		if err := (&dumpManifest{MaskedColumns: named, Load: held}).checkMaskedColumns(); err != nil {
			t.Errorf("a dump holding %s's rows and naming its masked columns was refused: %v", table, err)
		}
		last := columns[len(columns)-1]
		if err := (&dumpManifest{MaskedColumns: named[:len(named)-1], Load: held}).checkMaskedColumns(); err == nil || !strings.Contains(err.Error(), last) {
			t.Errorf("a dump holding %s's rows without masked column %s answered %v; want a refusal naming it", table, last, err)
		}
		if err := (&dumpManifest{MaskedColumns: named}).checkMaskedColumns(); err == nil || !strings.Contains(err.Error(), columns[0]) {
			t.Errorf("a dump naming %s's masked columns without its rows answered %v; want a refusal naming them", table, err)
		}
	}
}

// TestTheRestoreRefusesAChangedPartBeforeItLoadsAnything changes a part in a way that still loads,
// so only the part's check stops the restore.
func TestTheRestoreRefusesAChangedPartBeforeItLoadsAnything(t *testing.T) {
	t.Parallel()
	restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(dir string, _ map[string]any) {
		f, err := os.OpenFile(filepath.Join(dir, "masked-post-data.sql"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("-- changed after the writer wrote the manifest\n"); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}, "part masked-post-data.sql")
}

// TestTheRestoreRefusesASnapshot25HoursBeforeItsStart: the copy's build starts with the restore, so
// a restore that starts 25 hours after the dump's snapshot loads nothing, and names both times.
func TestTheRestoreRefusesASnapshot25HoursBeforeItsStart(t *testing.T) {
	t.Parallel()
	snapshot := time.Now().Add(-25 * time.Hour).UTC().Truncate(time.Second)
	start := snapshot.Add(25 * time.Hour)
	restoreRefusal(t, snapshot, start, func(string, map[string]any) {},
		"25h0m0s", snapshot.Format(time.RFC3339Nano), start.Format(time.RFC3339))
}

func restoreTestTOC(dumpedFrom string) string {
	var b strings.Builder
	b.WriteString(";\n; Archive created at 2026-12-19 03:00:00 UTC\n;     dbname: dispatch\n;     TOC Entries: 2\n" +
		";     Compression: gzip\n;     Dump Version: 1.16-0\n;     Format: CUSTOM\n;     Integer: 4 bytes\n;     Offset: 8 bytes\n")
	if dumpedFrom != "" {
		b.WriteString(";     Dumped from database version: " + dumpedFrom + "\n")
	}
	b.WriteString(";     Dumped by pg_dump version: 18.7 (Debian 18.7-1.pgdg13+5)\n;\n;\n; Selected TOC Entries:\n;\n" +
		"2; 3079 16384 EXTENSION - vector\n3735; 0 0 COMMENT - EXTENSION vector\n")
	return b.String()
}

// TestTheRestoreRefusesADumpOfAnotherMinorThanTheCopysPostgres: a dump whose TOC names 18.6 is
// refused on a copy that runs 18.7, naming both, and taken on a copy that runs 18.6 of another
// package build.
func TestTheRestoreRefusesADumpOfAnotherMinorThanTheCopysPostgres(t *testing.T) {
	t.Parallel()
	dump, err := dumpServerVersion(map[string]dumpTOC{"dispatch.pgdump": {serverVersion: tocServerVersion(restoreTestTOC("18.6 (Debian 18.6-1.pgdg13+1)"))}})
	if err != nil {
		t.Fatalf("a TOC that names 18.6: %v", err)
	}
	const refusal = "the dump is of PostgreSQL 18.6 and the copy runs 18.7: a run counts only on the source's version; bring the copy up on an image of 18.6"
	if err := checkCopyServerVersion(dump, "18.7 (Debian 18.7-1.pgdg13+5)"); err == nil || err.Error() != refusal {
		t.Errorf("a dump of %s on a copy of 18.7 answered %v; want %q", dump, err, refusal)
	}
	if err := checkCopyServerVersion(dump, "18.6 (Debian 18.6-1.pgdg13+2)"); err != nil {
		t.Errorf("a dump of %s on a copy of 18.6 was refused: %v", dump, err)
	}
}

func TestTheRestoreRefusesADumpWhoseTOCNamesNoVersion(t *testing.T) {
	t.Parallel()
	_, err := dumpServerVersion(map[string]dumpTOC{"dispatch.pgdump": {serverVersion: tocServerVersion(restoreTestTOC(""))}})
	if err == nil || !strings.Contains(err.Error(), "the TOC of part dispatch.pgdump names no PostgreSQL version") {
		t.Errorf("a TOC that names no version answered %v; want a refusal naming the part", err)
	}
}

func TestTheRestoreRefusesADumpWhosePartsNameTwoVersions(t *testing.T) {
	t.Parallel()
	_, err := dumpServerVersion(map[string]dumpTOC{
		"a.pgdump": {serverVersion: tocServerVersion(restoreTestTOC("18.6"))},
		"b.pgdump": {serverVersion: tocServerVersion(restoreTestTOC("18.7"))},
	})
	if err == nil || !strings.Contains(err.Error(), "a.pgdump and b.pgdump") || !strings.Contains(err.Error(), "18.6 and 18.7") {
		t.Errorf("parts dumped from 18.6 and 18.7 answered %v; want a refusal naming both", err)
	}
}

// TestTheRestoreRefusesADumpWithNoCustomFormatPartBeforeItLoadsAnything: no TOC names the version
// of a dump of .sql and .copy parts alone, so the restore loads none of them.
func TestTheRestoreRefusesADumpWithNoCustomFormatPartBeforeItLoadsAnything(t *testing.T) {
	t.Parallel()
	restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(dir string, m map[string]any) {
		if err := os.Remove(filepath.Join(dir, "dispatch.pgdump")); err != nil {
			t.Fatal(err)
		}
		custom := func(v any) bool {
			e := v.(map[string]any)
			return e["name"] == "dispatch.pgdump" || e["part"] == "dispatch.pgdump"
		}
		m["parts"] = slices.DeleteFunc(m["parts"].([]any), custom)
		m["load"] = slices.DeleteFunc(m["load"].([]any), custom)
	}, "the dump holds no custom-format part")
}

func restoreTestStageManifest(t *testing.T, dir string, parts map[string][]byte) *dumpManifest {
	t.Helper()
	m := &dumpManifest{parts: map[string]bool{}}
	for _, name := range slices.Sorted(maps.Keys(parts)) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, parts[name], 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(parts[name])
		n := int64(len(parts[name]))
		m.Parts = append(m.Parts, dumpPart{Name: name, SHA256: hex.EncodeToString(sum[:]), Bytes: &n})
		m.parts[name] = true
	}
	return m
}

// TestTheStagedCopyHoldsEachPartByteForByte stages a part of four ranges and a part smaller than
// one from a directory standing for the dump's mount: each staged part equals its source byte for
// byte and passes the size and SHA-256 check, which refuses a staged part one byte short and one
// with a byte changed at a range's edge, naming the part.
func TestTheStagedCopyHoldsEachPartByteForByte(t *testing.T) {
	t.Parallel()
	mount, stage := t.TempDir(), t.TempDir()
	big := make([]byte, 1<<20+12345)
	for i := range big {
		big[i] = byte(i*7 + i/251)
	}
	parts := map[string][]byte{"dispatch.pgdump": big, "sql/masked-post-data.sql": []byte("-- a part smaller than one range\n")}
	m := restoreTestStageManifest(t, mount, parts)
	copied, err := stageDumpParts(context.Background(), mount, stage, m, 4, openDumpPartFile, newLogger("restore"))
	if err != nil {
		t.Fatalf("stageDumpParts: %v", err)
	}
	if want := int64(len(big) + len(parts["sql/masked-post-data.sql"])); copied != want {
		t.Errorf("the stage copied %d bytes, want %d", copied, want)
	}
	for name, want := range parts {
		got, err := os.ReadFile(filepath.Join(stage, filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("the staged %s differs from its source (%d of %d bytes, %v)", name, len(got), len(want), err)
		}
	}
	if checked, err := checkDumpParts(stage, m); err != nil || checked != copied {
		t.Fatalf("the staged parts' check gives %d bytes and %v, want %d and no refusal", checked, err, copied)
	}
	staged := filepath.Join(stage, "dispatch.pgdump")
	if err := os.Truncate(staged, int64(len(big)-1)); err != nil {
		t.Fatal(err)
	}
	if _, err := checkDumpParts(stage, m); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("part dispatch.pgdump holds %d bytes; the manifest says %d", len(big)-1, len(big))) {
		t.Errorf("a staged part one byte short gives %v, want its size refused by name", err)
	}
	changed := slices.Clone(big)
	changed[len(big)/4] ^= 0xff
	if err := os.WriteFile(staged, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkDumpParts(stage, m); err == nil || !strings.Contains(err.Error(), "part dispatch.pgdump has SHA-256 ") {
		t.Errorf("a staged part with a byte changed gives %v, want its SHA-256 refused by name", err)
	}
}

type restoreTestRead struct{ off, n int64 }

type restoreTestHandle struct {
	f     *os.File
	mu    *sync.Mutex
	reads *[]restoreTestRead
}

func (h restoreTestHandle) ReadAt(p []byte, off int64) (int, error) {
	n, err := h.f.ReadAt(p, off)
	h.mu.Lock()
	*h.reads = append(*h.reads, restoreTestRead{off, int64(n)})
	h.mu.Unlock()
	return n, err
}

func (h restoreTestHandle) Close() error { return h.f.Close() }

// TestEachStagedRangeReadsThroughAHandleOfItsOwnFromItsStartToItsEnd stages a part of three
// ranges, each longer than one read, through an opener that records each handle's reads: every
// handle reads one range, from the range's start to its end with each read where the last ended,
// as a FUSE mount such as gcsfuse needs to read each range as one sequential stream.
func TestEachStagedRangeReadsThroughAHandleOfItsOwnFromItsStartToItsEnd(t *testing.T) {
	t.Parallel()
	mount, stage := t.TempDir(), t.TempDir()
	const readers, span = 3, 5 << 20
	part := make([]byte, readers*span)
	for i := range part {
		part[i] = byte(i*13 + i/509)
	}
	m := restoreTestStageManifest(t, mount, map[string][]byte{"dispatch.pgdump": part})
	var mu sync.Mutex
	var handles []*[]restoreTestRead
	open := func(name string) (dumpPartReader, error) {
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		reads := &[]restoreTestRead{}
		mu.Lock()
		handles = append(handles, reads)
		mu.Unlock()
		return restoreTestHandle{f: f, mu: &mu, reads: reads}, nil
	}
	if _, err := stageDumpParts(context.Background(), mount, stage, m, readers, open, newLogger("restore")); err != nil {
		t.Fatalf("stageDumpParts: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(stage, "dispatch.pgdump")); err != nil || !bytes.Equal(got, part) {
		t.Fatalf("the staged part differs from its source (%d of %d bytes, %v)", len(got), len(part), err)
	}
	starts := map[int64]bool{}
	for i, reads := range handles {
		if len(*reads) == 0 {
			t.Errorf("handle %d read nothing", i)
			continue
		}
		start := (*reads)[0].off
		at := start
		for _, r := range *reads {
			if r.off != at {
				t.Errorf("handle %d read at %d after reading to %d: its reads are not one sequential stream (%v)", i, r.off, at, *reads)
				break
			}
			at += r.n
		}
		if start%span != 0 || at != start+span {
			t.Errorf("handle %d read bytes %d to %d, want exactly one range of %d bytes from a range's start", i, start, at, int64(span))
		}
		starts[start] = true
	}
	if len(starts) != readers {
		t.Errorf("%d handles read %d distinct ranges, want each of the %d ranges through a handle of its own", len(handles), len(starts), readers)
	}
}

// TestTheStagedCopyRefusesPartsLargerThanTheStagesFreeSpace: parts whose total, as the manifest
// gives it, is above the stage's free space are refused before any byte is copied, naming both.
func TestTheStagedCopyRefusesPartsLargerThanTheStagesFreeSpace(t *testing.T) {
	t.Parallel()
	mount, stage := t.TempDir(), t.TempDir()
	m := restoreTestStageManifest(t, mount, map[string][]byte{"dispatch.pgdump": []byte("a small part")})
	huge := int64(1) << 60
	m.Parts[0].Bytes = &huge
	_, err := stageDumpParts(context.Background(), mount, stage, m, 4, openDumpPartFile, newLogger("restore"))
	if err == nil || !strings.Contains(err.Error(), "1152921504606846976 bytes") || !strings.Contains(err.Error(), "bytes free in "+stage) {
		t.Errorf("parts above the stage's free space give %v, want a refusal naming their total and the free space", err)
	}
	if entries, err := os.ReadDir(stage); err != nil || len(entries) != 0 {
		t.Errorf("the refused stage holds %d entries (%v), want none", len(entries), err)
	}
}

// TestTheOffsetRepairMakesAStreamedDumpTheFileDump dumps one database to a file and to a pipe:
// pg_dump writes the data offsets into the file's TOC and leaves them unset in the pipe's, and the
// repair fills them so the two archives hold the same bytes apart from the header's dump time.
func TestTheOffsetRepairMakesAStreamedDumpTheFileDump(t *testing.T) {
	t.Parallel()
	admin, _ := restoreTestServer(t)
	dsn := testdb.DatabaseOn(t, admin, "", "dump_offsets")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`create table wide (id int primary key, body text)`,
		`insert into wide select i, repeat(md5(i::text), 40) from generate_series(1, 20000) i`,
		`create table narrow (id int)`,
		`insert into narrow select generate_series(1, 1000)`,
		`create table empty (id int)`,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = conn.Close(ctx)
	target, err := newRestoreTarget(dsn)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "file.pgdump")
	if err := target.run(ctx, newLogger("offsets-test"), "pg_dump", "--format=custom", "--compress=zstd", "--file="+file); err != nil {
		t.Fatal(err)
	}
	var piped, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "pg_dump", "--format=custom", "--compress=zstd")
	cmd.Env = append(os.Environ(), target.env...)
	cmd.Stdout, cmd.Stderr = &piped, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("pg_dump to a pipe: %v %s", err, &stderr)
	}
	stream := filepath.Join(dir, "stream.pgdump")
	if err := os.WriteFile(stream, piped.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	clock := 12 + 7*(1+int(want[8]))
	firstDifference := func(got []byte) int {
		for i := range max(len(got), len(want)) {
			if i >= 12 && i < clock {
				continue
			}
			if i >= len(got) || i >= len(want) || got[i] != want[i] {
				return i
			}
		}
		return -1
	}
	if at := firstDifference(piped.Bytes()); at < 0 {
		t.Fatal("the piped dump already equals the file dump, so the repair would prove nothing")
	}

	fill, err := fillDumpOffsets(stream, true)
	if err != nil {
		t.Fatal(err)
	}
	if fill.DataBlocks != 3 || fill.Filled != 3 {
		t.Errorf("the repair found %d data blocks and wrote %d offsets; want 3 of each, one a table", fill.DataBlocks, fill.Filled)
	}
	got, err := os.ReadFile(stream)
	if err != nil {
		t.Fatal(err)
	}
	if at := firstDifference(got); at >= 0 {
		t.Errorf("the repaired dump differs from the file dump at byte %d of %d", at, len(want))
	}

	if fill, err := fillDumpOffsets(file, true); err != nil || fill.Filled != 0 {
		t.Errorf("the repair of the file dump wrote %d offsets (%v); want none, since pg_dump wrote them", fill.Filled, err)
	}
	if again, _ := os.ReadFile(file); !bytes.Equal(again, want) {
		t.Error("the repair changed the file dump, whose offsets pg_dump had written")
	}

	older := slices.Clone(piped.Bytes())
	older[6] = 15
	refused := filepath.Join(dir, "older.pgdump")
	if err := os.WriteFile(refused, older, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fillDumpOffsets(refused, true); err == nil || !strings.Contains(err.Error(), "1.16") {
		t.Errorf("the repair of an archive of version 1.15 answered %v; want a refusal naming version 1.16", err)
	}
}
