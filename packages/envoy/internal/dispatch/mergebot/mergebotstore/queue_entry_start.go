package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const queueEntryPresentSQL = `groups @> jsonb_build_array(jsonb_build_object(
	'entries', jsonb_build_array(jsonb_build_object('number', $2::int, 'head', $3::text))))`

const queueEntryLastAbsenceSQL = `select read_at from merge_bot_queue_reads
	where repo = $1 and read_at <= $4 and not (` + queueEntryPresentSQL + `)
	order by read_at desc limit 1`

const queueEntryFirstPresenceSQL = `select read_at from merge_bot_queue_reads
	where repo = $1 and read_at > coalesce($5::timestamptz, '-infinity'::timestamptz)
		and read_at <= $4 and ` + queueEntryPresentSQL + `
	order by read_at limit 1`

// QueueEntryStart answers the first read of the continuous entry at or before at. A read lacking
// this number at this head ends the earlier entry. The caller supplies the database read_at that
// established the run's membership. Both queries compare readings of the database clock.
func (s *Store) QueueEntryStart(ctx context.Context, repo string, number int, head string, at time.Time) (time.Time, *time.Time, bool, error) {
	var missing time.Time
	var after *time.Time
	err := s.pool.QueryRow(ctx, queueEntryLastAbsenceSQL, repo, number, head, at).Scan(&missing)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil, false, err
	}
	if err == nil {
		after = &missing
	}
	var first time.Time
	err = s.pool.QueryRow(ctx, queueEntryFirstPresenceSQL, repo, number, head, at, after).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, after, false, nil
	}
	if err != nil {
		return time.Time{}, nil, false, err
	}
	return first.UTC(), after, true, nil
}
