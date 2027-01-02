//go:build testhooks

package store

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSessionSocketObserverRefusesTLSBeforeDial(t *testing.T) {
	t.Parallel()
	for _, observer := range []struct {
		name    string
		observe func(*pgxpool.Config)
	}{
		{"session locks", func(config *pgxpool.Config) { observeSessionLockWire(config) }},
		{"failed preparation", func(config *pgxpool.Config) {
			faults, wire := newPreparationFaults()
			observeFailedPreparation(config, faults, wire)
		}},
	} {
		t.Run(observer.name, func(t *testing.T) {
			for _, row := range []struct {
				name, host, mode string
				fallbackTLS      bool
			}{
				{name: "require", host: "127.0.0.1", mode: "require"},
				{name: "allow", host: "127.0.0.1", mode: "allow"},
				{name: "prefer", host: "127.0.0.1", mode: "prefer"},
				{name: "verify-ca", host: "127.0.0.1", mode: "verify-ca"},
				{name: "verify-full", host: "127.0.0.1", mode: "verify-full"},
				{name: "injected TLS fallback", host: "127.0.0.1", mode: "disable", fallbackTLS: true},
				{name: "remote primary", host: "192.0.2.1", mode: "disable"},
				{name: "mixed originals", host: "127.0.0.1,192.0.2.1", mode: "disable"},
				{name: "mixed answers", host: "127.0.0.1,localhost", mode: "disable"},
			} {
				t.Run(row.name, func(t *testing.T) {
					config, err := pgxpool.ParseConfig("host=" + row.host + " user=observer sslmode=" + row.mode)
					if err != nil {
						t.Fatal(err)
					}
					config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
					if row.fallbackTLS {
						config.ConnConfig.Fallbacks = []*pgconn.FallbackConfig{{Host: "127.0.0.1", Port: 5432, TLSConfig: &tls.Config{ServerName: "localhost"}}}
					}
					config.ConnConfig.LookupFunc = func(context.Context, string) ([]string, error) {
						return []string{"127.0.0.1", "192.0.2.1"}, nil
					}
					var dials atomic.Int32
					config.ConnConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) {
						dials.Add(1)
						return nil, errors.New("the observer dialed a protected fixture")
					}
					observer.observe(config)
					pool, err := pgxpool.NewWithConfig(t.Context(), config)
					if err != nil {
						t.Fatal(err)
					}
					defer pool.Close()
					conn, err := pool.Acquire(t.Context())
					if conn != nil {
						conn.Release()
					}
					if err == nil || dials.Load() != 0 {
						t.Fatalf("protected or mixed observer fixture: error=%v, dials=%d; want refusal before dial", err, dials.Load())
					}
				})
			}
		})
	}
}

func TestSessionSocketObserverUsesTheSuppliedPeer(t *testing.T) {
	t.Parallel()
	config, err := pgxpool.ParseConfig("host=127.0.0.1,127.0.0.2 port=5432 user=observer sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	stopped := errors.New("the supplied peer dial")
	var addresses []string
	config.ConnConfig.DialFunc = func(_ context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" {
			t.Errorf("network=%q; want tcp", network)
		}
		addresses = append(addresses, address)
		return nil, stopped
	}
	observeSessionLockWire(config)
	for _, address := range []string{"127.0.0.2:5432", "127.0.0.1:5432"} {
		if _, err := config.ConnConfig.DialFunc(t.Context(), "tcp", address); !errors.Is(err, stopped) {
			t.Fatalf("supplied peer %q: error=%v; want the configured dial", address, err)
		}
	}
	if !slices.Equal(addresses, []string{"127.0.0.2:5432", "127.0.0.1:5432"}) {
		t.Fatalf("supplied peers dialed %v; want the supplied fallback before the primary", addresses)
	}
}
