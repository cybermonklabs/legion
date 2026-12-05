package setunset

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testdbcost"
)

// serverEnv names the server the harness's own tests send statements to. They make no database
// there: each works in a temporary table of its own session.
const serverEnv = "DISPATCH_TEST_DATABASE_URL"

// serverAddress is the host:port of the server serverEnv names, and its URL, skipping t where the
// variable is unset.
func serverAddress(t *testing.T) (string, *url.URL) {
	t.Helper()
	raw := os.Getenv(serverEnv)
	if raw == "" {
		t.Skip(serverEnv + " must be set to run the harness's tests against a server")
	}
	server, err := url.Parse(raw)
	if err != nil || server.Host == "" {
		t.Fatalf("%s is no URL with a host", serverEnv)
	}
	address := server.Host
	if server.Port() == "" {
		address = net.JoinHostPort(server.Hostname(), "5432")
	}
	return address, server
}

// throughProxy is server's URL with its host and port the proxy's, and its sslmode mode.
func throughProxy(server *url.URL, p *proxy, mode string) string {
	proxied := *server
	proxied.Host = p.addr()
	query := proxied.Query()
	query.Set("sslmode", mode)
	proxied.RawQuery = query.Encode()
	return proxied.String()
}

// startupCode writes the untyped packet of one of the two encryption requests, code, and reads the
// one byte the proxy answers.
func startupCode(conn net.Conn, code uint32) (byte, error) {
	var packet [8]byte
	binary.BigEndian.PutUint32(packet[:4], 8)
	binary.BigEndian.PutUint32(packet[4:], code)
	if _, err := conn.Write(packet[:]); err != nil {
		return 0, err
	}
	var answer [1]byte
	_, err := io.ReadFull(conn, answer[:])
	return answer[0], err
}

// The proxy records, for each connection and in its order, the SQL text of each Query and Parse
// message a pgx client sends, and forwards every byte else as it is. One client, asked for TLS
// where the server allows it (sslmode=prefer), sends an SSLRequest the proxy refuses with 'N', and
// pgx then connects again in the clear, so its first connection sends nothing. On its second it
// runs a statement with no argument, which pgx sends as a Query; a statement with arguments, which
// it prepares (Parse) once and then runs again with no Parse; a statement prepared under a name, a
// Parse recorded by its SQL text, not its name; a COPY of two rows, whose column read is a Parse and
// whose copy is a Query, the COPY data recorded nowhere; and a read in the simple protocol, a Query,
// which reads back every row and the sum the copied rows carry. A second client asks for GSS
// encryption and then TLS before its startup message, is refused each time, and goes on in the
// clear on that one connection.
func TestTheProxyRecordsEveryStatementAKnownClientSends(t *testing.T) {
	t.Parallel()
	address, server := serverAddress(t)
	p, err := startProxy(address)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close(0)
	ctx := context.Background()

	conn, err := pgx.Connect(ctx, throughProxy(server, p, "prefer"))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	if _, err := conn.Exec(ctx, "create temp table proxied (n int, s text)"); err != nil {
		t.Fatal(err)
	}
	for n, s := range map[int]string{1: "one", 2: "two"} {
		if _, err := conn.Exec(ctx, "insert into proxied values ($1, $2)", n, s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Prepare(ctx, "named", "select s from proxied where n = $1"); err != nil {
		t.Fatal(err)
	}
	var two string
	if err := conn.QueryRow(ctx, "named", 2).Scan(&two); err != nil || two != "two" {
		t.Fatalf("the prepared read through the proxy answered %q, %v; want two", two, err)
	}
	copied, err := conn.CopyFrom(ctx, pgx.Identifier{"proxied"}, []string{"n", "s"}, pgx.CopyFromRows([][]any{{3, "three"}, {4, "four"}}))
	if err != nil || copied != 2 {
		t.Fatalf("the copy through the proxy copied %d rows, %v; want 2", copied, err)
	}
	var rows, sum int
	if err := conn.QueryRow(ctx, "select count(*), sum(n) from proxied", pgx.QueryExecModeSimpleProtocol).Scan(&rows, &sum); err != nil || rows != 4 || sum != 10 {
		t.Fatalf("the read through the proxy answered %d rows of sum %d, %v; want 4 rows of sum 10", rows, sum, err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}

	config, err := pgx.ParseConfig(throughProxy(server, p, "disable"))
	if err != nil {
		t.Fatal(err)
	}
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		raw, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		for _, code := range []uint32{gssEncRequestCode, sslRequestCode} {
			answer, err := startupCode(raw, code)
			if err != nil || answer != 'N' {
				raw.Close()
				t.Errorf("the proxy answered the request %d with %q, %v; want 'N'", code, answer, err)
				return nil, io.ErrUnexpectedEOF
			}
		}
		return raw, nil
	}
	refused, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect through the proxy after its refusals: %v", err)
	}
	if _, err := refused.Exec(ctx, "select 1"); err != nil {
		t.Fatal(err)
	}
	if err := refused.Close(ctx); err != nil {
		t.Fatal(err)
	}

	recorded, err := p.close(connectionsBound)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		nil,
		{
			"create temp table proxied (n int, s text)",
			"insert into proxied values ($1, $2)",
			"select s from proxied where n = $1",
			`select "n", "s" from "proxied"`,
			`copy "proxied" ( "n", "s" ) from stdin binary;`,
			"select count(*), sum(n) from proxied",
		},
		{"select 1"},
	}
	if !slices.EqualFunc(recorded, want, slices.Equal) {
		t.Fatalf("the proxy recorded, by connection:\n%q\nwant:\n%q", recorded, want)
	}
}

