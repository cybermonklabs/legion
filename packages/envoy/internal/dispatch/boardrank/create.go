package boardrank

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

// NewIssueRank answers the rank of a new issue of project: after the project's last issue, or with
// parent, after the parent and its open descendants of the project and before the project's next
// rank above them. Where no key fits between those two ranks (rank.Fits), the new issue takes the
// rank it goes after: the board orders issues of one rank by their creation, so it still stands
// after them and before the next rank, and no other issue's rank changes.
func NewIssueRank(ctx context.Context, q Queryer, project, parent string) (string, error) {
	if parent == "" {
		last, err := readRank(q.QueryRow(ctx, lastStatement, project, ""), "")
		if err != nil {
			return "", fmt.Errorf("read the last rank of project %s: %w", project, err)
		}
		return rank.Between(last, ""), nil
	}
	var after, next string
	if err := q.QueryRow(ctx, `
		with recursive under (key, project_key, status, rank) as (
			select key, project_key, status, rank from issues where parent_key = $1
			union
			select i.key, i.project_key, i.status, i.rank from issues i join under u on i.parent_key = u.key
		), anchor (rank) as materialized (
			select coalesce((
				select max(u.rank) from under u where u.project_key = $2 and u.status <> 'done'
			), p.rank)
			from issues p
			where p.key = $1 and p.project_key = $2
		)
		select a.rank, coalesce((
			select n.rank from issues n
			where n.project_key = $2 and n.rank > a.rank
			order by n.rank
			limit 1
		), '')
		from anchor a
	`, parent, project).Scan(&after, &next); err != nil {
		return "", fmt.Errorf("read the rank under parent %s and of the issue after it: %w", parent, err)
	}
	if !rank.Fits(after, next) {
		return after, nil
	}
	return rank.Between(after, next), nil
}
