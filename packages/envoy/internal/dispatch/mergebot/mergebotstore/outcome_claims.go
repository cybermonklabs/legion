package mergebotstore

import (
	"context"
	"time"
)

// ClaimOutcomeStep atomically inserts or renews a repository's rate claim. Both
// the timestamp and the expiry comparison use the database clock; pod-clock
// offsets cannot grant an extra step. The statement releases its connection
// before the claimant makes any GitHub call. The claim is decided on
// merge_bot_marks; the same statement copies a granted claim to
// merge_bot_outcome_claims, which the release before this one reads.
func (s *Store) ClaimOutcomeStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `with claimed as (
		insert into merge_bot_marks (repo, kind, claimed_at) values ($1, 'outcome_claim', now())
		on conflict (repo, kind) do update set claimed_at = excluded.claimed_at
		where merge_bot_marks.claimed_at <= excluded.claimed_at - $2::bigint * interval '1 microsecond'
		returning claimed_at
	)
	insert into merge_bot_outcome_claims (repo, claimed_at) select $1, claimed_at - interval '1 second' from claimed -- CONTROL M-k: the copied claim's time shifted
	on conflict (repo) do update set claimed_at = excluded.claimed_at`, repo, interval.Microseconds())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
