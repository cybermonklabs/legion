package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ItemClaimMarksChannel wakes the immediate repair worker after a marked write commits.
const ItemClaimMarksChannel = "dispatch_item_claim_marks"

// ItemClaimMarksBatch bounds each read of pending items; each item commits independently.
const ItemClaimMarksBatch = 64

// laterItemClaimMarksBatch is how many later marks go before the worker looks for a new one that is not. It is small,
// because someone may be waiting for that one.
const laterItemClaimMarksBatch = 20

// ItemClaimMarksInstalled reports the installed item-maintenance contract at a schema boundary.
func (s *Store) ItemClaimMarksInstalled(ctx context.Context) (bool, error) {
	return itemClaimMarksInstalled(ctx, s.Pool)
}

func itemClaimMarksInstalled(ctx context.Context, q Queryer) (bool, error) {
	var installed bool
	if err := q.QueryRow(ctx, `select exists (select from public.schema_migrations where version = 20261229034000)`).Scan(&installed); err != nil {
		return false, fmt.Errorf("read the installed pull request item mark contract: %w", err)
	}
	return installed, nil
}

type markedPullRequest struct {
	repo   string
	number int
}

// DrainItemClaimMarks settles up to limit committed items, one transaction per item.
// writer restricts the selected items to marks made by that transaction; empty selects all writers.
func (s *Store) DrainItemClaimMarks(ctx context.Context, writer string, limit int) (int, error) {
	if limit < 1 || limit > ItemClaimMarksBatch {
		return 0, fmt.Errorf("settle pull request item marks: batch size must be between 1 and %d", ItemClaimMarksBatch)
	}
	installed, err := s.ItemClaimMarksInstalled(ctx)
	if err != nil || !installed {
		return 0, err
	}
	return s.drainItemClaimMarks(ctx, itemClaimMarksNow, writer, limit)
}

const (
	itemClaimMarksNow = `select repo, number from public.pull_request_item_claim_marks
		where not later and ($1::text = '' or writer_xid = nullif($1, '')::xid8)
		group by repo, number order by min(id) limit $2`
	itemClaimMarksLater = `select repo, number from public.pull_request_item_claim_marks where later order by id limit $1`
)

// drainItemClaimMarks settles the items of query, whose last argument is limit.
func (s *Store) drainItemClaimMarks(ctx context.Context, query string, args ...any) (int, error) {
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("read committed pull request item marks: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (markedPullRequest, error) {
		var item markedPullRequest
		err := row.Scan(&item.repo, &item.number)
		return item, err
	})
	if err != nil {
		return 0, fmt.Errorf("read committed pull request item marks: %w", err)
	}
	for index, item := range items {
		if err := s.settleItemClaim(ctx, item); err != nil {
			return index, err
		}
	}
	return len(items), nil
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

// SettleItemClaimMarks drains committed marks without fill pacing or a completion prerequisite. It leaves the later ones,
// which take minutes after the rename of a large repository, to SettleEveryItemClaimMark.
func (s *Store) SettleItemClaimMarks(ctx context.Context, writer string) error {
	installed, err := s.ItemClaimMarksInstalled(ctx)
	if err != nil || !installed {
		return err
	}
	for {
		taken, err := s.drainItemClaimMarks(ctx, itemClaimMarksNow, writer, ItemClaimMarksBatch)
		if err != nil {
			return err
		}
		if taken < ItemClaimMarksBatch {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// SettleEveryItemClaimMark drains the committed marks and then the later ones, a few at a time, behind each new mark that is
// none.
func (s *Store) SettleEveryItemClaimMark(ctx context.Context) error {
	for {
		if err := s.SettleItemClaimMarks(ctx, ""); err != nil {
			return err
		}
		installed, err := s.ItemClaimMarksInstalled(ctx)
		if err != nil || !installed {
			return err
		}
		taken, err := s.drainItemClaimMarks(ctx, itemClaimMarksLater, laterItemClaimMarksBatch)
		if err != nil || taken == 0 {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}
