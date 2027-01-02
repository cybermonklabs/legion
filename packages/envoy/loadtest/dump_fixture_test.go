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
