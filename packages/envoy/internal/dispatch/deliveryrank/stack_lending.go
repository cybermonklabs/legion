package deliveryrank

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// PullRequestRef identifies one pull request in a repository.
type PullRequestRef struct {
	Repository string `json:"repository" nullable:"false"`
	Number     int    `json:"number" nullable:"false"`
}

// StackRef identifies the lender's GitHub stack and its trunk as the completed pass read them.
type StackRef struct {
	Repository string `json:"repository" nullable:"false"`
	Number     int    `json:"number" nullable:"false"`
	Trunk      string `json:"trunk" nullable:"false"`
}

// StackLending names the ready upper layer the caller ranks highest among the stored candidates
// for an open lower pull request. PassAt is the repository's last completed pass's completion
// time, not the read time. This lending changes no across-project order entry.
type StackLending struct {
	Issue             string         `json:"issue" nullable:"false"`
	PullRequest       PullRequestRef `json:"pull_request" nullable:"false"`
	Lender            string         `json:"lender" nullable:"false"`
	LenderPullRequest PullRequestRef `json:"lender_pull_request" nullable:"false"`
	Stack             StackRef       `json:"stack" nullable:"false"`
	PassAt            time.Time      `json:"pass_at" nullable:"false"`
}

// readStackLending reads eligible candidates only where readable covers both issues, then
// chooses one lender per lower pull request by the caller's effective rank in this snapshot.
// A separate rank load preserves the requested issues' explanation graph. Any unread candidate
// rank refuses the whole answer rather than choosing from a partial order.
func readStackLending(ctx context.Context, tx pgx.Tx, keys []string, readable Readable, closureLimit int) ([]StackLending, *Unread, error) {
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
