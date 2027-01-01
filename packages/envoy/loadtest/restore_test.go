package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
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

const restoreTestNoRows = "0 rows d41d8cd98f00b204e9800998ecf8427e"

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

var restoreDumpParts struct {
	sync.Mutex
	parts map[string][]byte
}

func openRestoreTestSource(t *testing.T) (*store.Store, string) {
	t.Helper()
	source := storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-restore-source", Fill: func(_ context.Context, source *store.Store) error {
		seedRestoreTestSource(t, source)
		if t.Failed() {
			return fmt.Errorf("seed the restore template for %s: test failed", t.Name())
		}
		return nil
	}})
	_, server := restoreTestServer(t)
	return source, testdb.DatabaseURL(server, source.Pool.Config().ConnConfig.Database)
}

func writeRestoreTestDump(t *testing.T, snapshot time.Time) restoreTestDump {
	t.Helper()
	source, srcDSN := openRestoreTestSource(t)
	dir := t.TempDir()
	for name, raw := range restoreTestDumpParts(t, source) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	manifest := readRestoreTestManifest(t, dir)
	manifest["snapshot_time"] = snapshot.UTC().Format(time.RFC3339Nano)
	manifest["started_at"] = snapshot.Add(-time.Minute).UTC().Format(time.RFC3339)
	manifest["finished_at"] = snapshot.Add(time.Minute).UTC().Format(time.RFC3339)
	writeRestoreTestManifest(t, dir, manifest)
	return restoreTestDump{dir: dir, source: source, srcDSN: srcDSN}
}

func restoreTestDumpParts(t *testing.T, source *store.Store) map[string][]byte {
	t.Helper()
	restoreDumpParts.Lock()
	defer restoreDumpParts.Unlock()
	if restoreDumpParts.parts != nil {
		return restoreDumpParts.parts
	}
	dump := dumpRestoreTestSource(t, source, time.Now())
	parts := map[string][]byte{}
	if err := filepath.WalkDir(dump.dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dump.dir, path)
		if err != nil {
			return err
		}
		parts[name] = raw
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	restoreDumpParts.parts = parts
	return parts
}

func writeDirectRestoreTestDump(t *testing.T, snapshot time.Time) restoreTestDump {
	t.Helper()
	source := storetest.Open(t)
	seedRestoreTestSource(t, source)
	return dumpRestoreTestSource(t, source, snapshot)
}

func seedRestoreTestSource(t *testing.T, source *store.Store) {
	t.Helper()
	ctx := context.Background()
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
}

