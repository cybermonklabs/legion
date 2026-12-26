package store

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSessionSocketObserverRefusesTLSBeforeDial(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"require", "allow", "prefer", "verify-ca", "verify-full"} {
		t.Run(mode, func(t *testing.T) {
			config, err := pgxpool.ParseConfig("host=127.0.0.1 user=observer sslmode=" + mode)
			if err != nil {
				t.Fatal(err)
			}
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			var dials atomic.Int32
			config.ConnConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				dials.Add(1)
				return nil, errors.New("the observer dialed a protected fixture")
			}
			observeSessionLockWire(config)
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
				t.Fatalf("TLS-configured observer: error=%v, dials=%d; want refusal before dial", err, dials.Load())
			}
		})
	}
}
