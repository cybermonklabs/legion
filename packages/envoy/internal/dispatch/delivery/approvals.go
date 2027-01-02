package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Approval is a reviewer's approval of a pull request on GitHub. Commit is the commit that they approved.
type Approval struct {
	Reviewer string
	ReviewID int64
	Commit   string
}

// Approvals answers, for each of heads in their order, the approvals that Dispatch holds of the pull request. A reviewer
// whose newest review of it is no approval has none.
func Approvals(ctx context.Context, q store.Queryer, heads []AttributedHead) ([][]Approval, error) {
	repos, numbers := make([]string, len(heads)), make([]int, len(heads))
	for index, head := range heads {
		repos[index], numbers[index] = head.RowRepo(), head.Number
	}
	approvals := make([][]Approval, len(heads))
	rows, err := q.Query(ctx, `
		select newest.place, newest.reviewer, newest.review_id, newest.commit_sha from (
			select distinct on (pull.place, r.reviewer) pull.place, r.reviewer, r.review_id, r.commit_sha, r.state
			from unnest($1::text[], $2::int[]) with ordinality as pull (repo, number, place)
			join pull_request_reviews r on r.repo = any(array[pull.repo, lower(pull.repo)]) and r.number = pull.number
			order by pull.place, r.reviewer, r.submitted_at desc, r.review_id desc, r.state = 'DISMISSED' desc
		) newest where newest.state = 'APPROVED'`, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the approvals of %d pull requests: %w", len(heads), err)
	}
	var place int
	var approval Approval
	if _, err := pgx.ForEachRow(rows, []any{&place, &approval.Reviewer, &approval.ReviewID, &approval.Commit}, func() error {
		approvals[place-1] = append(approvals[place-1], approval)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the approvals of %d pull requests: %w", len(heads), err)
	}
	return approvals, nil
}
