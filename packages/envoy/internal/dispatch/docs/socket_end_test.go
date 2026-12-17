package docs

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// wireConn is a connection whose writes land on wire, in order.
type wireConn struct {
	net.Conn
	wire *bytes.Buffer
}

func (c wireConn) Write(p []byte) (int, error) { return c.wire.Write(p) }

// opaqueContext is a context the standard library cannot see into: it hides every value, so a
// child of it learns of its end only from a goroutine of its own (context.WithCancelCause), not in
// its cancel.
type opaqueContext struct{ context.Context }

func (opaqueContext) Value(any) any { return nil }

// An end finishes only the payload of a frame whose header was already admitted, then permits
// a close. A header still split at the end and any later continuation are undecided frames and
// are dropped whole. Every write is acknowledged in full. Own-context revocation and cancellation
// through an opaque request context obey the same rule; without an end every byte goes through.
func TestAnEndedSocketsConnectionLetsOutOnlyTheFrameGoingOutAndTheClose(t *testing.T) {
	t.Parallel()
	// The captured split of gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4's WriteMessage
	// (go.mod replace) for one room update to a revoked slow page: two connection Writes recorded by
	// the server socket's own recorder (first 4092 B SHA-256 89991d170590df9b31351f70a749092cb48af712732a306b5b3ef0b70027e4a6,
	// rest 101239 B SHA-256 a9a46411d3067db596d9b7c09ab5e09653ca0ad6fc80537595013a5d09926a17). The first
	// holds the whole ten-byte header and the start of the payload, the second the rest. The expected
	// bytes do not come from this package's own frame code.
	first, err := os.ReadFile("testdata/socket-end-gorilla-first.bin")
	if err != nil {
		t.Fatal(err)
	}
	rest, err := os.ReadFile("testdata/socket-end-gorilla-rest.bin")
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 4092 || len(rest) != 101239 || !bytes.Equal(first[:10], []byte{0x82, 0x7f, 0, 0, 0, 0, 0, 1, 0x9b, 0x69}) {
		t.Fatalf("the captured gorilla Writes have lengths %d/%d; want 4092/101239 and the recorded ten-byte header", len(first), len(rest))
	}
	captured := bytes.Join([][]byte{first, rest}, nil)
	upgrade := []byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n\r\n")
	before := serverFrame(gws.BinaryMessage, []byte("a frame before the end"))
	opening := serverFrame(gws.BinaryMessage, []byte("a non-final frame admitted before the end"))
	opening[0] &^= finalFrame
	continuation := serverFrame(continuationFrame, []byte("a continuation decided after the end"))
	update := serverFrame(gws.BinaryMessage, []byte("a room update after the end"))
	ping := serverFrame(gws.PingMessage, nil)
	closing := serverFrame(gws.CloseMessage, binary.BigEndian.AppendUint16(nil, uint16(contracts.DocumentAdmissionRevokedCloseCode)))
	for _, row := range []struct {
		name, assertion string
		before, after   [][]byte
		admitted        []byte
		framesBefore    int
	}{
		{"a complete header and initial payload before the end, the remaining payload after it",
			"a frame admitted before the end did not finish unchanged",
			[][]byte{first}, [][]byte{rest}, captured, 2},
		{"the end between two pieces of a header (a separate boundary, not gorilla's production split)",
			"a header undecided at the end reached the wire",
			[][]byte{captured[:5]}, [][]byte{captured[5:]}, nil, 1},
		{"a continuation after an admitted non-final frame",
			"a continuation decided after the end reached the wire",
			[][]byte{opening}, nil, opening, 2},
	} {
		for _, cause := range []struct {
			name string
			end  func(own, request context.CancelCauseFunc)
		}{
			{"own revoke", func(own, _ context.CancelCauseFunc) { own(errSchemaRevoked) }},
			{"opaque request cancellation", func(_, request context.CancelCauseFunc) { request(context.Canceled) }},
			{"no end (control)", nil},
		} {
			t.Run(row.name+"/"+cause.name, func(t *testing.T) {
				var wire bytes.Buffer
				base, endRequest := context.WithCancelCause(context.Background())
				testcleanup.Add(t, func() { endRequest(nil) })
				request := opaqueContext{base}
				own, endOwn := context.WithCancelCause(request)
				testcleanup.Add(t, func() { endOwn(nil) })
				end := newSocketEnd(own, request)
				conn := &socketEndConn{Conn: wireConn{wire: &wire}, end: end}
				write := func(p []byte) {
					t.Helper()
					if n, err := conn.Write(p); n != len(p) || err != nil {
						t.Fatalf("a write of %d bytes answered %d, %v; want every byte written", len(p), n, err)
					}
				}
				write(upgrade)
				write(before[:1])
				write(before[1:])
				for _, part := range row.before {
					write(part)
				}
				if end.refusesMessage() {
					t.Fatal("the connection refuses the page's messages before the end")
				}
				if cause.end != nil {
					cause.end(endOwn, endRequest)
				}
				for _, part := range row.after {
					write(part)
				}
				write(continuation)
				write(update[:3])
				write(update[3:])
				write(ping)
				write(closing)
				var want []byte
				if cause.end == nil {
					parts := append([][]byte{upgrade, before}, row.before...)
					parts = append(parts, row.after...)
					parts = append(parts, continuation, update, ping, closing)
					want = bytes.Join(parts, nil)
				} else {
					want = bytes.Join([][]byte{upgrade, before, row.admitted, closing}, nil)
				}
				if !bytes.Equal(wire.Bytes(), want) {
					t.Fatalf("%s: the connection let out %d bytes, want %d: %s", row.assertion, wire.Len(), len(want), describeWire(wire.Bytes(), want))
				}
				frames, ended := end.framesWrittenBeforeEnd()
				wantFrames, wantAdmitted := 0, 6
				if cause.end != nil {
					wantFrames, wantAdmitted = row.framesBefore, row.framesBefore+1
				}
				end.mu.Lock()
				admitted := end.frames
				end.mu.Unlock()
				if ended != (cause.end != nil) || frames != wantFrames || admitted != wantAdmitted {
					t.Fatalf("framesWrittenBeforeEnd = %d, %t and admitted frames = %d; want %d, %t and %d", frames, ended, admitted, wantFrames, cause.end != nil, wantAdmitted)
				}
				if refuses := end.refusesMessage(); refuses != ended {
					t.Fatalf("after the writes the connection refuses the page's messages = %t, want %t", refuses, ended)
				}
			})
		}
	}
}

