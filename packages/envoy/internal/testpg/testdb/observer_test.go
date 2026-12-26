package testdb

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestPlaintextObserverRefusesProtectedAndRemoteConnectionsBeforeDial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		settings string
		address  string
		network  string
		allowed  bool
	}{
		{name: "local plaintext", settings: "sslmode=disable", address: "127.0.0.1:5432", allowed: true},
		{name: "local IPv6 plaintext", settings: "sslmode=disable", address: "[::1]:5432", allowed: true},
		{name: "local Unix socket", settings: "sslmode=disable", network: "unix", address: "/fixture/.s.PGSQL.5432", allowed: true},
		{name: "verified TLS", settings: "sslmode=verify-full channel_binding=require", address: "127.0.0.1:5432"},
		{name: "TLS fallback", settings: "sslmode=allow", address: "127.0.0.1:5432"},
		{name: "remote plaintext", settings: "sslmode=disable", address: "192.0.2.1:5432"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, err := pgconn.ParseConfig("host=localhost user=observer " + tc.settings)
			if err != nil {
				t.Fatal(err)
			}
			dialed := 0
			stopped := errors.New("the local fixture dial")
			config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				dialed++
				return nil, stopped
			}
			network := tc.network
			if network == "" {
				network = "tcp"
			}
			_, err = PlaintextObserverDial(config)(t.Context(), network, tc.address)
			if tc.allowed {
				if !errors.Is(err, stopped) || dialed != 1 {
					t.Fatalf("local plaintext dial: count=%d, error=%v", dialed, err)
				}
			} else if err == nil || errors.Is(err, stopped) || dialed != 0 {
				t.Fatalf("protected or remote fixture reached dial: count=%d, error=%v", dialed, err)
			}
			if tc.settings == "sslmode=verify-full channel_binding=require" && (config.TLSConfig == nil || config.TLSConfig.InsecureSkipVerify || config.ChannelBinding != "require") {
				t.Fatal("the observer changed TLS verification or channel binding")
			}
		})
	}
}

func TestPlaintextObserverPreservesAFallbackTLSPolicy(t *testing.T) {
	t.Parallel()
	config, err := pgconn.ParseConfig("host=localhost sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	policy := &tls.Config{ServerName: "localhost"}
	config.Fallbacks = []*pgconn.FallbackConfig{{Host: "127.0.0.1", Port: 5432, TLSConfig: policy}}
	dialed := false
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		dialed = true
		return nil, errors.New("unexpected dial")
	}
	if _, err := PlaintextObserverDial(config)(t.Context(), "tcp", "127.0.0.1:5432"); err == nil || dialed || config.Fallbacks[0].TLSConfig != policy {
		t.Fatalf("TLS fallback: dialed=%t, error=%v, policy retained=%t", dialed, err, config.Fallbacks[0].TLSConfig == policy)
	}
}

func TestPlaintextObserverEndpointRefusesProtectedAndNonlocalFixtures(t *testing.T) {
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
		{name: "remote IPv6 primary", settings: "host=2001:db8::1 sslmode=disable"},
		{name: "remote fallback before localhost lookup", settings: "host=localhost,192.0.2.1 sslmode=disable"},
		{name: "remote fallback", settings: "host=127.0.0.1,192.0.2.1 sslmode=disable"},
		{name: "arbitrary hostname", settings: "host=database.example sslmode=disable"},
		{name: "remote localhost resolution", settings: "host=localhost sslmode=disable", resolved: []string{"192.0.2.1"}, wantLookups: 1},
		{name: "mixed localhost resolution", settings: "host=localhost sslmode=disable", resolved: []string{"127.0.0.1", "192.0.2.1"}, wantLookups: 1},
		{name: "unresolved localhost", settings: "host=localhost sslmode=disable", wantLookups: 1},
		{name: "hostname from resolver", settings: "host=localhost sslmode=disable", resolved: []string{"localhost"}, wantLookups: 1},
		{name: "remote resolved fallback", settings: "host=127.0.0.1,localhost sslmode=disable", resolved: []string{"192.0.2.1"}, wantLookups: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			config, err := pgconn.ParseConfig("user=observer " + row.settings)
			if err != nil {
				t.Fatal(err)
			}
			if row.fallbackTLS {
				config.Fallbacks = []*pgconn.FallbackConfig{{Host: "localhost", Port: 5432, TLSConfig: &tls.Config{ServerName: "localhost"}}}
			}
			host, port, policy, binding := config.Host, config.Port, config.TLSConfig, config.ChannelBinding
			fallbacks := append([]*pgconn.FallbackConfig(nil), config.Fallbacks...)
			lookups, dials := 0, 0
			config.LookupFunc = func(ctx context.Context, host string) ([]string, error) {
				lookups++
				if _, ok := ctx.Deadline(); !ok || host != "localhost" {
					t.Errorf("lookup host=%q, bounded=%t", host, ok)
				}
				return row.resolved, nil
			}
			config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				dials++
				return nil, errors.New("unexpected fixture dial")
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			connect, err := PlaintextObserverEndpoint(ctx, config)
			if err == nil || connect != nil || dials != 0 || lookups != row.wantLookups {
				t.Fatalf("fixture refusal: connect=%t, error=%v, dials=%d, lookups=%d; want no endpoint, no dial and %d lookups", connect != nil, err, dials, lookups, row.wantLookups)
			}
			if config.Host != host || config.Port != port || config.TLSConfig != policy || config.ChannelBinding != binding || len(config.Fallbacks) != len(fallbacks) {
				t.Fatal("endpoint validation changed the original connection policy")
			}
			for i, fallback := range fallbacks {
				if config.Fallbacks[i] != fallback {
					t.Fatal("endpoint validation replaced an original fallback")
				}
			}
		})
	}
}

