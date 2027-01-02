//go:build testhooks

package workflow_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

// cshDecPassedOver makes the write in the settle after the path's last event, after it computed
// and before it commits (main has no wait, so AfterCompute stands for the head's AfterWait).
func cshDecPassedOver(path heldPath, write func(*testing.T, *heldRun)) (heldPath, func(*testing.T, *heldRun), func(*heldRun) bool) {
	wrote := false
	return path, func(t *testing.T, run *heldRun) {
		hooks := delivery.CheckStatesSettlerHooksForTest(run.settler)
		before := *core.CheckStatesHooksAfterComputeForTest(hooks)
		*core.CheckStatesHooksAfterComputeForTest(hooks) = func(issue string) {
			if before != nil {
				before(issue)
			}
			if !wrote && run.next == len(run.path.events) {
				wrote = true
				write(t, run)
			}
		}
	}, func(*heldRun) bool { return wrote }
}
