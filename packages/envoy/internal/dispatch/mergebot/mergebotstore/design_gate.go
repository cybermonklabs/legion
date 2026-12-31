package mergebotstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Store) IsLegionPR(ctx context.Context, issue, repo string, number int, headBranch string) (bool, error) {
	return workflowstore.IsLegionPR(ctx, s.pool, issue, repo, number, headBranch)
}

// LegionPullRequests classifies a repository's pull requests from one workflow step read.
func (s *Store) LegionPullRequests(ctx context.Context, repo string, pulls []mergewindow.PullRequest) (map[int]bool, error) {
	legion := make(map[int]bool, len(pulls))
	seen := make(map[string]bool)
	var keys []string
	for _, pr := range pulls {
		issue := pr.Rank.IssueKey
		if workflowstore.IsLegionBranch(issue, pr.StoredHeadRef) {
			legion[pr.Number] = true
		} else if !seen[issue] {
			seen[issue] = true
			keys = append(keys, issue)
		}
	}
	if len(keys) > 0 {
		steps, err := workflowstore.IssuesStepReads(ctx, s.pool, keys)
		if err != nil {
			return nil, err
		}
		for _, pr := range pulls {
			if !legion[pr.Number] {
				legion[pr.Number] = workflowstore.HasProvenDaemonRun(steps[pr.Rank.IssueKey], repo, pr.Number)
			}
		}
	}
	return legion, nil
}

func (s *Store) DesignGate(ctx context.Context, issue string) (open *bool, published, openPresent bool, err error) {
	err = s.pool.QueryRow(ctx, `select open,open_present from design_gate_publications where issue=$1`, issue).Scan(&open, &openPresent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, false, nil
	}
	return open, err == nil, openPresent, err
}
