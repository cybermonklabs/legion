//go:build testhooks

package store

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
)

// TestAPooledConnectionKeepsTheRegistrysClockAndTheAbortsSocketOnEitherTransport: PoolConfig wraps
// each connection twice, in the lock registry's write clock (advisorystore.TracePool) and in the
// socket that notes a read that met its deadline (cancelOnRequestAbort), and each must find its
// own wrapper under the other, whichever of the two is installed first. On plaintext and over TLS
// alike, the connection carries a write clock, and a connection that met the abort bound is not
// handed out again.
func TestAPooledConnectionKeepsTheRegistrysClockAndTheAbortsSocketOnEitherTransport(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	serverTLS, _ := abortTestCertificates(t)
	for _, order := range []struct {
		name   string
		config func(*testing.T, *pgxpool.Config)
	}{
		{"PoolConfig's order", func(*testing.T, *pgxpool.Config) {}},
		{"the abort before the clock", func(t *testing.T, config *pgxpool.Config) { *config = *abortBeforeClock(t, config.ConnString()) }},
	} {
		for _, transport := range []struct {
			name           string
			server, client *tls.Config
		}{
			{"plaintext", nil, nil},
			{"TLS", serverTLS, &tls.Config{InsecureSkipVerify: true}},
		} {
			t.Run(order.name+"/"+transport.name, func(t *testing.T) {
				t.Parallel()
				proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.CloseCancelAtOnce, transport.server, AbortedStatementBound)
				pool := abortPool(t, database, func(config *pgxpool.Config) {
					order.config(t, config)
					proxy.Carries(1)(config)
					config.ConnConfig.TLSConfig = transport.client
				})
				var met uint32
				if err := pool.pool.AcquireFunc(context.Background(), func(conn *pgxpool.Conn) error {
					if !advisorystore.HasWriteClockForTest(conn.Conn()) {
						t.Errorf("the connection carries no write clock, so its batched takes observe no wait and no hold")
					}
					abort, _ := conn.Conn().PgConn().CustomData()[requestAbortKey].(*requestAbort)
					if abort == nil || abort.socket != pooledSocketOf(conn.Conn().PgConn().Conn()) {
						t.Errorf("the abort notes deadlines on a socket that is not on the connection's path, so it never sees one met")
					}
					met = conn.Conn().PgConn().PID()
					socket := conn.Conn().PgConn().Conn()
					if err := socket.SetDeadline(time.Now()); err != nil {
						return err
					}
					if _, err := socket.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
						return fmt.Errorf("the read past the answer ended with %v, want the deadline", err)
					}
					return nil
				}); err != nil {
					t.Fatalf("meet the bound on an idle connection: %v", err)
				}
				if next := backendRunning(t, pool.pool); next == met {
					t.Errorf("the next statement ran on backend %d, whose connection met the bound, want a new connection", next)
				}
			})
		}
	}
}

// abortBeforeClock is PoolConfig with the abort's socket installed before the registry's write
// clock, so the clock wraps the socket.
func abortBeforeClock(t *testing.T, databaseURL string) *pgxpool.Config {
	t.Helper()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	config.AfterConnect = scanTimestampsInUTC
	cancelOnRequestAbort(config)
	advisorystore.TracePool(config)
	advisorystore.RefreshLiftedPrepares(config.ConnConfig)
	config.ConnConfig.AfterConnect = recordDefaultStatementTimeout
	applySessionSettings(config.ConnConfig)
	return config
}
