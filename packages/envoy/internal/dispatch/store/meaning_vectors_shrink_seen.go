package store

import (
	"context"
	"fmt"
)

// meaningVectorShrinkSweepRows bounds one pass of SweepMeaningVectorShrinkSeen: at most this many
// rows a pass, oldest first, through the index on seen_at, so a backlog never takes the maintenance
// slot from the passes after it.
const meaningVectorShrinkSweepRows = 10000

// SweepMeaningVectorShrinkSeen deletes, in one statement, at most meaningVectorShrinkSweepRows of
// the meaning_vectors_shrink_seen rows older than MeaningVectorShrinkRetentionDays, oldest first, and
// answers how many it deleted. The maintenance pass runs it once a pass; a backlog drains over the
// passes after it.
func SweepMeaningVectorShrinkSeen(ctx context.Context, pool *Pool) (int64, error) {
	tag, err := pool.Exec(ctx, `delete from public.meaning_vectors_shrink_seen
		 where ctid in (select ctid from public.meaning_vectors_shrink_seen
		                 where seen_at < now() - make_interval(days => $1)
		                 order by seen_at limit $2)`,
		MeaningVectorShrinkRetentionDays, meaningVectorShrinkSweepRows)
	if err != nil {
		return 0, fmt.Errorf("sweep the meaning vector shrink observations: %w", err)
	}
	return tag.RowsAffected(), nil
}