// describeWire says where got first differs from want.
func describeWire(got, want []byte) string {
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	return fmt.Sprintf("they differ from byte %d", at)
}

// endBetween reads before's bytes and then after's, and calls end once, the first time it is read
// past before. The filter reads a frame's bytes only as it reaches that frame, so every frame of
// before is decided before the end, and every frame of after once it has come.
type endBetween struct {
	before, after *bytes.Reader
	end           func()
	ended         bool
}

func (r *endBetween) Read(p []byte) (int, error) {
	if r.before.Len() > 0 {
		return r.before.Read(p)
	}
	if !r.ended {
		r.ended = true
		r.end()
	}
	return r.after.Read(p)
}

// endedSocket filters before's frames while live and after's frames after the requested end.
func endedSocket(t *testing.T, before, after [][]byte, ends bool) *awarenessLimitConn {
	t.Helper()
	own, endOwn := context.WithCancelCause(context.Background())
	testcleanup.Add(t, func() { endOwn(nil) })
	source := &endBetween{
		before: bytes.NewReader(bytes.Join(before, nil)),
		after:  bytes.NewReader(bytes.Join(after, nil)),
		end:    func() {},
	}
	if ends {
		source.end = func() { endOwn(errSchemaRevoked) }
	}
	return newAwarenessLimitConn(&scriptedSocket{frames: source}, limitRoom, nil, nil, newSocketEnd(own, context.Background()))
}

