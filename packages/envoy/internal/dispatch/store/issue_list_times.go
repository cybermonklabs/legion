package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The statements of RefillIssueListTimes, in the order its transaction runs them.
const (
	// issueListTimesLockStatement holds every write of issues back until the refill commits, as the
	// create trigger of migration 20261220171500 does for its fill, so no write lands between the
	// read of issues and the commit, and a write that waited fires the triggers after it.
	issueListTimesLockStatement = `lock table issues in share row exclusive mode`
	// issueListTimesOrphansStatement deletes the rows whose key no issue holds: a delete or a key
	// change of an issue that fired no trigger leaves one, since the foreign key's cascade is a
	// trigger too.
	issueListTimesOrphansStatement = `delete from issue_list_times t where not exists (select from issues i where i.key = t.key)`
	// issueListTimesRefillStatement writes each issue's row again, as the trigger's upsert does:
	// it inserts a missing row and updates one whose times differ, and leaves every other row as it
	// is, so a table that kept up costs a read of both tables and no write.
	issueListTimesRefillStatement = `insert into issue_list_times as t (key, updated_at, closed_at)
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
		if _, err := tx.Exec(ctx, issueListTimesLockStatement); err != nil {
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
