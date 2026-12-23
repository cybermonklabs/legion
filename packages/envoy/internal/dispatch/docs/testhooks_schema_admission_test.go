package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The server's own re-check, RunSchemaAdmission as cmd/dispatch starts it, raises the count the
// test hooks serve on its ticker, with no call from the test: that count is what the
// concurrent-edit witness waits for, so a ticker that never makes a pass
// (packages/dispatch/e2e/planted-faults/concurrent_witness/recheck-never-runs.patch) fails here as
// well as in the browser lane. The service's period is 100 ms (schemaRecheckWindow), where the
// registry's is 15 s, and the hook serves it.
// If this test fails because it is brittle, delete it.
func TestTheServersOwnRecheckRaisesTheServedCount(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.hooks = newTestHooks()
	period := 100 * time.Millisecond
	service.schemaRecheckWindow = period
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

	counts := testwait.Until(t, "the server's own re-check to count two passes", func() (SchemaRecheckCounts, bool) {
		counts := readSchemaRechecks(t, service)
		return counts, counts.Passes >= 2
	})
	if counts.LiveWindowMs != period.Milliseconds() {
		t.Errorf("the hook serves a period of %d ms, want the service's %d ms", counts.LiveWindowMs, period.Milliseconds())
	}
}

// A service built without test hooks refuses the count, as every test hook does.
func TestSchemaRechecksAreRefusedWithoutTestHooks(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	if counts, err := service.SchemaRechecks(); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("a service without test hooks answered %+v, %v, want ErrTestHooksOff", counts, err)
	}
}

func readSchemaRechecks(t *testing.T, service *Service) SchemaRecheckCounts {
	t.Helper()
	counts, err := service.SchemaRechecks()
	if err != nil {
		t.Fatalf("read the schema re-check counts: %v", err)
	}
	return counts
}
