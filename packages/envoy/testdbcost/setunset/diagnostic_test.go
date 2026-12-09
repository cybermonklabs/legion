package setunset

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
)

// encoded is messages in the wire protocol, one after another.
func encoded(t *testing.T, messages ...pgproto3.Message) []byte {
	t.Helper()
	var wire []byte
	for _, message := range messages {
		var err error
		if wire, err = message.Encode(wire); err != nil {
			t.Fatal(err)
		}
	}
	return wire
}

// backendFrame is a message of type kind whose body is body, for a message pgproto3 does not write.
func backendFrame(kind byte, body []byte) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, uint32(4+len(body))), body...)
}

// exchange is one turn of a scripted session: the bytes the server writes, then the bytes the
// client writes back, none where the turn ends with the server's.
type exchange struct{ server, client []byte }

// scriptedServer listens on 127.0.0.1 as the server a proxy forwards to, until t ends. On each
// connection it reads a whole startup packet and then, for each exchange in turn, writes the
// exchange's server bytes and reads as many bytes as its client bytes hold; then it closes the
// connection.
func scriptedServer(t *testing.T, exchanges []exchange) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var length [4]byte
				if _, err := io.ReadFull(conn, length[:]); err != nil {
					return
				}
				if _, err := io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint32(length[:]))-4); err != nil {
					return
				}
				for _, turn := range exchanges {
					if _, err := conn.Write(turn.server); err != nil {
						return
					}
					if _, err := io.CopyN(io.Discard, conn, int64(len(turn.client))); err != nil {
						return
					}
				}
			}()
		}
	}()
	return listener.Addr().String()
}

// logged is what a connection's diagnostic line says of its records.
type logged struct {
	TrafficClass string
	RecordCount  int
}

// loggedOf is, for each connection p accepted and in its order, what its diagnostic line
// (diagnosticLines, in mode, as proxy 1) says of its records, each line logged for the run's
// output. It fails t on a line that holds any of absent, which no line may hold.
func loggedOf(t *testing.T, mode string, p *proxy, absent ...string) []logged {
	t.Helper()
	var said []logged
	for _, line := range diagnosticLines(mode, 1, p) {
		t.Log(line)
		encoded, ok := strings.CutPrefix(line, "setunset diag connection: mode="+mode+" proxy=1 ")
		var l logged
		if !ok || json.Unmarshal([]byte(encoded), &l) != nil {
			t.Fatalf("a diagnostic line is not one diagnosticLines writes: %s", line)
		}
		for _, text := range absent {
			if strings.Contains(line, text) {
				t.Errorf("a diagnostic line holds %q: %s", text, line)
			}
		}
		said = append(said, l)
	}
	return said
}

