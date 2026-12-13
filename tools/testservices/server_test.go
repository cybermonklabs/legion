// Package testservices holds the tests of the PostgreSQL services that bazel/postgres declares.
// They run under //bazel/postgres:server_test, which starts //bazel/postgres:server and
// //bazel/postgres:server_pg_stat before the test binary and gives the binary each server's URL:
// LEGION_TEST_PG_DSN for server and DISPATCH_PG_STAT_DATABASE_URL for server_pg_stat. The servers
// use the settings of CI's job services (.github/scripts/postgres-service-settings.sh), so these
// tests hold each setting a test that opts into the services reads.
package testservices

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// serverLabel is the key of the server's port in ASSIGNED_PORTS, which svcinit sets to a JSON
// object from each service's label to its port.
const serverLabel = "@@//bazel/postgres:server"

// The first test of the file, so its connects are the binary's first: svcinit runs the test only
// after each service's health check passed, so each server takes the first connect, and a test
// that retried would hide a health check that passes before the server accepts.
func TestTheServerAcceptsBeforeTheTestStarts(t *testing.T) {
	for _, name := range []string{"LEGION_TEST_PG_DSN", "DISPATCH_PG_STAT_DATABASE_URL"} {
		conn, err := pgx.Connect(t.Context(), serverURL(t, name))
		if err != nil {
			t.Fatalf("the first connect to the server %s names failed, with no retry", name)
		}
		var one int
		err = conn.QueryRow(t.Context(), "select 1").Scan(&one)
		_ = conn.Close(t.Context())
		if err != nil {
			t.Fatalf("select 1 on the first connection to the server %s names: %v", name, err)
		}
	}
}

func TestTheTimingLinesNameBothServerEndpoints(t *testing.T) {
	want := map[string]map[string]int{}
	for _, name := range []string{"LEGION_TEST_PG_DSN", "DISPATCH_PG_STAT_DATABASE_URL"} {
		parsed, err := url.Parse(serverURL(t, name))
		if err != nil {
			t.Fatal("the server URL does not parse")
		}
		want["127.0.0.1:"+parsed.Port()] = map[string]int{"initdb": 0, "start": 0, "healthy": 0}
	}
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		missing(t, "TEST_UNDECLARED_OUTPUTS_DIR is unset: Bazel keeps the servers' timing lines there")
	}
	text, err := os.ReadFile(filepath.Join(outputs, "services-start.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	pids := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		var got struct {
			Service string  `json:"service"`
			Part    string  `json:"part"`
			Seconds float64 `json:"seconds"`
			PID     int     `json:"pid"`
			Server  string  `json:"server"`
		}
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("decode a timing line: %v", err)
		}
		if got.Service != "postgres" {
			continue
		}
		parts, ok := want[got.Server]
		if !ok {
			t.Fatalf("timing line names server %q, want one of %v", got.Server, want)
		}
		if _, ok := parts[got.Part]; !ok {
			t.Fatalf("unexpected timing part %q", got.Part)
		}
		parts[got.Part]++
		if got.PID <= 0 || got.Seconds < 0 {
			t.Errorf("invalid timing line: %+v", got)
		}
		if previous := pids[got.Server]; previous != 0 && previous != got.PID {
			t.Errorf("server %s changed pid from %d to %d", got.Server, previous, got.PID)
		}
		pids[got.Server] = got.PID
	}
	for server, parts := range want {
		for part, count := range parts {
			if count != 1 {
				t.Errorf("server %s has %d %s lines, want 1", server, count, part)
			}
		}
	}
}

// The port svcinit chose for the server is the port of the URL the test reads, and it is not
// 5432, the port of CI's job service: a URL from the job's environment would pass every other
// test here against the job's server and prove nothing of this one.
func TestTheURLNamesTheAssignedPort(t *testing.T) {
	parsed, err := url.Parse(serverURL(t, "LEGION_TEST_PG_DSN"))
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("LEGION_TEST_PG_DSN does not parse as a URL")
	}
	raw := os.Getenv("ASSIGNED_PORTS")
	if raw == "" {
		missing(t, "ASSIGNED_PORTS is unset: svcinit sets it, so this test runs under //bazel/postgres:server_test")
	}
	var ports map[string]string
	if err := json.Unmarshal([]byte(raw), &ports); err != nil {
		t.Fatalf("ASSIGNED_PORTS %q is no JSON object of strings: %v", raw, err)
	}
	assigned, ok := ports[serverLabel]
	if !ok {
		t.Fatalf("ASSIGNED_PORTS %q holds no port for %s", raw, serverLabel)
	}
	if parsed.Port() != assigned {
		t.Errorf("LEGION_TEST_PG_DSN names port %q, and svcinit assigned %s port %q", parsed.Port(), serverLabel, assigned)
	}
	if parsed.Port() == "5432" || parsed.Port() == "" {
		t.Errorf("LEGION_TEST_PG_DSN names port %q, the port of CI's job service", parsed.Port())
	}
}

