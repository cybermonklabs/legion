package mergebotstore

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// stagingProgressMatches says whether staging id still holds expected, in the transaction of its
// stalled end, which holds the staging's row (transition). It also refuses where the push's build
// journal holds a start of a Job (mergebot.BuildStartKinds). A start of a Job of a staging in flight
// waits for the staging's row (AppendBuildEvent), so one written before this read is in it, and one
// written after the end is written after the staging ended.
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

// rowLockKeyShare is the row lock that a start of a Job and a read stamp take on the row of their
// staging in flight (lockInFlightStaging): it waits for a stalled end's FOR UPDATE (transition) and
// for no other start or stamp.
const rowLockKeyShare = "key share"

// lockInFlightStaging takes the row of staging id of repo, while the staging is in flight, in tx with
// the row lock mode, and answers whether it took it. The take waits for a holder past the role's
// default statement_timeout (store.ExecLockWaitTag): a stalled end holds the row for its whole
// transaction.
func lockInFlightStaging(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, mode string) (bool, error) {
	tag, err := store.ExecLockWaitTag(ctx, tx, `select from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null for `+mode, repo, id)
	return tag.RowsAffected() > 0, err
}

// sameTime says whether a nullable stored time is at, where a null is the zero time.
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
