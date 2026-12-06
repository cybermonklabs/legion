package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// recordedConn is a connection that keeps every byte read from it in read.
type recordedConn struct {
	net.Conn
	read *bytes.Buffer
}

func (c recordedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Write(p[:n])
	return n, err
}

// sampleMessages are messages of the sizes the live socket sends: an empty one, a short frame, one
// with letters of several UTF-8 bytes, and an evals snapshot of 40 items of 84 days each, some
// hundreds of kilobytes, which the socket writes in many frames and flate in several blocks.
func sampleMessages() []string {
	source := rand.New(rand.NewPCG(2918, 25))
	var snapshot strings.Builder
	snapshot.WriteString(`{"type":"snapshot","sub":"evals-1","body":{"items":[`)
	for item := range 40 {
		if item > 0 {
			snapshot.WriteByte(',')
		}
		fmt.Fprintf(&snapshot, `{"id":"ACME/eval-%d","series":[{"series":"lines","role":"headline","days":[`, item)
		for day := range 84 {
			if day > 0 {
				snapshot.WriteByte(',')
			}
			fmt.Fprintf(&snapshot, `{"day":"2026-%02d-%02d","statistics":{"median":%.2f,"n":%d}}`,
				9+day/28, 1+day%28, source.Float64()*40, source.IntN(30))
		}
		snapshot.WriteString(`]}]}`)
	}
	snapshot.WriteString(`],"total":40}}`)
	return []string{
		"",
		`{"type":"snapshot","sub":"legion-read-1","body":{"read_at":null}}`,
		`{"answer":"naïve – ✓ ` + strings.Repeat("ab", 12) + `"}`,
		snapshot.String(),
	}
}

// payloadsOf is, for each message of a server's frames after its handshake's answer (RFC 6455,
// 5.2: a server's frames are not masked), the bytes of its payload summed over its frames; each
// message must be a compressed text message (RSV1 set on its first frame, RFC 7692, 6).
func payloadsOf(t *testing.T, stream []byte) []int {
	t.Helper()
	end := bytes.Index(stream, []byte("\r\n\r\n"))
	if end < 0 {
		t.Fatalf("the connection read no end of the handshake's answer: %q", stream)
	}
	stream = stream[end+4:]
	var sizes []int
	size, first := 0, true
	for len(stream) > 0 {
		if len(stream) < 2 {
			t.Fatalf("a frame's header is cut after %d bytes", len(stream))
		}
		final, compressed, opcode := stream[0]&0x80 != 0, stream[0]&0x40 != 0, int(stream[0]&0x0f)
		if stream[1]&0x80 != 0 {
			t.Fatalf("message %d: the server masked a frame", len(sizes)+1)
		}
		length, at := int(stream[1]&0x7f), 2
		switch length {
		case 126:
			length, at = int(binary.BigEndian.Uint16(stream[2:4])), 4
		case 127:
			length, at = int(binary.BigEndian.Uint64(stream[2:10])), 10
		}
		switch {
		case first && (opcode != websocket.TextMessage || !compressed):
			t.Fatalf("message %d: its first frame is opcode %d with RSV1 %t; want a compressed text frame", len(sizes)+1, opcode, compressed)
		case !first && opcode != 0:
			t.Fatalf("message %d: a frame after its first is opcode %d; want a continuation", len(sizes)+1, opcode)
		case len(stream) < at+length:
			t.Fatalf("message %d: a frame of %d bytes is cut after %d", len(sizes)+1, length, len(stream)-at)
		}
		size += length
		stream = stream[at+length:]
		first = false
		if final {
			sizes = append(sizes, size)
			size, first = 0, true
		}
	}
	return sizes
}

