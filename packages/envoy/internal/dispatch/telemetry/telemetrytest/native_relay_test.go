package telemetrytest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNativeRelayUsesTheCurrentReplicaShutdown(t *testing.T) {
	const closed = "2027.01.02 01:02:03.123456 [ 7 ] {} <Warning> Application: Closed all listening sockets. Waiting for 1 outstanding connections.\n"
	dir := t.TempDir()
	logPath := filepath.Join(dir, "replica-1.log")
	if err := os.WriteFile(logPath, []byte(closed), 0600); err != nil {
		t.Fatal(err)
	}
	otherLogPath := filepath.Join(dir, "replica-2.log")
	if err := os.WriteFile(otherLogPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	relay := startNativeRelay(t, listener.Addr().String())
	connect := func() (*net.TCPConn, *net.TCPConn) {
		t.Helper()
		client, err := net.DialTimeout("tcp4", relay.address(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		deadline := time.Now().Add(5 * time.Second)
		if err := listener.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		server, err := listener.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = server.Close() })
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if err := server.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		return client.(*net.TCPConn), server
	}
	transfer := func(from, to *net.TCPConn, want []byte) {
		t.Helper()
		if n, err := from.Write(want); err != nil || n != len(want) {
			t.Fatalf("write %x: %d, %v", want, n, err)
		}
		got := make([]byte, len(want))
		if _, err := io.ReadFull(to, got); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("read %x, want %x: %v", got, want, err)
		}
	}
	readEOF := func(conn *net.TCPConn) {
		t.Helper()
		var b [1]byte
		if n, err := conn.Read(b[:]); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("read at close: %d, %v", n, err)
		}
	}
	client, server := connect()
	transfer(client, server, []byte{0, 2, 3, 0xff, 0, '\n'})
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	readEOF(server)
	transfer(server, client, []byte{0xff, '\n', 0, 4, 1})
	if err := server.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	readEOF(client)

	client, server = connect()
	transfer(client, server, []byte{1})
	shutdown, err := watchNativeShutdown(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(shutdown.close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		err := shutdown.wait(ctx)
		if err == nil {
			relay.closeConnections()
		}
		finished <- err
	}()
	appendLog := func(path, text string) {
		t.Helper()
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.WriteString(file, text)
		if err = errors.Join(err, file.Close()); err != nil {
			t.Fatal(err)
		}
	}
	appendLog(logPath, "2027.01.02 01:02:03.123455 [ 7 ] {} <Debug> Application: Received termination signal.\n")
	appendLog(otherLogPath, closed)
	if err := server.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if n, err := server.Read(b[:]); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("relay closed before this replica reported listener closure: %d, %v", n, err)
	}
	if err := server.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	transfer(server, client, []byte{2, 3})
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	appendLog(logPath, closed[:len(closed)-2])
	appendLog(logPath, closed[len(closed)-2:])
	readEOF(server)
	readEOF(client)
	if err := <-finished; err != nil {
		t.Fatalf("replica listener closure: %v", err)
	}
}
