package aborttest

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCancelProxyRelaysBackendKeyAndGrantedLockResult(t *testing.T) {
	t.Parallel()
	clock := make([]byte, 8)
	binary.BigEndian.PutUint64(clock, 852_076_800_000_000)
	for _, row := range []struct {
		name        string
		secretBytes int
		grant       []byte
	}{
		{"protocol 3.0 key", 4, dataRow(t, []byte{})},
		{"protocol 3.2 key", 32, dataRow(t, []byte{})},
		{"maximum key", 256, dataRow(t, []byte{})},
		{"the registry's timed grant with a binary clock", 4, dataRow(t, clock, []byte{})},
		{"the registry's timed grant with a text clock", 4, dataRow(t, []byte("2026-12-31 17:42:00.123456+00"), []byte{})},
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
				proxy.relayResults(client, server, testdb.PlaintextPeer{})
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
			passed := append(dataRow(t, []byte("30s")), dataRow(t, nil)...)
			ready := []byte{'Z', 0, 0, 0, 5, 'I'}
			written := make(chan error, 1)
			go func() {
				for _, packet := range [][]byte{key, passed, row.grant, ready} {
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
			got = make([]byte, len(passed))
			if _, err := io.ReadFull(downstream, got); err != nil {
				t.Fatalf("read the rows before the grant, which the proxy must not hold: %v", err)
			}
			if !bytes.Equal(got, passed) {
				t.Fatalf("rows before the grant = %v, want %v", got, passed)
			}
			if backend := testwait.Receive(t, "the granted lock's backend", gate.Granted); backend != 12345 {
				t.Fatalf("the lock grant names backend %d, want 12345", backend)
			}
			gate.Release()
			want := append(bytes.Clone(row.grant), ready...)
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

// dataRow encodes a DataRow of values, a nil value being NULL.
func dataRow(t *testing.T, values ...[]byte) []byte {
	t.Helper()
	encoded, err := (&pgproto3.DataRow{Values: values}).Encode(nil)
	if err != nil {
		t.Fatalf("encode a data row: %v", err)
	}
	return encoded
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
				proxy.relayResults(client, headerOnly, testdb.PlaintextPeer{})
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

func TestCancelProxyRefusesOriginalProtectedAndNonlocalFixtures(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		settings    string
		fallbackTLS bool
		resolved    []string
		wantLookups int
	}{
		{name: "required TLS", settings: "host=localhost sslmode=require"},
		{name: "allowed TLS fallback", settings: "host=localhost sslmode=allow"},
		{name: "preferred TLS", settings: "host=localhost sslmode=prefer"},
		{name: "verified CA", settings: "host=localhost sslmode=verify-ca"},
		{name: "verified hostname", settings: "host=localhost sslmode=verify-full channel_binding=require"},
		{name: "injected TLS fallback", settings: "host=localhost sslmode=disable", fallbackTLS: true},
		{name: "remote primary", settings: "host=192.0.2.1 sslmode=disable"},
		{name: "remote fallback", settings: "host=127.0.0.1,192.0.2.1 sslmode=disable"},
		{name: "remote fallback before localhost lookup", settings: "host=localhost,192.0.2.1 sslmode=disable"},
		{name: "arbitrary hostname", settings: "host=database.example sslmode=disable"},
		{name: "remote localhost resolution", settings: "host=localhost sslmode=disable", resolved: []string{"192.0.2.1"}, wantLookups: 1},
		{name: "mixed localhost resolution", settings: "host=localhost sslmode=disable", resolved: []string{"127.0.0.1", "192.0.2.1"}, wantLookups: 1},
		{name: "remote resolved fallback", settings: "host=127.0.0.1,localhost sslmode=disable", resolved: []string{"192.0.2.1"}, wantLookups: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			config, err := pgx.ParseConfig("user=observer " + row.settings)
			if err != nil {
				t.Fatal(err)
			}
			if row.fallbackTLS {
				config.Fallbacks = []*pgconn.FallbackConfig{{Host: "localhost", Port: 5432, TLSConfig: &tls.Config{ServerName: "localhost"}}}
			}
			host, port, policy, binding := config.Host, config.Port, config.TLSConfig, config.ChannelBinding
			fallbacks := append([]*pgconn.FallbackConfig(nil), config.Fallbacks...)
			dials, lookups := 0, 0
			config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				dials++
				return nil, errors.New("a refused upstream fixture reached dial")
			}
			config.LookupFunc = func(ctx context.Context, host string) ([]string, error) {
				lookups++
				if _, ok := ctx.Deadline(); !ok || host != "localhost" {
					t.Errorf("lookup host=%q, bounded=%t", host, ok)
				}
				return row.resolved, nil
			}
			refused := false
			func() {
				defer func() {
					if failure := recover(); failure != nil {
						if _, ok := failure.(cancelProxyFatal); !ok {
							panic(failure)
						}
						refused = true
					}
				}()
				NewCancelProxy(cancelProxyFatalTB{TB: t}, config, RelayCancelClose, nil, time.Second)
			}()
			if !refused || dials != 0 || lookups != row.wantLookups {
				t.Fatalf("original fixture: refused=%t, dials=%d, lookups=%d; want refusal, no dial and %d lookups", refused, dials, lookups, row.wantLookups)
			}
			if config.Host != host || config.Port != port || config.TLSConfig != policy || config.ChannelBinding != binding || len(config.Fallbacks) != len(fallbacks) {
				t.Fatal("proxy construction changed the original connection policy")
			}
			for i, fallback := range fallbacks {
				if config.Fallbacks[i] != fallback {
					t.Fatal("proxy construction replaced an original fallback")
				}
			}
		})
	}
}

func TestCancelProxyCarriesAndForwardsThroughOriginalGuardedEndpoint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		host        string
		network     string
		address     string
		wantLookups int
	}{
		{name: "IPv4", host: "127.0.0.7", network: "tcp", address: "127.0.0.7:6543"},
		{name: "localhost", host: "localhost", network: "tcp", address: "127.0.0.7:6543", wantLookups: 1},
		{name: "Unix", host: "/fixture", network: "unix", address: "/fixture/.s.PGSQL.6543"},
	} {
		t.Run(row.name, func(t *testing.T) {
			config, err := pgx.ParseConfig("host=" + row.host + " port=6543 user=observer sslmode=disable require_auth=scram-sha-256")
			if err != nil {
				t.Fatal(err)
			}
			lookups := 0
			config.LookupFunc = func(context.Context, string) ([]string, error) {
				lookups++
				return []string{"::1", "127.0.0.7"}, nil
			}
			dialed := make(chan string, 8)
			upstreams := make(chan net.Conn, 4)
			var ipv6Available atomic.Bool
			config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("an upstream dial has no deadline")
				}
				dialed <- network + " " + address
				if address == "[::1]:6543" && !ipv6Available.Load() {
					return nil, errors.New("the initial IPv6 listener refuses")
				}
				server, client := net.Pipe()
				t.Cleanup(func() { _ = server.Close() })
				t.Cleanup(func() { _ = client.Close() })
				if err := server.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Error(err)
				}
				upstreams <- server
				return &proxyPeerConn{Conn: client, peer: proxyPeerAddr{network, address}}, nil
			}
			serverTLS := &tls.Config{MinVersion: tls.VersionTLS12}
			proxy := NewCancelProxy(t, config, RelayCancelClose, serverTLS, time.Second)
			if lookups != row.wantLookups || config.Host != row.host || config.Port != 6543 || config.RequireAuth != "scram-sha-256" || proxy.serverTLS != serverTLS {
				t.Fatalf("proxy preparation changed its original fixture or client TLS: lookups=%d, host=%q, port=%d", lookups, config.Host, config.Port)
			}
			pool := &pgxpool.Config{ConnConfig: config}
			proxy.Carries(1)(pool)
			config.TLSConfig = &tls.Config{ServerName: "proxy-client"}
			config.Fallbacks = []*pgconn.FallbackConfig{{Host: "192.0.2.1", Port: 5432, TLSConfig: &tls.Config{ServerName: "rewritten"}}}
			config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				t.Error("the proxy used the rewritten client dial")
				return nil, errors.New("unexpected rewritten dial")
			}
			config.LookupFunc = func(context.Context, string) ([]string, error) {
				t.Error("the proxy resolved its rewritten client route")
				return nil, errors.New("unexpected rewritten lookup")
			}
			client, downstream := net.Pipe()
			defer downstream.Close()
			carried := make(chan struct{})
			go func() {
				defer close(carried)
				proxy.carry(client)
			}()
			defer func() {
				_ = downstream.Close()
				for len(upstreams) > 0 {
					_ = (<-upstreams).Close()
				}
				_ = client.Close()
				testwait.ReceiveInCleanup(t, "the routed ordinary connection to close", carried)
			}()
			if err := downstream.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			startup := []byte{0, 0, 0, 8, 0, 3, 0, 0}
			if _, err := downstream.Write(startup); err != nil {
				t.Fatal(err)
			}
			upstream := testwait.Receive(t, "the connected original upstream", upstreams)
			defer upstream.Close()
			got := make([]byte, len(startup))
			if _, err := io.ReadFull(upstream, got); err != nil || !bytes.Equal(got, startup) {
				t.Fatalf("relayed startup: bytes=%v, error=%v", got, err)
			}
			key := []byte{'K', 0, 0, 0, 12, 0, 0, 48, 57, 0, 0, 0, 1}
			keyWritten := make(chan error, 1)
			go func() { _, err := upstream.Write(key); keyWritten <- err }()
			got = make([]byte, len(key))
			if _, err := io.ReadFull(downstream, got); err != nil || !bytes.Equal(got, key) {
				t.Fatalf("relayed backend key: bytes=%v, error=%v", got, err)
			}
			if err := testwait.Receive(t, "the backend key to finish", keyWritten); err != nil {
				t.Fatal(err)
			}
			if row.host == "localhost" {
				if first := testwait.Receive(t, "the refused IPv6 attempt", dialed); first != "tcp [::1]:6543" {
					t.Fatalf("initial candidate = %q, want IPv6 first", first)
				}
			}
			if got := testwait.Receive(t, "the successful ordinary peer", dialed); got != row.network+" "+row.address {
				t.Fatalf("ordinary peer = %q, want %q", got, row.network+" "+row.address)
			}
			ipv6Available.Store(true)
			_ = upstream.Close()
			_ = downstream.Close()
			testwait.Receive(t, "the original backend connection to close before its late cancel", carried)
			packet := []byte{0, 0, 0, 16, 4, 210, 22, 46, 0, 0, 48, 57, 0, 0, 0, 1}
			delivered := make(chan error, 1)
			go func() {
				cancelUpstream := <-upstreams
				defer cancelUpstream.Close()
				got := make([]byte, len(packet))
				_, err := io.ReadFull(cancelUpstream, got)
				if err == nil && !bytes.Equal(got, packet) {
					err = errors.New("the established peer received different cancel bytes")
				}
				delivered <- err
			}()
			proxy.Forward(t, HeldCancel{PID: 12345, packet: packet})
			if err := testwait.Receive(t, "the established peer's cancel", delivered); err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the cancel's upstream peer", dialed); got != row.network+" "+row.address {
				t.Fatalf("forwarded peer = %q, want established peer %q even after IPv6 becomes available", got, row.network+" "+row.address)
			}
			mismatched := bytes.Clone(packet)
			mismatched[len(mismatched)-1]++
			failure := captureProxyFatal(func() {
				proxy.Forward(cancelProxyFatalTB{TB: t}, HeldCancel{PID: 12345, packet: mismatched})
			})
			if failure == "" || len(dialed) != 0 {
				t.Fatal("a cancel with another secret reached an upstream instead of being refused")
			}
			if len(dialed) != 0 || lookups != row.wantLookups || config.TLSConfig.ServerName != "proxy-client" {
				t.Fatal("forwarding retried a candidate, resolved again or changed the client TLS policy")
			}
		})
	}
}

