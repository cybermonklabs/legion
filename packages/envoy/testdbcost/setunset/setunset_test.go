package setunset

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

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

// The proxy records, for each connection and in its order, the work a pgx client asks of the
// server, and forwards every byte as it is. One client, asked for TLS where the server allows it
// (sslmode=prefer), sends an SSLRequest the proxy refuses with 'N', and pgx then connects again in
// the clear, so its first connection sends nothing. On its second it runs a statement with no
// argument, which pgx sends as a Query; a statement with arguments twice, which pgx prepares
// (Parse) once and executes at each run, each execution recorded with its run's values, an int4 in
// binary and a text; a statement prepared under a name, a Parse recorded by its SQL text, not its
// name, and executed by that name; a COPY of two rows, whose column read is a Parse, whose copy is
// a Query, and whose data is recorded by its length and SHA-256; and a read in the simple protocol,
// a Query, which reads back every row and the sum the copied rows carry. A second client asks for
// GSS encryption and then TLS before its startup message, is refused each time, and goes on in the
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
	for _, row := range []struct {
		n int
		s string
	}{{1, "one"}, {2, "two"}} {
		if _, err := conn.Exec(ctx, "insert into proxied values ($1, $2)", row.n, row.s); err != nil {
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
			"query: create temp table proxied (n int, s text)",
			"parse: insert into proxied values ($1, $2)",
			`execute ($1 = binary 4 bytes 1, $2 = "one"): insert into proxied values ($1, $2)`,
			`execute ($1 = binary 4 bytes 2, $2 = "two"): insert into proxied values ($1, $2)`,
			"parse: select s from proxied where n = $1",
			"execute ($1 = binary 4 bytes 2): select s from proxied where n = $1",
			`parse: select "n", "s" from "proxied"`,
			`query: copy "proxied" ( "n", "s" ) from stdin binary;`,
			copyRecord([][]byte{int4(3), []byte("three")}, [][]byte{int4(4), []byte("four")}),
			"query: select count(*), sum(n) from proxied",
		},
		{"query: select 1"},
	}
	if !slices.EqualFunc(recorded, want, slices.Equal) {
		t.Fatalf("the proxy recorded, by connection:\n%q\nwant:\n%q", recorded, want)
	}
}

// copyRecord is what the proxy records of the data of a binary COPY of rows that pgx sends, each
// row its fields in binary: the stream's header, then each row's count of fields and each field's
// length and bytes, as pgx's CopyFrom writes it, by its length and SHA-256.
func copyRecord(rows ...[][]byte) string {
	stream := append([]byte("PGCOPY\n\377\r\n\000"), 0, 0, 0, 0, 0, 0, 0, 0)
	for _, row := range rows {
		stream = binary.BigEndian.AppendUint16(stream, uint16(len(row)))
		for _, field := range row {
			stream = binary.BigEndian.AppendUint32(stream, uint32(len(field)))
			stream = append(stream, field...)
		}
	}
	return fmt.Sprintf("copy in: %d bytes, sha256 %x, done", len(stream), sha256.Sum256(stream))
}

// int4 is n as an int4 in binary.
func int4(n int32) []byte { return binary.BigEndian.AppendUint32(nil, uint32(n)) }

