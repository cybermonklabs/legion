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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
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
				NewCancelProxy(cancelProxyFatalTB{TB: t}, config, CloseCancelAtOnce, nil, time.Second)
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
				return []string{"127.0.0.7"}, nil
			}
			dialed := make(chan string, 2)
			stopped := errors.New("the original guarded upstream dial")
			config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("an upstream dial has no deadline")
				}
				dialed <- network + " " + address
				return nil, stopped
			}
			serverTLS := &tls.Config{MinVersion: tls.VersionTLS12}
			proxy := NewCancelProxy(t, config, CloseCancelAtOnce, serverTLS, time.Second)
			if lookups != row.wantLookups || config.Host != row.host || config.Port != 6543 || config.RequireAuth != "scram-sha-256" || proxy.serverTLS != serverTLS {
				t.Fatalf("proxy preparation changed its original fixture or client TLS: lookups=%d, host=%q, port=%d", lookups, config.Host, config.Port)
			}
			pool := &pgxpool.Config{ConnConfig: config}
			proxy.Carries(1)(pool)
			if config.Host == row.host || config.Port == 6543 || pool.MaxConns != 1 || config.RequireAuth != "scram-sha-256" {
				t.Fatal("Carries did not rewrite only the client route")
			}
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
			t.Cleanup(func() { _ = client.Close() })
			t.Cleanup(func() { _ = downstream.Close() })
			if err := downstream.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			carried := make(chan struct{})
			go func() {
				defer close(carried)
				proxy.carry(client)
			}()
			if _, err := downstream.Write([]byte{0, 0, 0, 8, 0, 3, 0, 0}); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the ordinary connection's refused upstream dial", carried)
			select {
			case got := <-dialed:
				if got != row.network+" "+row.address {
					t.Fatalf("carry dial = %q, want %q", got, row.network+" "+row.address)
				}
			default:
				t.Fatal("carry bypassed the configured guarded dial")
			}
			failure := ""
			func() {
				defer func() {
					if recovered := recover(); recovered != nil {
						if fatal, ok := recovered.(cancelProxyFatal); ok {
							failure = string(fatal)
						} else {
							panic(recovered)
						}
					}
				}()
				proxy.Forward(cancelProxyFatalTB{TB: t}, HeldCancel{PID: 12345, packet: []byte{0, 0, 0, 16, 4, 210, 22, 46, 0, 0, 48, 57, 0, 0, 0, 1}})
			}()
			if !strings.Contains(failure, stopped.Error()) {
				t.Fatalf("Forward error = %q, want the original dial's error %q", failure, stopped)
			}
			select {
			case got := <-dialed:
				if got != row.network+" "+row.address {
					t.Fatalf("Forward dial = %q, want %q", got, row.network+" "+row.address)
				}
			default:
				t.Fatal("Forward bypassed the configured guarded dial")
			}
			if lookups != row.wantLookups || config.TLSConfig.ServerName != "proxy-client" {
				t.Fatal("upstream access resolved again or changed the client TLS policy")
			}
		})
	}
}

type cancelProxyFatal string

type cancelProxyFatalTB struct {
	testing.TB
}

func (cancelProxyFatalTB) Fatalf(format string, args ...any) {
	panic(cancelProxyFatal(fmt.Sprintf(format, args...)))
}
