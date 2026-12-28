package delivery

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAReconcilePassWhoseLeaseIsHeldElsewhereAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	leases := deliveryTestLeases(t, pool)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())

	taken, release := make(chan struct{}), make(chan struct{})
	held := make(chan bool, 1)
	releaseHolder := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHolder)
	go func() {
		held <- duty.Exclusive(ctx, nil, leases, deliveryReconcileLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the other caller to take the delivery-reconcile lease", taken)

	due := time.Now()
	reconcile.leasedPass(ctx, leases, due)
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Fatalf("the pass minted %d installation tokens under a lease held elsewhere; want none", mints)
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the settings after the skipped pass: %v", err)
	}
	if settings.LastReconcileAt != nil || settings.LastError != nil {
		t.Fatalf("the skipped pass recorded last_reconcile_at=%v last_error=%v; want neither",
			settings.LastReconcileAt, settings.LastError)
	}
	releaseHolder()
	if !testwait.Receive(t, "the other caller's pass to return", held) {
		t.Fatal("the other caller never held the lease, so the pass was free to reconcile")
	}

	reconcile.leasedPass(ctx, leases, due)
	settings, err = GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the settings after the pass that ran: %v", err)
	}
	if settings.LastReconcileAt == nil && settings.LastError == nil {
		t.Fatal("the pass with the lease free recorded neither a reconcile nor a failure: it did not run")
	}
}

func TestTwoReconcileTicksTheShortestWaitApartBothRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	leases := deliveryTestLeases(t, pool)
	settings := seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	var checks atomic.Int64
	fake.handle("GET /repos/"+settings.DeployRepo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		checks.Add(1)
		mustEncode(t, w, map[string]any{"id": fake.installID, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())

	interval := ReconcileInterval.Nanoseconds()
	first := time.Unix(0, time.Now().UnixNano()/interval*interval)
	second := first.Add(ReconcileInterval - ReconcileInterval/10 + 1)

	reconcile.leasedPass(ctx, leases, first)
	afterFirst := checks.Load()
	if afterFirst == 0 {
		t.Fatal("the first tick asked GitHub for no permission check: it did not run")
	}
	reconcile.leasedPass(ctx, leases, second)
	if afterSecond := checks.Load(); afterSecond == afterFirst {
		t.Fatalf("the second tick, %v after the first, asked GitHub for no permission check: it did not run, when it is due more than a lease period after the first, in a period no pass has served", second.Sub(first))
	}
}
