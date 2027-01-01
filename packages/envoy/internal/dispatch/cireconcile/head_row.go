package cireconcile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const markHeadQuery = `
	select check_states_owe_ci_pull_request($1, $2)
	from (select w.state, w.head_sha from pull_request_heads w
	      where lower(w.repo) = lower($1) and w.number = $2
	      order by w.repo
	      limit 1) w
	where w.state = 'open' and ($3::text = '' or w.head_sha = $3::text)`

func (r *Reconciler) markPullRequest(ctx context.Context, q execer, repo string, number int, sha string) error {
	if r.Pool == nil {
		return nil
	}
	_, err := q.Exec(ctx, markHeadQuery, repo, number, sha)
	return err
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type winningRow struct {
	repo        string
	state       string
	sha         string
	eventAt     *time.Time
	headVersion pgtype.Int8
	former      bool
}

func (row winningRow) sameHeadVersion(other winningRow) bool {
	return row.repo == other.repo && row.state == other.state && row.sha == other.sha &&
		row.former == other.former && row.headVersion == other.headVersion
}

const authoritativeHeadQuery = `
	select w.repo, w.state, coalesce(w.head_sha, ''), w.event_at, w.ci_head_version,
	  w.state = 'open' and exists (select 1 from pull_request_former_heads f
	          where lower(f.repo) = lower($1) and f.number = $2 and f.head_sha = $3)
	from pull_request_heads w
	where lower(w.repo) = lower($1) and w.number = $2
	order by w.repo
	limit 1`

func authoritativeHead(ctx context.Context, q rowQuerier, repo string, number int, sha string) (winningRow, bool, error) {
	var row winningRow
	err := q.QueryRow(ctx, authoritativeHeadQuery, repo, number, sha).Scan(&row.repo, &row.state, &row.sha, &row.eventAt, &row.headVersion, &row.former)
	if errors.Is(err, pgx.ErrNoRows) {
		return winningRow{}, false, nil
	}
	if err != nil {
		return winningRow{}, false, err
	}
	row.former = row.former && row.sha != sha
	return row, true, nil
}

// headWriteTimeout is the longest that one head's records are written under its lock. A later read writes what is left.
const headWriteTimeout = time.Minute

const headCheckTimeout = 10 * time.Second

func (r *Reconciler) writeUnderHeadLock(ctx context.Context, repo string, number int, sha string, check func(context.Context, pgx.Tx) (bool, error), write func(context.Context)) (wrote bool, err error) {
	limit := cmp.Or(r.headWriteLimit, headWriteTimeout)
	err = r.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "ci-head-records", Subject: store.PullRequestHeadLockArg(repo, number), Hold: headCheckTimeout + limit,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			return delivery.LockPullRequestHead(ctx, tx, repo, number)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			defer func() { _ = rollbackOnItsOwnContext(ctx, tx) }()
			if err := store.AllowIdle(ctx, tx, limit); err != nil {
				return err
			}
			checking, stop := context.WithTimeout(ctx, headCheckTimeout)
			current, err := check(checking, tx)
			stop()
			if err != nil || !current {
				return err
			}
			r.hooks.runAfterHeadLocked(repo, number, sha)
			_ = store.Within(ctx, r.Logger, limit, "the records of a pull request's head", func(ctx context.Context) error {
				write(ctx)
				return ctx.Err()
			})
			if err := rollbackOnItsOwnContext(ctx, tx); err != nil {
				return fmt.Errorf("keep the lock of the pull request's head until the write ended: %w", err)
			}
			wrote = true
			return nil
		},
	})
	return wrote, err
}

const headLockRelease = 2 * time.Second

func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) error {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), headLockRelease)
	defer cancel()
	return tx.Rollback(rollback)
}
