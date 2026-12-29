package mergebotstore

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func (s *Store) LastAuthoritativeStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	r, found, err := s.oneStaging(ctx, `where s.repo=$1 and s.ended_at is not null and s.verdict in ('passed','lands','leaves','splits','conflict') order by s.ended_at desc,s.id desc limit 1`, repo)
	return r.staging, found, err
}