// A whole message first read after the end is refused without hiding the page's close reply.
// The rows include each filter mode that has not passed a first frame to gorilla. Once a
// non-final frame has passed through, a new data frame instead ends gorilla's read with a
// protocol error. Valid complete messages still reach the reader unchanged with no end.
func TestAnEndedSocketsFilterRefusesEveryMessageThePageBeginsAfterTheEnd(t *testing.T) {
	t.Parallel()
	edit := documentMessage(limitRoom, 0, []byte("EDIT-AFTER-END"))
	editFrame := clientFrame(gws.BinaryMessage, true, edit)
	textFrame := clientFrame(gws.TextMessage, true, edit)
	opening := clientFrame(gws.BinaryMessage, false, documentMessage(limitRoom, 0, []byte("an opening")))
	deciding := clientFrame(gws.BinaryMessage, false, edit[:1])
	awarenessOpen := clientFrame(gws.BinaryMessage, false, awarenessMessageOf(limitRoom, noAwarenessChange))
	closing := clientFrame(gws.CloseMessage, true, binary.BigEndian.AppendUint16(nil, 1000))
	for _, c := range []struct {
		name          string
		before, after [][]byte
		ends          bool
		wantClose     bool
	}{
		{"a FIN binary edit after the end", nil, [][]byte{editFrame}, true, true},
		{"a FIN text edit after the end", nil, [][]byte{textFrame}, true, true},
		{"a refused non-final frame, then a FIN binary edit", nil, [][]byte{opening, editFrame}, true, true},
		{"a refused non-final frame, then a FIN text edit", nil, [][]byte{opening, textFrame}, true, true},
		{"a non-final awareness frame before the end, then a FIN binary edit after it", [][]byte{awarenessOpen}, [][]byte{editFrame}, true, true},
		{"a held undecided header before the end, then a FIN binary edit after it", [][]byte{deciding}, [][]byte{editFrame}, true, true},
		{"a passed non-final frame, then an invalid new FIN data frame after the end", [][]byte{opening}, [][]byte{editFrame}, true, false},
		{"collected awareness with no end (control)", [][]byte{awarenessOpen}, [][]byte{editFrame}, false, true},
		{"a FIN binary edit with no end (control)", nil, [][]byte{editFrame}, false, true},
		{"a FIN text edit with no end (control)", nil, [][]byte{textFrame}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			after := append(append([][]byte(nil), c.after...), closing)
			stream, err := io.ReadAll(endedSocket(t, c.before, after, c.ends))
			if err != nil {
				t.Fatalf("read the filtered stream: %v", err)
			}
			messages, closeRead := gorillaMessages(t, stream)
			if c.ends && len(messages) != 0 {
				t.Fatalf("a message begun after the end reached gorilla: %q", messages)
			}
			if !c.ends && (len(messages) != 1 || !bytes.Equal(messages[0], edit)) {
				t.Fatalf("with no end gorilla read %q; want the complete unchanged edit %q", messages, edit)
			}
			if closeRead != c.wantClose {
				t.Fatalf("the close reply remained readable after refusing a whole message = %t; want %t", closeRead, c.wantClose)
			}
		})
	}
}

// gorillaMessages decodes the complete data messages and whether gorilla can read a close frame.
// Like gorilla, it stops at an incomplete frame, data before FIN, or continuation after FIN;
// it never restarts a message after a protocol error.
func gorillaMessages(t *testing.T, stream []byte) (messages [][]byte, closeRead bool) {
	t.Helper()
	var open []byte
	inMessage := false
	for rest := stream; ; {
		frame, after, cut := nextClientFrame(t, rest)
		if cut != "" {
			return messages, false
		}
		opcode, final := frame.opcode, frame.final
		rest = after
		switch {
		case opcode == gws.CloseMessage:
			return messages, true
		case opcode == gws.BinaryMessage || opcode == gws.TextMessage:
			if inMessage {
				return messages, false
			}
			open, inMessage = open[:0], true
		case opcode == continuationFrame:
			if !inMessage {
				return messages, false
			}
		default:
			continue
		}
		for i, b := range frame.payload {
			open = append(open, b^frame.key[i%4])
		}
		if final {
			messages = append(messages, bytes.Clone(open))
			inMessage = false
		}
	}
}

