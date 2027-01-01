package codegraphsched

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// DefaultBranchChanged is the CodeGraph side of GitHub's `repository` `edited` event that changes a
// repository's default branch from from to to (ruling 213 item 5). The immutable repository ID
// names the source. In one transaction, under both tenant locks, it sets the default branch of
// each enabled source of that ID that is not authorization-only, in the test and the production row
// sets, to to; where the branch changes it clears the push recorded on the old branch, whose commit
// and time would misstate the new branch's lag, and enqueues the new source list. It marks each
// chain of those sources due and wakes the role (DueChannel), so the next run fetches the new
// branch's tip with no push, and later pushes of to mark the chains (Pushed). A redelivery marks
// the chains due again and changes nothing else. from names the branch GitHub changed from; the
// write does not depend on it, so a change whose earlier change was lost still lands. A repository
// that is no such source, or a to that is no literal branch name, changes nothing and wakes
// nothing. It answers the number of chains it marked.
func (a *Admin) DefaultBranchChanged(ctx context.Context, repositoryID int64, from, to string) (int64, error) {
	if repositoryID <= 0 || !literalBranch(to) {
		return 0, nil
	}
	var count int64
	change := func(tx pgx.Tx) error {
		for _, test := range [...]bool{false, true} {
			if err := lockTenant(ctx, tx, test); err != nil {
				return err
			}
		}
		for _, test := range [...]bool{false, true} {
			changed, err := tx.Exec(ctx, `
				update codegraph_sources set default_branch = $3, pushed_commit = null, pushed_at = null
				where test = $1 and repository_id = $2 and enabled and not authorization_only and default_branch <> $3`,
				test, repositoryID, to)
			if err != nil {
				return err
			}
			if changed.RowsAffected() > 0 {
				if err := enqueueList(ctx, tx, test, a.now()); err != nil {
					return err
				}
			}
		}
		result, err := tx.Exec(ctx, `
			update codegraph_chains c set due_version = c.due_version + 1
			from codegraph_sources s, codegraph_engines e
			where (c.test, c.repository_id) = (s.test, s.repository_id) and (c.test, c.engine_hash) = (e.test, e.hash)
			and s.repository_id = $1 and s.default_branch = $2 and s.enabled and not s.authorization_only
			and e.state in ('active', 'preparing')`, repositoryID, to)
		if err != nil {
			return err
		}
		count = result.RowsAffected()
		if count == 0 {
			return nil
		}
		return notifyDue(ctx, tx)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if a.tx != nil {
		err := change(a.tx)
		return count, err
	}
	err := pgx.BeginTxFunc(ctx, a.db, pgx.TxOptions{}, change)
	return count, err
}
