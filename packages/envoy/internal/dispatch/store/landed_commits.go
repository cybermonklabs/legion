package store

import (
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
// answers how many commits it left because a write of theirs was still open or held one of their rows.
func (s *Store) SettleLandedCommits(ctx context.Context) (left int, err error) {
	var installed bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from public.schema_migrations where version = $1)`, landedCommitsVersion).Scan(&installed); err != nil || !installed {
		return 0, err
	}
	var after int64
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
			settled, err := s.settleLandedCommit(ctx, landed)
			if err != nil {
				return left, err
			}
			if !settled {
				left++
			}
			after = landed.id
		}
		if len(commits) < landedCommitsBatch {
			return left, nil
		}
	}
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