// Each extension a migration or a test of the repository creates or loads is in the merged tree:
// vector from conda-forge's pgvector, pg_textsearch from PGDG's package, and btree_gin, pgcrypto,
// pg_stat_statements and auto_explain from the archive. Each test owns a fresh database copied
// from template0, so CREATE EXTENSION proves installation without inheriting template1's extensions.
func TestTheServerHasItsExtensions(t *testing.T) {
	conn := freshDatabase(t, "LEGION_TEST_PG_DSN")
	var availableVersion string
	if err := conn.QueryRow(t.Context(),
		"select default_version from pg_available_extensions where name = 'pg_textsearch'").Scan(&availableVersion); err != nil {
		t.Fatalf("discover pg_textsearch: %v", err)
	}
	if availableVersion != "1.5.1" {
		t.Errorf("pg_available_extensions holds pg_textsearch at version %q, want 1.5.1", availableVersion)
	}
	for _, statement := range []string{
		"create extension vector",
		// The form of btree_gin_migration_test.go: 1.0 is the extension's first version.
		"create extension btree_gin version '1.0'",
		"create extension pgcrypto",
		"create extension pg_stat_statements",
		"create extension pg_textsearch",
	} {
		if _, err := conn.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	versions := map[string]string{}
	rows, err := conn.Query(t.Context(), "select extname, extversion from pg_extension")
	if err != nil {
		t.Fatalf("read pg_extension: %v", err)
	}
	for rows.Next() {
		var name, version string
		if err := rows.Scan(&name, &version); err != nil {
			t.Fatalf("read a row of pg_extension: %v", err)
		}
		versions[name] = version
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read pg_extension: %v", err)
	}
	for _, name := range []string{"vector", "pgcrypto", "pg_stat_statements"} {
		if versions[name] == "" {
			t.Errorf("pg_extension holds no %s after its create: %v", name, versions)
		}
	}
	if versions["btree_gin"] != "1.0" {
		t.Errorf("pg_extension holds btree_gin at version %q, want the 1.0 it was created at", versions["btree_gin"])
	}
	// vector.so itself answers: the distance of two vectors one apart.
	var distance float64
	if err := conn.QueryRow(t.Context(), "select '[1,2,3]'::vector <-> '[1,2,4]'::vector").Scan(&distance); err != nil {
		t.Fatalf("the distance of two vectors: %v", err)
	}
	if distance != 1 {
		t.Errorf("the distance of [1,2,3] and [1,2,4] is %v, want 1", distance)
	}
	// pg_textsearch.so answers too: it is the 1.5.1 the CI image preloads, and a bm25 index ranks
	// the row that holds the term first.
	if versions["pg_textsearch"] != "1.5.1" {
		t.Errorf("pg_extension holds pg_textsearch at version %q, want 1.5.1", versions["pg_textsearch"])
	}
	for _, statement := range []string{
		"create table testservices_bm25 (body text)",
		"insert into testservices_bm25 values ('a database'), ('a storm')",
		"create index testservices_bm25_idx on testservices_bm25 using bm25 (body) with (text_config = 'english')",
	} {
		if _, err := conn.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var ranked string
	if err := conn.QueryRow(t.Context(),
		"select body from testservices_bm25 order by body <@> to_bm25query('database', 'testservices_bm25_idx') limit 1").Scan(&ranked); err != nil {
		t.Fatalf("rank by bm25: %v", err)
	}
	if ranked != "a database" {
		t.Errorf("the bm25 rank of the term \"database\" puts %q first, want \"a database\"", ranked)
	}
	if _, err := conn.Exec(t.Context(), "load 'auto_explain'"); err != nil {
		t.Errorf("load 'auto_explain': %v", err)
	}
}

// The settings of CI's job services (.github/scripts/postgres-service-settings.sh) and the
// defaults of their image, which tests of the repository read.
func TestTheServerHasTheJobServicesSettings(t *testing.T) {
	conn := connect(t, "LEGION_TEST_PG_DSN")
	var version int
	if err := conn.QueryRow(t.Context(), "select current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatalf("read server_version_num: %v", err)
	}
	if version < 180000 || version >= 190000 {
		t.Errorf("server_version_num is %d, want PostgreSQL 18 (18xxxx)", version)
	}
	for setting, want := range map[string]string{
		"fsync":                     "off",
		"full_page_writes":          "off",
		"synchronous_commit":        "off",
		"max_connections":           "1030",
		"shared_preload_libraries":  "pg_textsearch",
		"max_prepared_transactions": "10",
	} {
		var got string
		if err := conn.QueryRow(t.Context(), "select current_setting($1)", setting).Scan(&got); err != nil {
			t.Fatalf("read %s: %v", setting, err)
		}
		if got != want {
			t.Errorf("%s is %q, want %q", setting, got, want)
		}
	}

	// pg_textsearch.compress_segments=off, as CI's job services and production hold it: read as a
	// boolean, so PostgreSQL's own parsing decides (off, false, no and 0 are one value).
	var compress bool
	if err := conn.QueryRow(t.Context(), "select current_setting('pg_textsearch.compress_segments')::boolean").Scan(&compress); err != nil {
		t.Fatalf("read pg_textsearch.compress_segments: %v", err)
	}
	if compress {
		t.Errorf("pg_textsearch.compress_segments is on, want off")
	}

	// The image's default collation, which a test's `order by` on text follows.
	var provider, collate, ctype string
	if err := conn.QueryRow(t.Context(),
		"select datlocprovider::text, datcollate, datctype from pg_database where datname = current_database()").
		Scan(&provider, &collate, &ctype); err != nil {
		t.Fatalf("read the database's locale: %v", err)
	}
	if provider != "c" || collate != "en_US.utf8" || ctype != "en_US.utf8" {
		t.Errorf("the database's locale is provider %q, collate %q, ctype %q; want libc (c) en_US.utf8 for both", provider, collate, ctype)
	}

	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	// advances_collation_test.go makes this ICU collation, and legion_status_scope_lookalike_test.go
	// collates under libc's C.utf8.
	if _, err := tx.Exec(t.Context(), "create collation testservices_punctuation_last (provider = icu, locale = 'en-US-u-ka-shifted')"); err != nil {
		t.Errorf("create the ICU collation en-US-u-ka-shifted: %v", err)
	}
	var lowered string
	if err := tx.QueryRow(t.Context(), `select lower('ABC' collate "C.utf8")`).Scan(&lowered); err != nil {
		t.Errorf(`collate "C.utf8": %v`, err)
	}
	// main_pass_oracle_test.go sets the zone this way, and a named zone needs the archive's
	// time-zone data.
	if _, err := tx.Exec(t.Context(), "set local time zone 'UTC'"); err != nil {
		t.Fatalf("set local time zone 'UTC': %v", err)
	}
	var newYork time.Time
	if err := tx.QueryRow(t.Context(),
		"select timestamptz '2026-01-15 12:00:00+00' at time zone 'America/New_York'").Scan(&newYork); err != nil {
		t.Fatalf("at time zone 'America/New_York': %v", err)
	}
	if want := time.Date(2026, 1, 15, 7, 0, 0, 0, time.UTC); !newYork.Equal(want) {
		t.Errorf("noon UTC at time zone 'America/New_York' is %v, want %v", newYork, want)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatalf("roll back: %v", err)
	}

	scramLogin(t, conn)
}

// The server started with pg_stat_statements and pg_textsearch preloaded and 200 connections, as the
// job service of ci-job-envoy-go.yaml's pg_stat steps starts: pg_stat_statements' view answers only
// where the library was preloaded, and an explicit preload list replaces the default one.
func TestThePgStatServerPreloadsPgStatStatements(t *testing.T) {
	conn := freshDatabase(t, "DISPATCH_PG_STAT_DATABASE_URL")
	var preload, connections string
	if err := conn.QueryRow(t.Context(),
		"select current_setting('shared_preload_libraries'), current_setting('max_connections')").
		Scan(&preload, &connections); err != nil {
		t.Fatalf("read shared_preload_libraries and max_connections: %v", err)
	}
	members := strings.Split(preload, ",")
	for _, library := range []string{"pg_stat_statements", "pg_textsearch"} {
		found := false
		for _, member := range members {
			if strings.TrimSpace(member) == library {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("shared_preload_libraries is %q, want it to hold %s", preload, library)
		}
	}
	if connections != "200" {
		t.Errorf("max_connections is %q, want 200", connections)
	}
	var availableVersion string
	if err := conn.QueryRow(t.Context(),
		"select default_version from pg_available_extensions where name = 'pg_textsearch'").Scan(&availableVersion); err != nil {
		t.Fatalf("discover pg_textsearch: %v", err)
	}
	if availableVersion != "1.5.1" {
		t.Errorf("pg_available_extensions holds pg_textsearch at version %q, want 1.5.1", availableVersion)
	}
	for _, statement := range []string{"create extension pg_stat_statements", "create extension pg_textsearch"} {
		if _, err := conn.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var installedVersion string
	if err := conn.QueryRow(t.Context(),
		"select extversion from pg_extension where extname = 'pg_textsearch'").Scan(&installedVersion); err != nil {
		t.Fatalf("read pg_textsearch's installed version: %v", err)
	}
	if installedVersion != "1.5.1" {
		t.Errorf("pg_extension holds pg_textsearch at version %q, want 1.5.1", installedVersion)
	}
	var statements int
	if err := conn.QueryRow(t.Context(), "select count(*) from pg_stat_statements").Scan(&statements); err != nil {
		t.Errorf("read pg_stat_statements: %v", err)
	}
}

// scramLogin holds the server's pg_hba to asking a role over TCP for its password by scram, as
// cipher/store/iam_test.go needs: a role that is no superuser signs in with its password, and
// is refused with another one. The role spans the server, so it is dropped when the test ends.
func scramLogin(t *testing.T, admin *pgx.Conn) {
	t.Helper()
	role := "testservices_scram_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	// A secret made for this run alone, so no fixed one sits in the source.
	secret := rand.Text()
	if _, err := admin.Exec(t.Context(), "create role "+role+" login password '"+secret+"'"); err != nil {
		t.Fatalf("create the role %s: %v", role, err)
	}
	// t.Context is cancelled before the cleanups run.
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop role if exists "+role); err != nil {
			t.Errorf("drop the role %s: %v", role, err)
		}
	})
	parsed, err := url.Parse(serverURL(t, "LEGION_TEST_PG_DSN"))
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("LEGION_TEST_PG_DSN does not parse as a URL")
	}

	parsed.User = url.UserPassword(role, "not-"+secret)
	refused, err := pgx.Connect(t.Context(), parsed.String())
	if err == nil {
		_ = refused.Close(t.Context())
		t.Fatalf("the role %s signed in with a wrong password: the server's pg_hba does not ask for one", role)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "28P01" {
		t.Fatalf("the role %s with a wrong password was not refused with invalid_password (28P01)", role)
	}

	parsed.User = url.UserPassword(role, secret)
	conn, err := pgx.Connect(t.Context(), parsed.String())
	if err != nil {
		t.Fatalf("the role %s could not sign in over TCP with its password", role)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	// system_user is the method and the identity the server authenticated the session by.
	var by string
	if err := conn.QueryRow(t.Context(), "select system_user").Scan(&by); err != nil {
		t.Fatalf("read system_user: %v", err)
	}
	if want := "scram-sha-256:" + role; by != want {
		t.Errorf("the role's session was authenticated as %q, want %q", by, want)
	}
}

// freshDatabase opens a database copied from template0 on the named server, with JIT off.
// Cleanup closes its connection, drops only that database, then closes the admin connection.
func freshDatabase(t *testing.T, name string) *pgx.Conn {
	t.Helper()
	config, err := pgx.ParseConfig(serverURL(t, name))
	if err != nil {
		// Parse and connect errors can contain URL credentials, so neither is printed.
		t.Fatalf("%s does not parse as a PostgreSQL connection configuration", name)
	}
	config.Database = "postgres"
	admin, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect to the admin database on the server %s names", name)
	}
	t.Cleanup(func() {
		if err := admin.Close(context.Background()); err != nil {
			t.Errorf("close the admin connection to the server %s names: %v", name, err)
		}
	})
	database := "testservices_" + rand.Text()
	quoted := pgx.Identifier{database}.Sanitize()
	if _, err := admin.Exec(t.Context(), "create database "+quoted+" template template0 strategy file_copy"); err != nil {
		t.Fatalf("create the fresh database %s: %v", database, err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop database "+quoted); err != nil {
			t.Errorf("drop the fresh database %s: %v", database, err)
		}
	})
	if _, err := admin.Exec(t.Context(), "alter database "+quoted+" set jit = off"); err != nil {
		t.Fatalf("disable JIT in the fresh database %s: %v", database, err)
	}
	config = config.Copy()
	config.Database = database
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect to the fresh database %s on the server %s names", database, name)
	}
	t.Cleanup(func() {
		if err := conn.Close(context.Background()); err != nil {
			t.Errorf("close the fresh database %s: %v", database, err)
		}
	})
	return conn
}

// connect opens a connection to the server the variable name names, closed when the test ends.
func connect(t *testing.T, name string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), serverURL(t, name))
	if err != nil {
		t.Fatalf("connect to the server %s names failed", name)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// serverURL is the value of the variable name, which //bazel/postgres:server_test sets.
func serverURL(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		missing(t, name+" is unset: //bazel/postgres:server_test sets it to the URL of a server it starts, so this test runs under that target")
	}
	return value
}

// missing skips a test whose server is not there, and fails it on GitHub Actions, where
// GITHUB_ACTIONS is "true": CI runs these tests under //bazel/postgres:server_test, which starts
// the servers, so a skip there would hide the one run that counts. CI is not read, since an
// agent's shell sets CI=true too (packages/envoy/internal/testpg/testdb's SkipOutsideCI).
func missing(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}
