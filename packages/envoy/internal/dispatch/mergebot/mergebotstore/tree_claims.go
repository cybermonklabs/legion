package mergebotstore

import (
	"context"
	"time"
)

// ClaimTreeStep paces every pod from the database clock without holding a lease over HTTP.
func (s *Store) ClaimTreeStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `insert into merge_bot_tree_claims(repo,claimed_at) values($1,clock_timestamp())
 on conflict(repo) do update set claimed_at=excluded.claimed_at
 where merge_bot_tree_claims.claimed_at<=excluded.claimed_at-$2::bigint*interval '1 microsecond'`, repo, interval.Microseconds())
	return tag.RowsAffected() == 1, err
}
