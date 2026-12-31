package store

import (
	"context"
	"crypto/tls"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary reaches.
func TestTheSharedPoolAndADirectConnectionTimeAnAdvisoryLock(t *testing.T) {
	ctx := testwait.Context(t)
	database := openEmptyTestStore(t)
	direct, err := Connect(ctx, database.Pool.Config().ConnString(), "advisory lock timers test")
	if err != nil {
		t.Fatalf("open the direct connection: %v", err)
	}
	t.Cleanup(func() { direct.Close(context.Background()) })
	serverTLS, _ := abortTestCertificates(t)
	proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.RelayCancelClose, serverTLS, AbortedStatementBound)
	secured := abortPool(t, database, func(config *pgxpool.Config) {
		proxy.Carries(1)(config)
		config.ConnConfig.TLSConfig = &tls.Config{InsecureSkipVerify: true}
	})

	for _, session := range []struct {
		name  string
		begin func(context.Context) (pgx.Tx, error)
	}{
		{"the shared pool", database.Pool.Begin},
		{"the shared pool over TLS", secured.Begin},
		{"a direct connection", direct.Begin},
	} {
		t.Run(session.name, func(t *testing.T) {
			registry := metrics.New()
			advisorystore.Instrument(registry)
			tx, err := session.begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(context.Background())
			if _, err := advisorystore.LockDependencyTree("TIMERS-1", advisorystore.Exclusive).Exec(ctx, tx); err != nil {
				t.Fatalf("take the tree's lock: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			for _, metric := range []string{"envoy_dispatch_advisory_lock_wait_seconds", "envoy_dispatch_advisory_lock_hold_seconds"} {
				want := metric + `_count{lock="dependency-tree"} 1`
				if text := string(registry.Text(metric)); !strings.Contains(text, want+"\n") {
					t.Errorf("%s has no line %q after one take; it reads:\n%s", metric, want, text)
				}
			}
		})
	}
}
