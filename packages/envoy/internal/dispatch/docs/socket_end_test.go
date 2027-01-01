package docs

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type wireConn struct {
	net.Conn
	wire *bytes.Buffer
}

func (c wireConn) Write(p []byte) (int, error) { return c.wire.Write(p) }

type opaqueContext struct{ context.Context }

func (opaqueContext) Value(any) any { return nil }

func describeWire(got, want []byte) string {
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	return fmt.Sprintf("they differ from byte %d", at)
}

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
		{"the upgrade's process header", func(conn net.Conn) net.Conn { return &upgradeHeaderConn{Conn: conn} }},
		{"the awareness filter", func(conn net.Conn) net.Conn { return &awarenessLimitConn{Conn: conn} }},
		{"the socket's end", func(conn net.Conn) net.Conn {
			return &socketEndConn{Conn: conn, end: newSocketEnd(context.Background(), context.Background())}
		}},
		{"all three, as ServeHTTP stacks them", func(conn net.Conn) net.Conn {
			return &socketEndConn{
				Conn: &awarenessLimitConn{Conn: &upgradeHeaderConn{Conn: conn}},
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
