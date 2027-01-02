package mergebotstore

import (
	"context"
	"time"
)

func (s *Store) ClaimOutcomeStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	return s.claimStep(ctx, repo, "outcome", interval)
}

func (s *Store) claimStep(ctx context.Context, repo, kind string, interval time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `insert into merge_bot_marks (repo, kind, claimed_at) values ($1, $2, now())
		on conflict (repo, kind) do update set claimed_at = excluded.claimed_at
		where merge_bot_marks.claimed_at <= excluded.claimed_at - $3::bigint * interval '1 microsecond'`, repo, kind, interval.Microseconds())
	return tag.RowsAffected() == 1, err
}
