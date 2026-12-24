package refs

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const PullRequestURLPattern = `^[hH][tT][tT][pP][sS]://[gG][iI][tT][hH][uU][bB]\.[cC][oO][mM]/(` + GitHubOwnerPattern + `)/(` + GitHubNamePattern + `)/pull/([1-9][0-9]{0,8})$`

var projectRepositoriesQuery = `
	with recursive subjects as (select key from issues where project_key = $1), ` + IssueRepoTerms + `
	select i.key, lower(` + IssueRepoResolved + `), ` + IssueRepoTooDeep + `
	from issues i ` + IssueRepoJoin + `
	where i.project_key = $1
	union all
	select '', lower(h.repo), false
	from pull_request_heads h join issues i on i.key = h.issue_key
	where i.project_key = $1 and h.read_via is null
	union all
	select '', lower(d.repo), false
	from delivery_pull_requests d join issues i on i.key = d.issue_key
	where i.project_key = $1
	union all
	select '', lower(link.part[1] || '/' || link.part[2]), false
	from issue_external_links l
		join issues i on i.key = l.issue_key
		cross join lateral (select regexp_match(l.url, '` + PullRequestURLPattern + `') as part) link
	where i.project_key = $1 and link.part is not null and link.part[2] not in ('.', '..')`

func ProjectRepositories(ctx context.Context, q store.Queryer, project string) ([]string, error) {
	rows, err := q.Query(ctx, projectRepositoriesQuery, project)
	if err != nil {
		return nil, fmt.Errorf("read the repositories of %s: %w", project, err)
	}
	repositories := []string{}
	var key string
	var resolved *string
	var tooDeep bool
	_, err = pgx.ForEachRow(rows, []any{&key, &resolved, &tooDeep}, func() error {
		if tooDeep {
			return errIssueRepoTooDeep(key)
		}
		if resolved != nil {
			repositories = append(repositories, *resolved)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the repositories of %s: %w", project, err)
	}
	slices.Sort(repositories)
	return slices.Compact(repositories), nil
}