// The proxy records a connection as a session the server refused after authentication only where
// the server signed the client in and then sent one or more ErrorResponse and no ReadyForQuery, and
// the client sent nothing but password messages: then as one record of each ErrorResponse, in
// order, of the database and user the startup message asked for, no other parameter and no
// password, and the error's SQLSTATE and message; its diagnostic line says
// refused_after_authentication and counts those records, and holds neither the database nor a
// secret. A fake server answers a startup message, in turn: a request for a password, which the
// client sends, then AuthenticationOk and an ErrorResponse; AuthenticationOk and two; then each of
// these, of which the proxy records nothing, so that the line's RecordCount is 0: AuthenticationOk
// alone before it closes; AuthenticationOk, a Sync or a Terminate from the client, then an
// ErrorResponse; AuthenticationOk, a ReadyForQuery and an ErrorResponse; a password refused before
// AuthenticationOk; and AuthenticationOk and an ErrorResponse over refusalBodyLimit, or one whose
// fields do not read. Every byte the server sent reaches the client unchanged.
func TestTheProxyRecordsASessionTheServerRefusedAfterAuthenticationAndNoOtherEmptyConnection(t *testing.T) {
	t.Parallel()
	startup := encoded(t, &pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{
		"user": "setunset", "database": "absent", "application_name": "setunset secret"}})
	join := func(messages ...[]byte) []byte { return bytes.Join(messages, nil) }
	signedIn := encoded(t, &pgproto3.AuthenticationOk{})
	refused := encoded(t, &pgproto3.ErrorResponse{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: "3D000",
		Message: `database "absent" does not exist`, File: "postinit.c", Line: 1092, Routine: "InitPostgres"})
	terminated := encoded(t, &pgproto3.ErrorResponse{Severity: "FATAL", Code: "57P01", Message: "terminating connection due to administrator command"})
	record := refusedPrefix + `database "absent", user "setunset": SQLSTATE "3D000": "database \"absent\" does not exist"`
	passwordRequest := exchange{encoded(t, &pgproto3.AuthenticationCleartextPassword{}), encoded(t, &pgproto3.PasswordMessage{Password: "secret"})}
	for _, row := range []struct {
		name      string
		exchanges []exchange
		records   []string
		class     string
	}{
		{"a password, AuthenticationOk and an ErrorResponse", []exchange{passwordRequest, {join(signedIn, refused), nil}},
			[]string{record}, "refused_after_authentication"},
		{"AuthenticationOk and two ErrorResponses", []exchange{{join(signedIn, refused, terminated), nil}},
			[]string{record, refusedPrefix + `database "absent", user "setunset": SQLSTATE "57P01": "terminating connection due to administrator command"`},
			"refused_after_authentication"},
		{"AuthenticationOk and then the server closes", []exchange{{signedIn, nil}}, nil, "no_complete_frontend_messages"},
		{"a Sync after AuthenticationOk, then an ErrorResponse", []exchange{{signedIn, encoded(t, &pgproto3.Sync{})}, {refused, nil}},
			nil, "control_auth_or_unknown_only"},
		{"a Terminate after AuthenticationOk, then an ErrorResponse", []exchange{{signedIn, encoded(t, &pgproto3.Terminate{})}, {refused, nil}},
			nil, "control_auth_or_unknown_only"},
		{"a ReadyForQuery before the ErrorResponse", []exchange{{join(signedIn, encoded(t, &pgproto3.ReadyForQuery{TxStatus: 'I'}), refused), nil}},
			nil, "no_complete_frontend_messages"},
		{"a password refused before AuthenticationOk", []exchange{passwordRequest, {encoded(t, &pgproto3.ErrorResponse{Severity: "FATAL", Code: "28P01", Message: `password authentication failed for user "setunset"`}), nil}},
			nil, "control_auth_or_unknown_only"},
		{"an ErrorResponse over the bound", []exchange{{join(signedIn, encoded(t, &pgproto3.ErrorResponse{Code: "3D000", Message: strings.Repeat("x", refusalBodyLimit)})), nil}},
			nil, "no_complete_frontend_messages"},
		{"an ErrorResponse whose fields do not read", []exchange{{join(signedIn, backendFrame('E', []byte("C3D000"))), nil}},
			nil, "no_complete_frontend_messages"},
	} {
		t.Run(row.name, func(t *testing.T) {
			p, err := startProxy(scriptedServer(t, row.exchanges))
			if err != nil {
				t.Fatal(err)
			}
			defer p.close(0)
			conn, err := net.Dial("tcp", p.addr())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := conn.Write(startup); err != nil {
				t.Fatal(err)
			}
			for _, turn := range row.exchanges {
				got := make([]byte, len(turn.server))
				if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, turn.server) {
					t.Fatalf("the client read %v, %v; want the server's %v", got, err, turn.server)
				}
				if _, err := conn.Write(turn.client); err != nil {
					t.Fatal(err)
				}
			}
			// The server closed, and the proxy closes the client.
			if rest, err := io.ReadAll(conn); len(rest) != 0 || err != nil {
				t.Fatalf("after the server's last bytes the client read %v, %v; want the end", rest, err)
			}
			conn.Close()

			recorded, err := p.close(connectionsBound)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(recorded, [][]string{row.records}, slices.Equal) || slices.ContainsFunc(recorded, func(records []string) bool {
				return slices.ContainsFunc(records, func(record string) bool { return strings.Contains(record, "secret") })
			}) {
				t.Errorf("the proxy recorded, by connection:\n%q\nwant:\n%q", recorded, [][]string{row.records})
			}
			if got, want := loggedOf(t, modeSet, p, "absent", "secret"), []logged{{row.class, len(row.records)}}; !slices.Equal(got, want) {
				t.Errorf("the diagnostic lines say %+v; want %+v", got, want)
			}
		})
	}
}
