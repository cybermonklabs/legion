package indexupkeep

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAStartEndedAfterThePassReadTheRecordIsNotDecidedAgain: a rebuild waits behind a writer while
// it holds the key; a second upkeep's pass reads the record, and before that pass checks the key the
// writer rolls back, the rebuild completes, its own process records its end and frees the key. The
// pass decides no start a second time from the record it read before: the rebuild logs one end
// line, its own.
func TestAStartEndedAfterThePassReadTheRecordIsNotDecidedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.rr")}
	h.upkeep = h.buildWith(config)
	h.graphTable("rr", true, "a")
	release := h.writer("rr")
	defer release()
	h.pass()
	h.waiting(store.MaintenanceReindexApplication)
	second := h.buildWith(config)
	second.afterRecordRead = func() {
		second.afterRecordRead = nil
		release()
		h.idle(h.upkeep)
		h.keyFree()
	}
	h.passOf(second)
	h.idle(second)
	ended := h.linesWhere(LineRebuild, "index", "public.rr_a")
	if len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeCompleted) {
		t.Errorf("the rebuild logged the ends %q, want one, completed, from its own process: a pass decided the start a second time "+
			"from the record it read before the start ended", ended)
	}
}
