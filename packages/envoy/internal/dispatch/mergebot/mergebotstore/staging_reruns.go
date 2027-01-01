package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// newestRerunPush names push n of staging id in repo as its newest push, with no lost work stored.
const newestRerunPush = `n=$3 and $3=(select max(p.n) from merge_bot_staging_pushes p where (p.repo,p.staging)=($1,$2))
 and not exists(select from merge_bot_staging_cancels c where (c.repo,c.staging,c.n)=($1,$2,$3))`

// IntendReruns journals runs, the Actions run and attempt behind each failed check of push n of
// staging id, the newest push with run expectRun, at commit, before the bot asks GitHub to run
// their failed jobs once more (spec R5). A push takes one set of reruns: a call for a push that
// holds reruns, or whose lost work is stored, writes nothing and answers false.
func (s *Store) IntendReruns(ctx context.Context, repo string, id uuid.UUID, n int, expectRun int64, commit string, runs []mergebot.GroupRun) (bool, error) {
	if len(runs) == 0 || commit == "" {
		return false, errors.New("a rerun needs a run and the staging commit")
	}
	return s.transition(ctx, repo, id, n, expectRun, func(tx pgx.Tx) (bool, error) {
		var open bool
		if err := tx.QueryRow(ctx, `select not exists(select from merge_bot_staging_reruns r where (r.repo,r.staging,r.n)=($1,$2,$3))
 and not exists(select from merge_bot_staging_cancels c where (c.repo,c.staging,c.n)=($1,$2,$3))`, repo, id, n).Scan(&open); err != nil || !open {
			return false, err
		}
		for _, run := range runs {
			if run.ID <= 0 {
				return false, errors.New("a rerun needs an Actions run")
			}
			if _, err := tx.Exec(ctx, `insert into merge_bot_staging_reruns(repo,staging,n,run,attempt,commit_sha) values($1,$2,$3,$4,$5,$6)`,
				repo, id, n, run.ID, max(run.Attempt, 1), commit); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

// MarkRerunRequested stores that GitHub took the bot's rerun of run, a rerun of push n of staging
// id, the newest push, that the bot had neither asked for nor seen advanced.
func (s *Store) MarkRerunRequested(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	return s.transition(ctx, repo, id, -1, 0, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_reruns set requested_at=now()
 where (repo,staging,run)=($1,$2,$4) and `+newestRerunPush+` and requested_at is null and not advanced and completed_at is null`, repo, id, n, run)
		return tag.RowsAffected() == 1, err
	})
}

// MarkRerunAdvanced stores attempt, newer than the one journaled, as the newer attempt of run, a
// rerun of push n of staging id, the newest push: GitHub already held it when the bot read run
// before it asked, so the bot reads that attempt and does not rerun the run.
func (s *Store) MarkRerunAdvanced(ctx context.Context, repo string, id uuid.UUID, n int, run int64, attempt int) (bool, error) {
	return s.transition(ctx, repo, id, -1, 0, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_reruns set advanced=true,rerun_attempt=$5
 where (repo,staging,run)=($1,$2,$4) and `+newestRerunPush+` and requested_at is null and not advanced and completed_at is null and attempt<$5`,
			repo, id, n, run, attempt)
		return tag.RowsAffected() == 1, err
	})
}

// RecordRerunCompletion stores the end of attempt, newer than the one journaled, of run, a rerun
// of push n of staging id, the newest push, with GitHub's conclusion of that attempt.
func (s *Store) RecordRerunCompletion(ctx context.Context, repo string, id uuid.UUID, n int, run int64, attempt int, conclusion string) (bool, error) {
	return s.transition(ctx, repo, id, -1, 0, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_reruns set rerun_attempt=$5,conclusion=$6,completed_at=now()
 where (repo,staging,run)=($1,$2,$4) and `+newestRerunPush+` and (requested_at is not null or advanced) and completed_at is null and attempt<$5`,
			repo, id, n, run, attempt, conclusion)
		return tag.RowsAffected() == 1, err
	})
}

// PendingRerunFlakes lists each rerun of an ended staging whose newer attempt ended and whose
// flaky tests main's failure document has not taken, oldest staging first.
func (s *Store) PendingRerunFlakes(ctx context.Context, repo string, limit int) ([]mergebot.RerunFlakes, error) {
	rows, err := s.pool.Query(ctx, `select s.id,s.group_id,r.n,coalesce(s.sha,''),s.base_sha,r.run,r.attempt,r.rerun_attempt,coalesce(r.conclusion,'')
 from merge_bot_staging_reruns r join merge_bot_stagings s on (s.repo,s.id)=(r.repo,r.staging)
 where r.repo=$1 and r.completed_at is not null and r.flaky_written_at is null and s.ended_at is not null
 order by s.ended_at,s.id,r.n,r.run limit $2`, repo, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.RerunFlakes, error) {
		f := mergebot.RerunFlakes{Batch: mergebot.MainFailureBatch{Flaky: true}, Rerun: mergebot.GroupRun{Completed: true}}
		b := &f.Batch
		err := row.Scan(&b.Run.Staging, &b.Group, &b.Run.Push, &b.Commit, &b.BaseSHA, &b.Actions.ID, &b.Actions.Attempt, &f.Rerun.Attempt, &f.Rerun.Conclusion)
		f.Rerun.ID, f.Rerun.HeadSHA = b.Actions.ID, b.Commit
		return f, err
	})
}

// AcknowledgeRerunFlakes records once that main's failure document holds the flaky tests of the
// rerun of run after push n of staging id.
func (s *Store) AcknowledgeRerunFlakes(ctx context.Context, repo string, id uuid.UUID, n int, run int64) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_staging_reruns set flaky_written_at=now()
 where (repo,staging,n,run)=($1,$2,$3,$4) and flaky_written_at is null and completed_at is not null`, repo, id, n, run)
	return err
}