// A message whose first frame was read before the end but whose final byte is requested after
// it never completes. The filter also withholds the close reply that follows that abandoned
// message. Rows hold open one byte, the decoder's document header, or the whole 164-byte fixture
// followed by an empty final frame, and cover passed-through text and collected awareness too.
// With no end each valid complete message and its close frame remain readable.
func TestAnEndedSocketsFilterCompletesNoMessageAfterTheEnd(t *testing.T) {
	t.Parallel()
	edit := documentMessage(limitRoom, 0, []byte(strings.Repeat("EDIT-TYPED-AFTER-THE-END ", 5)+"!"))
	if len(edit) != 164 {
		t.Fatalf("the edit is %d bytes; the row holds open parts of a 164-byte message", len(edit))
	}
	_, _, read, named := documentMessageKind(edit)
	if !named || read <= 1 || read >= len(edit) {
		t.Fatalf("the edit's decoded document header has named=%t read=%d length=%d; want named && 1 < read && read < len(edit)", named, read, len(edit))
	}
	awareness := awarenessMessageOf(limitRoom, noAwarenessChange)
	ping := clientFrame(gws.PingMessage, true, nil)
	closing := clientFrame(gws.CloseMessage, true, binary.BigEndian.AppendUint16(nil, 1000))
	held := func(opcode byte, message []byte, at int) (before, after [][]byte) {
		return [][]byte{clientFrame(opcode, false, message[:at])},
			[][]byte{ping, clientFrame(continuationFrame, true, message[at:]), closing}
	}
	for _, c := range []struct {
		name    string
		opcode  byte
		message []byte
		at      int
	}{
		{"one byte held open (the filter deciding)", gws.BinaryMessage, edit, 1},
		{fmt.Sprintf("the %d-byte decoded header held open (already passed to gorilla)", read), gws.BinaryMessage, edit, read},
		{"the whole message held open, its final frame empty", gws.BinaryMessage, edit, len(edit)},
		{"one byte of a text message held open (passed to gorilla unread)", gws.TextMessage, edit, 1},
		{"an awareness message held open", gws.BinaryMessage, awareness, len(awareness) - 1},
	} {
		for _, ends := range []bool{true, false} {
			name := c.name + ", no end (control)"
			if ends {
				name = c.name + ", completed after the end"
			}
			t.Run(name, func(t *testing.T) {
				before, after := held(c.opcode, c.message, c.at)
				conn := endedSocket(t, before, after, ends)
				stream, err := io.ReadAll(conn)
				if err != nil {
					t.Fatalf("read the filtered stream: %v", err)
				}
				messages, closeRead := gorillaMessages(t, stream)
				switch {
				case ends && len(messages) > 0:
					t.Fatalf("gorilla completed %d message(s) from what the filter handed it after the end, the first of %d bytes: the room took a message the page completed after the end", len(messages), len(messages[0]))
				case !ends && len(messages) != 1:
					t.Fatalf("with no end gorilla completed %d message(s); want the one message the page sent", len(messages))
				case !ends && !bytes.Equal(messages[0], c.message):
					t.Fatalf("with no end gorilla completed %q; want the unchanged %d-byte message %q", messages[0], len(c.message), c.message)
				}
				if closeRead == ends {
					t.Fatalf("the close reply after an abandoned message remained readable = %t; want %t", closeRead, !ends)
				}
			})
		}
	}
}

// ygo ends a socket it sent a close frame by shutting its write side and reading on until the page
// closes, so a reset does not lose the frame, and closes at once where the connection cannot shut
// its write side alone (the pinned fork's peer.go, lingerClose). Each connection Dispatch puts
// under a document socket shuts the write side of the TCP connection beneath it: the page reads
// the end of the stream and can still send, and the server still reads what it sends.
func TestADocumentSocketsConnectionsShutTheirWriteSideAlone(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	testcleanup.Add(t, func() { _ = listener.Close() })
	for _, c := range []struct {
		name string
		wrap func(net.Conn) net.Conn
	}{
		{"the upgrade's process header", func(conn net.Conn) net.Conn { return &processHeaderConn{Conn: conn} }},
		{"the awareness filter", func(conn net.Conn) net.Conn { return &awarenessLimitConn{Conn: conn} }},
		{"the socket's end", func(conn net.Conn) net.Conn {
			return &socketEndConn{Conn: conn, end: newSocketEnd(context.Background(), context.Background())}
		}},
		{"all three, as ServeHTTP stacks them", func(conn net.Conn) net.Conn {
			return &socketEndConn{
				Conn: &awarenessLimitConn{Conn: &processHeaderConn{Conn: conn}},
				end:  newSocketEnd(context.Background(), context.Background()),
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			page, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			testcleanup.Add(t, func() { _ = page.Close() })
			server, err := listener.Accept()
			if err != nil {
				t.Fatalf("accept: %v", err)
			}
			testcleanup.Add(t, func() { _ = server.Close() })
			half, ok := c.wrap(server).(interface{ CloseWrite() error })
			if !ok {
				t.Fatalf("%s hides CloseWrite: ygo closes the connection at once after its close frame", c.name)
			}
			if err := half.CloseWrite(); err != nil {
				t.Fatalf("CloseWrite through %s: %v", c.name, err)
			}
			if n, err := page.Read(make([]byte, 1)); n != 0 || err != io.EOF {
				t.Fatalf("the page read %d bytes, %v after the shut; want the end of the stream", n, err)
			}
			if _, err := page.Write([]byte("x")); err != nil {
				t.Fatalf("the page could not send after the server shut its write side: %v", err)
			}
			got := make([]byte, 1)
			if _, err := io.ReadFull(server, got); err != nil || got[0] != 'x' {
				t.Fatalf("the server read %q, %v after its shut; want the page's byte", got, err)
			}
		})
	}
}
