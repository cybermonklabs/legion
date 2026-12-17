package mergebotstore

import (
	"context"
	"time"
)

// ClaimTreeStep paces every pod from the database clock without holding a lease over HTTP. The
// claim is decided on merge_bot_marks; the same statement copies a granted claim to
// merge_bot_tree_claims, which the release before this one reads.
func (s *Store) ClaimTreeStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `with claimed as (
 insert into merge_bot_marks(repo,kind,claimed_at) values($1,'tree_claim',clock_timestamp())
 on conflict(repo,kind) do update set claimed_at=excluded.claimed_at
 where merge_bot_marks.claimed_at<=excluded.claimed_at-$2::bigint*interval '1 microsecond'
 returning claimed_at
)
insert into merge_bot_tree_claims(repo,claimed_at) select $1,claimed_at from claimed
 on conflict(repo) do update set claimed_at=excluded.claimed_at`, repo, interval.Microseconds())
	return tag.RowsAffected() == 1, err
}
