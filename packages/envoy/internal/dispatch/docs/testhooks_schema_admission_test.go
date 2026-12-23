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
// The admission loop closes an already authenticated socket when a live process joins that
// cannot read what the page creates. The test advances the service's clock, not the registry.
func TestTheScheduledSchemaRecheckClosesANoLongerWritableSocket(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Now())
	service, server := newTestServiceInstanceOnClock(t, database, nil, fake)
	query := page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())
	connection := mustDialPage(t, server.URL, artifactID, query)
	if !tokenWritable(t, connection, artifactID, query.Get("schema_version")) {
		t.Fatal("the current page was authenticated read-only before the fleet changed")
	}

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

// A service built without test hooks refuses the count, as every test hook does.
func TestSchemaRechecksAreRefusedWithoutTestHooks(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	if counts, err := service.SchemaRechecks(); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("a service without test hooks answered %+v, %v, want ErrTestHooksOff", counts, err)
	}
}
