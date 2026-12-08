package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const queueEntryPresentSQL = `groups @> jsonb_build_array(jsonb_build_object(
	'entries', jsonb_build_array(jsonb_build_object('number', $2::int, 'head', $3::text))))`

// An unnamed entry could be this head. Only a read naming every entry proves its absence.
const queueEntryAbsentSQL = `not (` + queueEntryPresentSQL + `) and not exists (
	select 1 from jsonb_array_elements(groups) as g(value)
		cross join lateral jsonb_array_elements(g.value->'entries') as e(value)
	where coalesce((e.value->>'number')::int, 0) = 0 or coalesce(e.value->>'head', '') = '')`

const queueEntryLastAbsenceSQL = `select read_at from merge_bot_queue_reads
	where repo = $1 and read_at <= $4 and ` + queueEntryAbsentSQL + `
	order by read_at desc limit 1`

const queueEntryFirstPresenceSQL = `select read_at from merge_bot_queue_reads
	where repo = $1 and read_at > coalesce($5::timestamptz, '-infinity'::timestamptz)
		and read_at <= $4 and ` + queueEntryPresentSQL + `
	order by read_at limit 1`

// The last holding read before the current entry belongs to its predecessor. The first absent
// read after that holding read ends the predecessor, not each later timed read of an empty queue.
const queueEntryPreviousEndSQL = `select read_at from merge_bot_queue_reads
	where repo = $1 and read_at < $4 and ` + queueEntryAbsentSQL + `
		and read_at > (
			select read_at from merge_bot_queue_reads
			where repo = $1 and read_at < $4 and ` + queueEntryPresentSQL + `
			order by read_at desc limit 1)
	order by read_at limit 1`

// QueueEntryStart answers the current entry's first read and the previous entry's removal read,
// nil where this head had no prior entry. The caller supplies the database read_at that
// established the run's membership. Ordinary absent reads are not removals. Unnamed reads are not absences.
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
		return time.Time{}, nil, false, nil
	}
	if err != nil {
		return time.Time{}, nil, false, err
	}
	if after == nil {
		return first.UTC(), nil, true, nil
	}
	var previousEnd time.Time
	err = s.pool.QueryRow(ctx, queueEntryPreviousEndSQL, repo, number, head, first).Scan(&previousEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return first.UTC(), nil, true, nil
	}
	if err != nil {
		return time.Time{}, nil, false, err
	}
	previousEnd = previousEnd.UTC()
	return first.UTC(), &previousEnd, true, nil
}
