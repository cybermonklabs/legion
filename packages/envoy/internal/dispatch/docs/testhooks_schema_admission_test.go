//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pass of the schema-admission re-check that reads the live fleet raises the count the test
// hooks serve by one, as each of the ticker's passes does (RunSchemaAdmission makes no other
// call), and the hook serves the registry's live window, the ticker's period. That a pass that
// cannot read the fleet is not counted is TestAdmissionRecheckOnAnEndedContextClosesNothingAndSaysSo's.
func TestASchemaRecheckPassRaisesTheServedCountByOne(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.hooks = newTestHooks(TestHooks{Enabled: true})

	before := readSchemaRechecks(t, service)
	if before.Passes != 0 || before.Closed != 0 {
		t.Fatalf("a service that has made no pass serves %+v, want no pass and no closed socket", before)
	}
	if want := processes.LiveWindow.Milliseconds(); before.LiveWindowMs != want {
		t.Errorf("the hook serves a live window of %d ms, want the registry's %d ms", before.LiveWindowMs, want)
	}

	if err := service.recheckSchemaAdmissions(context.Background()); err != nil {
		t.Fatalf("re-check the sockets' admission: %v", err)
	}
	if after := readSchemaRechecks(t, service); after.Passes != before.Passes+1 || after.Closed != before.Closed {
		t.Fatalf("after one pass that closed nothing the hook serves %+v, want %d passes and %d closed", after, before.Passes+1, before.Closed)
	}
}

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