// The proxy records each execution with what it ran. Through pgconn, a client runs one statement
// with an int8 in binary, a text and a NULL, and again with the int8 in text, each run a Parse of
// the unnamed statement and an execution whose values keep the int8's digits and its format. Then,
// in messages of its own on that connection, it prepares a statement under a name, binds a portal
// of it to an int4 in binary with binary results and executes the portal twice for at most two
// rows, each execution recorded with its limit; binds the unnamed portal to the statement and binds
// it again before executing it, the first Bind recorded as never executed; and closes the
// statement and binds and executes it again, which the server refuses and the proxy records as an
// execution of no statement.
func TestTheProxyRecordsEachExecutionWithItsValuesAndRowLimit(t *testing.T) {
	t.Parallel()
	address, server := serverAddress(t)
	p, err := startProxy(address)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close(0)
	ctx := context.Background()

	conn, err := pgconn.Connect(ctx, throughProxy(server, p, "disable"))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	const typed = "select $1::int8, $2::text, $3::int8"
	for _, run := range []struct {
		values  [][]byte
		formats []int16
	}{
		{[][]byte{binary.BigEndian.AppendUint64(nil, 20261206010203), []byte("seven"), nil}, []int16{1, 0, 1}},
		{[][]byte{[]byte("20261206010203"), []byte("seven"), nil}, []int16{0}},
	} {
		result := conn.ExecParams(ctx, typed, run.values, nil, run.formats, nil).Read()
		if result.Err != nil || len(result.Rows) != 1 || string(result.Rows[0][0]) != "20261206010203" || string(result.Rows[0][1]) != "seven" || result.Rows[0][2] != nil {
			t.Fatalf("the typed read through the proxy answered %q, %v; want 20261206010203, seven and NULL", result.Rows, result.Err)
		}
	}

	hijacked, err := conn.Hijack()
	if err != nil {
		t.Fatal(err)
	}
	defer hijacked.Conn.Close()
	frontend := hijacked.Frontend
	const series = "select g from generate_series(1, $1::int4) g"
	for _, message := range []pgproto3.FrontendMessage{
		&pgproto3.Parse{Name: "series", Query: series},
		&pgproto3.Bind{DestinationPortal: "rows", PreparedStatement: "series", ParameterFormatCodes: []int16{1}, Parameters: [][]byte{int4(3)}, ResultFormatCodes: []int16{1}},
		&pgproto3.Execute{Portal: "rows", MaxRows: 2},
		&pgproto3.Execute{Portal: "rows", MaxRows: 2},
		&pgproto3.Bind{PreparedStatement: "series", Parameters: [][]byte{[]byte("4")}},
		&pgproto3.Bind{PreparedStatement: "series", Parameters: [][]byte{[]byte("5")}},
		&pgproto3.Execute{},
		&pgproto3.Sync{},
		&pgproto3.Close{ObjectType: 'S', Name: "series"},
		&pgproto3.Bind{PreparedStatement: "series", Parameters: [][]byte{[]byte("6")}},
		&pgproto3.Execute{},
		&pgproto3.Sync{},
	} {
		frontend.Send(message)
	}
	if err := frontend.Flush(); err != nil {
		t.Fatal(err)
	}
	var rows int
	var refusals []string
	for ready := 0; ready < 2; {
		message, err := frontend.Receive()
		if err != nil {
			t.Fatalf("read the server's answers through the proxy: %v", err)
		}
		switch message := message.(type) {
		case *pgproto3.DataRow:
			rows++
		case *pgproto3.ErrorResponse:
			refusals = append(refusals, message.Message)
		case *pgproto3.ReadyForQuery:
			ready++
		}
	}
	if wantRefusals := []string{`prepared statement "series" does not exist`}; rows != 8 || !slices.Equal(refusals, wantRefusals) {
		t.Fatalf("the server answered %d rows and the refusals %q; want 8 rows, 2 and 1 of the portal and 5 of the unnamed one, and the refusals %q", rows, refusals, wantRefusals)
	}
	frontend.Send(&pgproto3.Terminate{})
	if err := frontend.Flush(); err != nil {
		t.Fatal(err)
	}
	hijacked.Conn.Close()

	recorded, err := p.close(connectionsBound)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{
		"parse: " + typed,
		`execute ($1 = binary 8 bytes 20261206010203, $2 = "seven", $3 = null): ` + typed,
		"parse: " + typed,
		`execute ($1 = "20261206010203", $2 = "seven", $3 = null): ` + typed,
		"parse: " + series,
		"execute ($1 = binary 4 bytes 3) results binary limit 2: " + series,
		"execute ($1 = binary 4 bytes 3) results binary limit 2: " + series,
		`bind, never executed ($1 = "4"): ` + series,
		`execute ($1 = "5"): ` + series,
		`execute ($1 = "6") of no statement "series"`,
	}}
	if !slices.EqualFunc(recorded, want, slices.Equal) {
		t.Fatalf("the proxy recorded, by connection:\n%q\nwant:\n%q", recorded, want)
	}
}

