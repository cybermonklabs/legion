package refs

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestURLPattern is a pull request's own URL as an issue's external link names it,
// https://github.com/<owner>/<repo>/pull/<n>, with the owner and the name held to GitHub's
// patterns (GitHubOwnerPattern, GitHubNamePattern) and the number to nine digits, so the cast of
// a number a person typed cannot fail. PostgreSQL's and Go's regular expressions read its text
// alike, so a statement matches it in SQL and Go matches it from the same text. The scheme and
// host match without case. A name of `.` or `..` matches it and is no repository; each reader
// refuses those two names.
const PullRequestURLPattern = `^[hH][tT][tT][pP][sS]://[gG][iI][tT][hH][uU][bB]\.[cC][oO][mM]/(` + GitHubOwnerPattern + `)/(` + GitHubNamePattern + `)/pull/([1-9][0-9]{0,8})$`

// projectRepositoriesQuery is IssueRepoTerms over every issue of one project, of every status,
// with the pull requests of those issues: each row a key, a repository in lower case (null where
// an issue resolves to none) and whether the issue's walk ran out of depth. The first arm is each
// issue and the repository it resolves to; the others name no issue, and are each pull request a
// stored row attributes to an issue of the project, of any state (pull_request_heads, every one
// Dispatch has seen, but a pull request of a fork's parent, whose head is another repository's
// (pull_request_head_repository: head_repo, else read_via) and whose own repository the project
// does not own, installed or not; and delivery_pull_requests, the merged ones, but one whose head
// row is such a parent's or whose stored head repository is another), and each one an issue of the
// project links (PullRequestURLPattern).
var projectRepositoriesQuery = `
	with recursive subjects as (select key from issues where project_key = $1), ` + IssueRepoTerms + `
	select i.key, lower(` + IssueRepoResolved + `), ` + IssueRepoTooDeep + `
	from issues i ` + IssueRepoJoin + `
	where i.project_key = $1
	union all
	select '', lower(h.repo), false
	from pull_request_heads h join issues i on i.key = h.issue_key
	where i.project_key = $1 and lower(pull_request_head_repository(h.repo, h.head_repo, h.read_via)) = lower(h.repo)
	union all
	select '', lower(d.repo), false
	from delivery_pull_requests d join issues i on i.key = d.issue_key
	where i.project_key = $1
		and not exists (select from pull_request_heads h where lower(h.repo) = lower(d.repo) and h.number = d.number
			and lower(pull_request_head_repository(h.repo, h.head_repo, h.read_via)) <> lower(h.repo))
		and (d.attribution_head_repo is null or d.attribution_head_repo = '' or lower(d.attribution_head_repo) = lower(d.repo))
	union all
	select '', lower(link.part[1] || '/' || link.part[2]), false
	from issue_external_links l
		join issues i on i.key = l.issue_key
		cross join lateral (select regexp_match(l.url, '` + PullRequestURLPattern + `') as part) link
	where i.project_key = $1 and link.part is not null and link.part[2] not in ('.', '..')`

// ProjectRepositories is every repository an issue of project resolves to, read through q by the
// rule IssueRepository reads one issue by, and every repository of a pull request of those
// issues, attributed to one or linked from one, but a pull request of a fork's parent, whose head
// is the fork's, which the attribution does not add: each in lower case and once, sorted byte by byte,
// and an empty list, never nil, where there is none, as for a key no project has. The pull
// requests are in it because a role is given the repositories of its issue's pull requests, which
// can be another repository than the issue's own, and the broker holds a credential's
// repositories to this list (GET /api/v2/access/projects/{key}/repositories). One issue whose
// chain the walk could not finish makes the whole read an error with no list: a shorter one would
// be a wrong answer about what the project owns.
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
