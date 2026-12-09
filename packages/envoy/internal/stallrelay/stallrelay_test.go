//go:build unix

package stallrelay

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/url"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// After a stall, what a client writes past the relay's small window reaches neither the relay's
// reader nor the server: it stays in the client's own kernel send queue, or in its process while
// its write waits. Once the relay moves, the client's write returns, and everything it wrote
// reaches the server whole, in order, before the connection ends at both ends. The server is a
// plain TCP listener that records each byte it reads, so nothing but the relay stands between the
// two.
//
// Each row connects a client through a relay to a server of its own, sends a first whole
// operation, which the server must read, then stalls the relay (Stall or Freeze) and has the
// client write a 64 KiB PUB, from a goroutine, since that write waits once the windows are full.
// Once the relay's reader has stopped at its stall (AwaitParked), what the relay read and holds
// unread (ReadByRelay) must be a start of the PUB shorter than it, and the server must have read
// nothing of the PUB: the relay forwards whole operations only, and its reader read at most one
// buffer of the PUB after the stall began. While stalled, the server writes a message to the
// client: a stalled link drops it (Stall), and a frozen one holds it until the relay moves
// (Freeze), so the client reads nothing of it, or all of it, before the end of the connection.
func TestTheStallRelayKeepsTheClientsBytesInItsOwnSendQueue(t *testing.T) {
	t.Parallel()
	for _, link := range []struct {
		name  string
		stall func(*Relay)
		// keeps says the link keeps what the server sends while it is stalled.
		keeps bool
	}{
		{"stalled", (*Relay).Stall, false},
		{"frozen", (*Relay).Freeze, true},
	} {
		t.Run(link.name, func(t *testing.T) {
			t.Parallel()
			server := startServer(t)
			relay, err := Start("nats://user:secret@" + server.addr)
			if err != nil {
				t.Fatalf("start the stall relay: %v", err)
			}
			t.Cleanup(func() { _ = relay.Close() })
			relayed, err := url.Parse(relay.URL())
			if err != nil || relayed.User.String() != "user:secret" || relayed.Host == server.addr {
				t.Fatalf("the relay's URL %q: want the target's credentials at the relay's own address (%v)", relay.URL(), err)
			}
			dialed, err := net.Dial("tcp", relayed.Host)
			if err != nil {
				t.Fatalf("connect the client to the relay: %v", err)
			}
			client := dialed.(*net.TCPConn)
			t.Cleanup(func() { _ = client.Close() })

			const first = "CONNECT {}\r\nPING\r\n"
			if _, err := client.Write([]byte(first)); err != nil {
				t.Fatalf("write the client's first operations: %v", err)
			}
			server.take(t)
			if got := server.await(t, len(first)); string(got) != first {
				t.Fatalf("the server read %q, want the client's first operations %q", got, first)
			}
			if accepted := relay.Accepted(); accepted != 1 {
				t.Fatalf("the relay accepted %d connections, want the client's one", accepted)
			}

			link.stall(relay)
			payload := bytes.Repeat([]byte("0123456789abcdef"), (64<<10)/16)
			pub := append(fmt.Appendf(nil, "PUB stallrelay.message %d\r\n", len(payload)), payload...)
			pub = append(pub, "\r\n"...)
			written := make(chan error, 1)
			go func() {
				_, err := client.Write(pub)
				written <- err
			}()
			if err := relay.AwaitParked(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			read, err := relay.ReadByRelay()
			if err != nil {
				t.Fatal(err)
			}
			if len(read) >= len(pub) || !bytes.Equal(read, pub[:len(read)]) {
				t.Fatalf("the relay read or holds %d bytes of the stalled client's %d-byte PUB (a start of it: %t), want only a start of it, the rest in the client's own send queue",
					len(read), len(pub), bytes.Equal(read, pub[:min(len(read), len(pub))]))
			}
			if got := server.bytes(); !bytes.Equal(got, []byte(first)) {
				t.Fatalf("the server read %d bytes past the client's first operations while the relay stalled, want none of the PUB", len(got)-len(first))
			}
			const message = "MSG stallrelay.reply 1 5\r\nhello\r\n"
			if _, err := server.conn.Write([]byte(message)); err != nil {
				t.Fatalf("write the server's message to the stalled client: %v", err)
			}

			relay.Move()
			if err := testwait.Receive(t, "the client's write of the PUB to return once the relay moved", written); err != nil {
				t.Fatalf("write the PUB: %v", err)
			}
			if err := client.CloseWrite(); err != nil {
				t.Fatalf("end the client's side: %v", err)
			}
			if err := relay.AwaitEnded(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the server to read the end of the client's stream", server.ended)
			if got, want := server.bytes(), append([]byte(first), pub...); !bytes.Equal(got, want) {
				t.Fatalf("the server read %d bytes once the relay moved, want the client's %d bytes whole and in order", len(got), len(want))
			}
			var fromServer []byte
			var readErr error
			testwait.Returns(t, "the client's read of what the server sent, to the end of the connection", func() { fromServer, readErr = io.ReadAll(client) })
			if readErr != nil {
				t.Fatalf("read what the server sent the client: %v", readErr)
			}
			want := ""
			if link.keeps {
				want = message
			}
			if string(fromServer) != want {
				t.Fatalf("the client read %q of what the server sent while the link was %s, want %q", fromServer, link.name, want)
			}
		})
	}
}

// server is the far end of the relay: a TCP listener that accepts one connection, the relay's, and
// records every byte it reads of it until the stream ends, then closes its side.
type server struct {
	addr     string
	accepted chan net.Conn
	// conn is the relay's connection, once take has it; only the test's goroutine reads it.
	conn net.Conn
	// ended is closed once the server has read the end of the stream and closed its side.
	ended chan struct{}

	mu   sync.Mutex
	read []byte
}

// startServer listens on a loopback port for the relay's connection, which take waits for.
func startServer(t *testing.T) *server {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the relay's connection: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	s := &server{addr: listener.Addr().String(), accepted: make(chan net.Conn, 1), ended: make(chan struct{})}
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			close(s.accepted)
			return
		}
		s.accepted <- conn
	}()
	return s
}

// take waits for the relay's connection, which the relay makes once it accepts its client's, and
// starts reading it.
func (s *server) take(t *testing.T) {
	t.Helper()
	conn := testwait.Receive(t, "the relay's connection to the server", s.accepted)
	if conn == nil {
		t.Fatal("the server's listener closed before the relay connected")
	}
	t.Cleanup(func() { _ = conn.Close() })
	s.conn = conn
	go s.readAll(conn)
}

// readAll records what conn carries until its stream ends, then closes conn, as a NATS server
// closes a connection whose client ended its side once it has handled what came before the end.
func (s *server) readAll(conn net.Conn) {
	defer close(s.ended)
	defer conn.Close()
	buffer := make([]byte, 32<<10)
	for {
		n, err := conn.Read(buffer)
		s.mu.Lock()
		s.read = append(s.read, buffer[:n]...)
		s.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// bytes is what the server has read so far.
func (s *server) bytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.read)
}

// await waits until the server has read at least n bytes, and returns what it has read.
func (s *server) await(t *testing.T, n int) []byte {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the server to read %d bytes", n), func() ([]byte, bool) {
		read := s.bytes()
		return read, len(read) >= n
	})
}
