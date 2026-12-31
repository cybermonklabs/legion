package search

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const searchRecordRetention = 90 * 24 * time.Hour

const searchRecordSweepLimit = 1000

func SweepSearchRecords(ctx context.Context, pool *store.Pool) error {
	if core.SweepStopped(ctx) {
		return nil
	}
	_, err := pool.Exec(ctx, `
		delete from search_records where id in (
			select id from search_records
			where searched_at < now() - make_interval(secs => $1)
			order by searched_at, id
			limit $2)
	`, searchRecordRetention.Seconds(), searchRecordSweepLimit)
	return err
}
