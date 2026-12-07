package setunset

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"maps"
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

// answeringServer listens on 127.0.0.1 as the server a proxy forwards to, until t ends. To a
// startup message of protocol 3.0 it writes answer one byte at a time; of every other packet, and
// after answer, it reads what comes to the end and writes nothing.
func answeringServer(t *testing.T, answer []byte) string {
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
				var head [8]byte
				if _, err := io.ReadFull(conn, head[:]); err != nil {
					return
				}
				if binary.BigEndian.Uint32(head[4:]) == pgproto3.ProtocolVersion30 {
					for i := range answer {
						if _, err := conn.Write(answer[i : i+1]); err != nil {
							return
						}
					}
				}
				io.Copy(io.Discard, conn)
			}()
		}
	}()
	return listener.Addr().String()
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

// The proxy answers each connection it accepted, as one empty sequence where the connection asked
// for no work, however its startup ended, and notes how that was. A client sends no startup; an
// SSLRequest alone; two bytes of a length; a length under eight and one past startupPacketLimit; a
// CancelRequest with a key of 4 bytes, as protocol 3.0 has, with one of 32, which protocol 3.2
// allows, and with none; 10 bytes of a CancelRequest; a packet of an unknown code; and, twice, a
// startup message the server answers with AuthenticationOk and ReadyForQuery one byte at a time,
// then a Terminate, or three bytes of a message header. The proxy forwards each whole packet but
// a probe to the server. Each whole CancelRequest with a key and the unknown packet are complete,
// while the keyless CancelRequest, the partial one, each short read and each refused length are
// incomplete, each with the end that made it so; the two startups say the server signed the client
// in and was ready.
func TestTheProxyKeepsEachConnectionThatAsksNoWorkAndNotesHowItsStartupEnded(t *testing.T) {
	t.Parallel()
	answer := encoded(t, &pgproto3.AuthenticationOk{}, &pgproto3.ReadyForQuery{TxStatus: 'I'})
	p, err := startProxy(answeringServer(t, answer))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close(0)

	startup := encoded(t, &pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "setunset"}})
	cancel := encoded(t, &pgproto3.CancelRequest{ProcessID: 7, SecretKey: []byte{1, 2, 3, 4}})
	longCancel := encoded(t, &pgproto3.CancelRequest{ProcessID: 7, SecretKey: bytes.Repeat([]byte{5}, 32)})
	keyless := encoded(t, &pgproto3.CancelRequest{ProcessID: 7})
	unknown := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 8), 12345)
	writes := func(data []byte) func(net.Conn) error {
		return func(conn net.Conn) error {
			_, err := conn.Write(data)
			return err
		}
	}
	// signIn sends the startup message and reads all of the server's answer, so the close that
	// follows leaves the client nothing unread, and then sends rest.
	signIn := func(rest []byte) func(net.Conn) error {
		return func(conn net.Conn) error {
			if _, err := conn.Write(startup); err != nil {
				return err
			}
			if _, err := io.ReadFull(conn, make([]byte, len(answer))); err != nil {
				return err
			}
			_, err := conn.Write(rest)
			return err
		}
	}
	// noted is what a row checks of what the proxy noted of its connection.
	type noted struct {
		class      string
		complete   bool
		upstream   bool
		session    bool
		terminate  bool
		incomplete bool
	}
	rows := []struct {
		name    string
		send    func(net.Conn) error
		startup []startupDiagnostic
		want    noted
		ends    []diagnosticEnd
	}{
		{"no startup", func(net.Conn) error { return nil }, nil,
			noted{}, []diagnosticEnd{{"startup-length", "eof", 0}}},
		{"an SSLRequest alone", func(conn net.Conn) error {
			if reply, err := startupCode(conn, sslRequestCode); err != nil || reply != 'N' {
				t.Fatalf("the proxy answered an SSLRequest with %q, %v; want 'N'", reply, err)
			}
			return nil
		}, []startupDiagnostic{{sslRequestCode, "ssl_probe", true, 8}},
			noted{}, []diagnosticEnd{{"startup-length", "eof", 0}}},
		{"part of a length", writes([]byte{0, 0}), nil,
			noted{incomplete: true}, []diagnosticEnd{{"startup-length", "short_read", 2}}},
		{"a length under eight", writes([]byte{0, 0, 0, 7}), nil,
			noted{incomplete: true}, []diagnosticEnd{{"startup-length", "malformed", 0}}},
		{"a length past the limit", writes(binary.BigEndian.AppendUint32(nil, startupPacketLimit+1)), nil,
			noted{incomplete: true}, []diagnosticEnd{{"startup-length", "malformed", 0}}},
		{"a CancelRequest", writes(cancel), []startupDiagnostic{{cancelRequestCode, "cancel_request", true, 16}},
			noted{class: "cancel_request", complete: true, upstream: true},
			[]diagnosticEnd{{"startup-forward", "complete", 16}, {"frontend-header", "eof", 0}}},
		{"a CancelRequest with a 32-byte key", writes(longCancel), []startupDiagnostic{{cancelRequestCode, "cancel_request", true, 44}},
			noted{class: "cancel_request", complete: true, upstream: true},
			[]diagnosticEnd{{"startup-forward", "complete", 44}, {"frontend-header", "eof", 0}}},
		{"a CancelRequest with no key", writes(keyless), []startupDiagnostic{{cancelRequestCode, "cancel_request", true, 12}},
			noted{class: "cancel_request", complete: true, upstream: true, incomplete: true},
			[]diagnosticEnd{{"startup-shape", "malformed", 0}, {"startup-forward", "complete", 12}}},
		{"part of a CancelRequest", writes(cancel[:10]), []startupDiagnostic{{cancelRequestCode, "cancel_request", false, 10}},
			noted{class: "cancel_request", incomplete: true}, []diagnosticEnd{{"startup-body", "short_read", 6}}},
		{"an unknown code", writes(unknown), []startupDiagnostic{{12345, "unknown", true, 8}},
			noted{class: "unknown", complete: true, upstream: true}, []diagnosticEnd{{"startup-forward", "complete", 8}}},
		{"a startup and a Terminate", signIn(encoded(t, &pgproto3.Terminate{})), []startupDiagnostic{{protocolVersion30, "normal_startup", true, len(startup)}},
			noted{class: "normal_startup", complete: true, upstream: true, session: true, terminate: true},
			[]diagnosticEnd{{"startup-forward", "complete", len(startup)}, {"frontend-header", "eof", 0}}},
		{"a startup and part of a header", signIn([]byte{'Q', 0, 0}), []startupDiagnostic{{protocolVersion30, "normal_startup", true, len(startup)}},
			noted{class: "normal_startup", complete: true, upstream: true, session: true, incomplete: true},
			[]diagnosticEnd{{"startup-forward", "complete", len(startup)}, {"frontend-header", "short_read", 3}}},
	}
	// Each client stays open until every row has sent, so no two connections share a port; its
	// close then ends what it sent.
	byPort := map[int]int{}
	var conns []net.Conn
	for i, row := range rows {
		conn, err := net.Dial("tcp", p.addr())
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, conn)
		byPort[conn.LocalAddr().(*net.TCPAddr).Port] = i
		if err := row.send(conn); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
	}
	for _, conn := range conns {
		conn.Close()
	}

	recorded, err := p.close(connectionsBound)
	if err != nil {
		t.Fatal(err)
	}
	if len(recorded) != len(rows) || slices.ContainsFunc(recorded, func(records []string) bool { return len(records) != 0 }) {
		t.Fatalf("the proxy answered, by connection:\n%q\nwant %d connections with no record", recorded, len(rows))
	}
	for _, c := range p.connections {
		d := c.diagnostic
		i, ok := byPort[d.ClientPort]
		if !ok {
			t.Errorf("the proxy noted a connection from port %d, which no row dialed or another connection had", d.ClientPort)
			continue
		}
		delete(byPort, d.ClientPort)
		row := rows[i]
		got := noted{d.StartupClass, d.StartupComplete, d.UpstreamConnected && d.StartupForwarded, d.AuthenticationOK && d.ReadyForQuery, d.Terminate, d.Incomplete}
		if !slices.Equal(d.Startup, row.startup) || got != row.want {
			t.Errorf("%s: the proxy noted the startup packets %+v and %+v; want %+v and %+v", row.name, d.Startup, got, row.startup, row.want)
		}
		for _, end := range row.ends {
			if !slices.Contains(d.Ends, end) {
				t.Errorf("%s: the proxy noted the ends %+v, which lack %+v", row.name, d.Ends, end)
			}
		}
	}
	if len(byPort) != 0 {
		t.Errorf("the proxy noted no connection from the ports %v", slices.Sorted(maps.Keys(byPort)))
	}
}

