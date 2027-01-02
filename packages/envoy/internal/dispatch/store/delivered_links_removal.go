package store

import (
	"context"
	"fmt"
	"time"
)

const (
	deliveredLinksBatch = 1000
	deliveredLinksRetry = 200 * time.Millisecond
)

const removeDeliveredLinks = `
	with batch as materialized (
		select seq, to_id from public.graph_tuples
		where kind = 'delivered_to' and to_kind = $1 and to_id >= $2
		order by to_id limit $3
		for update skip locked
	), gone as (
		delete from public.graph_tuples t using batch where t.seq = batch.seq
	)
	select coalesce(max(to_id), $2), count(*) from batch`

// RemoveDeliveredLinks deletes each link delivered_to of the graph and answers how many it deleted. No program writes or reads
// that link. Each batch commits by itself, and a later run goes on from what is left. A batch passes over a link that another
// transaction holds, because that transaction can wait for a link of the batch. The run ends once no link is left.
func RemoveDeliveredLinks(ctx context.Context, pool *Pool) (int64, error) {
	var removed int64
	for {
		for _, to := range [...]string{"session", "role"} {
			for from, batch := "", int64(deliveredLinksBatch); batch == deliveredLinksBatch; removed += batch {
				if err := pool.QueryRow(ctx, removeDeliveredLinks, to, from, deliveredLinksBatch).Scan(&from, &batch); err != nil {
					return removed, fmt.Errorf("remove a batch of links of deliveries to a %s: %w", to, err)
				}
			}
		}
		var left bool
		if err := pool.QueryRow(ctx, `select exists (select from public.graph_tuples where kind = 'delivered_to' and to_kind in ('session', 'role'))`).Scan(&left); err != nil {
			return removed, fmt.Errorf("read whether a link of a delivery is left: %w", err)
		}
		if !left {
			return removed, nil
		}
		select {
		case <-ctx.Done():
			return removed, ctx.Err()
		case <-time.After(deliveredLinksRetry):
		}
	}
}
