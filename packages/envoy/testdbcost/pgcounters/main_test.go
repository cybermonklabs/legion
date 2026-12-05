package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/testdbcost"
)

// serverVariables are the variables that name a Postgres server, in the order
// .github/scripts/go-cpu-exec.py gives them to pg-counters.
var serverVariables = []string{"DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL", "LEGION_TEST_PG_DSN", "DISPATCH_BENCH_DATABASE_URL"}

// The fields of a line, sorted: of a server that was read, and of one that was not.
var (
	readFields = []string{"buffers_written", "instance_id", "num_done", "num_requested", "num_timed", "read_s", "server",
		"server_version_num", "source", "stats_reset", "sync_time", "system_identifier", "var", "vars", "wal_insert_lsn",
		"write_time"}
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

// facts is what a server says of itself to the test's own connection.
type facts struct {
	version    int
	systemID   string
	instanceID string
}

func serverFacts(t *testing.T, conn *pgx.Conn) facts {
	t.Helper()
	var f facts
	var start, dataDir string
	err := conn.QueryRow(t.Context(), "select current_setting('server_version_num')::int, "+
		"(select system_identifier::text from pg_control_system()), pg_postmaster_start_time()::text, "+
		"current_setting('data_directory')").Scan(&f.version, &f.systemID, &start, &dataDir)
	if err != nil {
		t.Fatalf("the server's facts: %v", err)
	}
	f.instanceID = testdbcost.InstanceID(f.systemID, start, dataDir)
	return f
}

// checkpoints is a server's checkpoint counters, as the test reads them by the server's version:
// from pg_stat_checkpointer from PostgreSQL 17, num_done from 18, else from pg_stat_bgwriter; and
// wal, its WAL insertion position in bytes.
type checkpoints struct {
	timed, requested, buffers int64
	done                      *int64
	write, sync               float64
	wal                       uint64
}

func readCheckpoints(t *testing.T, conn *pgx.Conn, version int) checkpoints {
	t.Helper()
	var c checkpoints
	var wal string
	query := "select checkpoints_timed, checkpoints_req, buffers_checkpoint, null::bigint, checkpoint_write_time, " +
		"checkpoint_sync_time, pg_current_wal_insert_lsn()::text from pg_stat_bgwriter"
	switch {
	case version >= 180000:
		query = "select num_timed, num_requested, buffers_written, num_done, write_time, sync_time, pg_current_wal_insert_lsn()::text from pg_stat_checkpointer"
	case version >= 170000:
		query = "select num_timed, num_requested, buffers_written, null::bigint, write_time, sync_time, pg_current_wal_insert_lsn()::text from pg_stat_checkpointer"
	}
	if err := conn.QueryRow(t.Context(), query).Scan(&c.timed, &c.requested, &c.buffers, &c.done, &c.write, &c.sync, &wal); err != nil {
		t.Fatalf("the server's checkpoint counters: %v", err)
	}
	c.wal = lsnBytes(t, "the server's own insertion position", wal)
	return c
}

// lsnBytes is the byte position a pg_lsn's text names: its two hexadecimal halves, the high 32
// bits and the low, joined by a slash. It fails t on any other text, naming it as what.
func lsnBytes(t *testing.T, what, text string) uint64 {
	t.Helper()
	high, low, found := strings.Cut(text, "/")
	hi, errHigh := strconv.ParseUint(high, 16, 32)
	lo, errLow := strconv.ParseUint(low, 16, 32)
	if !found || errHigh != nil || errLow != nil {
		t.Fatalf("%s is %q, which is no pg_lsn", what, text)
	}
	return hi<<32 | lo
}

// between fails t unless low <= got <= high: a counter pg-counters read between the test's two
// readings of it.
func between[N int64 | uint64 | float64](t *testing.T, name string, low, got, high N) {
	t.Helper()
	if got < low || got > high {
		t.Errorf("%s is %v, outside the test's own readings before and after it, %v and %v", name, got, low, high)
	}
}

// M4e: pg-counters given the name of the pod's LEGION_TEST_PG_DSN (or CI's DISPATCH_TEST_DATABASE_URL)
// prints one line, of that server's identity, its counters and its WAL insertion position, each
// between the test's own readings before and after it, and nothing of the variable's value. M4h:
// the line is of the view the server's version keeps its counters in, with num_done only from
// PostgreSQL 18; run with the variable naming a PostgreSQL 16 server, this reads pg_stat_bgwriter.
func TestPrintsTheCountersOfTheServerAVariableNames(t *testing.T) {
	t.Parallel()
	name := liveVariable(t)
	dsn := os.Getenv(name)
	conn := connect(t, dsn)
	server := serverFacts(t, conn)
	low := readCheckpoints(t, conn, server.version)
	o := runCounters(t, []string{name}, os.Getenv, readBound)
	high := readCheckpoints(t, conn, server.version)
	t.Logf("pg-counters %s printed: %s", name, o.stdout)

	if o.code != 0 || o.stderr != "" || len(o.lines) != 1 {
		t.Fatalf("pg-counters exited %d with %d lines and stderr %q, want 0, one line and none", o.code, len(o.lines), o.stderr)
	}
	if got := fieldsOf(o.fields[0]); !slices.Equal(got, readFields) {
		t.Errorf("the line's fields are %v, want %v", got, readFields)
	}
	line := o.lines[0]
	if line.Var != name || !slices.Equal(line.Vars, []string{name}) {
		t.Errorf("the line names var %q and vars %q, want %q alone", line.Var, line.Vars, name)
	}
	if line.Server != server.systemID || line.SystemIdentifier != server.systemID {
		t.Errorf("the line's server is %q and its system_identifier %q, want the server's %q", line.Server, line.SystemIdentifier, server.systemID)
	}
	if line.InstanceID != server.instanceID || line.ServerVersionNum != server.version {
		t.Errorf("the line's instance id is %q and its version %d, want %q and %d", line.InstanceID, line.ServerVersionNum, server.instanceID, server.version)
	}
	wantSource := testdbcost.SourceCheckpointer
	if server.version < 170000 {
		wantSource = testdbcost.SourceBgwriter
	}
	if line.Source != wantSource {
		t.Errorf("version %d's counters were read from %q, want %q", server.version, line.Source, wantSource)
	}
	if (line.NumDone != nil) != (server.version >= 180000) {
		t.Errorf("version %d's num_done is %v, want a count from PostgreSQL 18 and null before", server.version, line.NumDone)
	} else if line.NumDone != nil {
		between(t, "num_done", *low.done, *line.NumDone, *high.done)
	}
	between(t, "num_timed", low.timed, line.NumTimed, high.timed)
	between(t, "num_requested", low.requested, line.NumRequested, high.requested)
	between(t, "buffers_written", low.buffers, line.BuffersWritten, high.buffers)
	between(t, "write_time", low.write, line.WriteTime, high.write)
	between(t, "sync_time", low.sync, line.SyncTime, high.sync)
	if line.WALInsertLSN == nil {
		t.Error("the line's wal_insert_lsn is null, want the server's insertion position")
	} else {
		between(t, "wal_insert_lsn", low.wal, lsnBytes(t, "the line's wal_insert_lsn", *line.WALInsertLSN), high.wal)
	}
	if line.ReadS <= 0 || line.ReadS >= readBound.Seconds() {
		t.Errorf("read_s is %v, want above 0 and below the %v bound", line.ReadS, readBound)
	}
	var password string
	if config, err := pgx.ParseConfig(dsn); err == nil {
		password = config.Password
	}
	requireNoAddress(t, o.stdout+o.stderr, dsn, password)
}

// Variables that name one server, whatever database each selects, and two addresses of one server
// give one line, which names every one of them in the order given; a variable given twice counts
// once and an unset one is passed over.
func TestVariablesThatNameOneServerGiveOneLine(t *testing.T) {
	t.Parallel()
	name := liveVariable(t)
	dsn := os.Getenv(name)
	values := map[string]string{"PG_COUNTERS_SAME": dsn, "PG_COUNTERS_OTHER_DATABASE": dsn}
	want := []string{name, "PG_COUNTERS_SAME", "PG_COUNTERS_OTHER_DATABASE"}
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		// A database no test makes: the server is read over its first variable's connection, so
		// no connection is made to this one.
		other := *u
		other.Path = "/pg_counters_never_connected"
		values["PG_COUNTERS_OTHER_DATABASE"] = other.String()
		// The other loopback name of the same server, a server of its own until its reading gives
		// the same instance id.
		if host, port := u.Hostname(), u.Port(); host == "127.0.0.1" || host == "localhost" {
			loopback := *u
			loopback.Host = net.JoinHostPort(map[string]string{"127.0.0.1": "localhost", "localhost": "127.0.0.1"}[host], port)
			values["PG_COUNTERS_OTHER_ADDRESS"] = loopback.String()
			want = append(want, "PG_COUNTERS_OTHER_ADDRESS")
		}
	}
	getenv := func(variable string) string {
		if variable == name {
			return dsn
		}
		return values[variable]
	}
	names := []string{name, "PG_COUNTERS_UNSET", "PG_COUNTERS_SAME", name, "PG_COUNTERS_OTHER_DATABASE", "PG_COUNTERS_OTHER_ADDRESS"}
	o := runCounters(t, names, getenv, readBound)
	if o.code != 0 || len(o.lines) != 1 {
		t.Fatalf("pg-counters exited %d with %d lines, want 0 and one line: %s", o.code, len(o.lines), o.stdout)
	}
	if line := o.lines[0]; line.Unread != "" || line.Var != name || !slices.Equal(line.Vars, want) {
		t.Errorf("the line is unread %q, var %q and vars %q; want a reading, var %q and vars %q", line.Unread, line.Var, line.Vars, name, want)
	}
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

// A server that takes the connection and never answers is unread timeout once the bound has run
// out, and its read_s is that bound.
func TestASilentServerIsUnreadTimeout(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var held sync.WaitGroup
	t.Cleanup(func() {
		listener.Close()
		held.Wait()
	})
	held.Go(func() {
		var conns []net.Conn
		for {
			conn, err := listener.Accept()
			if err != nil {
				for _, conn := range conns {
					conn.Close()
				}
				return
			}
			conns = append(conns, conn)
		}
	})
	dsn := (&url.URL{Scheme: "postgres", User: url.User("pgcounters_user"), Host: listener.Addr().String(), Path: "/db",
		RawQuery: "sslmode=disable"}).String()
	const bound = 300 * time.Millisecond
	o := runCounters(t, []string{"PG_COUNTERS_SILENT"}, environment(map[string]string{"PG_COUNTERS_SILENT": dsn}), bound)
	if o.code != 0 || len(o.lines) != 1 {
		t.Fatalf("pg-counters exited %d with %d lines, want 0 and one line", o.code, len(o.lines))
	}
	if line := o.lines[0]; line.Unread != testdbcost.UnreadTimeout || line.ReadS < bound.Seconds() || line.ReadS >= readBound.Seconds() {
		t.Errorf("the line is unread %q after %v s, want %q after the %v bound and well before %v", line.Unread, line.ReadS, testdbcost.UnreadTimeout, bound, readBound)
	}
}

// column is one column of a fake server's one-row answer: its name, its type and its value as
// Postgres's text format gives it, nil for null.
type column struct {
	name  string
	oid   uint32
	value []byte
}

// fakeServer serves the Postgres protocol on a loopback port, answering each query whose text is
// a key of answers with its one row, and any other with the error Postgres gives for a relation
// that does not exist. It returns the URL that names it and a func that gives the queries it was
// sent, in order.
func fakeServer(t *testing.T, answers map[string][]column) (string, func() []string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var queries []string
	var served sync.WaitGroup
	t.Cleanup(func() {
		listener.Close()
		served.Wait()
	})
	served.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			served.Go(func() {
				defer conn.Close()
				serve(conn, answers, func(query string) {
					mu.Lock()
					defer mu.Unlock()
					queries = append(queries, query)
				})
			})
		}
	})
	dsn := (&url.URL{Scheme: "postgres", User: url.User("fake"), Host: listener.Addr().String(), Path: "/fake",
		RawQuery: "sslmode=disable"}).String()
	return dsn, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(queries)
	}
}

