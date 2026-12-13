package mergebotstore

import (
	"context"
	"time"
)

// ClaimOutcomeStep atomically inserts or renews a repository's rate claim. Both
// the timestamp and the expiry comparison use the database clock; pod-clock
// offsets cannot grant an extra step. The statement releases its connection
// before the claimant makes any GitHub call.
func (s *Store) ClaimOutcomeStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `insert into merge_bot_outcome_claims (repo, claimed_at) values ($1, now())
		on conflict (repo) do update set claimed_at = excluded.claimed_at
		where merge_bot_outcome_claims.claimed_at <= excluded.claimed_at - $2::bigint * interval '1 microsecond'`, repo, interval.Microseconds())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
