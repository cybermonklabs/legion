package store

import (
	"slices"
	"strings"
)

type repositoryLink struct {
	rows       string
	project    string
	repository string
	held       string
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
=======
	indexed    bool
>>>>>>> 7d74987e09d8
}

func issueProject(key string) string { return "split_part(" + key + ", '-', 1)" }

func gitHubRepositoryOfLink(url string) string {
	return "substring(lower(" + url + `) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$')`
}

// GitHubItemOfLink is the owner, the name, the kind and the number in the address of a GitHub pull request or issue, as
// owner/name/pull/7, or null.
func GitHubItemOfLink(url string) string {
	return "substring(lower(" + url + `) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$')`
}

// GitHubItemNamed is GitHubItemOfLink without the .git that can end the repository's name, so that every address of one
// pull request or issue gives one text.
func GitHubItemNamed(url string) string {
	return "regexp_replace(" + GitHubItemOfLink(url) + `, '\.git(/(?:issues|pull)/[0-9]+)$', '\1')`
}

// FoundSQL returns the SQL condition that query, which selects one column, finds a row. It reads the whole answer. An EXISTS
// stops at the first row, and the planner expects many rows of a text that it cannot know. So it would read a large table from
// its start until a row comes, which is the whole table where none does.
func FoundSQL(query string) string { return "(array(" + query + ") <> '{}')" }

var (
	repositoryOpenings = []repositoryLink{
		{rows: "public.projects naming_project", project: "naming_project.key", repository: "naming_project.default_repo"},
		{rows: "public.architecture_sources naming_source", project: "naming_source.project_key", repository: "lower(naming_source.repo)"},
		{rows: "public.spec_sources naming_spec", project: "naming_spec.project_key", repository: "lower(naming_spec.repo)"},
		{
			rows: "public.issues naming_issue", project: "naming_issue.project_key", repository: "lower(naming_issue.repo)",
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
			held: "naming_issue.repo is not null",
=======
			held: "naming_issue.repo is not null", indexed: true,
>>>>>>> 7d74987e09d8
		},
	}
	repositoryNamings = append(slices.Clone(repositoryOpenings),
		repositoryLink{
			rows: "public.pull_request_heads naming_head", project: issueProject("naming_head.issue_key"), repository: "lower(naming_head.repo)",
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
			held: "naming_head.issue_key is not null",
		},
		repositoryLink{
			rows: "public.pull_request_heads naming_head", project: issueProject("naming_head.issue_key"), repository: "lower(naming_head.read_via)",
			held: "naming_head.issue_key is not null and naming_head.read_via is not null",
		},
		repositoryLink{
			rows: "public.delivery_pull_requests naming_delivery", project: issueProject("naming_delivery.issue_key"), repository: "lower(naming_delivery.repo)",
			held: "naming_delivery.issue_key is not null",
=======
			held: "naming_head.issue_key is not null", indexed: true,
		},
		repositoryLink{
			rows: "public.pull_request_heads naming_head", project: issueProject("naming_head.issue_key"), repository: "lower(naming_head.read_via)",
			held: "naming_head.issue_key is not null and naming_head.read_via is not null", indexed: true,
		},
		repositoryLink{
			rows: "public.delivery_pull_requests naming_delivery", project: issueProject("naming_delivery.issue_key"), repository: "lower(naming_delivery.repo)",
			held: "naming_delivery.issue_key is not null", indexed: true,
>>>>>>> 7d74987e09d8
		},
		repositoryLink{
			rows: "public.pull_request_closes naming_close", project: issueProject("naming_close.issue_key"), repository: "lower(naming_close.repo)",
			held: `naming_close.closed_at is null and naming_close.dropped_at is null
			and (exists (select from public.pull_request_heads naming_head where naming_head.repo = naming_close.repo and naming_head.number = naming_close.number)
				or exists (select from public.pull_request_heads naming_head where lower(naming_head.repo) = lower(naming_close.repo) and naming_head.number = naming_close.number))`,
		},
		repositoryLink{
			rows: "public.check_results naming_result", project: issueProject("naming_result.check_issue_key"), repository: "lower(naming_result.commit_repo)",
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
			held: "naming_result.commit_repo is not null",
=======
			held: "naming_result.commit_repo is not null", indexed: true,
>>>>>>> 7d74987e09d8
		},
		repositoryLink{
			rows: `public.merge_window_stack_lending naming_stack
			join public.issues naming_lower on naming_lower.key = naming_stack.lower_issue
			join public.issues naming_lender on naming_lender.key = naming_stack.lender_issue
			cross join lateral (values (naming_lower.project_key), (naming_lender.project_key)) naming_endpoint (project)`,
			project: "naming_endpoint.project", repository: "lower(naming_stack.repo)",
		},
		repositoryLink{
			rows:    "public.merge_bot_staging_left naming_left join public.issues naming_issue on naming_issue.key = naming_left.issue_key",
			project: "naming_issue.project_key", repository: "lower(naming_left.repo)", held: "naming_left.told_at is null",
		},
		repositoryLink{
			rows: `public.merge_bot_stagings naming_staging
			cross join lateral jsonb_array_elements(case when jsonb_typeof(naming_staging.members) = 'array' then naming_staging.members else '[]' end) naming_member
			join public.issues naming_issue on naming_issue.key = naming_member -> 'rank' ->> 'issue_key'`,
			project: "naming_issue.project_key", repository: "lower(naming_staging.repo)",
			held: `naming_staging.verdict in ('unknown', 'stalled') and cardinality(naming_staging.told_members) <
				case when jsonb_typeof(naming_staging.members) = 'array' then jsonb_array_length(naming_staging.members) else 0 end
			and not (naming_member ->> 'number')::int = any(naming_staging.told_members)`,
		},
		repositoryLink{
			rows: "public.issue_external_links naming_link", project: issueProject("naming_link.issue_key"), repository: gitHubRepositoryOfLink("naming_link.url"),
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
			held: gitHubRepositoryOfLink("naming_link.url") + " is not null",
=======
			held: gitHubRepositoryOfLink("naming_link.url") + " is not null", indexed: true,
>>>>>>> 7d74987e09d8
		},
	)
)

