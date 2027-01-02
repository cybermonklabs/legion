package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RecordStagingCompletion stores the end of run, the run of push n of staging id. A push whose lost
// work is stored takes no end of its run: a pod that read the run before that store leaves the push
// to its recovery.
func (s *Store) RecordStagingCompletion(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	if run <= 0 {
		return false, errors.New("completion observation needs a selected run")
	}
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes p set completed_at=now() where repo=$1 and staging=$2 and n=$3 and run=$4 and sent_at is not null and completed_at is null
 and not exists(select from merge_bot_staging_cancels c where c.repo=p.repo and c.staging=p.staging and c.n=p.n)`, repo, id, n, run)
		return tag.RowsAffected() == 1, err
	})
}

// RecordStagingTimeout stores the end of run, the run of push n of staging id, with jobs, the jobs
// of it that the jobs read which saw that end confirmed GitHub ended at their time limit. It stores
// a push's timeout once, and keeps a completion time an earlier build stored for the run. A push
// whose lost work is stored takes no timeout: its recovery goes on.
func (s *Store) RecordStagingTimeout(ctx context.Context, repo string, id uuid.UUID, n int, run int64, jobs []string) (bool, error) {
	if run <= 0 || len(jobs) == 0 {
		return false, errors.New("timeout observation needs a selected run and a timed-out job")
	}
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes p set completed_at=coalesce(completed_at,now()),timed_out=$5 where repo=$1 and staging=$2 and n=$3 and run=$4 and sent_at is not null and timed_out is null
 and not exists(select from merge_bot_staging_cancels c where c.repo=p.repo and c.staging=p.staging and c.n=p.n)`, repo, id, n, run, jobs)
		return tag.RowsAffected() == 1, err
	})
}

// RecordStagingWait stamps the database time of a wait at the conclusion of push n's completed run
// for a fact the merge window still owes. The run's verdict budget counts from the later of its
// completion and this stamp (mergebot.StagingStallAfter), so the wait counts against no member. A
// stamp never moves back: a wait whose transaction began before a stored one keeps the stored one.
// A push whose lost work is stored takes no wait: its recovery keeps the budget it has.
func (s *Store) RecordStagingWait(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	if run <= 0 {
		return false, errors.New("a wait at a run's conclusion needs a selected run")
	}
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes p set waited_at=greatest(waited_at,now()) where repo=$1 and staging=$2 and n=$3 and run=$4 and completed_at is not null
 and not exists(select from merge_bot_staging_cancels c where c.repo=p.repo and c.staging=p.staging and c.n=p.n)`, repo, id, n, run)
		return tag.RowsAffected() == 1, err
	})
}
