package mergebotstore

import (
	"context"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// LastAuthoritativeStaging ignores operational aborts and held outcomes. Those
// outcomes cannot suppress ready work through the tested-contents deduplication.
func (s *Store) LastAuthoritativeStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	rows, err := s.stagings(ctx, `where s.repo=$1 and s.ended_at is not null and s.verdict in ('passed','lands','leaves','splits','conflict') order by s.ended_at desc,s.id desc limit 1`, repo)
	if err != nil || len(rows) == 0 {
		return mergebot.Staging{}, false, err
	}
	return rows[0].staging, true, nil
}
