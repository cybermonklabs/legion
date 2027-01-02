package mergebotstore

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func stagingProgressMatches(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, expected mergebot.StagingProgress) (bool, error) {
	var sha string
	var sent, completed, read, ended *time.Time
	var lost int
	var timedOut, started bool
	err := tx.QueryRow(ctx, `select coalesce(s.sha,''),p.sent_at,p.completed_at,p.timed_out is not null,
 (select count(*) from merge_bot_staging_cancels c where c.repo=s.repo and c.staging=s.id and c.n=$3),
 p.build_read_at,
 exists(select from merge_bot_build_journal j where j.repo=s.repo and j.staging=s.id and j.push=$3 and j.kind=any($4)),
 (select j.recorded_at from merge_bot_build_journal j where j.repo=s.repo and j.staging=s.id and j.push=$3 and j.kind='result' order by j.id limit 1)
 from merge_bot_stagings s left join merge_bot_staging_pushes p on p.repo=s.repo and p.staging=s.id and p.n=$3 where s.repo=$1 and s.id=$2`,
		repo, id, expected.Push, mergebot.BuildStartKinds).Scan(&sha, &sent, &completed, &timedOut, &lost, &read, &started, &ended)
	if err != nil {
		return false, err
	}
	same := sha == expected.SHA && sameTime(sent, expected.SentAt) && sameTime(completed, expected.CompletedAt) &&
		lost == expected.Lost && timedOut == expected.TimedOut
	if !expected.BuildEnded.IsZero() {
		return same && sameTime(ended, expected.BuildEnded), nil
	}
	return same && !started && sameTime(read, expected.BuildReadAt), nil
}

const rowLockKeyShare = "key share"

const rowLockNoKeyUpdate = "no key update"

func lockInFlightStaging(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, mode string) (bool, error) {
	tag, err := store.ExecLockWaitTag(ctx, tx, `select from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null for `+mode, repo, id)
	return tag.RowsAffected() > 0, err
}

func sameTime(stored *time.Time, at time.Time) bool {
	if stored == nil {
		return at.IsZero()
	}
	return stored.Equal(at)
}

// RecordBuildRead stamps push n of staging id, when it is sent and the staging is in flight, with
// the database time of a pass whose read of its build gave no error. It first takes the staging's
// row, as a start of a Job does (AppendBuildEvent), so the stamp and a stalled end, which holds the
// row while it compares the stamp (stagingProgressMatches), have one order: the end refuses a stamp
// that committed first, and a stamp that waited for an end that ended the staging stamps nothing.
// A stamp within mergebot.BuildReadStampEvery of the push's last one keeps it.
func (s *Store) RecordBuildRead(ctx context.Context, repo string, id uuid.UUID, n int) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		took, err := lockInFlightStaging(ctx, tx, repo, id, rowLockKeyShare)
		if err != nil || !took {
			return err
		}
		_, err = tx.Exec(ctx, `update merge_bot_staging_pushes set build_read_at=now() where repo=$1 and staging=$2 and n=$3 and sent_at is not null
			and (build_read_at is null or build_read_at <= now() - $4::bigint * interval '1 microsecond')`, repo, id, n, mergebot.BuildReadStampEvery.Microseconds())
		return err
	})
}