func dumpRestoreTestSource(t *testing.T, source *store.Store, snapshot time.Time) restoreTestDump {
	t.Helper()
	ctx := context.Background()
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
		if maskedRead && table == searchUnwrittenTable {
			out[table] = restoreTestNoRows
			continue
		}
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
// records the dump as the copy's source, with the restore's start as the start of the copy's build.
func TestTheRestoreLoadsADumpOfASeedWithItsMaskedColumnsByTheirRules(t *testing.T) {
	t.Parallel()
	snapshot := time.Now().Add(-25 * time.Hour).UTC()
	start := snapshot.Add(24 * time.Hour)
	dump := writeDirectRestoreTestDump(t, snapshot)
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

// writeDumpOfIssues writes the dump of an issues table that holds a row and, with policy, a policy
// for the role dispatch_app, then drops the database and the role from the server.
func writeDumpOfIssues(t *testing.T, admin *pgx.Conn, server url.URL, policy bool) string {
	t.Helper()
	ctx := context.Background()
	execute := func(conn *pgx.Conn, statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	execute(admin, `create role dispatch_app`, `create database policy_source`)
	source := testdb.DatabaseURL(server, "policy_source")
	conn, err := pgx.Connect(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	execute(conn, `create table issues (key text primary key)`, `insert into issues values ('RLS-1')`,
		`create table projects (key text primary key, created_at timestamptz not null)`)
	if policy {
		execute(conn, `alter table issues enable row level security`, `create policy issue_viewer on issues for all to dispatch_app using (true)`)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	from, err := newRestoreTarget(source)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "dispatch.pgdump")
	if err := from.run(ctx, newLogger("restore-test"), "pg_dump", "--format=custom", "--file="+file); err != nil {
		t.Fatal(err)
	}
	execute(admin, `drop database policy_source`, `drop role dispatch_app`)
	return file
}

// rolesOfTheMigrations reads the roles that a migrated database's grants and row policies name.
func rolesOfTheMigrations(t *testing.T) []string {
	t.Helper()
	var names []string
	if err := storetest.OpenWithReadRole(t).Pool.QueryRow(t.Context(), `select array_agg(distinct r.rolname::text)
		from pg_shdepend d join pg_roles r on r.oid = d.refobjid join pg_database b on b.oid = d.dbid
		where b.datname = current_database() and d.refclassid = 'pg_authid'::regclass and d.deptype in ('a', 'r')
			and r.rolname <> current_user`).Scan(&names); err != nil {
		t.Fatalf("read the roles that the migrations name: %v", err)
	}
	if len(names) == 0 {
		t.Fatal("a migrated database names no role")
	}
	return names
}

// TestARestoreMakesTheRolesOfADumpsPolicy restores, as a login that is no superuser, a dump whose
// issues table has a policy for dispatch_app into a server that has no such role, and then into a
// second database of that server, where the roles stand. pg_dump writes the role's name into the
// policy with --no-owner and --no-privileges too. Each time the policy names dispatch_app, the role
// can neither log in nor pass row security, and the restoring login can take it and inherits
// nothing from it. A login that may create no role is refused before the restore writes anything,
// so the same database takes the next restore. A dump without a policy, restored once the server has
// lost the roles again, brings each role that the migrations name too, since those that run after the
// restore name them and none makes them again. Roles belong to a server, so each case has a server
// of its own, and no other test sees them.
func TestARestoreMakesTheRolesOfADumpsPolicy(t *testing.T) {
	t.Parallel()
	named := rolesOfTheMigrations(t)
	for _, form := range []struct {
		name    string
		restore func(t *testing.T, file, target string) error
	}{
		{"a dump", func(t *testing.T, file, target string) error {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "dispatch.pgdump"), raw, 0o644); err != nil {
				t.Fatal(err)
			}
			var load []dumpLoadStep
			for _, section := range restoreSections {
				load = append(load, dumpLoadStep{Part: "dispatch.pgdump", Section: section})
			}
			writeRestoreTestPartsManifest(t, dir, restoreRecentSnapshot(), "20261225194950", load)
			_, err = restoreDump(t.Context(), target, restoreOptions{Dir: dir, DumpPrefix: "dumps/test/", Start: time.Now().UTC(), Jobs: 2}, newLogger("restore"))
			return err
		}},
		{"a seed", func(t *testing.T, file, target string) error {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			seed, dir := writeRestoreTestSeedParts(t, raw), t.TempDir()
			carryRestoreTestSeed(t, seed, dir, seed.parts)
			_, err = restoreSeed(t.Context(), target, restoreTestSeedOptions(seed, dir, time.Minute, time.Now().UTC()), newLogger("restore"))
			return err
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			_, dsn := continuationPostgres(t)
			server, err := url.Parse(dsn)
			if err != nil {
				t.Fatal(err)
			}
			admin, err := pgx.Connect(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = admin.Close(context.WithoutCancel(ctx)) }()
			file, bare := writeDumpOfIssues(t, admin, *server, true), writeDumpOfIssues(t, admin, *server, false)
			for _, statement := range []string{`create role restorer login`, `create database first owner restorer`, `create database second owner restorer`} {
				if _, err := admin.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			server.User = url.User("restorer")
			if err := form.restore(t, file, testdb.DatabaseURL(*server, "first")); err == nil || !strings.Contains(err.Error(), "make the roles of Dispatch's migrations") {
				t.Errorf("the restore of a login that may create no role answers %v, want the refusal to name the migrations' roles", err)
			}
			if _, err := admin.Exec(ctx, `alter role restorer createrole`); err != nil {
				t.Fatal(err)
			}
			for _, database := range []string{"first", "second"} {
				target := testdb.DatabaseURL(*server, database)
				if err := form.restore(t, file, target); err != nil {
					t.Fatalf("the %s restore into the server: %v", database, err)
				}
				restored, err := pgx.Connect(ctx, target)
				if err != nil {
					t.Fatal(err)
				}
				var policy string
				var bound, limited, settable, inherited bool
				err = restored.QueryRow(ctx, `select
					(select tablename || ' ' || policyname || ' ' || roles::text from pg_policies),
					(select not (rolcanlogin or rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls or rolinherit) from pg_roles where rolname = 'dispatch_app'),
					(select not rolcanlogin from pg_roles where rolname = 'dispatch_row_limited'),
					pg_has_role('restorer', 'dispatch_app', 'SET'), pg_has_role('restorer', 'dispatch_app', 'USAGE')`).
					Scan(&policy, &bound, &limited, &settable, &inherited)
				_ = restored.Close(ctx)
				if err != nil {
					t.Fatalf("read the policy and the roles after the %s restore: %v", database, err)
				}
				if want := "issues issue_viewer {dispatch_app}"; policy != want || !bound || !limited || !settable || inherited {
					t.Errorf("after the %s restore the policy is %q (want %q), dispatch_app is without a login and every privilege %t, dispatch_row_limited without a login %t, the login can take dispatch_app %t and inherits it %t (want true, true, true, false)",
						database, policy, want, bound, limited, settable, inherited)
				}
			}
			for _, statement := range []string{`drop database first`, `drop database second`, `drop role dispatch_app`, `drop role dispatch_row_limited`,
				`drop role if exists dispatch_reader`, `create database third owner restorer`} {
				if _, err := admin.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := form.restore(t, bare, testdb.DatabaseURL(*server, "third")); err != nil {
				t.Fatalf("the restore without a policy: %v", err)
			}
			var missing []string
			if err := admin.QueryRow(ctx, `select coalesce(array_agg(n order by n), '{}') from unnest($1::text[]) n
				where not exists (select from pg_roles where rolname = n and not rolcanlogin)`, named).Scan(&missing); err != nil {
				t.Fatal(err)
			}
			if len(missing) > 0 {
				t.Errorf("after the restore without a policy the server has no role %s without a login, which the migrations name", strings.Join(missing, ", "))
			}
		})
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
		`create table projects (key text, created_at timestamptz)`,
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

type restoreTestProjects struct {
	ReadAt    string            `json:"read_at"`
	Keys      []string          `json:"public_projects"`
	Count     int               `json:"count"`
	CreatedAt map[string]string `json:"created_at"`
}

func restoreTestProjectsOf(t *testing.T, database pgSession, snapshot time.Time) restoreTestProjects {
	t.Helper()
	const microseconds = "2006-01-02T15:04:05.000000Z"
	rows, err := database.Query(t.Context(), `select key, created_at from projects`)
	if err != nil {
		t.Fatal(err)
	}
	times := map[string]string{}
	var key string
	var created time.Time
	if _, err := pgx.ForEachRow(rows, []any{&key, &created}, func() error {
		times[key] = created.UTC().Format(microseconds)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return restoreTestProjects{ReadAt: snapshot.UTC().Format(microseconds), Keys: sortedKeys(times), Count: len(times), CreatedAt: times}
}

func keptRestoreTestProjects(t *testing.T, database pgSession) (restoreTestProjects, string) {
	t.Helper()
	var raw string
	if err := database.QueryRow(t.Context(), `select projects::text from loadtest_restore.source`).Scan(&raw); err != nil {
		t.Fatalf("read the projects that the restore kept: %v", err)
	}
	var kept restoreTestProjects
	if err := json.Unmarshal([]byte(raw), &kept); err != nil {
		t.Fatal(err)
	}
	return kept, raw
}

func requireRestoreProjectsWrittenOnce(t *testing.T, database pgSession, want restoreTestProjects, snapshot time.Time) {
	t.Helper()
	shifted := restoreTestProjectsOf(t, database, snapshot)
	if reflect.DeepEqual(shifted, want) {
		t.Fatalf("premise: the times in projects are still the source's: %+v", want)
	}
	if kept, _ := keptRestoreTestProjects(t, database); !reflect.DeepEqual(kept, want) {
		t.Errorf("once the times in projects have shifted the restore's projects are %+v, want the source's %+v", kept, want)
	}
	write := func() restoreTestProjects {
		t.Helper()
		if err := writeRestoreProjects(t.Context(), database, snapshot); err != nil {
			t.Fatal(err)
		}
		kept, _ := keptRestoreTestProjects(t, database)
		return kept
	}
	if kept := write(); !reflect.DeepEqual(kept, want) {
		t.Errorf("a second write left %+v, want the first one's %+v", kept, want)
	}
	if _, err := database.Exec(t.Context(), `alter table loadtest_restore.source drop column projects`); err != nil {
		t.Fatal(err)
	}
	if _, recorded, err := readRestoreSource(t.Context(), database); err != nil || !recorded {
		t.Errorf("a record without the column projects reads as recorded %t, %v", recorded, err)
	}
	if kept := write(); !reflect.DeepEqual(kept, shifted) {
		t.Errorf("control: a first write after the shift gives %+v, want the shifted %+v, which the comparisons above tell from the source's", kept, shifted)
	}
}

func restoreRecentSnapshot() time.Time { return time.Now().Add(-time.Hour).UTC() }

func TestTheRestoreRefusesAManifestThatLacksAField(t *testing.T) {
	t.Parallel()
	restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(_ string, m map[string]any) {
		delete(m["release"].(map[string]any), "last_migration")
	}, "lacks release.last_migration")
}

func TestTheRestoreRefusesADumpThatLacksAMaskOfTheDecision(t *testing.T) {
	t.Parallel()
	restoreRefusal(t, restoreRecentSnapshot(), time.Now().UTC(), func(_ string, m map[string]any) {
		m["masked_columns"] = []string{"agent_read_tokens.token_hash", "agent_tokens.token_hash", "github_connections.access_token", "github_connections.refresh_token"}
	}, "masked columns", "people.refresh_token")
}

var restoreTestTableMasks = map[string][]string{
	"passkey_links":      {"passkey_links.token_sha256"},
	"push_subscriptions": {"push_deliveries.endpoint", "push_subscriptions.auth", "push_subscriptions.endpoint", "push_subscriptions.p256dh"},
}

// TestTheRestoreWantsATablesMaskedColumnsWhereTheDumpHoldsItsRows: a dump that holds a masked
// table's rows is refused unless it names each of the table's masked columns, and a dump that
// masks more than the decision, as one of a later release does, is taken.
func TestTheRestoreWantsATablesMaskedColumnsWhereTheDumpHoldsItsRows(t *testing.T) {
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
		if err := (&dumpManifest{MaskedColumns: append(named, "request_keys.recovery")}).checkMaskedColumns(); err != nil {
			t.Errorf("a dump that masks more than the decision was refused: %v", err)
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

// TestAnOldDumpIsTakenByItsNamedSnapshotAloneThroughToTheReport restores and copies a dump whose
// snapshot is 61.5 hours before the restore's start. The restore refuses it with no exception and
// with one that names another snapshot, and takes it with one that names its own. Its record then
// carries the exception into each later copy, which names nothing, and a copy that names another
// snapshot is refused; without that record the copy needs the exception itself. copy.json holds the
// true age, the snapshot and the reason, and the judge reads that age as an accepted exception,
// where the same copy with no exception fails. The copy shifts the times in projects, and the projects
// that the restore kept stand with the source's times.
func TestAnOldDumpIsTakenByItsNamedSnapshotAloneThroughToTheReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const age = 61*time.Hour + 30*time.Minute
	const reason = "the small copy proves the steps | not the numbers"
	start := time.Now().UTC().Truncate(time.Second)
	snapshot := start.Add(-age)
	dump := writeRestoreTestDump(t, snapshot)
	admin, _ := restoreTestServer(t)
	target := testdb.DatabaseOn(t, admin, "", "dispatch_test_restore")
	named := &acceptedDump{SnapshotTime: snapshot, Reason: reason}
	other := &acceptedDump{SnapshotTime: snapshot.Add(time.Second), Reason: reason}
	restore := func(accept *acceptedDump) (copySource, error) {
		return restoreDump(ctx, target, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: start, Jobs: 2, Accept: accept}, newLogger("restore"))
	}
	for name, accept := range map[string]*acceptedDump{"no exception": nil, "an exception for another snapshot": other} {
		if _, err := restore(accept); err == nil || !strings.Contains(err.Error(), "-accept-dump") || !strings.Contains(err.Error(), snapshot.Format(time.RFC3339)) {
			t.Fatalf("the restore of a dump 61.5 hours old with %s answered %v, want a refusal naming -accept-dump and the dump's snapshot", name, err)
		}
	}
	if n := restoreTestPublicTables(t, target); n != 0 {
		t.Fatalf("the refused restores left %d tables, want none", n)
	}
	holds := func(what string, got *acceptedDump) {
		t.Helper()
		if got == nil || got.AgeHours != 61.5 || !got.SnapshotTime.Equal(snapshot) || got.Reason != reason {
			t.Errorf("%s records the exception %+v, want 61.5 hours, the snapshot at %s and the reason", what, got, snapshot)
		}
	}
	if _, err := restore(named); err != nil {
		t.Fatalf("the restore with the dump's own snapshot named: %v", err)
	}
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Pool.Close()
	rec, _, err := readRestoreSource(ctx, restored.Pool)
	if err != nil {
		t.Fatal(err)
	}
	holds("the restore", rec.AcceptedDump)

	copies := newStoreTestCopyTarget(t, restored)
	source := func(accept *acceptedDump) (copySource, error) {
		return readCopySource(ctx, restored, copies, time.Time{}, time.Time{}, accept)
	}
	refuses := func(what string, accept *acceptedDump) {
		t.Helper()
		if _, err := source(accept); err == nil || !strings.Contains(err.Error(), "-accept-dump") {
			t.Fatalf("a copy %s answered %v, want a refusal naming -accept-dump", what, err)
		}
	}
	refuses("whose exception names another snapshot", other)
	if _, err := restored.Pool.Exec(ctx, `update loadtest_restore.source set record = record - 'accepted_dump'`); err != nil {
		t.Fatal(err)
	}
	refuses("of an old dump whose restore records no exception", nil)
	again, err := source(named)
	if err != nil {
		t.Fatalf("the copy with the dump's own snapshot named: %v", err)
	}
	holds("the copy's source", again.AcceptedDump)
	raw, err := json.Marshal(again)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restored.Pool.Exec(ctx, `update loadtest_restore.source set record = $1`, raw); err != nil {
		t.Fatal(err)
	}

	out := t.TempDir()
	if _, err := copyDatabase(ctx, copies, copyOptions{CopyID: "aged", Multiple: 1, PrivateProjects: []string{}, PublicProjects: publicProjectsFile(t, time.Now(), "RST"), SkipMigrate: true, OutDir: out}); err != nil {
		t.Fatalf("a copy with no exception of its own, of a dump whose restore records one: %v", err)
	}
	requireRestoreProjectsWrittenOnce(t, restored.Pool, restoreTestProjectsOf(t, dump.source.Pool, snapshot), snapshot)

	facts, err := readStepCopyFacts(out)
	if err != nil {
		t.Fatal(err)
	}
	holds("copy.json", facts.AcceptedDump)
	line := func() measure {
		lines := loadMeasures(judgeInput{Copy: facts, Load: &loadFacts{RunStart: start}, Floors: floorsTenfold})
		return lines[slices.IndexFunc(lines, func(m measure) bool { return m.ID == measureCopySnapshotToBuild })]
	}
	if m := line(); m.State != measureAcceptedException || m.Value == nil || *m.Value != 61.5 || !strings.Contains(m.Reason, reason) {
		t.Errorf("the judge reads the copy's dump as %+v, want an accepted exception of 61.5 h with its reason", m)
	}
	facts.AcceptedDump = nil
	if m := line(); m.State != measureFail || m.Value == nil || *m.Value != 61.5 {
		t.Errorf("with no exception the judge reads the copy's dump as %+v, want a fail at 61.5 h", m)
	}
}
