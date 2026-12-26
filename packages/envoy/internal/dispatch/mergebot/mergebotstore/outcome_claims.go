package mergebotstore

import (
	"context"
	"time"
)

func (s *Store) ClaimOutcomeStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `insert into merge_bot_marks (repo, kind, claimed_at) values ($1, 'outcome', now())
		on conflict (repo, kind) do update set claimed_at = excluded.claimed_at
		where merge_bot_marks.claimed_at <= excluded.claimed_at - $2::bigint * interval '1 microsecond'`, repo, interval.Microseconds())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
