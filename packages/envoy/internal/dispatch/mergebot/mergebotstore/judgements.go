package mergebotstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func (s *Store) LatestJudgement(ctx context.Context, repo string) (int64, error) {
	var latest int64
	err := s.pool.QueryRow(ctx, `select coalesce((select judgement from merge_bot_judgements where repo = $1), 0)`, repo).Scan(&latest)
	return latest, err
}

func (s *Store) StagingWindowInput(ctx context.Context, repo string) (string, error) {
	var input string
	err := s.pool.QueryRow(ctx, `select coalesce((select coalesce(nullif(pending,''),completed) from merge_window_passes where repo=$1),'')`, repo).Scan(&input)
	return input, err
}

func (s *Store) LandingObservations(ctx context.Context, repo string, numbers []int) (map[int]mergebot.LandingObservation, error) {
	rows, err := s.pool.Query(ctx, `select f.number, f.github_readiness, claim.issue_key, h.head_ref
		from pull_request_window_facts f
		join pull_request_heads h on lower(h.repo)=lower(f.repo) and h.number=f.number and h.head_sha=f.head_sha
		cross join lateral (select merge_bot_claimed_issue(h) as issue_key) claim
		where f.repo=$1 and f.number=any($2::int[]) and f.github_readiness is not null
			and h.state='open' and h.checked_at is not null and claim.issue_key is not null
			and not exists (select from pull_request_link_reads l where l.repo=lower(h.repo) and l.number=h.number)
			and f.github_readiness->>'head'=f.head_sha and f.github_readiness->>'base_ref'=h.base_ref
			and f.closed_head is distinct from f.head_sha and f.draft is not true
			and not exists (select 1 from merge_window_repositories w where w.repo=f.repo
				and w.default_branch=f.github_readiness->>'base_ref'
				and w.base_sha is distinct from f.github_readiness->>'base')`, repo, numbers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int]mergebot.LandingObservation, len(numbers))
	for rows.Next() {
		var number int
		var o mergebot.LandingObservation
		if err := rows.Scan(&number, &o.GitHub, &o.IssueKey, &o.HeadRef); err != nil {
			return nil, err
		}
		out[number] = o
	}
	return out, rows.Err()
}

// CIRecordRevisions is, by head, a digest of what the issue gate reads of Dispatch's CI record of
// repo at that head (mergebot.LandStore): the record as the check selection reads it
// (cievents.Head.Checks), less its stream position, which a commit status alone also moves, and
// the version of repo's CI checks map that names the checks of its runs.
func (s *Store) CIRecordRevisions(ctx context.Context, repo string, heads []string) (map[string]string, error) {
	revisions := make(map[string]string, len(heads))
	if len(heads) == 0 {
		return revisions, nil
	}
	var checksMap string
	if err := s.pool.QueryRow(ctx, `select coalesce((select coalesce(map_id::text,'retired') from ci_check_map_heads where repo=lower($1)),'')`, repo).Scan(&checksMap); err != nil {
		return nil, err
	}
	for _, head := range heads {
		record, err := cievents.Read(ctx, s.pool, repo, head)
		if err != nil {
			return nil, err
		}
		read := record.Checks()
		read.Generation, read.StreamEpoch = 0, 0
		encoded, err := json.Marshal(struct {
			Map    string
			Record cievents.Head
		}{checksMap, read})
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(encoded)
		revisions[head] = hex.EncodeToString(sum[:])
	}
	return revisions, nil
}
