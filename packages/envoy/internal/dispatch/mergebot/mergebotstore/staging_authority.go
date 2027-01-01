package mergebotstore

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

const stagingResultVerdicts = `('passed','lands','leaves','splits','conflict')`

const stagingResult = `s.ended_at is not null and s.verdict in ` + stagingResultVerdicts + ` and (s.verdict<>'splits' or not exists (
 select 1 from merge_bot_stagings x where x.repo=s.repo and x.ended_at is not null and (x.ended_at,x.id)>(s.ended_at,s.id)
 and x.verdict not in ` + stagingResultVerdicts + ` and exists (select 1 from jsonb_array_elements(s.members) m
 where x.members @> jsonb_build_array(jsonb_build_object('number',m->'number','head',m->'head')))))`

// LastAuthoritativeStaging is repo's latest staging that ended on a result. A split stops being
// one once a later staging of one of its members, at the same head, ended without a result, as a
// half does after three cancels: that member was never tested apart, so the split no longer stands
// for the members at its base, and they can be staged there again.
func (s *Store) LastAuthoritativeStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	r, found, err := s.oneStaging(ctx, `where s.repo=$1 and `+stagingResult+` order by s.ended_at desc,s.id desc limit 1`, repo)
	return r.staging, found, err
}
