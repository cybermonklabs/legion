package cievents

import (
	"context"
	"fmt"
)

// ServingChannel wakes the release before this one, whose CI polling loops reread the operator's
// serving selection when a lane control applies.
const ServingChannel = "dispatch_ci_serving" // kept for one release: ci-polling-loops

// RecordFullBackfill records completion only for the activation the full run began on.
func RecordFullBackfill(ctx context.Context, q execer, generation int64, durable string) error {
	tag, err := q.Exec(ctx, `update ci_lane_controls c set backfill_completed_at = clock_timestamp()
		where generation = $1 and generation = (select max(generation) from ci_lane_controls) and op = 'activate'
		and exists (select from ci_event_positions p where p.durable = $2 and p.worker = 0 and p.stream_epoch = c.stream_epoch)`, generation, durable)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("activation %d or its stream changed during the full backfill", generation)
	}
	return err
}
