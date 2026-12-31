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
		host     string
		network  string
		allowed  bool
	}{
		{name: "local plaintext", settings: "sslmode=disable", address: "127.0.0.1:5432", allowed: true},
		{name: "local IPv6 plaintext", host: "::1", settings: "sslmode=disable", address: "[::1]:5432", allowed: true},
		{name: "local Unix socket", host: "/fixture", settings: "sslmode=disable", network: "unix", address: "/fixture/.s.PGSQL.5432", allowed: true},
		{name: "verified TLS", settings: "sslmode=verify-full channel_binding=require", address: "127.0.0.1:5432"},
		{name: "TLS fallback", settings: "sslmode=allow", address: "127.0.0.1:5432"},
		{name: "remote plaintext", settings: "sslmode=disable", address: "192.0.2.1:5432"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := tc.host
			if host == "" {
				host = "127.0.0.1"
			}
			config, err := pgconn.ParseConfig("host=" + host + " port=5432 user=observer " + tc.settings)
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
	config, err := pgconn.ParseConfig("host=localhost port=5432 sslmode=disable")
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
		{name: "Unix primary with remote fallback", settings: "host=/fixture,192.0.2.1 sslmode=disable"},
		{name: "arbitrary hostname", settings: "host=database.example sslmode=disable"},
		{name: "remote localhost resolution", settings: "host=localhost sslmode=disable", resolved: []string{"192.0.2.1"}, wantLookups: 1},
		{name: "mixed localhost resolution", settings: "host=localhost sslmode=disable", resolved: []string{"127.0.0.1", "192.0.2.1"}, wantLookups: 1},
		{name: "unresolved localhost", settings: "host=localhost sslmode=disable", wantLookups: 1},
		{name: "hostname from resolver", settings: "host=localhost sslmode=disable", resolved: []string{"localhost"}, wantLookups: 1},
		{name: "remote resolved fallback", settings: "host=127.0.0.1,localhost sslmode=disable", resolved: []string{"192.0.2.1"}, wantLookups: 1},
		{name: "mixed resolved fallback", settings: "host=127.0.0.1,localhost sslmode=disable", resolved: []string{"127.0.0.7", "192.0.2.1"}, wantLookups: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			config, err := pgconn.ParseConfig("port=5432 user=observer " + row.settings)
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
			for _, endpoint := range []bool{true, false} {
				lookups, dials = 0, 0
				if endpoint {
					connect, err := PlaintextObserverEndpoint(ctx, config)
					if err == nil || connect != nil {
						t.Fatalf("fixture refusal: endpoint=%t, error=%v; want no endpoint", connect != nil, err)
					}
				} else {
					dial := PlaintextObserverDial(config)
					for range 2 {
						if _, err := dial(ctx, "tcp", "127.0.0.1:5432"); err == nil {
							t.Fatal("an invalid original fixture reached a local peer")
						}
					}
					if _, err := config.LookupFunc(ctx, "127.0.0.1"); err == nil {
						t.Fatal("an invalid original fixture returned a pinned lookup")
					}
				}
				if dials != 0 || lookups != row.wantLookups {
					t.Fatalf("fixture refusal: endpoint=%t, dials=%d, lookups=%d; want no dial and %d lookups", endpoint, dials, lookups, row.wantLookups)
				}
				if config.Host != host || config.Port != port || config.TLSConfig != policy || config.ChannelBinding != binding || len(config.Fallbacks) != len(fallbacks) {
					t.Fatal("endpoint validation changed the original connection policy")
				}
				for i, fallback := range fallbacks {
					if config.Fallbacks[i] != fallback {
						t.Fatal("endpoint validation replaced an original fallback")
					}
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
				t.Fatalf("endpoint preparation: dials=%d, lookups=%d, host=%q, port=%d, fallback retained=%t, require_auth=%q", dials, lookups, config.Host, config.Port, config.Fallbacks[0] == fallback, config.RequireAuth)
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
				if _, _, err := connect.Dial(ctx); !errors.Is(err, stopped) {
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
			config, err := pgconn.ParseConfig("host=127.0.0.1 port=5432 sslmode=disable")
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
	server, rawClient := net.Pipe()
	client := &plaintextPeerConn{Conn: rawClient, peer: &net.TCPAddr{IP: net.ParseIP("127.0.0.7"), Port: 6543}}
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
	conn, peer, err := connect.Dial(ctx)
	if err != nil || conn != client || peer != (PlaintextPeer{Network: "tcp", Address: "127.0.0.7:6543"}) || lookups != 1 || len(dialed) != 2 || dialed[0] != "[::1]:6543" || dialed[1] != "127.0.0.7:6543" {
		t.Fatalf("pinned loopback alternatives: error=%v, connection=%t, peer=%+v, lookups=%d, dials=%v", err, conn == client, peer, lookups, dialed)
	}
	dialed = nil
	if _, err := connect.DialPeer(ctx, peer); err != nil || len(dialed) != 1 || dialed[0] != "127.0.0.7:6543" {
		t.Fatalf("selected peer: error=%v, dials=%v; want only the successful IPv4 peer", err, dialed)
	}
	if _, err := connect.DialPeer(ctx, PlaintextPeer{Network: "tcp", Address: "127.0.0.8:6543"}); err == nil || len(dialed) != 1 {
		t.Fatalf("unknown peer: error=%v, dials=%v; want refusal before dial", err, dialed)
	}
}

func TestPlaintextObserverPinsLookupAnswersBeforeAnyDial(t *testing.T) {
	t.Parallel()
	config, err := pgconn.ParseConfig("host=localhost,127.0.0.8 port=6543 sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	answers := []string{"::1", "127.0.0.7"}
	lookups := 0
	config.LookupFunc = func(ctx context.Context, host string) ([]string, error) {
		lookups++
		if _, bounded := ctx.Deadline(); !bounded || host != "localhost" {
			t.Errorf("lookup host=%q, bounded=%t; want bounded localhost lookup", host, bounded)
		}
		return answers, nil
	}
	stopped := errors.New("the supplied peer dial")
	var dialed []string
	config.DialFunc = func(_ context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" {
			t.Errorf("dial network=%q; want tcp", network)
		}
		dialed = append(dialed, address)
		return nil, stopped
	}
	dial := PlaintextObserverDial(config)
	first, err := config.LookupFunc(t.Context(), "localhost")
	if err != nil || len(first) != 2 || first[0] != "::1" || first[1] != "127.0.0.7" || lookups != 1 || len(dialed) != 0 {
		t.Fatalf("initial lookup: answers=%v, error=%v, lookups=%d, dials=%v", first, err, lookups, dialed)
	}
	first[0], answers[1] = "192.0.2.1", "192.0.2.2"
	pinned, err := config.LookupFunc(t.Context(), "localhost")
	if err != nil || len(pinned) != 2 || pinned[0] != "::1" || pinned[1] != "127.0.0.7" || lookups != 1 {
		t.Fatalf("pinned lookup: answers=%v, error=%v, lookups=%d", pinned, err, lookups)
	}
	for _, host := range []string{"127.0.0.7", "127.0.0.8"} {
		numeric, err := config.LookupFunc(t.Context(), host)
		if err != nil || len(numeric) != 1 || numeric[0] != host {
			t.Fatalf("numeric lookup %q: answers=%v, error=%v; want the approved singleton", host, numeric, err)
		}
	}
	if _, err := config.LookupFunc(t.Context(), "127.0.0.9"); err == nil || lookups != 1 {
		t.Fatalf("unknown lookup: error=%v, lookups=%d; want refusal without resolving", err, lookups)
	}
	for _, address := range []string{"127.0.0.8:6543", "127.0.0.7:6543"} {
		if _, err := dial(t.Context(), "tcp", address); !errors.Is(err, stopped) {
			t.Fatalf("peer dial %q: error=%v; want supplied dial", address, err)
		}
	}
	if len(dialed) != 2 || dialed[0] != "127.0.0.8:6543" || dialed[1] != "127.0.0.7:6543" || lookups != 1 {
		t.Fatalf("supplied peers: dials=%v, lookups=%d; want each supplied peer without another lookup", dialed, lookups)
	}
}

func TestPlaintextObserverEndpointValidatesEstablishedPeer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		host    string
		remote  net.Addr
		want    PlaintextPeer
		refused bool
	}{
		{name: "actual approved TCP peer", host: "127.0.0.7,127.0.0.8", remote: &net.TCPAddr{IP: net.ParseIP("127.0.0.8"), Port: 6543}, want: PlaintextPeer{Network: "tcp", Address: "127.0.0.8:6543"}},
		{name: "relative Unix peer", host: "/fixture", remote: &net.UnixAddr{Net: "unix", Name: "./.s.PGSQL.6543"}, want: PlaintextPeer{Network: "unix", Address: "/fixture/.s.PGSQL.6543"}},
		{name: "unknown local TCP peer", host: "127.0.0.7", remote: &net.TCPAddr{IP: net.ParseIP("127.0.0.8"), Port: 6543}, refused: true},
		{name: "unknown transport", host: "127.0.0.7", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			config, err := pgconn.ParseConfig("host=" + row.host + " port=6543 sslmode=disable")
			if err != nil {
				t.Fatal(err)
			}
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()
			var supplied net.Conn = client
			if row.remote != nil {
				supplied = &plaintextPeerConn{Conn: client, peer: row.remote}
			}
			config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				return supplied, nil
			}
			endpoint, err := PlaintextObserverEndpoint(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			conn, peer, err := endpoint.Dial(t.Context())
			if row.refused {
				if err == nil || conn != nil || peer != (PlaintextPeer{}) {
					t.Fatalf("unknown established peer: connection=%t, peer=%+v, error=%v", conn != nil, peer, err)
				}
			} else if err != nil || conn != supplied || peer != row.want {
				t.Fatalf("established peer: connection=%t, peer=%+v, error=%v; want %+v", conn == supplied, peer, err, row.want)
			}
		})
	}
}

type plaintextPeerConn struct {
	net.Conn
	peer net.Addr
}

func (c *plaintextPeerConn) RemoteAddr() net.Addr { return c.peer }
