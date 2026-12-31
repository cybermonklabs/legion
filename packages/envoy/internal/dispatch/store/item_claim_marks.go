package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ItemClaimMarksChannel wakes the immediate repair worker after a marked write commits.
const ItemClaimMarksChannel = "dispatch_item_claim_marks"

// ItemClaimMarksBatch bounds each read of pending items; each item commits independently.
const ItemClaimMarksBatch = 64

// ItemClaimMarksInstalled reports the installed item-maintenance contract at a schema boundary.
func (s *Store) ItemClaimMarksInstalled(ctx context.Context) (bool, error) {
	return itemClaimMarksInstalled(ctx, s.Pool)
}

func itemClaimMarksInstalled(ctx context.Context, q Queryer) (bool, error) {
	var installed bool
	if err := q.QueryRow(ctx, `select exists (select from public.schema_migrations where version = 20261229080704)`).Scan(&installed); err != nil {
		return false, fmt.Errorf("read the installed pull request item mark contract: %w", err)
	}
	return installed, nil
}

type markedPullRequest struct {
	repo   string
	number int
	oldest int64
}

// DrainItemClaimMarks settles up to limit committed items, one transaction per item, and reports how many it settled.
// writer restricts the selected items to marks made by that transaction; empty selects all writers.
func (s *Store) DrainItemClaimMarks(ctx context.Context, writer string, limit int) (int, error) {
	if limit < 1 || limit > ItemClaimMarksBatch {
		return 0, fmt.Errorf("settle pull request item marks: batch size must be between 1 and %d", ItemClaimMarksBatch)
	}
	installed, err := s.ItemClaimMarksInstalled(ctx)
	if err != nil || !installed {
		return 0, err
	}
	items, err := s.markedPullRequests(ctx, writer, 0, limit)
	if err != nil {
		return 0, err
	}
	return s.settleItemClaims(ctx, items)
}

func (s *Store) markedPullRequests(ctx context.Context, writer string, after int64, limit int) ([]markedPullRequest, error) {
	rows, err := s.Pool.Query(ctx, `select repo, number, min(id) from public.pull_request_item_claim_marks
		where ($1::text = '' or writer_xid = nullif($1, '')::xid8)
		group by repo, number having min(id) > $2 order by min(id) limit $3`, writer, after, limit)
	if err != nil {
		return nil, fmt.Errorf("read committed pull request item marks: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (markedPullRequest, error) {
		var item markedPullRequest
		err := row.Scan(&item.repo, &item.number, &item.oldest)
		return item, err
	})
	if err != nil {
		return nil, fmt.Errorf("read committed pull request item marks: %w", err)
	}
	return items, nil
}

func (s *Store) settleItemClaims(ctx context.Context, items []markedPullRequest) (int, error) {
	settled := 0
	var failed []error
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return settled, errors.Join(append(failed, err)...)
		}
		if err := s.settleItemClaim(ctx, item); err != nil {
			failed = append(failed, err)
			continue
		}
		settled++
	}
	return settled, errors.Join(failed...)
}

func (s *Store) settleItemClaim(ctx context.Context, item markedPullRequest) error {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackBounded(ctx, tx)
	if err := ExecLockWait(ctx, tx, `select public.settle_pull_request_item_claim_marks($1, $2)`, item.repo, item.number); err != nil {
		return fmt.Errorf("settle pull request item %s#%d: %w", item.repo, item.number, err)
	}
	return tx.Commit(ctx)
}

// SettleItemClaimMarks drains the marks that stand when it begins, without fill pacing or a completion prerequisite. An
// item that cannot be settled keeps its marks and holds up no other; the errors of all of them come back together.
func (s *Store) SettleItemClaimMarks(ctx context.Context, writer string) error {
	installed, err := s.ItemClaimMarksInstalled(ctx)
	if err != nil || !installed {
		return err
	}
	var newest int64
	if err := s.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from public.pull_request_item_claim_marks`).Scan(&newest); err != nil {
		return fmt.Errorf("read the newest pull request item mark: %w", err)
	}
	var failed []error
	for after := int64(0); after < newest; {
		items, err := s.markedPullRequests(ctx, writer, after, ItemClaimMarksBatch)
		if err != nil {
			return errors.Join(append(failed, err)...)
		}
		if _, err := s.settleItemClaims(ctx, items); err != nil {
			failed = append(failed, err)
		}
		if len(items) < ItemClaimMarksBatch || ctx.Err() != nil {
			break
		}
		after = items[len(items)-1].oldest
	}
	return errors.Join(failed...)
}
