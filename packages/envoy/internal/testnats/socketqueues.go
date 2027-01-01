//go:build unix

package testnats

import (
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const noSocketQueues = "this kernel reports no socket queues in /proc/net/tcp, so a stalled write cannot be proven"

func RequireSocketQueues(t *testing.T) {
	t.Helper()
	socketQueues.once.Do(func() { socketQueues.reported, socketQueues.err = probeSocketQueues(t) })
	if socketQueues.err != nil {
		t.Fatalf("read whether this kernel reports socket queues in /proc/net/tcp: %v", socketQueues.err)
	}
	if socketQueues.reported {
		return
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(noSocketQueues)
	}
	t.Skip(noSocketQueues)
}

var socketQueues struct {
	once     sync.Once
	reported bool
	err      error
}

func probeSocketQueues(t *testing.T) (bool, error) {
	listener, err := testport.ListenLoopback()
	if err != nil {
		return false, fmt.Errorf("listen: %w", err)
	}
	defer func() { _ = listener.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			accepted <- conn
		}
		close(accepted)
	}()
	client, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		return false, fmt.Errorf("dial %s: %w", listener.Addr(), err)
	}
	defer func() { _ = client.Close() }()
	server, ok := <-accepted
	if !ok {
		return false, fmt.Errorf("accept on %s failed", listener.Addr())
	}
	defer func() { _ = server.Close() }()
	writer := make(chan uint64, 1)
	var returned atomic.Int64
	go func() {
		writer <- goroutineID()
		payload := make([]byte, 64<<10)
		for {
			if _, err := client.Write(payload); err != nil {
				return
			}
			returned.Add(1)
		}
	}()
	id := <-writer
	bound, err := testwait.Left(t, testwait.Margin())
	if err != nil {
		return false, err
	}
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return false, fmt.Errorf("the listener's address %s is not a TCP address", listener.Addr())
	}
	for deadline := time.Now().Add(bound); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		before := returned.Load()
		if !writeParked(id) {
			continue
		}
		reported, err := sendQueueReported(func() ([]clientSocket, error) { return clientSockets(addr) }, client.LocalAddr().String())
		if err != nil {
			return false, err
		}
		if !writeParked(id) || returned.Load() != before {
			continue
		}
		return reported, nil
	}
	return false, fmt.Errorf("the writer to a loopback connection nobody reads was not parked on its socket %s before the test binary's deadline", testwait.Margin())
}

const socketRowReads = 3

func sendQueueReported(read func() ([]clientSocket, error), local string) (bool, error) {
	for range socketRowReads {
		sockets, err := read()
		if err != nil {
			return false, err
		}
		for _, socket := range sockets {
			if socket.local == local {
				return socket.sendQueue > 0, nil
			}
		}
	}
	return false, fmt.Errorf("/proc/net/tcp listed no row for the probe's socket %s in %d reads", local, socketRowReads)
}
