package store

import (
	"cmp"
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const landedCommitsBatch = 64

type landedCommit struct {
	id           int64
	repo, commit string
}

// SettleLandedCommits stamps the rows of each commit that has reached a default branch, one transaction for each commit. It
// answers how many commits it left because a write of theirs was still open or held one of their rows. A commit that fails
// holds up no other: the error names the first and says how many failed.
func (s *Store) SettleLandedCommits(ctx context.Context) (left int, err error) {
	var installed bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from public.schema_migrations where version = $1)`, landedCommitsVersion).Scan(&installed); err != nil || !installed {
		return 0, err
	}
	var after int64
	var failed int
	var first error
	for {
		rows, err := s.Pool.Query(ctx, `select min(id), repo, commit_sha from public.landed_commits where id > $1
			group by repo, commit_sha order by min(id) limit $2`, after, landedCommitsBatch)
		if err != nil {
			return left, fmt.Errorf("read the landed commits: %w", err)
		}
		commits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (landedCommit, error) {
			var landed landedCommit
			err := row.Scan(&landed.id, &landed.repo, &landed.commit)
			return landed, err
		})
		if err != nil {
			return left, fmt.Errorf("read the landed commits: %w", err)
		}
		for _, landed := range commits {
			after = landed.id
			settled, err := s.settleLandedCommit(ctx, landed)
			if err != nil {
				failed, first = failed+1, cmp.Or(first, err)
				if ctx.Err() != nil || failed == landedCommitsBatch {
					return left, landingsFailed(failed, first)
				}
				continue
			}
			if !settled {
				left++
			}
		}
		if len(commits) < landedCommitsBatch {
			return left, landingsFailed(failed, first)
		}
	}
}

func landingsFailed(failed int, first error) error {
	if failed == 0 {
		return nil
	}
	return fmt.Errorf("%d landed commits stay open, the first: %w", failed, first)
}

func (s *Store) settleLandedCommit(ctx context.Context, landed landedCommit) (bool, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer rollbackBounded(ctx, tx)
	settled, err := ExecLockWaitTag(ctx, tx, `select from (select public.settle_landed_commit($1, $2) as settled) done where settled`, landed.repo, landed.commit)
	if err != nil {
		return false, fmt.Errorf("settle the landed commit %s of %s: %w", landed.commit, landed.repo, err)
	}
	return settled.RowsAffected() == 1, tx.Commit(ctx)
}
