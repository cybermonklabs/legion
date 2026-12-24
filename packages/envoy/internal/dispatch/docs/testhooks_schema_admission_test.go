//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// If this test fails because it is brittle, delete it.
func TestTheScheduledSchemaRecheckClosesANoLongerWritableSocket(t *testing.T) {
	t.Parallel()
<<<<<<< ours
	service, _ := newTestService(t)
	service.hooks = newTestHooks(TestHooks{Enabled: true})

	before := readSchemaRechecks(t, service)
	if before.Passes != 0 || before.Closed != 0 {
		t.Fatalf("a service that has made no pass serves %+v, want no pass and no closed socket", before)
||||||| base
	service, _ := newTestService(t)
	service.hooks = newTestHooks()

	before := readSchemaRechecks(t, service)
	if before.Passes != 0 || before.Closed != 0 {
		t.Fatalf("a service that has made no pass serves %+v, want no pass and no closed socket", before)
=======
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Now())
	service, server := newTestServiceInstanceOnClock(t, database, nil, fake)
	query := page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())
	connection := mustDialPage(t, server.URL, artifactID, query)
	if !tokenWritable(t, connection, artifactID, query.Get("schema_version")) {
		t.Fatal("the current page was authenticated read-only before the fleet changed")
>>>>>>> theirs
	}

<<<<<<< ours
// The server's own re-check, RunSchemaAdmission as cmd/dispatch starts it, raises the count the
// test hooks serve on its ticker, with no call from the test: that count is what the
// concurrent-edit witness waits for, so a ticker that never makes a pass
// (packages/dispatch/e2e/planted-faults/concurrent_witness/recheck-never-runs.patch) fails here as
// well as in the browser lane. The service's period is 100 ms (schemaRecheckWindow), where the
// registry's is 15 s, and the hook serves it.
func TestTheServersOwnRecheckRaisesTheServedCount(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.hooks = newTestHooks(TestHooks{Enabled: true})
	period := 100 * time.Millisecond
	service.schemaRecheckWindow = period
||||||| base
// The server's own re-check, RunSchemaAdmission as cmd/dispatch starts it, raises the count the
// test hooks serve on its ticker, with no call from the test: that count is what the
// concurrent-edit witness waits for, so a ticker that never makes a pass
// (packages/dispatch/e2e/planted-faults/concurrent_witness/recheck-never-runs.patch) fails here as
// well as in the browser lane. The service's period is 100 ms (schemaRecheckWindow), where the
// registry's is 15 s, and the hook serves it.
func TestTheServersOwnRecheckRaisesTheServedCount(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.hooks = newTestHooks()
	period := 100 * time.Millisecond
	service.schemaRecheckWindow = period
=======
>>>>>>> theirs
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunSchemaAdmission(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})

	period := processes.LiveWindow
	fake.AwaitArmedAt(t, "the schema admission re-check", fake.Now().Add(period))
	fleetProcess(t, service, 0, 0, 0)
	fake.Advance(period)
	requireRevokedClose(t, connection, "the previously writable page's socket")
}

func TestSchemaRechecksAreRefusedWithoutTestHooks(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	if counts, err := service.SchemaRechecks(); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("a service without test hooks answered %+v, %v, want ErrTestHooksOff", counts, err)
	}
}
