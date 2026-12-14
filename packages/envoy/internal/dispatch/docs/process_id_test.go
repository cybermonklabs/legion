package docs

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// New takes the process id a service runs under from Deps.ProcessID, the one its composition root
// made before anything connected, and makes none of its own: it panics on an empty one, and a
// service built with one runs under it.
func TestNewPanicsOnAnEmptyProcessID(t *testing.T) {
	t.Parallel()
	deps := testServiceDeps(storetest.Open(t))
	deps.ProcessID = ""
	const want = "docs: Deps.ProcessID is required"
	func() {
		defer func() {
			if got := recover(); got != want {
				t.Errorf("New with an empty Deps.ProcessID panicked with %v, want %q", got, want)
			}
		}()
		built := New(deps)
		_ = built.Shutdown(context.Background())
	}()
	deps.ProcessID = uuid.NewString()
	service := New(deps)
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	if got := service.ProcessID(); got != deps.ProcessID {
		t.Errorf("a service built with Deps.ProcessID %s runs under %s, want the one it was given", deps.ProcessID, got)
	}
}
