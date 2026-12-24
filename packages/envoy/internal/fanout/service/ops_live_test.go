//go:build natslive

package service_test

import (
	"net/http"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A replica that serves answers healthy on both paths. Once its connections to NATS are cut it is
// degraded, /readyz 503 and /healthz 200, so a rollout that waits for readiness never counts it
// serving; once they are back it is healthy again. Once its drain has begun it is degraded again,
// with the same two answers, while the drain waits for partition 0's authority pass under way, whose
// copy the proxy holds back, and after the drain has ended.
func TestADrainingOrDisconnectedReplicaReportsDegraded(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	r := w.start(t, 0, w.options("replica-a"))
	w.awaitOwned(t, r, "the replica to run partition 0")
	r.awaitHealth(t, "the serving replica to answer healthy", listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)

	r.proxy.Cut()
	testwait.Until(t, "the replica's storage connection to lose its server", func() (natsgo.Status, bool) {
		status := r.conn.Status()
		return status, status != natsgo.CONNECTED
	})
	requireDegraded(t, r, "the cut replica")
	r.proxy.Restore()
	w.awaitOwned(t, r, "the reconnected replica to run partition 0")
	r.awaitHealth(t, "the reconnected replica to answer healthy", listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)

	held := r.proxy.Withhold(store.ControlPassSubject, `"projects"`)
	testwait.Receive(t, "partition 0's next pass copy to be held back", held.Held())
	drained := make(chan error, 1)
	go func() { drained <- r.Drain(testnats.Context(t)) }()
	// The drain takes partition 0 from the arm once the arm's run has ended, and then waits for
	// the pass.
	testwait.Until(t, "the drain to take partition 0 from the arm", func() ([]uint32, bool) {
		owned := r.Owned()
		return owned, len(owned) == 0
	})
	requireDegraded(t, r, "the draining replica")
	select {
	case err := <-drained:
		t.Fatalf("the drain ended with %v while partition 0's pass copy was held back; want it to wait for the pass", err)
	default:
	}
	held.Release()
	if err := testwait.Receive(t, "the drain to end", drained); err != nil {
		t.Fatalf("the drain: %v", err)
	}
	requireDegraded(t, r, "the drained replica")
}

// requireDegraded fails the test unless r, which what names, answers degraded now, /healthz 200
// and /readyz 503, naming what it reports.
func requireDegraded(t *testing.T, r *replica, what string) {
	t.Helper()
	a := r.both(t)
	if a.Health.Status != listenerwire.HealthDegraded || a.Healthz != http.StatusOK || a.Readyz != http.StatusServiceUnavailable || a.Health.Error == "" {
		t.Errorf("%s answered /healthz %d and /readyz %d with %+v; want 200, 503 and degraded, naming what it reports", what, a.Healthz, a.Readyz, a.Health)
	}
}
