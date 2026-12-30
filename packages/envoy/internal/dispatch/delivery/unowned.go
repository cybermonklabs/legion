package delivery

import (
	"context"
	"strings"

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

// unownedP0Climb is openP0Descent for a reader who may not see every issue. It climbs from the
// issues that the answer may list, since a descent cannot start at a P0 the reader does not see.
var unownedP0Climb = `with recursive subjects as (
		select key from issues where (priority = 0 or priority is null) and ` + unownedP0Rule + `
	), ` + refs.IssuePriorityReadTerms("subjects", "priority_resolved") + `, p0 as (
		select i.project_key, i.number, i.key, i.title, i.status, i.claimed_by, i.route
		from priority_resolved resolved join issues i on i.key = resolved.key
		where resolved.priority = 0
	)
	`

var (
	unownedP0Query             = openP0Descent + `select key, title from p0 where ` + unownedP0Rule + ` order by project_key, number`
	projectUnownedP0Query      = openP0Descent + `select key, title from p0 where project_key = $1 and ` + unownedP0Rule + ` order by number`
	projectUnownedP0CountQuery = openP0Descent + `select count(*) from p0 where project_key = $1 and ` + unownedP0Rule
)

func unownedP0Statement(query string, hidesRows bool) string {
	if hidesRows {
		return unownedP0Climb + strings.TrimPrefix(query, openP0Descent)
	}
	return query
}

// ListUnownedP0 names each issue by its own key and title only, so an issue that inherits P0 from a
// parent the reader cannot see is listed without a word of that parent. hidesRows is such a reader.
func ListUnownedP0(ctx context.Context, q store.Queryer, project string, hidesRows bool) ([]UnownedIssue, error) {
	query, arguments := unownedP0Query, []any{}
	if project != "" {
		query, arguments = projectUnownedP0Query, []any{project}
	}
	rows, err := q.Query(ctx, unownedP0Statement(query, hidesRows), arguments...)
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

func CountUnownedP0(ctx context.Context, q store.Queryer, project string, hidesRows bool) (int, error) {
	var count int
	err := q.QueryRow(ctx, unownedP0Statement(projectUnownedP0CountQuery, hidesRows), project).Scan(&count)
	return count, err
}
