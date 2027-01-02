//go:build testhooks

package store

import (
	"context"
	"crypto/tls"
	"slices"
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

// A try of several owners that another transaction holds one of (TryLockOwners) goes through the
// owner rows' try: it takes the free owner alone, each row observes one wait, only the row it took
// holds to the end of the transaction, and the recorder writes a take of that row alone.
//
//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument) and turns on its lock-order recorder (advisorystore.RecordTakesForTest), which every registry take of the test binary reaches.
func TestATryOfSeveralOwnersTimesAndRecordsTheOwnerItTook(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	busy, free := IssueOwner("TIMERS-1"), ProjectOwner("TIMERS")
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := LockOwner(ctx, holder, busy); err != nil {
		t.Fatalf("hold %s: %v", busy.Key, err)
	}
	registry := metrics.New()
	advisorystore.Instrument(registry)
	recorded := advisorystore.RecordTakesForTest(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the try: %v", err)
	}
	defer tx.Rollback(context.Background())
	held, err := TryLockOwners(ctx, tx, busy, free)
	if err != nil {
		t.Fatalf("try %s and %s: %v", busy.Key, free.Key, err)
	}
	if !slices.Equal(held, []Owner{free}) {
		t.Fatalf("the try took %v, want %s alone: another transaction holds %s", held, free.Key, busy.Key)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	waits, holds := string(registry.Text("envoy_dispatch_advisory_lock_wait_seconds")), string(registry.Text("envoy_dispatch_advisory_lock_hold_seconds"))
	for _, want := range []struct{ text, line string }{
		{waits, `envoy_dispatch_advisory_lock_wait_seconds_count{lock="owner-lock/issue"} 1`},
		{waits, `envoy_dispatch_advisory_lock_wait_seconds_count{lock="owner-lock/project"} 1`},
		{holds, `envoy_dispatch_advisory_lock_hold_seconds_count{lock="owner-lock/project"} 1`},
	} {
		if !strings.Contains(want.text, want.line+"\n") {
			t.Errorf("no line %q after the try; the timers read:\n%s", want.line, want.text)
		}
	}
	if refused := `envoy_dispatch_advisory_lock_hold_seconds_count{lock="owner-lock/issue"} 1`; strings.Contains(holds, refused+"\n") {
		t.Errorf("the try held %s, which it did not take; the hold timer reads:\n%s", busy.Key, holds)
	}
	var classes []string
	for _, take := range recorded() {
		if strings.HasPrefix(take.Class, "owner-lock/") {
			classes = append(classes, take.Class)
		}
	}
	if want := []string{"owner-lock/project"}; !slices.Equal(classes, want) {
		t.Errorf("the recorder took the owner rows %v, want %v", classes, want)
	}
}
