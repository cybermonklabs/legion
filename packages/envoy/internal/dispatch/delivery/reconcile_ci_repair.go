package delivery

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// WithCIRepair makes each pass run step, the CI repair (cievents.RepairStep), after the head pass,
// the prune of applied deliveries and the close pass, and before the settings gate, so neither a
// missing delivery setting nor a failed delivery step skips it. Without it a pass runs no repair.
// A step ends one tick interval after it starts, or after limit where a test process gives one.
// With a test's short interval on a busy machine, that end can fall between GitHub's answer and its
// storing, and the next pass then reads the same object again. A server test that counts the CI
// repair's reads of GitHub gives its server a DISPATCH_TEST_CI_REPAIR_PASS_LIMIT that no pass
// reaches, such as a minute.
func (r *Reconcile) WithCIRepair(step *cievents.RepairStep, limit time.Duration) *Reconcile {
	r.ciRepair, r.ciRepairLimit = step, limit
	return r
}

func (r *Reconcile) runCIRepair(ctx context.Context) {
	if r.ciRepair == nil {
		return
	}
	r.ciRepair.Run(ctx, time.Now().Add(cmp.Or(r.ciRepairLimit, r.tickInterval())))
}
