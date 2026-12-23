package txsample

import (
	"errors"
	"io"
	"net"
	"syscall"
	"testing"
	"time"
)

// terminate reads the end of the census's own connection from the server: the end of the stream
// after Terminate, or a reset on the write or on the read after it, which the server's kernel
// sends once the backend has closed its socket, as a drop of the database with force or a
// terminated backend leaves it. A connection the server never ends, and one this process closed
// itself, are not ended by the server, and terminate reports them.
func TestTerminateReadsTheServersEndAndOnlyThat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// peer is the server's side of the connection; client runs on the census's side before
		// terminate.
		peer    func(t *testing.T, conn *net.TCPConn)
		client  func(t *testing.T, conn net.Conn)
		wantErr bool
	}{
		{
			name: "the server ends the stream after Terminate",
			peer: func(t *testing.T, conn *net.TCPConn) {
				readTerminate(t, conn)
				_ = conn.Close()
			},
		},
		{
			name: "the server resets before Terminate",
			peer: func(t *testing.T, conn *net.TCPConn) { reset(t, conn) },
			// The census's side reads the reset before it sends Terminate, so the write answers it.
			client: func(t *testing.T, conn net.Conn) {
				if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, syscall.ECONNRESET) {
					t.Fatalf("read before Terminate: %v, want the peer's reset", err)
				}
			},
		},
		{
			name: "the server resets after Terminate",
			peer: func(t *testing.T, conn *net.TCPConn) {
				readTerminate(t, conn)
				reset(t, conn)
			},
		},
		{
			name:    "the server never ends the connection",
			peer:    func(t *testing.T, conn *net.TCPConn) { readTerminate(t, conn) },
			wantErr: true,
		},
		{
			name: "this process closed the connection",
			peer: func(t *testing.T, conn *net.TCPConn) {},
			client: func(t *testing.T, conn net.Conn) {
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			served := make(chan *net.TCPConn, 1)
			go func() {
				conn, err := listener.AcceptTCP()
				if err != nil {
					served <- nil
					return
				}
				served <- conn
			}()
			conn, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			server := <-served
			if server == nil {
				t.Fatal("accept the census's connection")
			}
			defer server.Close()
			peerDone := make(chan struct{})
			go func() {
				defer close(peerDone)
				tc.peer(t, server)
			}()
			if tc.client != nil {
				tc.client(t, conn)
			}
			err = terminate(conn, 500*time.Millisecond)
			if gotErr := err != nil; gotErr != tc.wantErr {
				t.Errorf("terminate: %v, want an error: %t", err, tc.wantErr)
			}
			<-peerDone
		})
	}
}

// readTerminate reads the Terminate message the census sends.
func readTerminate(t *testing.T, conn *net.TCPConn) {
	t.Helper()
	message := make([]byte, 5)
	if _, err := io.ReadFull(conn, message); err != nil {
		t.Errorf("read Terminate: %v", err)
		return
	}
	if string(message) != "X\x00\x00\x00\x04" {
		t.Errorf("read %q, want Terminate", message)
	}
}

// reset closes conn so that its kernel sends a reset in place of the end of the stream.
func reset(t *testing.T, conn *net.TCPConn) {
	t.Helper()
	if err := conn.SetLinger(0); err != nil {
		t.Errorf("set no linger: %v", err)
	}
	_ = conn.Close()
}
