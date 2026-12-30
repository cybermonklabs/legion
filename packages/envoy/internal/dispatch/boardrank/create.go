package boardrank

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func NewIssueRank(ctx context.Context, q Queryer, project, parent string) (string, error) {
	if parent == "" {
		last, err := readRank(q.QueryRow(ctx, lastStatement, project, ""), "")
		if err != nil {
			return "", fmt.Errorf("read the last rank of project %s: %w", project, err)
		}
		return rank.Between(last, ""), nil
	}
	var after, next string
	if err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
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
	`, parent, project).Scan(&after, &next)
	}); err != nil {
		return "", fmt.Errorf("read the rank under parent %s and of the issue after it: %w", parent, err)
	}
	return rank.Between(after, next), nil
}
