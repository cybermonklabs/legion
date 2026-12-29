package mergebotstore

import (
	"context"
	"time"
)

const queueEntryPresentSQL = `groups @> jsonb_build_array(jsonb_build_object(
	'entries', jsonb_build_array(jsonb_build_object('number', $2::int, 'head', $3::text))))`

const queueReadUnnamedSQL = `jsonb_path_exists(groups, '$[*].entries[*] ? (!exists(@.number) || @.number == null || @.number == 0 || !exists(@.head) || @.head == null || @.head == "")')`

const queueEntryAbsentSQL = `not (` + queueEntryPresentSQL + `) and not (` + queueReadUnnamedSQL + `)`

const queueEntryLastAbsenceSQL = `select read_at from merge_bot_queue_reads
	where repo = $1` + admitted + ` and read_at <= $4 and ` + queueEntryAbsentSQL + `
	order by read_at desc limit 1`

const queueEntryFirstPresenceSQL = `select read_at from merge_bot_queue_reads
	where repo = $1` + admitted + ` and read_at > coalesce($5::timestamptz, '-infinity'::timestamptz)
		and read_at <= $4 and ` + queueEntryPresentSQL + `
	order by read_at limit 1`

const queueEntryPreviousEndSQL = `select read_at from merge_bot_queue_reads
	where repo = $1` + admitted + ` and read_at < $4 and ` + queueEntryAbsentSQL + `
		and read_at > (
			select read_at from merge_bot_queue_reads
			where repo = $1` + admitted + ` and read_at < $4 and ` + queueEntryPresentSQL + `
			order by read_at desc limit 1)
	order by read_at limit 1`

const queueEntryAmbiguousSQL = `select read_at from merge_bot_queue_reads
	where repo = $1` + admitted + ` and read_at > coalesce($5::timestamptz, '-infinity'::timestamptz)
		and read_at <= $4 and ` + queueReadUnnamedSQL + ` and not (` + queueEntryPresentSQL + `)
	order by read_at limit 1`

func (s *Store) QueueEntryStart(ctx context.Context, repo string, number int, head string, at time.Time) (time.Time, *time.Time, bool, bool, error) {
	var after *time.Time
	missing, found, err := s.readQueueReadTime(ctx, repo, queueEntryLastAbsenceSQL, repo, number, head, at)
	if err != nil {
		return time.Time{}, nil, false, false, err
	}
	if found {
		after = &missing
	}
	first, found, err := s.readQueueReadTime(ctx, repo, queueEntryFirstPresenceSQL, repo, number, head, at, after)
	if err != nil || !found {
		return time.Time{}, nil, false, false, err
	}
	var previousEnd *time.Time
	if after != nil {
		removed, found, err := s.readQueueReadTime(ctx, repo, queueEntryPreviousEndSQL, repo, number, head, first)
		if err != nil {
			return time.Time{}, nil, false, false, err
		}
		if found {
			removed = removed.UTC()
			previousEnd = &removed
		}
	}
	_, ambiguous, err := s.readQueueReadTime(ctx, repo, queueEntryAmbiguousSQL, repo, number, head, at, previousEnd)
	if err != nil {
		return time.Time{}, nil, false, false, err
	}
	return first.UTC(), previousEnd, true, ambiguous, nil
}
