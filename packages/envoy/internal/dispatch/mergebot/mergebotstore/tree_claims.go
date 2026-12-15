package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ClaimTreeStep paces every pod from the database clock without holding a lease over HTTP. Every
// pod's bot claims the same row, so a claim holds the repository's tree claim key before its
// transaction, and the statement waits for no claim of an earlier build, which takes the row alone
// (store.TryWrite).
func (s *Store) ClaimTreeStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	var claimed bool
	err := s.pool.RunHolding(ctx, pgx.TxOptions{}, []store.HoldStep{store.HoldKeys(treeClaimKey(repo))}, func(tx pgx.Tx) error {
		tag, err := store.TryWrite(ctx, tx, `insert into merge_bot_tree_claims(repo,claimed_at) values($1,clock_timestamp())
 on conflict(repo) do update set claimed_at=excluded.claimed_at
 where merge_bot_tree_claims.claimed_at<=excluded.claimed_at-$2::bigint*interval '1 microsecond'`, repo, interval.Microseconds())
		claimed = tag.RowsAffected() == 1
		return err
	})
	return claimed && err == nil, err
}

// treeClaimKey admits one repository's claims of the tree step (ClaimTreeStep).
func treeClaimKey(repo string) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the merge bot tree claim of " + repo,
		Session: `select pg_advisory_lock(hashtext('merge_bot_tree_claims:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('merge_bot_tree_claims:' || $1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('merge_bot_tree_claims:' || $1))`,
		Args:    []any{repo},
	}
}
