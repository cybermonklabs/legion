package codegraphsched

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Gap is the CodeGraph side of a GitHub message that the delivery layer lost, let expire or gave
// up (ruling 213 item 4). In one transaction it marks each chain of the affected source due and
// wakes the role (DueChannel), so the next run fetches the branch tip with no person. repositoryID
// names the source by its immutable GitHub repository ID; 0 names every enabled source, for a loss
// whose repository is unknown. Like a push (Pushed), it marks the chains of enabled sources that
// are not authorization-only and whose engine is preparing or active, in the test and the
// production row sets, under both tenant locks. A repository that is no such source marks nothing
// and wakes nothing. It answers the number of chains it marked.
func (a *Admin) Gap(ctx context.Context, repositoryID int64) (int64, error) {
	if repositoryID < 0 {
		return 0, nil
	}
	var count int64
	mark := func(tx pgx.Tx) error {
		for _, test := range [...]bool{false, true} {
			if err := lockTenant(ctx, tx, test); err != nil {
				return err
			}
		}
		result, err := tx.Exec(ctx, `
			update codegraph_chains c set due_version = c.due_version + 1
			from codegraph_sources s, codegraph_engines e
			where (c.test, c.repository_id) = (s.test, s.repository_id) and (c.test, c.engine_hash) = (e.test, e.hash)
			and ($1::bigint = 0 or s.repository_id = $1) and s.enabled and not s.authorization_only
			and e.state in ('active', 'preparing')`, repositoryID)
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
		err := mark(a.tx)
		return count, err
	}
	err := pgx.BeginTxFunc(ctx, a.db, pgx.TxOptions{}, mark)
	return count, err
}
