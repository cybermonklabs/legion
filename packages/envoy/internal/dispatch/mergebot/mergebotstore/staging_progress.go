package mergebotstore

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

// sameTime says whether a nullable stored time is at, where a null is the zero time.
func sameTime(stored *time.Time, at time.Time) bool {
	if stored == nil {
		return at.IsZero()
	}
	return stored.Equal(at)
}

// RecordBuildRead stamps push n of staging id, when it is sent, with the database time of a pass
// whose read of its build gave no error. It takes no staging lock: a stalled end compares the stamp
// in its transaction (stagingProgressMatches), so a stamp committed before that read refuses it.
func (s *Store) RecordBuildRead(ctx context.Context, repo string, id uuid.UUID, n int) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_staging_pushes set build_read_at=now() where repo=$1 and staging=$2 and n=$3 and sent_at is not null`, repo, id, n)
	return err
}
