package aborttest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCancelProxyRelaysBackendKeyAndGrantedLockResult(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		body        []byte
		secretBytes int
	}{
		{"void with protocol 3.0 key", []byte{0, 1, 0, 0, 0, 0}, 4},
		{"binary true with protocol 3.2 key", []byte{0, 1, 0, 0, 0, 1, 1}, 32},
		{"text true with maximum key", []byte{0, 1, 0, 0, 0, 1, 't'}, 256},
	} {
		t.Run(row.name, func(t *testing.T) {
			proxy := &CancelProxy{stopped: make(chan struct{}), cleanup: t.Cleanup}
			server, upstream := net.Pipe()
			client, downstream := net.Pipe()
			for _, conn := range []net.Conn{server, upstream, client, downstream} {
				t.Cleanup(func() { _ = conn.Close() })
				if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			gate := proxy.HoldLockResult()
			relayed := make(chan struct{})
			go func() {
				defer close(relayed)
				proxy.relayResults(client, server)
			}()
			defer func() {
				gate.Release()
				_ = upstream.Close()
				_ = downstream.Close()
				testwait.ReceiveInCleanup(t, "the result relay to return", relayed)
			}()

			key := make([]byte, 9+row.secretBytes)
			key[0] = 'K'
			binary.BigEndian.PutUint32(key[1:5], uint32(len(key)-1))
			binary.BigEndian.PutUint32(key[5:9], 12345)
			for i := range row.secretBytes {
				key[9+i] = byte(i)
			}
			grant := make([]byte, 5+len(row.body))
			grant[0] = 'D'
			binary.BigEndian.PutUint32(grant[1:5], uint32(4+len(row.body)))
			copy(grant[5:], row.body)
			ready := []byte{'Z', 0, 0, 0, 5, 'I'}
			written := make(chan error, 1)
			go func() {
				for _, packet := range [][]byte{key, grant, ready} {
					if _, err := upstream.Write(packet); err != nil {
						written <- err
						return
					}
				}
				written <- nil
			}()
			got := make([]byte, len(key))
			if _, err := io.ReadFull(downstream, got); err != nil {
				t.Fatalf("read the relayed backend key: %v", err)
			}
			if !bytes.Equal(got, key) {
				t.Fatalf("backend key = %v, want %v", got, key)
			}
			if backend := testwait.Receive(t, "the granted lock's backend", gate.Granted); backend != 12345 {
				t.Fatalf("the lock grant names backend %d, want 12345", backend)
			}
			gate.Release()
			want := append(bytes.Clone(grant), ready...)
			got = make([]byte, len(want))
			if _, err := io.ReadFull(downstream, got); err != nil {
				t.Fatalf("read the released lock result: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("released result = %v, want %v", got, want)
			}
			if err := testwait.Receive(t, "the upstream messages to be written", written); err != nil {
				t.Fatal(err)
			}
		})
	}
}

//nolint:paralleltest // TotalAlloc measures this process; concurrent tests would move the allocation bound.
func TestCancelProxyBoundsBackendKeyBeforeReadingItsBody(t *testing.T) {
	for _, length := range []uint32{0, 7, 261, 16 << 20} {
		t.Run(fmt.Sprintf("%d body bytes", length), func(t *testing.T) {
			server, upstream := net.Pipe()
			client, downstream := net.Pipe()
			for _, conn := range []net.Conn{server, upstream, client, downstream} {
				defer conn.Close()
				if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			headerOnly := &backendKeyHeaderOnly{Conn: server}
			proxy := &CancelProxy{}
			var before runtime.MemStats
			runtime.ReadMemStats(&before)
			relayed := make(chan struct{})
			go func() {
				defer close(relayed)
				defer client.Close()
				proxy.relayResults(client, headerOnly)
			}()
			header := []byte{'K', 0, 0, 0, 0}
			binary.BigEndian.PutUint32(header[1:], length+4)
			if _, err := upstream.Write(header); err != nil {
				t.Fatalf("write the backend key header without a body: %v", err)
			}
			forwarded, err := io.ReadAll(downstream)
			if err != nil {
				t.Fatalf("read the relay's answer to the header without a body: %v", err)
			}
			if len(forwarded) != 0 {
				t.Errorf("the out-of-range backend key header forwarded %v, want the connection refused", forwarded)
			}
			testwait.Receive(t, "the out-of-range backend key header to end the relay", relayed)
			var after runtime.MemStats
			runtime.ReadMemStats(&after)
			if headerOnly.bodyRead != 0 {
				t.Errorf("the relay requested %d body bytes after an out-of-range backend key header with no body", headerOnly.bodyRead)
			}
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated >= 1<<20 {
				t.Errorf("the out-of-range backend key header allocated %d bytes without a body, want less than 1 MiB", allocated)
			}
		})
	}
}

type backendKeyHeaderOnly struct {
	net.Conn
	read     int
	bodyRead int
}

func (c *backendKeyHeaderOnly) Read(dst []byte) (int, error) {
	if c.read == 5 {
		c.bodyRead = len(dst)
		return 0, io.ErrUnexpectedEOF
	}
	n, err := c.Conn.Read(dst)
	c.read += n
	return n, err
}