// The comparison finds no difference between two runs that did the same work: the same value lines,
// and the same statements on each connection, where only random names, a time and a quoted pid
// differ and connections open in another order, including connections with no statements and
// pgx's liveness queries. It fails, naming the first difference and both modes'
// text, on a value line that differs or that one run lacks, a statement one run's connection adds,
// statements of a connection in another order, statements split over other connections, a
// connection one run adds, and statements that differ in a number no placeholder covers, a quoted
// pid of the other run's process included.
func TestTheComparisonFailsOnAValueOrAStatementThatDiffers(t *testing.T) {
	t.Parallel()
	base := func() run {
		return run{mode: modeSet, pid: 4242, values: []string{"migrations 12", "jit off"}, connections: [][]string{
			{"create table dispatch_test_0f3a5b6c7d8e9f01 (like dispatch_template_1122334455667788)",
				"-- ping", "alter table dispatch_test_0f3a5b6c7d8e9f01 set (autovacuum_enabled = false)",
				"select pg_advisory_lock(hashtext($1))"},
			{"set application_name = 'storetest admin 4242'", "select '2026-12-06 01:02:03.456+00'::timestamptz", "select count(*) from issues limit 200"},
			{"drop table dispatch_test_0f3a5b6c7d8e9f01"},
			{},
			{"-- ping"},
		}}
	}
	same := func() run {
		r := base()
		r.mode, r.pid = modeUnset, 977
		r.connections = [][]string{
			{"drop table dispatch_test_a1b2c3d4e5f60718"},
			{"set application_name = 'storetest admin 977'", "select '2026-12-07T23:59:58Z'::timestamptz", "select count(*) from issues limit 200"},
			{},
			{"-- ping"},
			{"create table dispatch_test_a1b2c3d4e5f60718 (like dispatch_template_99aabbccddeeff00)",
				"-- ping", "alter table dispatch_test_a1b2c3d4e5f60718 set (autovacuum_enabled = false)",
				"select pg_advisory_lock(hashtext($1))"},
		}
		return r
	}
	if err := compare(base(), same()); err != nil {
		t.Fatalf("two runs that did the same work compare as different: %v", err)
	}

	for _, row := range []struct {
		name  string
		edit  func(r *run)
		wants []string
	}{
		{"a value differs", func(r *run) { r.values[1] = "jit on" }, []string{"value line 2", `"jit off"`, `"jit on"`}},
		{"a value is missing", func(r *run) { r.values = r.values[:1] }, []string{"value line 2", `"jit off"`, "<none>"}},
		{"a connection adds a statement", func(r *run) {
			r.connections[4] = slices.Insert(r.connections[4], 2, "select 1")
		}, []string{"from statement 3", `"alter table dispatch_test_<hex> set (autovacuum_enabled = false)"`, `"select 1"`}},
		{"a connection sends its statements in another order", func(r *run) {
			c := r.connections[4]
			c[0], c[2] = c[2], c[0]
		}, []string{"from statement 1", `"create table dispatch_test_<hex> (like dispatch_template_<hex>)"`, `"alter table dispatch_test_<hex> set (autovacuum_enabled = false)"`}},
		{"the statements are split over other connections", func(r *run) {
			r.connections[4], r.connections[2] = r.connections[4][:3], r.connections[4][3:]
		}, []string{"from statement 4", `"select pg_advisory_lock(hashtext($1))"`, "<none>"}},
		{"a run adds a connection", func(r *run) {
			r.connections = append(r.connections, []string{"select pg_database_size($1)"})
		}, []string{"recorder unset, 1 connection(s)", `"select pg_database_size($1)"`}},
		{"a number differs", func(r *run) {
			r.connections[1][2] = "select count(*) from issues limit 201"
		}, []string{`"select count(*) from issues limit 200"`, `"select count(*) from issues limit 201"`}},
		{"a quoted pid is the other process's", func(r *run) {
			r.connections[1][0] = "set application_name = 'storetest admin 4242'"
		}, []string{`"set application_name = 'storetest admin <pid>'"`, `"set application_name = 'storetest admin 4242'"`}},
		{"a ping is missing", func(r *run) {
			r.connections[4] = slices.Delete(r.connections[4], 1, 2)
		}, []string{`"-- ping"`, `"alter table dispatch_test_<hex> set (autovacuum_enabled = false)"`}},
		{"an empty connection is added", func(r *run) {
			r.connections = append(r.connections, nil)
		}, []string{"recorder unset, 1 connection(s)", "<none>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := same()
			row.edit(&changed)
			err := compare(base(), changed)
			if err == nil {
				t.Fatal("the comparison found no difference")
			}
			for _, want := range row.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the comparison's failure does not name %s:\n%v", want, err)
				}
			}
		})
	}
}