// TestDeflateCountsAMessageAsGorillaSendsIt: measure deflate counts each message as the live socket
// sends it. Each sample message goes from a gorilla server connection with compression on, as
// api/live_socket.go's upgrader turns it on, at gorilla's default level, then at level 6, to a
// client whose connection keeps every byte the server sent; each message's frames' payloads add up
// to deflate's wire_l1_bytes at the default level and to its deflate_l6_bytes at level 6, and the
// client reads each message back as it was sent.
func TestDeflateCountsAMessageAsGorillaSendsIt(t *testing.T) {
	t.Parallel()
	messages := sampleMessages()
	upgrader := websocket.Upgrader{EnableCompression: true}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for round := range 2 {
			if round == 1 && conn.SetCompressionLevel(6) != nil {
				return
			}
			for _, message := range messages {
				if conn.WriteMessage(websocket.TextMessage, []byte(message)) != nil {
					return
				}
			}
		}
		// Until the client closes the connection.
		_, _, _ = conn.ReadMessage()
	}))
	t.Cleanup(server.Close)

	var received bytes.Buffer
	dialer := websocket.Dialer{EnableCompression: true, NetDialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return recordedConn{Conn: conn, read: &received}, nil
	}}
	client, answer, err := dialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial the server: %v", err)
	}
	defer client.Close()
	if extensions := answer.Header.Get("Sec-WebSocket-Extensions"); !strings.Contains(extensions, "permessage-deflate") {
		t.Fatalf("the server agreed to the extensions %q; want permessage-deflate", extensions)
	}
	for round := range 2 {
		for place, message := range messages {
			kind, got, err := client.ReadMessage()
			if err != nil {
				t.Fatalf("round %d: read message %d: %v", round+1, place+1, err)
			}
			if kind != websocket.TextMessage || string(got) != message {
				t.Fatalf("round %d: message %d read back as type %d, %d bytes; want the text message sent, %d bytes", round+1, place+1, kind, len(got), len(message))
			}
		}
	}
	sent := payloadsOf(t, received.Bytes())
	if len(sent) != 2*len(messages) {
		t.Fatalf("the server sent %d messages; want %d, each sample at two levels", len(sent), 2*len(messages))
	}

	var input, output bytes.Buffer
	for _, message := range messages {
		fmt.Fprintf(&input, "%d\n%s", len(message), message)
	}
	if err := deflate(&input, &output); err != nil {
		t.Fatalf("deflate: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n")
	if len(lines) != len(messages) {
		t.Fatalf("deflate printed %d lines for %d frames: %q", len(lines), len(messages), output.String())
	}
	for place, message := range messages {
		want := fmt.Sprintf("raw_bytes=%d wire_l1_bytes=%d deflate_l6_bytes=%d", len(message), sent[place], sent[len(messages)+place])
		if lines[place] != want {
			t.Errorf("message %d (%d bytes): deflate printed %q; gorilla sent %q", place+1, len(message), lines[place], want)
		}
	}
	if snapshot := len(messages) - 1; sent[snapshot] >= len(messages[snapshot])/2 || sent[len(messages)+snapshot] >= sent[snapshot] {
		t.Errorf("the snapshot of %d bytes was sent in %d bytes at the default level and %d at level 6; want it compressed, and further at level 6",
			len(messages[snapshot]), sent[snapshot], sent[len(messages)+snapshot])
	}
}

// TestDeflateRefusesAFrameItCannotRead: an input whose frame names no byte count, or ends before
// the bytes it names, fails deflate with the frame's place, so the tab's payload is never counted
// from part of a frame.
func TestDeflateRefusesAFrameItCannotRead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ input, want string }{
		{"2\nab5\nabc", "frame 2: 5 bytes named, and the input ends before them"},
		{"2\nabten\nabcdefghij", "frame 2: its byte count is a decimal number, not \"ten\""},
		{"2\nab12", "frame 2: the input ends in its byte count, before a newline"},
		{"-1\n", "frame 1: its byte count is a decimal number, not \"-1\""},
	} {
		var output bytes.Buffer
		err := deflate(strings.NewReader(test.input), &output)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("deflate of %q answered %v; want an error naming %q", test.input, err, test.want)
		}
	}
}