// chunkWriter keeps each chunk written to it, as it was written.
type chunkWriter struct{ chunks [][]byte }

func (w *chunkWriter) Write(data []byte) (int, error) {
	w.chunks = append(w.chunks, bytes.Clone(data))
	return len(data), nil
}

// The observer of the server's bytes reads the same messages wherever the server's stream is cut:
// at each pair of cuts of AuthenticationSASL, an ErrorResponse, AuthenticationOk, BackendKeyData, a
// second ErrorResponse, ReadyForQuery, a third ErrorResponse and a message of an unknown type,
// inside a header and inside an authentication status among them, it counts each message once by
// its type, both authentication codes, AuthenticationOk and a ready server, keeps the SQLSTATE and
// message of the second ErrorResponse alone, the one between AuthenticationOk and ReadyForQuery,
// and ends at a message boundary with nothing incomplete. It writes each of the three chunks to the
// client in one Write, as it was given.
func TestTheServerObserverReadsTheSameMessagesWhereverTheStreamIsCut(t *testing.T) {
	t.Parallel()
	input := encoded(t,
		&pgproto3.AuthenticationSASL{AuthMechanisms: []string{"SCRAM-SHA-256"}},
		&pgproto3.ErrorResponse{Code: "28P01", Message: "before"},
		&pgproto3.AuthenticationOk{},
		&pgproto3.BackendKeyData{ProcessID: 7, SecretKey: []byte{1, 2, 3, 4}},
		&pgproto3.ErrorResponse{Severity: "FATAL", Code: "3D000", Message: "kept"},
		&pgproto3.ReadyForQuery{TxStatus: 'I'},
		&pgproto3.ErrorResponse{Code: "57P01", Message: "after"},
	)
	input = append(input, backendFrame('~', []byte{1, 2})...)
	wantTypes := map[string]uint64{"82": 2, "69": 3, "75": 1, "90": 1, "126": 1}
	wantStatus := map[uint32]uint64{10: 1, 0: 1}
	wantEnds := []diagnosticEnd{{"server-frame-boundary", "eof", 0}}
	wantErrors := []refusalError{{"3D000", "kept"}}
	for first := 1; first < len(input); first++ {
		for second := first + 1; second < len(input); second++ {
			chunks := [][]byte{input[:first], input[first:second], input[second:]}
			c, client := &connection{}, &chunkWriter{}
			w := &diagnosticServerWriter{Writer: client, c: c}
			for _, chunk := range chunks {
				if n, err := w.Write(chunk); n != len(chunk) || err != nil {
					t.Fatalf("cut at %d and %d: the observer wrote %d of %d bytes, %v", first, second, n, len(chunk), err)
				}
			}
			w.finish(nil)
			d := &c.diagnostic
			if !slices.EqualFunc(client.chunks, chunks, bytes.Equal) {
				t.Fatalf("cut at %d and %d: the observer wrote the chunks %v; want %v", first, second, client.chunks, chunks)
			}
			if types := diagnosticTypeCounts(&d.backend); !maps.Equal(types, wantTypes) || !maps.Equal(d.AuthenticationStatus, wantStatus) ||
				!d.AuthenticationOK || !d.ReadyForQuery || d.Incomplete || !slices.Equal(d.Ends, wantEnds) {
				t.Fatalf("cut at %d and %d: the observer counted %v, the authentication codes %v, AuthenticationOk %t, ready %t, incomplete %t and ends %+v; want %v, %v, true, true, false and %+v",
					first, second, types, d.AuthenticationStatus, d.AuthenticationOK, d.ReadyForQuery, d.Incomplete, d.Ends, wantTypes, wantStatus, wantEnds)
			}
			if !slices.Equal(c.refusal.errors, wantErrors) || c.refusal.unreadable {
				t.Fatalf("cut at %d and %d: the observer kept the errors %+v, unreadable %t; want %+v, false", first, second, c.refusal.errors, c.refusal.unreadable, wantErrors)
			}
		}
	}
}