type proxyPeerAddr struct{ network, address string }

func (a proxyPeerAddr) Network() string { return a.network }
func (a proxyPeerAddr) String() string  { return a.address }

type proxyPeerConn struct {
	net.Conn
	peer net.Addr
}

func (c *proxyPeerConn) RemoteAddr() net.Addr { return c.peer }

type cancelProxyFatal string

type cancelProxyFatalTB struct {
	testing.TB
}

func (cancelProxyFatalTB) Fatalf(format string, args ...any) {
	panic(cancelProxyFatal(fmt.Sprintf(format, args...)))
}

func captureProxyFatal(call func()) (failure string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			fatal, ok := recovered.(cancelProxyFatal)
			if !ok {
				panic(recovered)
			}
			failure = string(fatal)
		}
	}()
	call()
	return ""
}

func TestCancelProxyForwardRequiresBoundedCleanCompletion(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"clean close", "stalled write", "stalled read", "reset", "unexpected bytes"} {
		t.Run(mode, func(t *testing.T) {
			config, err := pgx.ParseConfig("host=127.0.0.7 port=6543 sslmode=disable")
			if err != nil {
				t.Fatal(err)
			}
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()
			rescue := time.AfterFunc(2*time.Second, func() { _ = server.Close() })
			defer rescue.Stop()
			config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				return &proxyPeerConn{Conn: client, peer: proxyPeerAddr{"tcp", "127.0.0.7:6543"}}, nil
			}
			endpoint, err := testdb.PlaintextObserverEndpoint(t.Context(), &config.Config)
			if err != nil {
				t.Fatal(err)
			}
			proxy := &CancelProxy{upstream: endpoint, ctx: t.Context(), bound: 100 * time.Millisecond}
			packet := []byte{0, 0, 0, 16, 4, 210, 22, 46, 0, 0, 48, 57, 0, 0, 0, 1}
			proxy.bind(packet[8:], testdb.PlaintextPeer{Network: "tcp", Address: "127.0.0.7:6543"})
			if mode != "stalled write" {
				received := make(chan struct{})
				go func() {
					defer close(received)
					body := make([]byte, len(packet))
					if _, err := io.ReadFull(server, body); err != nil {
						return
					}
					switch mode {
					case "clean close":
						_ = server.Close()
					case "unexpected bytes":
						_, _ = server.Write([]byte{1})
						_ = server.Close()
					}
				}()
				defer func() {
					_ = server.Close()
					testwait.ReceiveInCleanup(t, "the synthetic cancel server to finish", received)
				}()
			}
			if mode == "reset" {
				config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
					return &proxyResetConn{proxyPeerConn: proxyPeerConn{Conn: client, peer: proxyPeerAddr{"tcp", "127.0.0.7:6543"}}}, nil
				}
				proxy.upstream, err = testdb.PlaintextObserverEndpoint(t.Context(), &config.Config)
				if err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now()
			failure := captureProxyFatal(func() {
				proxy.Forward(cancelProxyFatalTB{TB: t}, HeldCancel{PID: 12345, packet: packet})
			})
			if mode == "clean close" {
				if failure != "" {
					t.Fatalf("a clean cancel close failed: %s", failure)
				}
			} else if failure == "" || mode == "stalled write" && !strings.Contains(failure, "i/o timeout") ||
				mode == "stalled read" && !strings.Contains(failure, "i/o timeout") ||
				mode == "reset" && !strings.Contains(failure, syscall.ECONNRESET.Error()) ||
				mode == "unexpected bytes" && !strings.Contains(failure, "bytes=1") {
				t.Fatalf("a cancel with %s did not report its forwarding failure: %q", mode, failure)
			}
			if took := time.Since(started); took >= time.Second {
				t.Fatalf("forwarding with %s took %s under a %s bound", mode, took, proxy.bound)
			}
		})
	}
}

type proxyResetConn struct{ proxyPeerConn }

func (c *proxyResetConn) Read([]byte) (int, error) { return 0, syscall.ECONNRESET }
