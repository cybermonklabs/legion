package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const queueEntryPresentSQL = `groups @> jsonb_build_array(jsonb_build_object(
	'entries', jsonb_build_array(jsonb_build_object('number', $2::int, 'head', $3::text))))`

// Keep this immutable predicate identical to the partial index in 20261207200433.
const queueReadUnnamedSQL = `jsonb_path_exists(groups, '$[*].entries[*] ? (!exists(@.number) || @.number == null || @.number == 0 || !exists(@.head) || @.head == null || @.head == "")')`

// An unnamed entry could be this head. Only a read naming every entry proves its absence.
const queueEntryAbsentSQL = `not (` + queueEntryPresentSQL + `) and not (` + queueReadUnnamedSQL + `)`

const queueEntryLastAbsenceSQL = `select read_at from merge_bot_queue_reads
	where repo = $1 and read_at <= $4 and ` + queueEntryAbsentSQL + `
	order by read_at desc limit 1`

// Candidate lookups retain the GIN and partial indexes under the request role.
// Re-read their primary keys under row security before taking an entry bound.
const queueEntryHeadReadsSQL = `public.dispatch_merge_bot_queue_head_reads($1, $2, $3) found
	join merge_bot_queue_reads q on q.repo = found.repo and q.read_at = found.read_at`

const queueEntryFirstPresenceSQL = `select q.read_at from ` + queueEntryHeadReadsSQL + `
	where q.repo = $1 and q.read_at > coalesce($5::timestamptz, '-infinity'::timestamptz)
		and q.read_at <= $4
	order by q.read_at limit 1`

// The last holding read before the current entry belongs to its predecessor. The first absent
// read after that holding read ends the predecessor, not each later timed read of an empty queue.
const queueEntryPreviousEndSQL = `select read_at from merge_bot_queue_reads
	where repo = $1 and read_at < $4 and ` + queueEntryAbsentSQL + `
		and read_at > (
			select q.read_at from ` + queueEntryHeadReadsSQL + `
			where q.repo = $1 and q.read_at < $4
			order by q.read_at desc limit 1)
	order by read_at limit 1`

const queueEntryAmbiguousSQL = `select q.read_at
	from public.dispatch_merge_bot_queue_unnamed_reads($1) found
	join merge_bot_queue_reads q on q.repo = found.repo and q.read_at = found.read_at
	where q.repo = $1 and q.read_at > coalesce($5::timestamptz, '-infinity'::timestamptz)
		and q.read_at <= $4 and not (` + queueEntryPresentSQL + `)
	order by q.read_at limit 1`

// QueueEntryStart returns the entry's first read, its predecessor's removal (nil for a first
// entry), whether it was found, and whether an unnamed read in that span failed to name this
// member at its head. Positive member evidence remains valid beside unrelated unnamed entries.
// The upper bound is the database read_at that established the run's membership.
func (s *Store) QueueEntryStart(ctx context.Context, repo string, number int, head string, at time.Time) (time.Time, *time.Time, bool, bool, error) {
	var missing time.Time
	var after *time.Time
	err := s.pool.QueryRow(ctx, queueEntryLastAbsenceSQL, repo, number, head, at).Scan(&missing)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil, false, false, err
	}
	if err == nil {
		after = &missing
	}
	var first time.Time
	err = s.pool.QueryRow(ctx, queueEntryFirstPresenceSQL, repo, number, head, at, after).Scan(&first)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil, false, false, nil
	}
	if err != nil {
		return time.Time{}, nil, false, false, err
	}
	var previousEnd *time.Time
	if after != nil {
		var removed time.Time
		err = s.pool.QueryRow(ctx, queueEntryPreviousEndSQL, repo, number, head, first).Scan(&removed)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return time.Time{}, nil, false, false, err
		}
		if err == nil {
			removed = removed.UTC()
			previousEnd = &removed
		}
	}
	var ambiguousAt time.Time
	err = s.pool.QueryRow(ctx, queueEntryAmbiguousSQL, repo, number, head, at, previousEnd).Scan(&ambiguousAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil, false, false, err
	}
	return first.UTC(), previousEnd, true, err == nil, nil
}
