package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A pass of the schema-admission re-check that reads the live fleet raises the count the test
// hooks serve by one, as the ticker's pass does (RunSchemaAdmission makes no other call); a pass
// that cannot read the fleet closes nothing and is not counted. The live window served is the
// registry's, the ticker's period.
func TestASchemaRecheckPassRaisesTheServedCountByOne(t *testing.T) {
	t.Parallel()
	deps := testServiceDeps(storetest.Open(t))
	deps.TestHooks = true
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})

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

	unread, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.recheckSchemaAdmissions(unread); err == nil {
		t.Fatal("a pass whose context ended read the live fleet")
	}
	if after := readSchemaRechecks(t, service); after.Passes != before.Passes+1 {
		t.Fatalf("a pass that could not read the live fleet was counted: the hook serves %+v", after)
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
