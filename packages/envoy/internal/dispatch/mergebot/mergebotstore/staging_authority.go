package mergebotstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// resultEnding admits a staging's ending (alias s) to the same-group rule of
// LastAuthoritativeStaging and StartStaging: an ending on a result, or a landing that failed
// because the staging commit did not pass the required checks (mergebot.StagingChecksFailed),
// which a staging of the same heads on the same base would only repeat. Any other discard stays
// out, so an operational abort or a held outcome does not hold back ready work. The second arm is
// outside the merge_bot_stagings_authority index, which covers the first.
const resultEnding = `s.ended_at is not null and (s.verdict in ('passed','lands','leaves','splits','conflict')
	or starts_with(s.landing_failure, '` + mergebot.StagingChecksFailed + `'))`

func (s *Store) LastAuthoritativeStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	r, found, err := s.oneStaging(ctx, `where s.repo=$1 and `+resultEnding+` order by s.ended_at desc,s.id desc limit 1`, repo)
	return r.staging, found, err
}
