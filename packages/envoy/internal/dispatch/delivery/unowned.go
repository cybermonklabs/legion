package delivery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type UnownedIssue struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

const (
	openP0Predicate = `priority = 0 and status <> 'done'`

	doneP0Predicate = `priority = 0 and status = 'done'`

	openP0Rule = `status <> 'done'`

	unownedP0Rule = openP0Rule + ` and claimed_by is null and route is null`
)

var openP0Descent = `with recursive ` + refs.IssueInheritingDescent("p0",
	`c.project_key, c.number, c.title, c.status, c.claimed_by, c.route`,
	openP0Predicate, doneP0Predicate) + `
	`

var (
	unownedP0Query             = openP0Descent + `select key, title from p0 where ` + unownedP0Rule + ` order by project_key, number`
	projectUnownedP0Query      = openP0Descent + `select key, title from p0 where project_key = $1 and ` + unownedP0Rule + ` order by number`
	projectUnownedP0CountQuery = openP0Descent + `select count(*) from p0 where project_key = $1 and ` + unownedP0Rule
)

// ListUnownedP0 is the "P0 issues with no owner" KPI (CONTRACT.md "KPI targets"): every issue of
// project not done whose resolved priority is 0, its own or the one it takes from the nearest
// issue above it that has one, with claimed_by null and route null, in number order, or with
// project empty the same issues of every project, in project then number order (the prototype's
// collector/src/collector/dispatch.py:157-170 unowned_p0, without its fetch of three named
// projects). An issue of project that takes its P0 from an issue of another project is project's.
// The delivery measures read every project's. It follows neither the measures' window nor their
// facets; how many there are is the length of the list. It reads in q, the pool or a transaction
// whose snapshot an answer reads.
func ListUnownedP0(ctx context.Context, q store.Queryer, project string) ([]UnownedIssue, error) {
	query, arguments := unownedP0Query, []any{}
	if project != "" {
		query, arguments = projectUnownedP0Query, []any{project}
	}
	rows, err := q.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := []UnownedIssue{}
	for rows.Next() {
		var issue UnownedIssue
		if err := rows.Scan(&issue.Key, &issue.Title); err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}

// CountUnownedP0 is how many issues ListUnownedP0 lists for project, which names one project,
// counted by the statement rather than read. An empty project counts no issue and answers 0,
// unlike ListUnownedP0's empty project, which lists every project's. Nothing in this tree calls it
// yet: it is here because issues_open_p0's migration (20261117100010) and the plan test of this
// package name its statement.
func CountUnownedP0(ctx context.Context, q store.Queryer, project string) (int, error) {
	var count int
	err := q.QueryRow(ctx, projectUnownedP0CountQuery, project).Scan(&count)
	return count, err
}