// The comparison finds no difference between two runs that did the same work: the same value lines,
// and the same records on each connection, where only random names, a time and a quoted pid
// differ, a random name bound as a value among them, and connections open in another order,
// including connections with no records and pgx's liveness queries. It fails, naming the first
// difference and both modes' text, on a value line that differs or that one run lacks, a
// statement one run's connection adds, statements of a connection in another order, statements
// split over other connections, a connection one run adds, statements that differ in a number no
// placeholder covers, a quoted pid of the other run's process included, an execution one run's
// connection runs again, one that binds another value, a binary number or a text whose version
// digits differ, or that asks for another row limit, and a COPY whose data differs.
func TestTheComparisonFailsOnAValueOrAStatementThatDiffers(t *testing.T) {
	t.Parallel()
	const (
		exists   = `execute ($1 = "dispatch_test_0f3a5b6c7d8e9f01") limit 1: select exists (select from pg_database where datname = $1)`
		recorded = `execute ($1 = binary 8 bytes 20261206010203, $2 = "20261206010203_add_issues.up.sql"): insert into schema_migrations (version, name) values ($1, $2)`
		copied   = "copy in: 39 bytes, sha256 0f3a5b6c7d8e9f010f3a5b6c7d8e9f010f3a5b6c7d8e9f010f3a5b6c7d8e9f01, done"
	)
	base := func() run {
		return run{mode: modeSet, pid: 4242, values: []string{"migrations 12", "jit off"}, connections: [][]string{
			{"create table dispatch_test_0f3a5b6c7d8e9f01 (like dispatch_template_1122334455667788)",
				"-- ping", "alter table dispatch_test_0f3a5b6c7d8e9f01 set (autovacuum_enabled = false)",
				"select pg_advisory_lock(hashtext($1))", exists, recorded, copied},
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
				"select pg_advisory_lock(hashtext($1))", strings.ReplaceAll(exists, "0f3a5b6c7d8e9f01", "a1b2c3d4e5f60718"), recorded, copied},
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
		{"an execution runs again", func(r *run) {
			r.connections[4] = slices.Insert(r.connections[4], 5, r.connections[4][4])
		}, []string{"from statement 6", strconv.Quote(normalize(exists, 0)), strconv.Quote(recorded)}},
		{"an execution binds another binary number", func(r *run) {
			r.connections[4][5] = strings.Replace(recorded, "binary 8 bytes 20261206010203", "binary 8 bytes 20261206010204", 1)
		}, []string{"binary 8 bytes 20261206010203", "binary 8 bytes 20261206010204"}},
		{"an execution binds a text whose version differs", func(r *run) {
			r.connections[4][5] = strings.Replace(recorded, `"20261206010203_add_issues.up.sql"`, `"20261206010204_add_issues.up.sql"`, 1)
		}, []string{`20261206010203_add_issues.up.sql`, `20261206010204_add_issues.up.sql`}},
		{"an execution asks for another row limit", func(r *run) {
			r.connections[4][4] = strings.Replace(r.connections[4][4], " limit 1:", " limit 2:", 1)
		}, []string{"limit 1:", "limit 2:"}},
		{"a copy sends other data", func(r *run) {
			r.connections[4][6] = strings.Replace(copied, "sha256 0f3a", "sha256 0f3b", 1)
		}, []string{"sha256 0f3a5b6c", "sha256 0f3b5b6c"}},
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
// The first four change no value the scenario prints, so only the records of its work tell them.
const (
	noDefect         = ""
	addsAStatement   = "adds a statement"
	executesAgain    = "executes again"
	bindsAnotherKey  = "binds another key"
	copiesOtherRows  = "copies other rows"
	changesAValue    = "changes a value"
	printsNoValue    = "prints no value"
	failsItsTest     = "fails its test"
	recordsNoSpanFor = "records no span"
)

// scenarioKey is the key the scenario counts the rows of, bound as an int8 in binary; no row holds
// it, nor scenarioKey+1, which the scenario binds instead where its defect is bindsAnotherKey.
const scenarioKey = 20261206010203

// scenarioWith is a scenario that does a helper's kind of database work through the proxy, in a
// temporary table of a random name on serverEnv's server, times it as a span (key
// setunset.scenario), and prints what it read: it inserts two rows with bound values, copies two
// rows that sum to zero, counts the rows that hold scenarioKey and reads the sum. defect names what
// it does otherwise, only while its span records.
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
			// Rows that sum to zero, so the sum printed is the inserted rows'; another pair of the
			// same count and sum where the defect is copiesOtherRows.
			rows := [][]any{{-1}, {1}}
			if defect == copiesOtherRows && span != nil {
				rows = [][]any{{-2}, {2}}
			}
			copied, err := conn.CopyFrom(ctx, pgx.Identifier{table}, []string{"n"}, pgx.CopyFromRows(rows))
			if err != nil {
				t.Fatal(err)
			}
			if defect == addsAStatement && span != nil {
				if _, err := conn.Exec(ctx, "select 1"); err != nil {
					t.Fatal(err)
				}
			}
			bound := int64(scenarioKey)
			if defect == bindsAnotherKey && span != nil {
				bound++
			}
			var keyed int
			if err := conn.QueryRow(ctx, "select count(*) from "+table+" where n = $1::int8", bound).Scan(&keyed); err != nil {
				t.Fatal(err)
			}
			var sum int
			if err := conn.QueryRow(ctx, "select sum(n) from "+table).Scan(&sum); err != nil {
				t.Fatal(err)
			}
			if defect == executesAgain && span != nil {
				// The read again, which pgx prepared above and so executes with no Parse; it answers
				// the same sum, which the scenario does not print again.
				var again int
				if err := conn.QueryRow(ctx, "select sum(n) from "+table).Scan(&again); err != nil {
					t.Fatal(err)
				}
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
			Value(t, "%d rows copied, %d rows hold the key", copied, keyed)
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
// random table name and the proxy's address among them, and the same records, the same executions
// with the same values and the same COPY data among them.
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
	if err == nil || !strings.Contains(err.Error(), `"query: select 1"`) {
		t.Fatalf("a scenario that sends select 1 only with the recorder set: prove answered %v, want a failure naming the statement", err)
	}
}

// Run fails a scenario that, only while its span records, runs once more a read its connection
// already prepared, which pgx executes with no Parse, though every value it prints is the same;
// the failure names the extra execution.
func TestRunFailsWhereTheRecorderExecutesAPreparedStatementAgain(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, executesAgain)
	if inCopy() {
		return
	}
	want := strconv.Quote("execute results binary: select sum(n) from setunset_<hex>")
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("a scenario that executes its prepared read once more only with the recorder set: prove answered %v, want a failure naming %s", err, want)
	}
}

// Run fails a scenario that, only while its span records, binds another key to its count, an int8
// in binary no row holds, with the same SQL, the same executions and the same values printed; the
// failure names both keys, whose digits no normalizing makes one.
func TestRunFailsWhereTheRecorderBindsAnotherValue(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, bindsAnotherKey)
	if inCopy() {
		return
	}
	for _, want := range []string{
		fmt.Sprintf("binary 8 bytes %d) results binary: select count(*) from setunset_<hex> where n = $1::int8", scenarioKey+1),
		fmt.Sprintf("binary 8 bytes %d) results binary: select count(*) from setunset_<hex> where n = $1::int8", scenarioKey),
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("a scenario that binds another key only with the recorder set: prove answered %v, want a failure naming %q", err, want)
		}
	}
}

// Run fails a scenario that, only while its span records, copies other rows, with the same COPY
// statement, the same number of rows and the same sum printed; the failure names both copies' data.
func TestRunFailsWhereTheRecorderCopiesOtherRows(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, copiesOtherRows)
	if inCopy() {
		return
	}
	for _, want := range []string{
		strconv.Quote(copyRecord([][]byte{int4(-2)}, [][]byte{int4(2)})),
		strconv.Quote(copyRecord([][]byte{int4(-1)}, [][]byte{int4(1)})),
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("a scenario that copies other rows only with the recorder set: prove answered %v, want a failure naming %s", err, want)
		}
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
