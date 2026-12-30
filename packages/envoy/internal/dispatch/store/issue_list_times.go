package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	issueListTimesLockStatement    = `lock table issues in share row exclusive mode`
	issueListTimesOrphansStatement = `delete from issue_list_times t where not exists (select from issues i where i.key = t.key)`
	issueListTimesRefillStatement  = `insert into issue_list_times as t (key, updated_at, closed_at)
select key, updated_at, closed_at from issues
on conflict (key) do update set updated_at = excluded.updated_at, closed_at = excluded.closed_at
  where t.updated_at is distinct from excluded.updated_at or t.closed_at is distinct from excluded.closed_at`
)

// IssueListTimesRefill is what RefillIssueListTimes wrote: the rows it deleted because no issue
// holds their key, and the rows it inserted or updated to an issue's times.
type IssueListTimesRefill struct {
	Deleted int64
	Written int64
}

// RefillIssueListTimes writes issue_list_times again from issues, in one transaction that locks
// out every write of issues. The triggers of migration 20261220171500 keep the table on every
// write that fires them; a write under session_replication_role = replica, or with the triggers of
// issues disabled, fires none and leaves a continued list's time window answering by the old times
// until this runs. It keeps the table, so a continued first page with a window answers throughout.
func (s *Store) RefillIssueListTimes(ctx context.Context) (IssueListTimesRefill, error) {
	var refill IssueListTimesRefill
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := ExecLockWait(ctx, tx, issueListTimesLockStatement); err != nil {
			return fmt.Errorf("lock issues for the refill of issue_list_times: %w", err)
		}
		tag, err := tx.Exec(ctx, issueListTimesOrphansStatement)
		if err != nil {
			return fmt.Errorf("delete the rows of issue_list_times that no issue holds: %w", err)
		}
		refill.Deleted = tag.RowsAffected()
		tag, err = tx.Exec(ctx, issueListTimesRefillStatement)
		if err != nil {
			return fmt.Errorf("write issue_list_times from issues: %w", err)
		}
		refill.Written = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return IssueListTimesRefill{}, err
	}
	return refill, nil
}