func (l repositoryLink) where(conditions ...string) string {
	if l.held != "" {
		conditions = append([]string{l.held}, conditions...)
	}
	return " where " + strings.Join(conditions, " and ")
}

func armsOf(links []repositoryLink, arm func(repositoryLink) string) string {
	arms := make([]string, len(links))
	for index, link := range links {
		arms[index] = arm(link)
	}
	return strings.Join(arms, "\n\t\tunion all")
}

func (l repositoryLink) pairs(repositories string) string {
	named := l.repository + " is not null"
	where := l.where(named)
	switch {
	case repositories != "":
		where = l.where(l.repository + " = any((" + repositories + ")::text[])")
	case l.held == named:
		where = l.where()
	}
	return "\n\t\tselect " + l.project + ", " + l.repository + " from " + l.rows + "\n\t\t" + where
}

// RepositoryNamingSQL returns the CTE naming (project, repository): each project beside a repository that it names by
// any live link. repositories is a SQL text[] expression of lower-case names, which can read the query around the CTE;
// "" reads every repository. A name keeps the .git suffix that its row stores.
func RepositoryNamingSQL(repositories string) string {
	return "naming (project, repository) as (" +
		armsOf(repositoryNamings, func(l repositoryLink) string { return l.pairs(repositories) }) + "\n\t)"
}

// RepositoryNamedByHiddenSQL returns the SQL condition that one of the projects hidden names one of names by a live
// link. Both are SQL text[] expressions, which can read the query around the condition; a name is in lower case, once
// without a .git suffix and once with it.
func RepositoryNamedByHiddenSQL(names, hidden string) string {
	links := make([]string, len(repositoryNamings))
	for index, l := range repositoryNamings {
		links[index] = "exists (select from " + l.rows + l.where(l.repository+" = any(("+names+")::text[])", l.project+" = any(("+hidden+")::text[])") + ")"
	}
	return "(" + strings.Join(links, "\n\t\tor ") + ")"
}
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
=======

// RepositoryIdentitiesSQLForNobody is each stored owner/name, in lower case, with the id of the repository that
// GitHub last gave it to. A name can be used again after a rename, so two names are one repository only
// where their ids are equal.
const RepositoryIdentitiesSQLForNobody = `select distinct on (named.name) named.name, o.repository_id
	from public.github_repository_observations o
	cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
	where named.name <> ''
	order by named.name, o.last_observed_at desc, o.repository_id desc`
>>>>>>> 7d74987e09d8