func TestPlaintextObserverEndpointPinsOriginalLocalFixture(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		host        string
		resolved    []string
		network     string
		address     string
		wantLookups int
	}{
		{name: "IPv4", host: "127.0.0.7", network: "tcp", address: "127.0.0.7:6543"},
		{name: "IPv6", host: "::1", network: "tcp", address: "[::1]:6543"},
		{name: "Unix", host: "/fixture", network: "unix", address: "/fixture/.s.PGSQL.6543"},
		{name: "localhost", host: "localhost", resolved: []string{"127.0.0.7"}, network: "tcp", address: "127.0.0.7:6543", wantLookups: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			config, err := pgconn.ParseConfig("host=" + row.host + " port=6543 user=observer sslmode=disable require_auth=scram-sha-256")
			if err != nil {
				t.Fatal(err)
			}
			config.Fallbacks = []*pgconn.FallbackConfig{{Host: "/fallback", Port: 6544}}
			fallback := config.Fallbacks[0]
			lookups, dials := 0, 0
			config.LookupFunc = func(context.Context, string) ([]string, error) {
				lookups++
				return row.resolved, nil
			}
			stopped := errors.New("the original local fixture dial")
			config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
				dials++
				if _, ok := ctx.Deadline(); !ok || network != row.network || address != row.address {
					t.Errorf("fixture dial: network=%q, address=%q, bounded=%t; want %q %q", network, address, ok, row.network, row.address)
				}
				return nil, stopped
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			connect, err := PlaintextObserverEndpoint(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			if dials != 0 || lookups != row.wantLookups || config.Host != row.host || config.Port != 6543 || config.Fallbacks[0] != fallback || config.RequireAuth != "scram-sha-256" {
				t.Fatalf("endpoint preparation: dials=%d, lookups=%d, config=%+v", dials, lookups, config)
			}
			config.Host, config.Port = "192.0.2.1", 5432
			config.TLSConfig = &tls.Config{ServerName: "changed"}
			fallback.Host, fallback.TLSConfig = "192.0.2.2", &tls.Config{ServerName: "changed-fallback"}
			config.Fallbacks = nil
			config.LookupFunc = func(context.Context, string) ([]string, error) {
				t.Error("a pinned endpoint looked up the rewritten config")
				return nil, errors.New("unexpected lookup")
			}
			config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				t.Error("a pinned endpoint used the rewritten dial")
				return nil, errors.New("unexpected dial")
			}
			for range 2 {
				if _, err := connect(ctx); !errors.Is(err, stopped) {
					t.Fatalf("the original fixture dial returned %v, want %v", err, stopped)
				}
			}
			if dials != 2 || lookups != row.wantLookups {
				t.Fatalf("pinned fixture: dials=%d, lookups=%d; want two original dials and no new lookup", dials, lookups)
			}
		})
	}
}

func TestPlaintextObserverEndpointPropagatesLookupCancellation(t *testing.T) {
	t.Parallel()
	config, err := pgconn.ParseConfig("host=localhost sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.LookupFunc = func(ctx context.Context, _ string) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		t.Error("a canceled lookup reached the fixture dial")
		return nil, errors.New("unexpected dial")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if connect, err := PlaintextObserverEndpoint(ctx, config); connect != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup: connect=%t, error=%v", connect != nil, err)
	}
}

func TestPlaintextObserverRechecksPolicyAtDialTime(t *testing.T) {
	t.Parallel()
	for _, fallback := range []bool{false, true} {
		name := "primary"
		if fallback {
			name = "fallback"
		}
		t.Run(name, func(t *testing.T) {
			config, err := pgconn.ParseConfig("host=127.0.0.1 sslmode=disable")
			if err != nil {
				t.Fatal(err)
			}
			dials := 0
			config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				dials++
				return nil, errors.New("a changed policy reached the fixture dial")
			}
			dial := PlaintextObserverDial(config)
			policy := &tls.Config{ServerName: "localhost"}
			if fallback {
				config.Fallbacks = []*pgconn.FallbackConfig{{Host: "127.0.0.1", Port: 5432, TLSConfig: policy}}
			} else {
				config.TLSConfig = policy
			}
			if _, err := dial(t.Context(), "tcp", "127.0.0.1:5432"); err == nil || dials != 0 {
				t.Fatalf("updated TLS policy: error=%v, dials=%d; want refusal before dial", err, dials)
			}
		})
	}
}

func TestPlaintextObserverEndpointUsesTheNextPinnedLoopbackAddress(t *testing.T) {
	t.Parallel()
	config, err := pgconn.ParseConfig("host=localhost port=6543 sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	lookups := 0
	config.LookupFunc = func(context.Context, string) ([]string, error) {
		lookups++
		return []string{"::1", "127.0.0.7"}, nil
	}
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	var dialed []string
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if _, ok := ctx.Deadline(); !ok || network != "tcp" {
			t.Errorf("unbounded or unexpected dial: network=%q, bounded=%t", network, ok)
		}
		dialed = append(dialed, address)
		if address == "[::1]:6543" {
			return nil, errors.New("the fixture listens on IPv4 only")
		}
		return client, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	connect, err := PlaintextObserverEndpoint(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := connect(ctx)
	if err != nil || conn != client || lookups != 1 || len(dialed) != 2 || dialed[0] != "[::1]:6543" || dialed[1] != "127.0.0.7:6543" {
		t.Fatalf("pinned loopback alternatives: error=%v, connection=%t, lookups=%d, dials=%v", err, conn == client, lookups, dialed)
	}
}