// Normalize replaces a random suffix after an underscore or in a quote, a time and a quoted pid of
// its process, and leaves a hex run inside a word, a short one, a number outside a quote and a
// number that only holds the pid's digits.
func TestNormalizeReplacesOnlyWhatDiffersFromRunToRun(t *testing.T) {
	t.Parallel()
	pid := strconv.Itoa(os.Getpid())
	for text, want := range map[string]string{
		"alter role r rename to broker_template_0123456789abcdef_a1b2c3d4e5f6": "alter role r rename to broker_template_<hex>_<hex>",
		"create role r password 'deadbeefdeadbeefdeadbeefdeadbeef'":            "create role r password '<hex>'",
		"select 'x1234567890abcdef', abcdef0123456789z, cafe":                  "select 'x1234567890abcdef', abcdef0123456789z, cafe",
		"select '2026-12-06 01:02:03+00', '2026-12-06T01:02:03.5Z'":            "select '<time>', '<time>'",
		"select version from schema_migrations where version = 20261206010203": "select version from schema_migrations where version = 20261206010203",
		"select 'admin " + pid + "', " + pid + ", 'x" + pid + "1'":             "select 'admin <pid>', " + pid + ", 'x" + pid + "1'",
	} {
		if got := Normalize(text); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", text, got, want)
		}
	}
}

// inCopy is whether this process is a copy setunset.Run started, where a test that checks what
// prove answers runs its scenario instead.
func inCopy() bool { return os.Getenv(modeEnv) != "" }

// The ways the end-to-end scenario below can go wrong, each only in the mode with the recorder set.
const (
	noDefect         = ""
	addsAStatement   = "adds a statement"
	changesAValue    = "changes a value"
	printsNoValue    = "prints no value"
	failsItsTest     = "fails its test"
	recordsNoSpanFor = "records no span"
)

