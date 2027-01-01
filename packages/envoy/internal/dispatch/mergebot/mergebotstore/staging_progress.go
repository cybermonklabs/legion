package mergebotstore

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func stagingProgressMatches(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, expected mergebot.StagingProgress) (bool, error) {
	var sha string
	var sent, completed *time.Time
	var lost int
	var timedOut bool
	err := tx.QueryRow(ctx, `select coalesce(s.sha,''),p.sent_at,p.completed_at,p.timed_out is not null,
 (select count(*) from merge_bot_staging_cancels c where c.repo=s.repo and c.staging=s.id and c.n=$3)
 from merge_bot_stagings s left join merge_bot_staging_pushes p on p.repo=s.repo and p.staging=s.id and p.n=$3 where s.repo=$1 and s.id=$2`, repo, id, expected.Push).Scan(&sha, &sent, &completed, &timedOut, &lost)
	if err != nil {
		return false, err
	}
	var sentAt, completedAt time.Time
	if sent != nil {
		sentAt = *sent
	}
	if completed != nil {
		completedAt = *completed
	}
	return sha == expected.SHA && sentAt.Equal(expected.SentAt) && completedAt.Equal(expected.CompletedAt) && lost == expected.Lost && timedOut == expected.TimedOut, nil
}

// RecordBuildRead stamps push n of staging id, when it is sent, with the database time of a pass
// whose read of its build gave no error. It takes no staging lock: a stalled end compares the stamp
// in its transaction (stagingProgressMatches), so a stamp committed before that read refuses it.
func (s *Store) RecordBuildRead(ctx context.Context, repo string, id uuid.UUID, n int) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_staging_pushes set build_read_at=now() where repo=$1 and staging=$2 and n=$3 and sent_at is not null`, repo, id, n)
	return err
}
