//go:build testhooks

package processes

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Only the test hooks' fanout listens on DeregisteredChannel (api/core test_hooks_fanout.go), so a
// registration of a production process, whose test hooks are off, deregisters with the delete
// alone and notifies nothing there. The test's one listener hub connection (hubtest.Wakes) delivers
// notifications in commit order, so a marker notified after Deregister returned, once received,
// says that the deregistration's commit sent nothing on the channel. A registration told
// AnnounceDeregistration, as a process with its test hooks on is, does notify it.
func TestAProductionDeregistrationSendsNoTestHookNotice(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const markerChannel = "processes_deregistered_test_marker"
	wakes := hubtest.Wakes(t, database, DeregisteredChannel, markerChannel)
	deregistered, marker := wakes[0], wakes[1]
	testwait.Receive(t, "the deregistration wake once its LISTEN stands", deregistered)
	testwait.Receive(t, "the marker wake once its LISTEN stands", marker)
	ctx := testwait.Context(t)

	registration := mustRegisterHolding(t, database, "c1", "K0", clocktest.New(time.Now()))
	if err := registration.Deregister(ctx); err != nil {
		t.Fatalf("deregister the production registration: %v", err)
	}
	if rowExists(t, database, registration.ID) {
		t.Fatal("the production deregistration left its row in the registry")
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, markerChannel); err != nil {
		t.Fatalf("notify the marker: %v", err)
	}
	testwait.Receive(t, "the marker after the production deregistration", marker)
	select {
	case <-deregistered:
		t.Fatalf("the production registration %s notified %s at its deregistration, want no notice: only the test hooks listen there",
			registration.ID, DeregisteredChannel)
	default:
	}

	announced := mustRegisterHolding(t, database, "c2", "K0", clocktest.New(time.Now()))
	announced.AnnounceDeregistration()
	if err := announced.Deregister(ctx); err != nil {
		t.Fatalf("deregister the registration of a process with its test hooks on: %v", err)
	}
	if rowExists(t, database, announced.ID) {
		t.Fatal("the announced deregistration left its row in the registry")
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, markerChannel); err != nil {
		t.Fatalf("notify the marker: %v", err)
	}
	testwait.Receive(t, "the marker after the announced deregistration", marker)
	select {
	case <-deregistered:
	default:
		t.Fatalf("the announced registration %s sent no notice on %s at its deregistration, want one: the test hooks wait for it",
			announced.ID, DeregisteredChannel)
	}
}
