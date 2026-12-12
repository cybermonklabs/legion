package mergebotstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ClaimOutcomeStep atomically inserts or renews a repository's rate claim. Both
// the timestamp and the expiry comparison use the database clock; pod-clock
// offsets cannot grant an extra step. The statement releases its connection
// before the claimant makes any GitHub call. Every pod's bot claims the same row, so a claim holds
// the repository's claim key before its transaction, and the statement does not wait for a claim
// of an earlier build, which takes the row alone (store.TryWrite).
func (s *Store) ClaimOutcomeStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	var claimed bool
	err := s.pool.RunHolding(ctx, pgx.TxOptions{}, []store.HoldStep{store.HoldKeys(outcomeClaimKey(repo))}, func(tx pgx.Tx) error {
		tag, err := store.TryWrite(ctx, tx, `insert into merge_bot_outcome_claims (repo, claimed_at) values ($1, now())
			on conflict (repo) do update set claimed_at = excluded.claimed_at
			where merge_bot_outcome_claims.claimed_at <= excluded.claimed_at - $2::bigint * interval '1 microsecond'`, repo, interval.Microseconds())
		claimed = tag.RowsAffected() == 1
		return err
	})
	return claimed && err == nil, err
}

// outcomeClaimKey admits one repository's claims of the outcome step (ClaimOutcomeStep).
func outcomeClaimKey(repo string) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the merge bot outcome claim of " + repo,
		Session: `select pg_advisory_lock(hashtext('merge_bot_outcome_claims:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('merge_bot_outcome_claims:' || $1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('merge_bot_outcome_claims:' || $1))`,
		Args:    []any{repo},
	}
}