// scenarioWith is a scenario that does a helper's kind of database work through the proxy, in a
// temporary table of a random name on serverEnv's server, times it as a span (key
// setunset.scenario), and prints what it read; defect names what it does otherwise, only while its
// span records.
func scenarioWith(defect string) Scenario {
	return Scenario{
		Variables: []string{serverEnv},
		Spans:     []string{"seed setunset.scenario"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			conn, err := pgx.Connect(ctx, os.Getenv(serverEnv))
			if err != nil {
				t.Fatalf("connect through the proxy: %v", err)
			}
			defer conn.Close(ctx)
			var suffix [8]byte
			if _, err := rand.Read(suffix[:]); err != nil {
				t.Fatal(err)
			}
			table := "setunset_" + hex.EncodeToString(suffix[:])
			key := "setunset.scenario"
			if defect == recordsNoSpanFor {
				key = "setunset.other"
			}
			span := testdbcost.Start(t, "seed", key, testdbcost.String("table", table))
			if _, err := conn.Exec(ctx, "create temp table "+table+" (n int)"); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, "insert into "+table+" values ($1), ($2)", 3, 4); err != nil {
				t.Fatal(err)
			}
			if defect == addsAStatement && span != nil {
				if _, err := conn.Exec(ctx, "select 1"); err != nil {
					t.Fatal(err)
				}
			}
			var sum int
			if err := conn.QueryRow(ctx, "select sum(n) from "+table).Scan(&sum); err != nil {
				t.Fatal(err)
			}
			span.End(nil)
			if defect == failsItsTest && span != nil {
				t.Fatal("the scenario fails while its span records")
			}
			if defect == printsNoValue && span != nil {
				return
			}
			if defect == changesAValue && span != nil {
				sum++
			}
			Value(t, "the sum of %s is %d", Normalize(table), sum)
			Value(t, "the server at %s answered", os.Getenv(proxiesEnv))
		},
	}
}

// proveScenario runs scenarioWith(defect) in this test's copies and answers what prove found; in a
// copy it runs the scenario.
func proveScenario(t *testing.T, defect string) error {
	t.Helper()
	if inCopy() {
		Run(t, scenarioWith(defect))
		return nil
	}
	serverAddress(t)
	return prove(t, scenarioWith(defect))
}

// Run finds no difference where a scenario does the same work in both modes: the same values, a
// random table name and the proxy's address among them, and the same statements.
func TestRunFindsNoDifferenceWhereTheModesDoTheSameWork(t *testing.T) {
	t.Parallel()
	if err := proveScenario(t, noDefect); err != nil {
		t.Fatalf("a scenario that does the same work in both modes: %v", err)
	}
}

// Run fails a scenario that sends a statement only while its span records, naming the statement.
func TestRunFailsWhereTheRecorderAddsAStatement(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, addsAStatement)
	if inCopy() {
		return
	}
	if err == nil || !strings.Contains(err.Error(), `"select 1"`) {
		t.Fatalf("a scenario that sends select 1 only with the recorder set: prove answered %v, want a failure naming the statement", err)
	}
}

// Run fails a scenario that prints another value while its span records, naming both values.
func TestRunFailsWhereTheRecorderChangesAValue(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, changesAValue)
	if inCopy() {
		return
	}
	if err == nil || !strings.Contains(err.Error(), "the sum of setunset_<hex> is 8") || !strings.Contains(err.Error(), "the sum of setunset_<hex> is 7") {
		t.Fatalf("a scenario whose value differs with the recorder set: prove answered %v, want a failure naming both values", err)
	}
}

// Run fails a copy that prints no value.
func TestRunFailsACopyThatPrintsNoValue(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, printsNoValue)
	if inCopy() {
		return
	}
	if err == nil || !strings.Contains(err.Error(), "printed no value line") {
		t.Fatalf("a scenario that prints no value with the recorder set: prove answered %v, want a failure saying so", err)
	}
}

// Run fails a copy whose test fails, quoting what the copy printed.
func TestRunFailsACopyWhoseTestFails(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, failsItsTest)
	if inCopy() {
		return
	}
	if err == nil || !strings.Contains(err.Error(), "the copy with the recorder set failed") || !strings.Contains(err.Error(), "the scenario fails while its span records") {
		t.Fatalf("a scenario that fails with the recorder set: prove answered %v, want a failure quoting the copy's", err)
	}
}

// Run fails a scenario that does not record, with the recorder set, a span it names.
func TestRunFailsAScenarioThatRecordsNoSpanItNames(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, recordsNoSpanFor)
	if inCopy() {
		return
	}
	if err == nil || !strings.Contains(err.Error(), `recorded no span ["seed setunset.scenario"]`) {
		t.Fatalf("a scenario that records another span than it names: prove answered %v, want a failure naming the span", err)
	}
}
