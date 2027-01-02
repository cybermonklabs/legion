package deliveryrank

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// PullRequestRef names a pull request, as dispatchwire/issues declares it.
type PullRequestRef = issues.PullRequestRef

// StackRef names a stack, as dispatchwire/issues declares it.
type StackRef = issues.StackRef

// StackLending is a lent place in a stack, as dispatchwire/issues declares it.
type StackLending = issues.StackLending

func readStackLending(ctx context.Context, tx pgx.Tx, keys []string, readable Readable, closureLimit int) ([]StackLending, *issues.RankUnread, error) {
	rows, err := tx.Query(ctx, `
		with `+readableProjects+`
		select s.lower_issue, s.lender_issue, s.repo, s.lower_pr, s.lender_pr, s.stack_number, s.stack_trunk, s.pass_at
		from merge_window_stack_lending s
		join issues li on li.key = s.lower_issue
		join readable_projects lp on lp.key = li.project_key
		join issues ui on ui.key = s.lender_issue
		join readable_projects up on up.key = ui.project_key
		where s.lower_issue = any($3::text[])
		order by s.lower_issue collate "C", s.repo collate "C", s.lower_pr, s.lender_pr
	`, readable.args(keys)...)
	if err != nil {
		return nil, nil, readFailure(ctx, "read delivery rank stack lending", err)
	}
	defer rows.Close()
	candidates := []StackLending{}
	var lenders []string
	seen := map[string]bool{}
	for rows.Next() {
		var l StackLending
		if err := rows.Scan(&l.Issue, &l.Lender, &l.PullRequest.Repository, &l.PullRequest.Number,
			&l.LenderPullRequest.Number, &l.Stack.Number, &l.Stack.Trunk, &l.PassAt); err != nil {
			return nil, nil, readFailure(ctx, "scan delivery rank stack lending", err)
		}
		l.LenderPullRequest.Repository = l.PullRequest.Repository
		l.Stack.Repository = l.PullRequest.Repository
		l.PassAt = l.PassAt.UTC()
		candidates = append(candidates, l)
		if !seen[l.Lender] {
			lenders = append(lenders, l.Lender)
			seen[l.Lender] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, readFailure(ctx, "read delivery rank stack lending", err)
	}
	rows.Close()
	if len(candidates) == 0 {
		return candidates, nil, nil
	}
	ranks, err := newLoaded().rank(ctx, tx, lenders, readable, closureLimit)
	if err != nil || ranks.Unread != nil {
		return nil, ranks.Unread, err
	}
	lending := candidates[:0]
	for _, candidate := range candidates {
		last := len(lending) - 1
		if last < 0 || lending[last].PullRequest != candidate.PullRequest {
			lending = append(lending, candidate)
		} else if CompareRanked(ranks.ranked[candidate.Lender], ranks.ranked[lending[last].Lender]) == Higher {
			lending[last] = candidate
		}
	}
	return lending, nil, nil
}
