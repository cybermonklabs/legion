package boardrank

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

// NewIssueRank is the rank of an issue that a write creates in project: the end of the project's board,
// or under a parent of the project, the place right after the last open issue below the parent, else
// after the parent.
func NewIssueRank(ctx context.Context, q Queryer, project, parent string) (string, error) {
	board := boardRanks{q: q, project: project}
	if parent == "" {
		return rank.Place(ctx, board, "", "")
	}
	var after string
	if err := q.QueryRow(ctx, `
		with recursive under (key, project_key, status, rank) as (
			select key, project_key, status, rank from issues where parent_key = $1
			union
			select i.key, i.project_key, i.status, i.rank from issues i join under u on i.parent_key = u.key
		)
		select coalesce((
			select max(u.rank) from under u where u.project_key = $2 and u.status <> 'done'
		), p.rank)
		from issues p
		where p.key = $1 and p.project_key = $2
	`, parent, project).Scan(&after); err != nil {
		return "", fmt.Errorf("read the rank under parent %s: %w", parent, err)
	}
	return rank.Place(ctx, board, after, "")
}
