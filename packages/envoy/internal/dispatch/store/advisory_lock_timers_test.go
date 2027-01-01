package store

import (
	"context"
	"crypto/tls"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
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

// An owner's wait outside a turn, LockOwners and QueueLockOwners in a write phase alike, is the lock
// registry's wait over owner keys, so the registry's timers observe one wait and one hold of the
// owner's row for each.
//
//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary reaches.
func TestAnOwnersWaitOutsideATurnIsTimedByItsRow(t *testing.T) {
	ctx := testwait.Context(t)
	database := openEmptyTestStore(t)
	owner := IssueOwner("TIMED-1")
	for _, wait := range []struct {
		name string
		lock func(context.Context, pgx.Tx) error
	}{
		{"LockOwners", func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, owner) }},
		{"QueueLockOwners", func(ctx context.Context, tx pgx.Tx) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				QueueLockOwners(b, "", owner)
				return nil
			})
		}},
	} {
		t.Run(wait.name, func(t *testing.T) {
			registry := metrics.New()
			advisorystore.Instrument(registry)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(context.Background())
			if err := wait.lock(ctx, tx); err != nil {
				t.Fatalf("take %s's owner lock: %v", owner.Key, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			for _, metric := range []string{"envoy_dispatch_advisory_lock_wait_seconds", "envoy_dispatch_advisory_lock_hold_seconds"} {
				want := metric + `_count{lock="owner-lock/issue"} 1`
				if text := string(registry.Text(metric)); !strings.Contains(text, want+"\n") {
					t.Errorf("%s has no line %q after one wait; it reads:\n%s", metric, want, text)
				}
			}
		})
	}
}
