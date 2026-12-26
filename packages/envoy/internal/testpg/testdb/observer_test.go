package testdb

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"testing"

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