// The observer of the server's bytes says the server signed the client in only at a whole
// AuthenticationOk, a status of 0 with no more body, and says it was ready only at a whole
// ReadyForQuery of one status byte I, T or E. It notes as malformed an authentication message
// shorter than its status, a ReadyForQuery of another status or of two bytes, and a length under
// four, after which it reads no more of the framing; and as incomplete a stream that ends inside a
// header or inside a body. Whether the stream comes in one write or a byte at a time, it writes
// every byte to the client as it came.
func TestTheServerObserverSaysSignedInAndReadyOnlyAtTheirWholeMessages(t *testing.T) {
	t.Parallel()
	authenticationOK := encoded(t, &pgproto3.AuthenticationOk{})
	for _, row := range []struct {
		name            string
		input           []byte
		status          map[uint32]uint64
		signedIn, ready bool
		incomplete      bool
		ends            []diagnosticEnd
	}{
		{"a status of 0 with more body", backendFrame('R', []byte{0, 0, 0, 0, 1, 2, 3, 4}), map[uint32]uint64{0: 1}, false, false, false, nil},
		{"an authentication message shorter than its status", backendFrame('R', []byte{0, 0}), nil, false, false, true,
			[]diagnosticEnd{{"server-auth-status", "malformed", 0}}},
		{"ReadyForQuery in a transaction and in a failed one", encoded(t, &pgproto3.ReadyForQuery{TxStatus: 'T'}, &pgproto3.ReadyForQuery{TxStatus: 'E'}), nil, false, true, false, nil},
		{"a ReadyForQuery of another status", backendFrame('Z', []byte{'X'}), nil, false, false, true,
			[]diagnosticEnd{{"server-ready-status", "malformed", 0}}},
		{"a ReadyForQuery of two bytes", backendFrame('Z', []byte{'I', 'I'}), nil, false, false, true,
			[]diagnosticEnd{{"server-ready-status", "malformed", 0}}},
		{"a stream that ends inside a header", authenticationOK[:3], nil, false, false, true,
			[]diagnosticEnd{{"server-frame-header", "eof", 3}}},
		{"a stream that ends inside a body", authenticationOK[:7], nil, false, false, true,
			[]diagnosticEnd{{"server-frame-body", "eof", 5}}},
		{"a length under four", append([]byte{'R', 0, 0, 0, 3}, authenticationOK...), nil, false, false, true,
			[]diagnosticEnd{{"server-frame-length", "malformed", 0}}},
	} {
		for _, size := range []int{len(row.input), 1} {
			var client bytes.Buffer
			c := &connection{}
			w := &diagnosticServerWriter{Writer: &client, c: c}
			for chunk := range slices.Chunk(row.input, size) {
				w.Write(chunk)
			}
			w.finish(nil)
			d := &c.diagnostic
			if !bytes.Equal(client.Bytes(), row.input) {
				t.Errorf("%s, in writes of %d bytes: the observer wrote %v; want %v", row.name, size, client.Bytes(), row.input)
			}
			if !maps.Equal(d.AuthenticationStatus, row.status) || d.AuthenticationOK != row.signedIn || d.ReadyForQuery != row.ready || d.Incomplete != row.incomplete {
				t.Errorf("%s, in writes of %d bytes: the observer noted the authentication codes %v, AuthenticationOk %t, ready %t and incomplete %t; want %v, %t, %t and %t",
					row.name, size, d.AuthenticationStatus, d.AuthenticationOK, d.ReadyForQuery, d.Incomplete, row.status, row.signedIn, row.ready, row.incomplete)
			}
			for _, end := range row.ends {
				if !slices.Contains(d.Ends, end) {
					t.Errorf("%s, in writes of %d bytes: the observer noted the ends %+v, which lack %+v", row.name, size, d.Ends, end)
				}
			}
		}
	}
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
