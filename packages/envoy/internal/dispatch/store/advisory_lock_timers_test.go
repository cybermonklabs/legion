//go:build testhooks

package store

import (
	"context"
	"crypto/tls"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestALockBesideAnOwnerStepIsTimedAndHeld takes a lock as the first statement of an owner step and as the first one after it,
// so a switch of the role is due before each, and the COMMIT of the last step brings a switch too.
//
//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary reaches.
func TestALockBesideAnOwnerStepIsTimedAndHeld(t *testing.T) {
	_, request, ctx := openRoleProbe(t)
	for _, way := range []struct {
		name, lock string
		take       func(tx pgx.Tx, key string) error
	}{
		{"a take", "dependency-tree", func(tx pgx.Tx, key string) error {
			_, err := advisorystore.LockDependencyTree(key, advisorystore.Exclusive).Exec(ctx, tx)
			return err
		}},
		{"a try", "document-room", func(tx pgx.Tx, key string) error {
			granted, err := advisorystore.LockDocumentRoom(key, advisorystore.Tried, advisorystore.Transaction).Try(ctx, tx)
			if err == nil && !granted {
				return errors.New("the try is refused")
			}
			return err
		}},
		{"in a batch", "dependency-tree", func(tx pgx.Tx, key string) error {
			var takes advisorystore.Batch
			batch := &pgx.Batch{}
			takes.Queue(batch, advisorystore.LockDependencyTree(key, advisorystore.Exclusive))
			batch.Queue(`select 1`)
			return takes.Send(ctx, tx, batch).Close()
		}},
	} {
		t.Run(way.name, func(t *testing.T) {
			registry := metrics.New()
			advisorystore.Instrument(registry)
			tx, err := request.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			inStep := func(key string) error {
				return AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { return way.take(tx, key) })
			}
			if err := errors.Join(inStep("TIMERS-1"), way.take(tx, "TIMERS-2"), inStep("TIMERS-3")); err != nil {
				t.Fatal(err)
			}
			const waits, holds = `envoy_dispatch_advisory_lock_wait_seconds`, `envoy_dispatch_advisory_lock_hold_seconds`
			counted := func(metric string) bool {
				return strings.Contains(string(registry.Text(metric)), metric+`_count{lock="`+way.lock+`"} 3`+"\n")
			}
			if !counted(waits) || strings.Contains(string(registry.Text(holds)), `lock="`+way.lock+`"`) {
				t.Errorf("before the commit the timers read\n%s%s\nwant three waits and no ended hold", registry.Text(waits), registry.Text(holds))
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !counted(holds) {
				t.Errorf("after the commit the timer reads\n%s\nwant three ended holds", registry.Text(holds))
			}
		})
	}
}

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
