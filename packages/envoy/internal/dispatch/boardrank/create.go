package boardrank

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

// NewIssueRank ranks a new issue of project, under the project's board rank lock (Lock). With no
// parent, which the caller also passes for a parent of another project, it goes after its project's
// last issue. A child goes right after the lowest-ranked open (not done) issue of its parent's
// subtree in the project, else right after the parent, and before the issue that followed that
// place. The walk goes through done issues, so an open issue under a done one still anchors; only
// the anchor skips them. No issue already ranked moves.
//
// Keep this read to one statement: it runs inside create's xid window, which
// TestXidWindowsUnderTheParentStatusRule bounds at 12 statements.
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
	return rank.Between(after, next), nil
}
