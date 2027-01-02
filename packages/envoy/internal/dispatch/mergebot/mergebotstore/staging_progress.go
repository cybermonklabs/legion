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
	var sent, completed, read *time.Time
	var lost int
	var timedOut, started bool
	err := tx.QueryRow(ctx, `select coalesce(s.sha,''),p.sent_at,p.completed_at,p.timed_out is not null,
 (select count(*) from merge_bot_staging_cancels c where c.repo=s.repo and c.staging=s.id and c.n=$3),
 p.build_read_at,
 exists(select from merge_bot_build_journal j where j.repo=s.repo and j.staging=s.id and j.push=$3 and j.kind=any($4))
 from merge_bot_stagings s left join merge_bot_staging_pushes p on p.repo=s.repo and p.staging=s.id and p.n=$3 where s.repo=$1 and s.id=$2`,
		repo, id, expected.Push, mergebot.BuildStartKinds).Scan(&sha, &sent, &completed, &timedOut, &lost, &read, &started)
	if err != nil {
		return false, err
	}
	return !started && sha == expected.SHA && sameTime(sent, expected.SentAt) && sameTime(completed, expected.CompletedAt) &&
		sameTime(read, expected.BuildReadAt) && lost == expected.Lost && timedOut == expected.TimedOut, nil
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

// RecordBuildRead stamps push n of staging id with the database time of a pass whose read of its
// build or its bound GitHub run gave no error, where the staging is in flight with no verdict and n
// is its newest push, sent, whose completion and lost work are not stored. A stamp after the
// completion would move the progress that a stalled end of the completed run compares, and a stamp
// of a replaced or lost push would move what a later loss reads. It first takes the staging's row,
// as a start of a Job does (AppendBuildEvent), so the stamp and a stalled end, which holds the row
// while it compares the stamp (stagingProgressMatches), have one order: the end refuses a stamp that
// committed first, and a stamp that waited for an end that ended the staging stamps nothing. A stamp
// within mergebot.BuildReadStampEvery of the push's last one keeps it.
func (s *Store) RecordBuildRead(ctx context.Context, repo string, id uuid.UUID, n int) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		took, err := lockInFlightStaging(ctx, tx, repo, id, rowLockKeyShare)
		if err != nil || !took {
			return err
		}
		_, err = tx.Exec(ctx, `update merge_bot_staging_pushes p set build_read_at=now()
			from merge_bot_stagings s
			where (p.repo,p.staging,p.n)=($1,$2,$3) and (s.repo,s.id)=(p.repo,p.staging)
			and s.verdict is null and p.sent_at is not null and p.completed_at is null
			and not exists (select from merge_bot_staging_pushes newer where (newer.repo,newer.staging)=(p.repo,p.staging) and newer.n>p.n)
			and not exists (select from merge_bot_staging_cancels c where (c.repo,c.staging,c.n)=(p.repo,p.staging,p.n))
			and (p.build_read_at is null or p.build_read_at <= now() - $4::bigint * interval '1 microsecond')`, repo, id, n, mergebot.BuildReadStampEvery.Microseconds())
		return err
	})
}