// serve is one connection of fakeServer: it admits the client with what pgx's simple protocol
// needs of a server and answers its queries until it says goodbye.
func serve(conn net.Conn, answers map[string][]column, asked func(string)) {
	backend := pgproto3.NewBackend(conn, conn)
	startup, err := backend.ReceiveStartupMessage()
	for err == nil {
		if _, ok := startup.(*pgproto3.StartupMessage); ok {
			break
		}
		// An SSLRequest or a GSSEncRequest: this server takes neither.
		if _, err = conn.Write([]byte{'N'}); err == nil {
			startup, err = backend.ReceiveStartupMessage()
		}
	}
	if err != nil {
		return
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
	backend.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
	backend.Send(&pgproto3.BackendKeyData{ProcessID: 1, SecretKey: []byte{1, 2, 3, 4}})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if backend.Flush() != nil {
		return
	}
	for {
		message, err := backend.Receive()
		if err != nil {
			return
		}
		query, ok := message.(*pgproto3.Query)
		if !ok {
			return
		}
		asked(query.String)
		if row, ok := answers[query.String]; ok {
			description := &pgproto3.RowDescription{}
			data := &pgproto3.DataRow{}
			for _, c := range row {
				description.Fields = append(description.Fields, pgproto3.FieldDescription{Name: []byte(c.name), DataTypeOID: c.oid, DataTypeSize: -1, TypeModifier: -1})
				data.Values = append(data.Values, c.value)
			}
			backend.Send(description)
			backend.Send(data)
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
		} else {
			backend.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42P01", Message: "relation does not exist"})
		}
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		if backend.Flush() != nil {
			return
		}
	}
}

// M4h: a server of PostgreSQL 16, which has no pg_stat_checkpointer, is read from pg_stat_bgwriter,
// and one of PostgreSQL 17, whose pg_stat_checkpointer has no num_done, from that view with
// num_done null. Each fake server answers as the real one answered the plan's Appendix B item 3:
// PostgreSQL 16.2, from the PyPI package pgserver 0.1.4 under $TMPDIR, whose probe answered
// 160002 and f, whose pg_stat_bgwriter's checkpoint columns were all 0 with stats_reset
// 2026-12-04 15:32:33.398585+00, and whose identity was 7715472178296601035 and a start of
// 2026-12-04 15:32:34.271045+00; PostgreSQL 17.5, as PGlite 0.3.14 runs it, whose probe answered
// 170005, true and no num_done, and whose pg_stat_checkpointer's counters were all 0 with
// stats_reset 2026-12-04T15:41:40.909Z. PGlite gave no identity, so the 17.5 server's is the
// test's own, and neither data directory was kept, so each is a placeholder. Neither capture read
// a WAL insertion position, so each server's is the test's own too. Every other query fails as on
// those servers.
func TestOlderServersAreReadFromTheViewsTheyHave(t *testing.T) {
	t.Parallel()
	text := func(value string) []byte { return []byte(value) }
	probe := func(version string, hasCheckpointer bool) []column {
		answer := map[bool]string{false: "f", true: "t"}[hasCheckpointer]
		return []column{{"current_setting", pgtype.Int4OID, text(version)}, {"?column?", pgtype.BoolOID, text(answer)},
			{"coalesce", pgtype.BoolOID, text("f")}}
	}
	identity := func(systemID, start, dataDir string) []column {
		return []column{{"system_identifier", pgtype.TextOID, text(systemID)}, {"pg_postmaster_start_time", pgtype.TextOID, text(start)},
			{"current_setting", pgtype.TextOID, text(dataDir)}}
	}
	zeros := func(statsReset, wal string) []column {
		return []column{{"num_timed", pgtype.Int8OID, text("0")}, {"num_requested", pgtype.Int8OID, text("0")}, {"int8", pgtype.Int8OID, nil},
			{"write_time", pgtype.Float8OID, text("0")}, {"sync_time", pgtype.Float8OID, text("0")},
			{"buffers_written", pgtype.Int8OID, text("0")}, {"coalesce", pgtype.TextOID, text(statsReset)},
			{"case", pgtype.TextOID, text(wal)}}
	}
	for _, server := range []struct {
		name                     string
		version                  int
		systemID, start, dataDir string
		hasCheckpointer          bool
		source, statsReset, wal  string
	}{
		{name: "PostgreSQL 16.2", version: 160002, systemID: "7715472178296601035", start: "2026-12-04 15:32:34.271045+00",
			dataDir: "<dir>/data", source: testdbcost.SourceBgwriter, statsReset: "2026-12-04 15:32:33.398585+00",
			wal: "0/1A2B3C8"},
		{name: "PostgreSQL 17.5", version: 170005, systemID: "1700050000000000001", start: "2026-12-04 15:41:40.909+00",
			dataDir: "<pglite>/data", hasCheckpointer: true, source: testdbcost.SourceCheckpointer,
			statsReset: "2026-12-04 15:41:40.909+00", wal: "0/2000F10"},
	} {
		t.Run(server.name, func(t *testing.T) {
			t.Parallel()
			counters := testdbcost.CountersQuery(server.hasCheckpointer, false)
			dsn, queries := fakeServer(t, map[string][]column{
				testdbcost.ProbeQuery:    probe(strconv.Itoa(server.version), server.hasCheckpointer),
				testdbcost.IdentityQuery: identity(server.systemID, server.start, server.dataDir),
				counters:                 zeros(server.statsReset, server.wal),
			})
			o := runCounters(t, []string{"PG_COUNTERS_FAKE"}, environment(map[string]string{"PG_COUNTERS_FAKE": dsn}), readBound)
			if o.code != 0 || len(o.lines) != 1 {
				t.Fatalf("pg-counters exited %d with %d lines, want 0 and one line: %s %s", o.code, len(o.lines), o.stdout, o.stderr)
			}
			if got := fieldsOf(o.fields[0]); !slices.Equal(got, readFields) {
				t.Errorf("the line's fields are %v, want %v: %s", got, readFields, o.stdout)
			}
			want := testdbcost.Counters{ServerVersionNum: server.version, SystemIdentifier: server.systemID,
				InstanceID: testdbcost.InstanceID(server.systemID, server.start, server.dataDir), Source: server.source,
				StatsReset: server.statsReset}
			got := o.lines[0]
			position := got.WALInsertLSN
			got.WALInsertLSN = nil
			if got.Counters != want || got.Server != server.systemID || position == nil || *position != server.wal {
				t.Errorf("the line is %s\nwant the counters %+v, server %q, num_done null and wal_insert_lsn %q", o.stdout, want,
					server.systemID, server.wal)
			}
			if got, want := queries(), []string{testdbcost.ProbeQuery, testdbcost.IdentityQuery, counters}; !slices.Equal(got, want) {
				t.Errorf("the server was asked %q, want %q", got, want)
			}
		})
	}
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

// Given no variable's name, pg-counters prints its usage on standard error, nothing on standard
// output, and exits 2.
func TestNoArgumentIsAUsageError(t *testing.T) {
	t.Parallel()
	o := runCounters(t, nil, environment(nil), readBound)
	if o.code != 2 || o.stdout != "" || !strings.HasPrefix(o.stderr, "usage: pg-counters <VAR>...") {
		t.Errorf("pg-counters exited %d with stdout %q and stderr %q, want 2, nothing and its usage", o.code, o.stdout, o.stderr)
	}
}

// A variable that is unset or empty is passed over: no line, and exit 0.
func TestAnUnsetVariableIsPassedOver(t *testing.T) {
	t.Parallel()
	o := runCounters(t, []string{"PG_COUNTERS_UNSET", "PG_COUNTERS_EMPTY"}, environment(map[string]string{"PG_COUNTERS_EMPTY": ""}), readBound)
	if o.code != 0 || o.stdout != "" || o.stderr != "" {
		t.Errorf("pg-counters exited %d with stdout %q and stderr %q, want 0 and nothing", o.code, o.stdout, o.stderr)
	}
}

// A write to standard output that fails is exit 1.
func TestALineNotWrittenIsExit1(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	refused := (&url.URL{Scheme: "postgres", Host: refusedAddress(t), RawQuery: "sslmode=disable"}).String()
	code := run([]string{"PG_COUNTERS_REFUSED"}, environment(map[string]string{"PG_COUNTERS_REFUSED": refused}), readBound, failingWriter{}, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "the lines were not written") {
		t.Errorf("pg-counters exited %d with stderr %q, want 1 and why", code, stderr.String())
	}
}

// failingWriter is a standard output that takes no byte.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }
