package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testdbcost"
)

// serverVariables are the variables that name a Postgres server, in the order
// .github/scripts/go-cpu-exec.py gives them to pg-counters.
var serverVariables = []string{"DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL", "LEGION_TEST_PG_DSN", "DISPATCH_BENCH_DATABASE_URL"}

// The fields of a line, sorted: of a server that was read, and of one that was not.
var (
	readFields = []string{"buffers_written", "instance_id", "num_done", "num_requested", "num_timed", "read_s", "server",
		"server_version", "server_version_num", "source", "stats_reset", "sync_time", "system_identifier", "var", "vars",
		"wal_insert_lsn", "write_time"}
	unreadFields = []string{"read_s", "unread", "var", "vars"}
)

// liveVariable is the first of serverVariables the test's environment sets: LEGION_TEST_PG_DSN in
// a pod, DISPATCH_TEST_DATABASE_URL in CI's envoy-go legs. The test skips when none is.
func liveVariable(t *testing.T) string {
	t.Helper()
	for _, name := range serverVariables {
		if os.Getenv(name) != "" {
			return name
		}
	}
	t.Skip("none of " + strings.Join(serverVariables, ", ") + " is set, so there is no server to read")
	return ""
}

// environment is a getenv over values alone.
func environment(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

// output is what one run of the program gave: its status, its standard output and error, and each
// line both as its fields and as the program's own type reads it back.
type output struct {
	code           int
	stdout, stderr string
	fields         []map[string]any
	lines          []readLine
}

// runCounters runs the program over names, reading the variables through getenv, each server
// within bound.
func runCounters(t *testing.T, names []string, getenv func(string) string, bound time.Duration) output {
	t.Helper()
	var stdout, stderr bytes.Buffer
	o := output{code: run(names, getenv, bound, &stdout, &stderr), stdout: stdout.String(), stderr: stderr.String()}
	if o.stdout == "" {
		return o
	}
	if !strings.HasSuffix(o.stdout, "\n") {
		t.Fatalf("the output does not end with a newline: %q", o.stdout)
	}
	for _, text := range strings.Split(strings.TrimSuffix(o.stdout, "\n"), "\n") {
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.UseNumber()
		var fields map[string]any
		var line readLine
		if err := decoder.Decode(&fields); err != nil {
			t.Fatalf("a line is not a JSON object: %v: %q", err, text)
		}
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("a line does not read back: %v: %q", err, text)
		}
		o.fields = append(o.fields, fields)
		o.lines = append(o.lines, line)
	}
	return o
}

// fieldsOf is the names of a line's fields, sorted.
func fieldsOf(fields map[string]any) []string {
	return slices.Sorted(maps.Keys(fields))
}

// requireNoAddress fails t when text holds any of secrets, "://" or "@": a URL, a DSN's user and
// host, or a password.
func requireNoAddress(t *testing.T, text string, secrets ...string) {
	t.Helper()
	for _, secret := range append([]string{"://", "@"}, secrets...) {
		if secret != "" && strings.Contains(text, secret) {
			t.Errorf("the output holds part of a URL or a credential, %q", secret)
		}
	}
}

// connect is a connection of the test's own to the server dsn names, closed when the test ends.
func connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		// pgx's error can quote the DSN's user and host, so it is not printed.
		t.Fatal("the test's own connection to the server failed")
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// facts is what a server says of itself to the test's own connection: its version's number and
// text, its system identifier, and the instance id its identity gives, its postmaster's start
// read in Unix seconds.
type facts struct {
	version     int
	versionText string
	systemID    string
	instanceID  string
}

func serverFacts(t *testing.T, conn *pgx.Conn) facts {
	t.Helper()
	var f facts
	var start, dataDir string
	err := conn.QueryRow(t.Context(), "select current_setting('server_version_num')::int, current_setting('server_version'), "+
		"(select system_identifier::text from pg_control_system()), extract(epoch from pg_postmaster_start_time())::text, "+
		"current_setting('data_directory')").Scan(&f.version, &f.versionText, &f.systemID, &start, &dataDir)
	if err != nil {
		t.Fatalf("the server's facts: %v", err)
	}
	f.instanceID = testdbcost.InstanceID(f.systemID, start, dataDir)
	return f
}

// A successful counter reading exposes only its allowed fields, never its DSN or password.
func TestPrintsTheCountersOfTheServerAVariableNames(t *testing.T) {
	t.Parallel()
	name := liveVariable(t)
	dsn := os.Getenv(name)
	o := runCounters(t, []string{name}, os.Getenv, readBound)
	t.Logf("pg-counters %s printed: %s", name, o.stdout)

	if o.code != 0 || o.stderr != "" || len(o.lines) != 1 {
		t.Fatalf("pg-counters exited %d with %d lines and stderr %q, want 0, one line and none", o.code, len(o.lines), o.stderr)
	}
	if got := fieldsOf(o.fields[0]); !slices.Equal(got, readFields) {
		t.Errorf("the line's fields are %v, want %v", got, readFields)
	}
	var password string
	if config, err := pgx.ParseConfig(dsn); err == nil {
		password = config.Password
	}
	requireNoAddress(t, o.stdout+o.stderr, dsn, password)
}

// refusedAddress is a loopback address no server listens on: a port the test held and let go.
func refusedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

// M4e: a variable whose server refuses the connection, and one whose value does not parse, each get
// a line of the fixed reason connect failed, its fields var, vars, unread and read_s alone, and no
// part of the value: its user, password, host, port or database.
func TestAServerNotReachedIsUnreadConnectFailed(t *testing.T) {
	t.Parallel()
	refused := refusedAddress(t)
	secret := "pg-counters-secret-" + strconv.Itoa(os.Getpid())
	dsn := (&url.URL{Scheme: "postgres", User: url.UserPassword("pgcounters_user", secret), Host: refused,
		Path: "/pgcounters_db", RawQuery: "sslmode=disable"}).String()
	unparsed := strings.Replace(dsn, refused, "127.0.0.1:notaport", 1)
	if _, err := pgx.ParseConfig(unparsed); err == nil {
		t.Fatal("the control: a URL whose port is notaport parses")
	}
	names := []string{"PG_COUNTERS_REFUSED", "PG_COUNTERS_UNPARSED"}
	o := runCounters(t, names, environment(map[string]string{"PG_COUNTERS_REFUSED": dsn, "PG_COUNTERS_UNPARSED": unparsed}), readBound)
	t.Logf("pg-counters %s printed: %s", strings.Join(names, " "), o.stdout)
	if o.code != 0 || o.stderr != "" || len(o.lines) != 2 {
		t.Fatalf("pg-counters exited %d with %d lines and stderr %q, want 0, two lines and none", o.code, len(o.lines), o.stderr)
	}
	for i, line := range o.lines {
		if got := fieldsOf(o.fields[i]); !slices.Equal(got, unreadFields) {
			t.Errorf("line %d's fields are %v, want %v", i, got, unreadFields)
		}
		if line.Var != names[i] || !slices.Equal(line.Vars, names[i:i+1]) || line.Unread != testdbcost.UnreadConnectFailed {
			t.Errorf("line %d is var %q, vars %q, unread %q; want %q alone and %q", i, line.Var, line.Vars, line.Unread, names[i], testdbcost.UnreadConnectFailed)
		}
	}
	host, _, _ := net.SplitHostPort(refused)
	// Not the port: its digits can be read_s's.
	requireNoAddress(t, o.stdout+o.stderr, secret, "pgcounters_user", "pgcounters_db", host, "notaport")
}

// M4h: the query pg-counters runs on a server whose pg_stat_checkpointer has no num_done, as
// PostgreSQL 17's, runs on the live server's view and gives num_done null and the server's WAL
// insertion position.
func TestTheQueryOfAViewWithoutNumDoneRunsOnTheLiveServer(t *testing.T) {
	t.Parallel()
	name := liveVariable(t)
	conn := connect(t, os.Getenv(name))
	if version := serverFacts(t, conn).version; version < 170000 {
		t.Skipf("the server named by %s is version %d, which has no pg_stat_checkpointer", name, version)
	}
	var c testdbcost.Counters
	err := conn.QueryRow(t.Context(), testdbcost.CountersQuery(true, false)).Scan(&c.NumTimed, &c.NumRequested, &c.NumDone,
		&c.WriteTime, &c.SyncTime, &c.BuffersWritten, &c.StatsReset, &c.WALInsertLSN)
	if err != nil {
		t.Fatalf("CountersQuery(true, false): %v", err)
	}
	if c.NumDone != nil {
		t.Errorf("num_done is %d, want null", *c.NumDone)
	}
	if c.WALInsertLSN == nil {
		t.Error("wal_insert_lsn is null, want the live server's insertion position")
	}
}
