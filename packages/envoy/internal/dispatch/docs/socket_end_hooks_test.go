//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// If this test fails because it is brittle, delete it.
func TestAnEndedSocketsConnectionLetsOutOnlyTheFrameGoingOutAndTheClose(t *testing.T) {
	t.Parallel()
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
