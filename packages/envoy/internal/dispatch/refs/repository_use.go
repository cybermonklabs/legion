package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RepositoryUse distinguishes an unused repository from one named only by hidden projects.
// Readable means at least one naming project is visible; no naming identity leaves this result.
type RepositoryUse struct{ Used, Readable bool }

// Hidden says that every project naming the repository is hidden from the reader.
func (u RepositoryUse) Hidden() bool { return u.Used && !u.Readable }

const gitHubRepositoryLinkPattern = `^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#\s]+)(?:[/?#\s].*)?$`

func repositoryNamingQuery(restricted bool) string {
	where := func(repository string) string {
		if restricted {
			return " where " + repository + " = any($1)"
		}
		return " where true"
	}
	linkWhere := where("link.part[1] || '/' || link.part[2]")
	if restricted {
		linkWhere += " and strpos(lower(l.url), '/' || ($1::text[])[1]) > 0"
	}
	return `naming (project, repository) as (
		select p.key, p.default_repo from projects p` + where("p.default_repo") + `
		union all
		select s.project_key, lower(s.repo) from architecture_sources s` + where("lower(s.repo)") + `
		union all
		select s.project_key, lower(s.repo) from spec_sources s` + where("lower(s.repo)") + `
		union all
		select i.project_key, lower(i.repo) from issues i` + where("lower(i.repo)") + ` and i.repo is not null
		union all
		select i.project_key, lower(h.repo)
		from pull_request_heads h join issues i on i.key = h.issue_key` + where("lower(h.repo)") + `
		union all
		select i.project_key, lower(h.read_via)
		from pull_request_heads h join issues i on i.key = h.issue_key` + where("lower(h.read_via)") + ` and h.read_via is not null
		union all
		select i.project_key, lower(d.repo)
		from delivery_pull_requests d join issues i on i.key = d.issue_key` + where("lower(d.repo)") + `
		union all
		select i.project_key, lower(c.repo)
		from pull_request_closes c
			join pull_request_heads h on lower(h.repo) = lower(c.repo) and h.number = c.number
			join issues i on i.key = c.issue_key` + where("lower(c.repo)") + ` and c.closed_at is null and c.dropped_at is null
		union all
		select i.project_key, lower(r.commit_repo)
		from check_results r join issues i on i.key = r.check_issue_key` + where("lower(r.commit_repo)") + ` and r.commit_repo is not null
		union all
		select endpoint.project, lower(s.repo)
		from merge_window_stack_lending s
			join issues lower_layer on lower_layer.key = s.lower_issue
			join issues lender on lender.key = s.lender_issue
			cross join lateral (values (lower_layer.project_key), (lender.project_key)) endpoint (project)` + where("lower(s.repo)") + `
		union all
		select i.project_key, lower(l.repo)
		from merge_bot_staging_left l join issues i on i.key = l.issue_key` + where("lower(l.repo)") + ` and l.told_at is null
		union all
		select i.project_key, lower(s.repo)
		from merge_bot_stagings s
			cross join lateral jsonb_array_elements(case when jsonb_typeof(s.members) = 'array' then s.members else '[]' end) m
			join issues i on i.key = m -> 'rank' ->> 'issue_key'` + where("lower(s.repo)") + ` and s.verdict in ('unknown', 'stalled')
			and not (m ->> 'number')::int = any(s.told_members)
		union all
		select i.project_key, link.part[1] || '/' || link.part[2]
		from issue_external_links l
			join issues i on i.key = l.issue_key
			cross join lateral (select regexp_match(lower(l.url), '` + gitHubRepositoryLinkPattern + `') as part offset 0) link` + linkWhere + `
	)`
}

var repositoryUseQuery = `with ` + repositoryNamingQuery(true) + `
	select exists (select from naming), exists (select from naming where project = any($2))`

// ReadRepositoryUse requires complete live-link metadata, not request-filtered naming rows.
func ReadRepositoryUse(ctx context.Context, q store.Queryer, repository string, projects []string) (RepositoryUse, error) {
	owner, name, err := ParseGitHubRepo(repository)
	if err != nil {
		return RepositoryUse{}, err
	}
	full := owner + "/" + name
	var use RepositoryUse
	if err := q.QueryRow(ctx, repositoryUseQuery, []string{full, full + ".git"}, projects).Scan(&use.Used, &use.Readable); err != nil {
		return RepositoryUse{}, fmt.Errorf("read which projects name %s: %w", full, err)
	}
	return use, nil
}

// RepositoryNamesPageLimit bounds the names returned by one background discovery page.
const RepositoryNamesPageLimit = 1000

var repositoryNamesQuery = `with ` + repositoryNamingQuery(false) + `, normalized as (
	select regexp_replace(repository, '\.git$', '') as repository from naming
), valid as (
	select distinct repository collate "C" as repository from normalized
	where repository ~ '^[a-z0-9][a-z0-9_-]{0,38}/[a-z0-9._-]{1,100}$'
		and split_part(repository, '/', 2) not in ('.', '..')
)
select repository from valid where repository > $1 collate "C" order by repository limit $2`

// RepositoryNames returns one exclusive keyset page of normalized names from the admission population.
// A full page requires a later page; this read establishes neither ownership nor reader access.
func RepositoryNames(ctx context.Context, q store.Queryer, after string, limit int) ([]string, error) {
	if limit < 1 || limit > RepositoryNamesPageLimit {
		return nil, fmt.Errorf("repository name page limit must be between 1 and %d", RepositoryNamesPageLimit)
	}
	if after != "" {
		_, _, err := SplitGitHubRepo(after)
		if err != nil || after != strings.ToLower(after) {
			return nil, fmt.Errorf("repository name cursor must be a normalized owner/name")
		}
	}
	rows, err := q.Query(ctx, repositoryNamesQuery, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
