package setunset

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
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
	"github.com/jackc/pgx/v5/pgtype"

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

// Identical records keep their fixed comments when the child pids differ. A changed comment still
// differs, even when each run's comment holds that child's pid.
func TestTheComparisonPreservesFixedSQLComments(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, record string
	}{
		{"line", "query: -- A writer's fixed reference 4242.\n-- Another's '4242'.\nselect 1"},
		{"block", "parse: /* A writer's fixed reference 4242 and '4242'. */ select 1"},
		{"nested block", `execute ($1 = "-- value"): /* A writer's /* 4242 */ fixed '4242'. */ select $1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			set := run{mode: modeSet, pid: 4242, connections: [][]string{{row.record}}}
			unset := run{mode: modeUnset, pid: 977, connections: [][]string{{row.record}}}
			if err := compare(set, unset); err != nil {
				t.Fatalf("identical records with different child pids compare as different: %v", err)
			}
			changed := strings.Replace(row.record, "4242", "977", 1)
			unset.connections[0][0] = changed
			err := compare(set, unset)
			if err == nil {
				t.Fatal("the comparison found no difference in a fixed comment")
			}
			for _, want := range []string{strconv.Quote(row.record), strconv.Quote(changed)} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the comparison's failure does not name %s:\n%v", want, err)
				}
			}
		})
	}
}

// The comparison numbers each version-4 UUID of a connection by where that UUID first appears in
// the connection. Two runs that bind other random ids in the same places compare as the same work:
// one id bound twice, a second inside a JSON text and a third in a quoted SQL literal beside the
// first, each record reading the numbers. It fails, naming each run's UUID as the run wrote it,
// where two runs differ in a version-5 UUID, a version-3 one, an upper-case version-4 one, or a
// version-4 one a letter or a digit adjoins, none of which it numbers; and, naming the numbers,
// where one run binds one random id twice and the other binds two.
func TestTheComparisonNumbersEachVersion4UUIDByItsFirstUse(t *testing.T) {
	t.Parallel()
	const insert = "insert into artifact_versions (artifact_id, number) values ($1::uuid, $2)"
	records := func(first, second, third string) []string {
		return []string{
			`execute ($1 = "` + first + `", $2 = binary 4 bytes 1): ` + insert,
			`execute ($1 = "` + first + `", $2 = binary 4 bytes 2): ` + insert,
			`execute ($1 = "{\"id\":\"` + second + `\"}"): insert into events (payload) values ($1)`,
			"query: select '" + third + "'::uuid, '" + first + "'::uuid",
		}
	}
	runOf := func(mode string, pid int, connection []string) run {
		return run{mode: mode, pid: pid, values: []string{"17 issues"}, connections: [][]string{connection}}
	}
	v4 := [...]string{
		"18576fdf-9e91-4a39-bd99-192675cc099d", "0f3a5b6c-1d2e-4f30-8a4b-5c6d7e8f9012", "7c9e6679-7425-40de-944b-e07fc1f90ae7",
		"1a126e27-b7f9-45be-a6cd-e588629b8105", "c56a4180-65aa-42ec-a945-5fd21dec0538", "9b2f1c3e-58d1-4e7a-b0c4-2d6f8a1e3b5c",
	}
	set := runOf(modeSet, 4242, records(v4[0], v4[1], v4[2]))
	if err := compare(set, runOf(modeUnset, 977, records(v4[3], v4[4], v4[5]))); err != nil {
		t.Fatalf("two runs that bind other random ids in the same places compare as different: %v", err)
	}
	want := [][]string{{
		`execute ($1 = "<uuid1>", $2 = binary 4 bytes 1): ` + insert,
		`execute ($1 = "<uuid1>", $2 = binary 4 bytes 2): ` + insert,
		`execute ($1 = "{\"id\":\"<uuid2>\"}"): insert into events (payload) values ($1)`,
		"query: select '<uuid3>'::uuid, '<uuid1>'::uuid",
	}}
	if got := set.sequences(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("the comparison reads the records as:\n%q\nwant:\n%q", got, want)
	}

	twice := records(v4[3], v4[4], v4[5])
	twice[1] = strings.Replace(twice[1], v4[3], "e0d1c2b3-a495-4687-b8c9-dafbecfd0e1f", 1)
	for _, row := range []struct {
		name       string
		set, unset []string
		wants      []string
	}{
		{"a version-5 UUID differs",
			records("886313e1-3b8a-5372-9b90-0c9aee199e5d", v4[1], v4[2]), records("a6edc906-2f9f-5fb2-a373-efac406f0ef2", v4[4], v4[5]),
			[]string{"886313e1-3b8a-5372-9b90-0c9aee199e5d", "a6edc906-2f9f-5fb2-a373-efac406f0ef2"}},
		{"a version-3 UUID differs",
			records("6fa459ea-ee8a-3ca4-894e-db77e160355e", v4[1], v4[2]), records("a3bb189e-8bf9-3888-9912-ace4e6543002", v4[4], v4[5]),
			[]string{"6fa459ea-ee8a-3ca4-894e-db77e160355e", "a3bb189e-8bf9-3888-9912-ace4e6543002"}},
		{"an upper-case version-4 UUID differs",
			records(strings.ToUpper(v4[0]), v4[1], v4[2]), records(strings.ToUpper(v4[3]), v4[4], v4[5]),
			[]string{strings.ToUpper(v4[0]), strings.ToUpper(v4[3])}},
		{"a version-4 UUID a letter adjoins differs",
			records("x"+v4[0], v4[1], v4[2]), records("x"+v4[3], v4[4], v4[5]),
			[]string{"x" + v4[0], "x" + v4[3]}},
		{"a version-4 UUID a digit adjoins differs",
			records(v4[0]+"7", v4[1], v4[2]), records(v4[3]+"7", v4[4], v4[5]),
			[]string{v4[0] + "7", v4[3] + "7"}},
		{"one run binds one random id twice and the other binds two",
			records(v4[0], v4[1], v4[2]), twice,
			[]string{"from statement 2", strconv.Quote(`execute ($1 = "<uuid1>", $2 = binary 4 bytes 2): ` + insert), strconv.Quote(`execute ($1 = "<uuid2>", $2 = binary 4 bytes 2): ` + insert)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := compare(runOf(modeSet, 4242, row.set), runOf(modeUnset, 977, row.unset))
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

// The proxy writes the text in a binary value as text, so the comparison reads it as it reads a
// text value. pgx clients, each through a proxy of its own, bind a text[] array, which pgx sends in
// binary, holding 'comment/' and a version-4 UUID, as Envoy's refs tests bind a window's owner key.
// Two runs whose UUIDs differ compare as the same work: the array reads as its header's bytes in
// decimal, then its element's length byte and text as one literal, the UUID in it numbered. Two
// runs that differ in a byte of the text outside the UUID, or in the array's header (its lower
// bound), differ, naming both. A binary value of a length other than 2, 4 or 8 bytes with no run
// of eight printable bytes, a uuid and a bytea whose printable bytes run seven long, is written byte
// by byte in decimal, and a bytea whose printable bytes run eight long holds them as one literal.
func TestTheProxyWritesTheTextInABinaryValueAsText(t *testing.T) {
	t.Parallel()
	address, server := serverAddress(t)
	ctx := context.Background()
	// recordsOf runs statement with args on a pgx connection through a proxy of its own and answers
	// what the proxy recorded of that connection.
	recordsOf := func(statement string, args ...any) []string {
		t.Helper()
		p, err := startProxy(address)
		if err != nil {
			t.Fatal(err)
		}
		defer p.close(0)
		conn, err := pgx.Connect(ctx, throughProxy(server, p, "disable"))
		if err != nil {
			t.Fatalf("connect through the proxy: %v", err)
		}
		var answer any
		if err := conn.QueryRow(ctx, statement, args...).Scan(&answer); err != nil {
			t.Fatalf("%s through the proxy: %v", statement, err)
		}
		if err := conn.Close(ctx); err != nil {
			t.Fatal(err)
		}
		recorded, err := p.close(connectionsBound)
		if err != nil {
			t.Fatal(err)
		}
		if len(recorded) != 1 {
			t.Fatalf("the proxy recorded %d connections, want 1: %q", len(recorded), recorded)
		}
		return recorded[0]
	}
	runOf := func(mode string, pid int, records []string) run {
		return run{mode: mode, pid: pid, values: []string{"1"}, connections: [][]string{records}}
	}
	const ownerKeys = "select cardinality($1::text[])"
	// keyRecord is the record of ownerKeys bound to an array of lower bound lower whose one element
	// is 44 bytes of text, after the comparison has read it: the length 44 is a printable byte, a
	// comma, which opens the literal.
	keyRecord := func(lower int, text string) string {
		return fmt.Sprintf("execute ($1 = binary 68 bytes [0 0 0 1 0 0 0 0 0 0 0 25 0 0 0 1 0 0 0 %d 0 0 0 %s]) results binary: %s", lower, strconv.Quote(","+text), ownerKeys)
	}
	const (
		first  = "18576fdf-9e91-4a39-bd99-192675cc099d"
		second = "1a126e27-b7f9-45be-a6cd-e588629b8105"
	)

	set := runOf(modeSet, 4242, recordsOf(ownerKeys, []string{"comment/" + first}))
	if err := compare(set, runOf(modeUnset, 977, recordsOf(ownerKeys, []string{"comment/" + second}))); err != nil {
		t.Errorf("two runs whose owner keys hold other random ids compare as different: %v", err)
	}
	if got, want := set.sequences(), [][]string{{"parse: " + ownerKeys, keyRecord(1, "comment/<uuid1>")}}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the comparison reads the owner key's records as:\n%q\nwant:\n%q", got, want)
	}

	for _, row := range []struct {
		name  string
		unset any
		wants []string
	}{
		{"a byte of the text differs", []string{"commenu/" + second},
			[]string{keyRecord(1, "comment/<uuid1>"), keyRecord(1, "commenu/<uuid1>")}},
		{"the array's lower bound differs", pgtype.Array[string]{Elements: []string{"comment/" + second}, Dims: []pgtype.ArrayDimension{{Length: 1, LowerBound: 2}}, Valid: true},
			[]string{keyRecord(1, "comment/<uuid1>"), keyRecord(2, "comment/<uuid1>")}},
	} {
		err := compare(set, runOf(modeUnset, 977, recordsOf(ownerKeys, row.unset)))
		if err == nil {
			t.Errorf("%s: the comparison found no difference", row.name)
			continue
		}
		for _, want := range row.wants {
			if !strings.Contains(err.Error(), strconv.Quote(want)) {
				t.Errorf("%s: the comparison's failure does not name %q:\n%v", row.name, want, err)
			}
		}
	}

	const others = "select $1::uuid is not null and length($2::bytea) = 9 and length($3::bytea) = 9"
	id := [16]byte{0x18, 0x57, 0x6f, 0xdf, 0x9e, 0x91, 0x4a, 0x39, 0xbd, 0x99, 0x19, 0x26, 0x75, 0xcc, 0x09, 0x9d}
	got := recordsOf(others, id, []byte("\x00abcdefg\x00"), []byte("\x01abcdefgh"))
	want := []string{
		"parse: " + others,
		`execute ($1 = binary 16 bytes [24 87 111 223 158 145 74 57 189 153 25 38 117 204 9 157], $2 = binary 9 bytes [0 97 98 99 100 101 102 103 0], $3 = binary 9 bytes [1 "abcdefgh"]) results binary: ` + others,
	}
	if !slices.Equal(got, want) {
		t.Errorf("the proxy recorded a uuid and two byteas as:\n%q\nwant:\n%q", got, want)
	}
}

// The databases the harness's tests ask for that no server holds, so that the server refuses each
// session asking for one after authentication, with SQLSTATE 3D000.
const (
	absentDatabase      = "setunset_absent"
	otherAbsentDatabase = "setunset_absent_other"
)

// serverUser is the user a pgx client of serverEnv's URL signs in as.
func serverUser(t *testing.T) string {
	t.Helper()
	config, err := pgx.ParseConfig(os.Getenv(serverEnv))
	if err != nil {
		// The error can quote the URL's password, so none of it is printed.
		t.Fatalf("%s does not parse as pgx's configuration", serverEnv)
	}
	return config.User
}

// refusedRecord is what the proxy records of a session asking for database as user that the server
// refused after authentication, database being one that does not exist.
func refusedRecord(database, user string) string {
	return refusedPrefix + "database " + textLiteral(database) + ", user " + textLiteral(user) + `: SQLSTATE "3D000": ` + textLiteral(`database "`+database+`" does not exist`)
}

// connectRefused connects to the server at raw, a URL, asking for database, which does not exist,
// and fails t unless the server refused the session for that, with SQLSTATE 3D000.
func connectRefused(t *testing.T, raw, database string) {
	t.Helper()
	server, err := url.Parse(raw)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatal("the server's URL does not parse")
	}
	server.Path = "/" + database
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, server.String())
	if err == nil {
		conn.Close(ctx)
	}
	if refused := (*pgconn.PgError)(nil); !errors.As(err, &refused) || refused.Code != "3D000" {
		t.Fatalf("connect to the database %s, which does not exist: %v; want the server's refusal, SQLSTATE 3D000", database, err)
	}
}

// A session the server refuses after authentication runs no statement, and the proxy records it by
// what the client asked for and what the server refused it with. A pgx client asks, once through
// each of two proxies, as the two copies of a scenario would, for a database that does not exist:
// the server signs it in and then refuses it with SQLSTATE 3D000. Each proxy records that one
// connection as one record of the database and user the client's startup message asked for and of
// the error's SQLSTATE and message; its diagnostic line says refused_after_authentication and counts
// that one record, and holds neither the database nor the user; and the two runs compare as the
// same work.
func TestTheProxyRecordsASessionTheServerRefusesAfterAuthentication(t *testing.T) {
	t.Parallel()
	address, server := serverAddress(t)
	want := refusedRecord(absentDatabase, serverUser(t))
	runs := map[string]run{}
	for pid, mode := range []string{modeSet, modeUnset} {
		p, err := startProxy(address)
		if err != nil {
			t.Fatal(err)
		}
		defer p.close(0)
		connectRefused(t, throughProxy(server, p, "disable"), absentDatabase)
		recorded, err := p.close(connectionsBound)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.EqualFunc(recorded, [][]string{{want}}, slices.Equal) {
			t.Fatalf("with the recorder %s the proxy recorded, by connection:\n%q\nwant:\n%q", mode, recorded, [][]string{{want}})
		}
		if got, want := loggedOf(t, mode, p, absentDatabase, textLiteral(serverUser(t))), []logged{{"refused_after_authentication", 1}}; !slices.Equal(got, want) {
			t.Errorf("with the recorder %s the diagnostic lines say %+v; want %+v", mode, got, want)
		}
		runs[mode] = run{mode: mode, pid: 4242 + pid, values: []string{"1"}, connections: recorded}
	}
	if err := compare(runs[modeSet], runs[modeUnset]); err != nil {
		t.Errorf("two runs whose one session the server refused alike compare as different: %v", err)
	}
}

// The comparison reads a session the server refused after authentication by its record, and the
// refused sessions of each mode in the order the proxies accepted them. Two runs whose refused
// sessions asked for the same databases, as logins of other random names, and were refused with
// the same SQLSTATE and message, in the same order among connections that come in another order,
// compare as the same work. It fails, naming the first record that differs and both modes' text,
// where one run's session was refused with another SQLSTATE; and, naming the first refused session
// out of its place and both modes' text, where the two runs' refused sessions are the same but in
// the other order.
func TestTheComparisonReadsEachRefusedSessionByItsContentAndOrder(t *testing.T) {
	t.Parallel()
	refused := func(database, login, code string) string {
		return refusedPrefix + "database " + textLiteral(database) + ", user " + textLiteral(login) + ": SQLSTATE " + textLiteral(code) + ": " + textLiteral(`database "`+database+`" does not exist`)
	}
	const (
		noBuild = "broker_setunset_no_build"
		setUser = "broker_setunset_0f3a5b6c7d8e9f01"
	)
	set := run{mode: modeSet, pid: 4242, values: []string{"17 issues"}, connections: [][]string{
		{"query: select 1"},
		{refused(noBuild, setUser, "3D000")},
		{"query: select 2"},
		{refused(absentDatabase, setUser, "3D000")},
	}}
	unset := func(user string) run {
		return run{mode: modeUnset, pid: 977, values: []string{"17 issues"}, connections: [][]string{
			{"query: select 2"},
			{refused(noBuild, user, "3D000")},
			{refused(absentDatabase, user, "3D000")},
			{"query: select 1"},
		}}
	}
	const unsetUser = "broker_setunset_a1b2c3d4e5f60718"
	if err := compare(set, unset(unsetUser)); err != nil {
		t.Fatalf("two runs whose refused sessions are the same compare as different: %v", err)
	}

	for _, row := range []struct {
		name  string
		edit  func(r *run)
		wants []string
	}{
		{"a refused session's SQLSTATE differs", func(r *run) {
			r.connections[1][0] = refused(noBuild, unsetUser, "28000")
		}, []string{"from statement 1:", strconv.Quote(normalize(refused(noBuild, setUser, "3D000"), 0)), strconv.Quote(normalize(refused(noBuild, unsetUser, "28000"), 0))}},
		{"the refused sessions come in the other order", func(r *run) {
			r.connections[1], r.connections[2] = r.connections[2], r.connections[1]
		}, []string{"come in another order", "from refused session 1:",
			"recorder set:   " + strconv.Quote(normalize(refused(noBuild, setUser, "3D000"), 0)),
			"recorder unset: " + strconv.Quote(normalize(refused(absentDatabase, unsetUser, "3D000"), 0))}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := unset(unsetUser)
			row.edit(&changed)
			err := compare(set, changed)
			if err == nil {
				t.Fatal("the comparison found no difference")
			}
			t.Log(err)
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

	for _, row := range []struct {
		pid        int
		text, want string
	}{
		{4242, "-- A writer's fixed reference 4242.\n-- Another's '4242'.\nselect 'admin 4242'",
			"-- A writer's fixed reference 4242.\n-- Another's '4242'.\nselect 'admin <pid>'"},
		{977, "-- A writer's fixed reference 4242.\n-- Another's '4242'.\nselect 'admin 977'",
			"-- A writer's fixed reference 4242.\n-- Another's '4242'.\nselect 'admin <pid>'"},
		{4242, "select '4242' -- one's '4242'\r\nselect '4242' -- another's 4242\rselect '4242'",
			"select '<pid>' -- one's '4242'\r\nselect '<pid>' -- another's 4242\rselect '<pid>'"},
		{4242, "/* one's '4242' /* nested 4242 */ still '4242' */ select '4242'",
			"/* one's '4242' /* nested 4242 */ still '4242' */ select '<pid>'"},
		{4242, "select '-- 4242', '/* 4242 */', 'it''s -- 4242', '4242' -- one's '4242'",
			"select '-- <pid>', '/* <pid> */', 'it''s -- <pid>', '<pid>' -- one's '4242'"},
		{4242, `select E'it\'s -- 4242', '4242' /* one's '4242' */`,
			`select E'it\'s -- <pid>', '<pid>' /* one's '4242' */`},
		{4242, `select 'path\', '4242' /* one's '4242' */`,
			`select 'path\', '<pid>' /* one's '4242' */`},
		{4242, `select "one's -- /* 4242 */ ""name""", '4242'`,
			`select "one's -- /* 4242 */ ""name""", '<pid>'`},
		{4242, `execute ($1 = "-- /* \"quoted\" \x27 4242"): select '4242'`,
			`execute ($1 = "-- /* \"quoted\" \x27 4242"): select '<pid>'`},
		{4242, "query: do $$ begin -- one's '4242'\nperform '4242'; /* one's '4242' */ end $$;",
			"query: do $$ begin -- one's '4242'\nperform '<pid>'; /* one's '4242' */ end $$;"},
		{4242, "select '4242 14242 42421 x4242 4242x x4242x -4242 4242.0 4242_ 4242:4242', 4242",
			"select '<pid> 14242 42421 x<pid> <pid>x x<pid>x -<pid> <pid>.0 <pid>_ <pid>:<pid>', 4242"},
		{4242, "select '4242", "select '4242"},
		{0, "select '4242' -- one's '4242'", "select '4242' -- one's '4242'"},
	} {
		if got := normalize(row.text, row.pid); got != row.want {
			t.Errorf("normalize(%q, %d) = %q, want %q", row.text, row.pid, got, row.want)
		}
	}
}

// inCopy is whether this process is a copy setunset.Run started, where a test that checks what
// prove answers runs its scenario instead.
func inCopy() bool { return os.Getenv(modeEnv) != "" }

// The ways the end-to-end scenario below can go wrong, each only in the mode with the recorder set.
// The first seven change no value the scenario prints, so only the records of its work tell them.
const (
	noDefect                  = ""
	addsAStatement            = "adds a statement"
	executesAgain             = "executes again"
	bindsAnotherKey           = "binds another key"
	copiesOtherRows           = "copies other rows"
	bindsAnotherUUID          = "binds another uuid"
	refusesOnlyWhileRecording = "opens a refused session"
	refusesAnotherDatabase    = "asks a refused session for another database"
	changesAValue             = "changes a value"
	printsNoValue             = "prints no value"
	failsItsTest              = "fails its test"
	recordsNoSpanFor          = "records no span"
)

// scenarioKey is the key the scenario counts the rows of, bound as an int8 in binary; no row holds
// it, nor scenarioKey+1, which the scenario binds instead where its defect is bindsAnotherKey.
const scenarioKey = 20261206010203

// scenarioWith is a scenario that does a helper's kind of database work through the proxy, in a
// temporary table of a random name on serverEnv's server, times it as a span (key
// setunset.scenario), and prints what it read: it inserts two rows with bound values, copies two
// rows that sum to zero, counts the rows that hold scenarioKey, reads the sum, has the server make
// two random ids (version-4 UUIDs, other in each run), binds the first of them twice, and binds it
// once more inside a text[] array, which pgx sends in binary. On a connection of its own it then
// asks for absentDatabase, which the server refuses after authentication, and prints nothing of
// that. defect names what it does otherwise, only while its span records.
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
			// Where the defect is bindsAnotherUUID, the second id the server made takes the place of
			// the first at its second use.
			var ids [2]string
			if err := conn.QueryRow(ctx, "select gen_random_uuid()::text, gen_random_uuid()::text").Scan(&ids[0], &ids[1]); err != nil {
				t.Fatal(err)
			}
			reused := ids[0]
			if defect == bindsAnotherUUID && span != nil {
				reused = ids[1]
			}
			var bothIDs bool
			if err := conn.QueryRow(ctx, "select $1::uuid is not null and $2::uuid is not null", ids[0], reused).Scan(&bothIDs); err != nil {
				t.Fatal(err)
			}
			var ownerKeys int
			if err := conn.QueryRow(ctx, "select cardinality($1::text[])", []string{"comment/" + ids[0]}).Scan(&ownerKeys); err != nil {
				t.Fatal(err)
			}
			// Where the defect is refusesOnlyWhileRecording, only the recorder set asks for the
			// database; where it is refusesAnotherDatabase, the recorder set asks for another.
			if defect != refusesOnlyWhileRecording || span != nil {
				database := absentDatabase
				if defect == refusesAnotherDatabase && span != nil {
					database = otherAbsentDatabase
				}
				connectRefused(t, os.Getenv(serverEnv), database)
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
			Value(t, "both ids bound are uuids: %t; %d owner key", bothIDs, ownerKeys)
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
// with the same values and the same COPY data among them, the random ids the server makes in each
// run bound in the same places, and the same session the server refused after authentication.
func TestRunFindsNoDifferenceWhereTheModesDoTheSameWork(t *testing.T) {
	t.Parallel()
	if err := proveScenario(t, noDefect); err != nil {
		t.Fatalf("a scenario that does the same work in both modes: %v", err)
	}
}

// Run fails a scenario that opens a session the server refuses after authentication only while
// its span records, though every value it prints is the same; the failure names the refused
// session's record, and none with the recorder unset.
func TestRunFailsWhereTheRecorderOpensASessionTheServerRefuses(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, refusesOnlyWhileRecording)
	if inCopy() {
		return
	}
	want := "first statement with the recorder set: " + strconv.Quote(normalize(refusedRecord(absentDatabase, serverUser(t)), 0)) + "; with the recorder unset: <none>"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("a scenario that opens a refused session only with the recorder set: prove answered %v, want a failure naming %s", err, want)
	}
	t.Log(err)
}

// Run fails a scenario whose session the server refuses after authentication asks, only while its
// span records, for another database that does not exist, though every value it prints is the
// same; the failure names both refused sessions' records.
func TestRunFailsWhereTheRecorderAsksARefusedSessionForAnotherDatabase(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, refusesAnotherDatabase)
	if inCopy() {
		return
	}
	user := serverUser(t)
	want := fmt.Sprintf("from statement 1:\n  recorder set:   %s\n  recorder unset: %s",
		strconv.Quote(normalize(refusedRecord(otherAbsentDatabase, user), 0)), strconv.Quote(normalize(refusedRecord(absentDatabase, user), 0)))
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("a scenario whose refused session asks for another database only with the recorder set: prove answered %v, want a failure naming %s", err, want)
	}
	t.Log(err)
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

// Run fails a scenario that, only while its span records, binds the second of the two random ids
// the server made where it binds the first again, with the same SQL, the same executions and the
// same values printed; the failure names both, each by the number of its first use.
func TestRunFailsWhereTheRecorderBindsAnotherUUID(t *testing.T) {
	t.Parallel()
	err := proveScenario(t, bindsAnotherUUID)
	if inCopy() {
		return
	}
	for _, want := range []string{
		strconv.Quote(`execute ($1 = "<uuid1>", $2 = "<uuid2>") results binary: select $1::uuid is not null and $2::uuid is not null`),
		strconv.Quote(`execute ($1 = "<uuid1>", $2 = "<uuid1>") results binary: select $1::uuid is not null and $2::uuid is not null`),
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("a scenario that binds another random id only with the recorder set: prove answered %v, want a failure naming %s", err, want)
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
