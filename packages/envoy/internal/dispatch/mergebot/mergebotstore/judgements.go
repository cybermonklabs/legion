package mergebotstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// LatestJudgement includes an accepted evaluation even when its group did not change.
func (s *Store) LatestJudgement(ctx context.Context, repo string) (int64, error) {
	var latest int64
	err := s.pool.QueryRow(ctx, `select coalesce((select judgement from merge_bot_judgements where repo = $1), 0)`, repo).Scan(&latest)
	return latest, err
}

// StagingWindowInput follows the window's input while publication is pending,
// then its completed input. Numeric judgement markers order group writes only.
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
