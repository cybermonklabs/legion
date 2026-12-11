package setunset

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	_ "github.com/sjawhar/envoy/testdbcost"
)

// Diagnostic labels and the existing bound for closing every proxy connection.
const (
	modeSet          = "set"
	modeUnset        = "unset"
	connectionsBound = time.Minute
)

// serverEnv names the server the harness's own tests send statements to. They create no database
// or temporary table there: they send read-only SELECT queries and sessions refused after sign-in.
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

// int4 is n as an int4 in binary.
func int4(n int32) []byte { return binary.BigEndian.AppendUint32(nil, uint32(n)) }

// PostgreSQL returns typed values and NULL, enforces the portal row limit across repeated
// executions, and refuses a Bind to a statement that the client has closed.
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

	_, err = p.close(connectionsBound)
	if err != nil {
		t.Fatal(err)
	}
}

// This absent database makes PostgreSQL refuse the session after authentication, with SQLSTATE 3D000.
const absentDatabase = "setunset_absent"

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
// each of two proxies, for a database that does not exist: the server signs it in and then refuses
// it with SQLSTATE 3D000. Each proxy records one allowed record, and its diagnostic line contains
// neither the database nor the user.
func TestTheProxyRecordsASessionTheServerRefusesAfterAuthentication(t *testing.T) {
	t.Parallel()
	address, server := serverAddress(t)
	want := refusedRecord(absentDatabase, serverUser(t))
	for _, mode := range []string{modeSet, modeUnset} {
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
	}
}

// Normalize must not retain the explicit credential in this supported password form.
func TestNormalizeReplacesOnlyWhatDiffersFromRunToRun(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"create role r password 'deadbeefdeadbeefdeadbeefdeadbeef'": "create role r password '<hex>'",
	} {
		if got := Normalize(text); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", text, got, want)
		}
	}
}
