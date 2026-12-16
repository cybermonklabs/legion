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
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// wireConn is a connection whose writes land on wire, in order. The socket's writer writes it
// from a goroutine of its own, so every read of the wire takes the lock.
type wireConn struct {
	net.Conn
	mu   *sync.Mutex
	wire *bytes.Buffer
}

func (c wireConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wire.Write(p)
}

func (c wireConn) SetWriteDeadline(time.Time) error { return nil }

func (c wireConn) Close() error { return nil }

func (c wireConn) read() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.wire.Bytes())
}

// opaqueContext is a context the standard library cannot see into: it hides every value, so a
// child of it learns of its end only from a goroutine of its own (context.WithCancelCause), not in
// its cancel.
type opaqueContext struct{ context.Context }

func (opaqueContext) Value(any) any { return nil }

// After the end the connection lets out a close frame and nothing else: the socket's writer
// decides each whole frame as it writes it (storeHold.send), so a frame whose bytes began before
// the end but which completes after it is dropped whole rather than finished. Own-context
// revocation and cancellation through an opaque request context obey the same rule; without an
// end every frame goes out, in the order ygo wrote it.
func TestAnEndedSocketsConnectionLetsOutOnlyTheCloseFrame(t *testing.T) {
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
	continuation := serverFrame(continuationFrame, []byte("a continuation written after the end"))
	update := serverFrame(gws.BinaryMessage, []byte("a room update after the end"))
	ping := serverFrame(gws.PingMessage, nil)
	closing := serverFrame(gws.CloseMessage, binary.BigEndian.AppendUint16(nil, uint16(contracts.DocumentAdmissionRevokedCloseCode)))
	for _, row := range []struct {
		name, assertion string
		// written are the writes made while the socket is live, each one waited for on the wire,
		// and after them the writes made once it has ended.
		written, after [][]byte
		// admitted is what the frames of written put on the wire.
		admitted []byte
		// framesBefore is how many frames went out before the end.
		framesBefore int
	}{
		{"a frame gorilla split across two writes, the end between them",
			"a frame whose last byte came after the end reached the wire",
			nil, [][]byte{first, rest}, nil, 1},
		{"the end between two pieces of a header",
			"a header undecided at the end reached the wire",
			nil, [][]byte{captured[:5], captured[5:]}, nil, 1},
		{"a continuation after a non-final frame written before the end",
			"a continuation written after the end reached the wire",
			[][]byte{opening}, [][]byte{continuation}, opening, 2},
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
				t.Parallel()
				var wire bytes.Buffer
				var mu sync.Mutex
				base, endRequest := context.WithCancelCause(context.Background())
				testcleanup.Add(t, func() { endRequest(nil) })
				request := opaqueContext{base}
				own, endOwn := context.WithCancelCause(request)
				testcleanup.Add(t, func() { endOwn(nil) })
				end := newSocketEnd(own, request)
				connection := wireConn{mu: &mu, wire: &wire}
				hold := newStoreHold(nil, limitRoom, nil, end, connection)
				conn := &socketEndConn{Conn: connection, end: end, hold: hold}
				testcleanup.Add(t, hold.stopWriting)
				write := func(p []byte) {
					t.Helper()
					if n, err := conn.Write(p); n != len(p) || err != nil {
						t.Fatalf("a write of %d bytes answered %d, %v; want every byte written", len(p), n, err)
					}
				}
				// Each write before the end is waited for on the wire, so what the end decides is
				// decided by the order of the two and not by how fast the writer ran.
				awaitWire := func(want []byte) {
					t.Helper()
					testwait.Until(t, fmt.Sprintf("the socket's writer to put %d bytes on the wire", len(want)), func() (string, bool) {
						got := connection.read()
						return fmt.Sprintf("%d bytes", len(got)), bytes.Equal(got, want)
					})
				}
				live := bytes.Clone(upgrade)
				write(upgrade)
				awaitWire(live)
				write(before[:1])
				write(before[1:])
				live = append(live, before...)
				awaitWire(live)
				for _, part := range row.written {
					write(part)
				}
				if len(row.written) > 0 {
					live = append(live, row.admitted...)
					awaitWire(live)
				}
				if end.refusesMessage() {
					t.Fatal("the connection refuses the page's messages before the end")
				}
				if cause.end != nil {
					cause.end(endOwn, endRequest)
				}
				// With no end every frame goes out, and each is waited for before the next is
				// written: a close frame goes out ahead of whatever is still queued, so a close
				// written behind frames the writer has not reached yet would drop them.
				for _, part := range row.after {
					write(part)
				}
				if cause.end == nil && len(row.after) > 0 {
					live = append(live, bytes.Join(row.after, nil)...)
					awaitWire(live)
				}
				write(update[:3])
				write(update[3:])
				if cause.end == nil {
					live = append(live, update...)
					awaitWire(live)
				}
				write(ping)
				if cause.end == nil {
					live = append(live, ping...)
					awaitWire(live)
				}
				write(closing)
				// The close frame is the last thing ygo writes and goes out ahead of whatever is
				// still queued, so a wire holding it holds everything that was ever going out.
				want := bytes.Join([][]byte{live, closing}, nil)
				awaitWire(want)
				if got := connection.read(); !bytes.Equal(got, want) {
					t.Fatalf("%s: the connection let out %d bytes, want %d: %s", row.assertion, len(got), len(want), describeWire(got, want))
				}
				frames, ended := end.framesWrittenBeforeEnd()
				wantFrames := 0
				if cause.end != nil {
					wantFrames = row.framesBefore
				}
				if ended != (cause.end != nil) || frames != wantFrames {
					t.Fatalf("framesWrittenBeforeEnd = %d, %t; want %d, %t", frames, ended, wantFrames, cause.end != nil)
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
