package mergebotstore

import (
	"context"
	"time"
)

func (s *Store) ClaimOutcomeStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `insert into merge_bot_outcome_claims (repo, claimed_at) values ($1, now())
		on conflict (repo) do update set claimed_at = excluded.claimed_at
		where merge_bot_outcome_claims.claimed_at <= excluded.claimed_at - $2::bigint * interval '1 microsecond'`, repo, interval.Microseconds())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
