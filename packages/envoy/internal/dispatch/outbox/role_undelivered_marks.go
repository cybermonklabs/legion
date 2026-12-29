package outbox

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (o *Outbox) repairUndeliveredMarks(ctx context.Context, hold fence) (full, failed bool) {
	if ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	repair, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	taken, _, err := o.deps.Store.DrainUndeliveredMarks(repair)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: repair late-marked undelivered summaries", "error", err)
		}
		return false, true
	}
	return taken == store.UndeliveredMarksBatch, false
}
