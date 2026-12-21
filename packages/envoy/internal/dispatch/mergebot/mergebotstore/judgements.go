package mergebotstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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

func (s *Store) LandingObservations(ctx context.Context, repo string, numbers []int) (map[int]*mergewindow.GitHubReadiness, error) {
	rows, err := s.pool.Query(ctx, `select number, github_readiness from pull_request_window_facts
		where repo=$1 and number=any($2::int[]) and github_readiness is not null
			and github_readiness->>'head'=head_sha and closed_head is distinct from head_sha`, repo, numbers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int]*mergewindow.GitHubReadiness, len(numbers))
	for rows.Next() {
		var number int
		var o *mergewindow.GitHubReadiness
		if err := rows.Scan(&number, &o); err != nil {
			return nil, err
		}
		out[number] = o
	}
	return out, rows.Err()
}
