package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchRecordRetention is how long a search's record is kept: 90 days after the search
// (searched_at), its opened hits with it.
const searchRecordRetention = 90 * 24 * time.Hour

// searchRecordSweepLimit is the most records one pass of the sweep deletes, so no statement on the
// table runs long: at one pass a minute (MaintenanceSweepInterval) the sweep deletes up to 1.44
// million records a day, above 435,192, a day of 24 hours each as busy as the busiest hour the
// request log has held (18,133 searches).
const searchRecordSweepLimit = 1000

// sweepSearchRecords deletes, in one statement, the searchRecordSweepLimit oldest records whose
// search is more than searchRecordRetention before the database's clock, the oldest first, as the
// read route pages them (searched_at, then id, on the index the two share), and their opened hits
// with them (on delete cascade). A pass that finds more leaves them to the next, a minute later.
// The delete of a record waits for an opened hit being stored for it, whose transaction holds the
// record's key (storeSearchOpenedHit's for key share), and then deletes that hit with its record.
func sweepSearchRecords(ctx context.Context, pool *store.Pool) error {
	if sweepStopped(ctx) {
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
