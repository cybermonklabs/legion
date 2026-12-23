//go:build unix

package testnats

import (
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
)

type severableShape struct {
	net.Conn
	socket net.Conn
}

type embeddingShape struct {
	net.Conn
	writes int
}

type namedFieldShape struct {
	net.Conn
	inner net.Conn
}

type otherShape struct {
	inner net.Conn
}

func (otherShape) Read([]byte) (int, error)         { return 0, nil }
func (otherShape) Write([]byte) (int, error)        { return 0, nil }
func (otherShape) Close() error                     { return nil }
func (otherShape) LocalAddr() net.Addr              { return nil }
func (otherShape) RemoteAddr() net.Addr             { return nil }
func (otherShape) SetDeadline(time.Time) error      { return nil }
func (otherShape) SetReadDeadline(time.Time) error  { return nil }
func (otherShape) SetWriteDeadline(time.Time) error { return nil }

func tcpConn(t *testing.T) *net.TCPConn {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn.(*net.TCPConn)
}

// socketOf reads a wrapper's field socket before the connection it embeds, and the connection a
// wrapper embeds through more than one wrapper.
func TestSocketOfReadsTheSocketFieldFirstAndElseTheEmbeddedConn(t *testing.T) {
	t.Parallel()
	socket, embedded := tcpConn(t), tcpConn(t)
	for _, row := range []struct {
		name string
		conn net.Conn
		want *net.TCPConn
	}{
		{"the socket itself", socket, socket},
		{"a socket field beside an embedded socket", &severableShape{Conn: embedded, socket: socket}, socket},
		{"a socket field beside an embedded wrapper", &severableShape{Conn: &embeddingShape{Conn: embedded}, socket: socket}, socket},
		{"an embedded connection", &embeddingShape{Conn: socket}, socket},
		{"an embedded connection under an embedded wrapper", &embeddingShape{Conn: &embeddingShape{Conn: socket}}, socket},
		{"four wrappers", &embeddingShape{Conn: &embeddingShape{Conn: &embeddingShape{Conn: &embeddingShape{Conn: socket}}}}, socket},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := socketOf(row.conn)
			if err != nil {
				t.Fatal(err)
			}
			if got != syscall.Conn(row.want) {
				t.Errorf("socketOf(%T) = %v, want the socket %v", row.conn, got, row.want.LocalAddr())
			}
		})
	}
}

// A wrapper that holds its connection in neither a field socket nor an embedded net.Conn is
// refused, naming its type, rather than read for whatever net.Conn field it holds.
func TestSocketOfRefusesAWrapperOfAnotherShape(t *testing.T) {
	t.Parallel()
	socket := tcpConn(t)
	for _, row := range []struct {
		name string
		conn net.Conn
		want string
	}{
		{"a connection under a field of another name", &otherShape{inner: socket}, "*testnats.otherShape holds neither a socket net.Conn field nor an embedded net.Conn"},
		{"a value, not a pointer", otherShape{inner: socket}, "testnats.otherShape is neither a socket nor a pointer to a wrapper struct"},
		{"an embedded nil beside a named field", &namedFieldShape{inner: socket}, "*testnats.namedFieldShape's Conn field holds no connection"},
		{"a wrapper under a wrapper", &embeddingShape{Conn: &otherShape{inner: socket}}, "*testnats.otherShape holds neither"},
		{"no socket within four wrappers", &embeddingShape{Conn: &embeddingShape{Conn: &embeddingShape{Conn: &embeddingShape{Conn: &embeddingShape{Conn: socket}}}}}, "within four wrappers"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := socketOf(row.conn)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("socketOf(%T) = %v, %v; want an error holding %q", row.conn, got, err, row.want)
			}
		})
	}
}
