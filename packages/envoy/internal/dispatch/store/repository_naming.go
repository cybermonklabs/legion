package store

import (
	"slices"
	"strings"
)

type repositoryLink struct {
	rows       string // the rows that hold the name, an item of FROM
	project    string // SQL of the project that a row names the repository for
	repository string // SQL of the repository in lower case
	held       string // the condition of a row that counts, "" where each does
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

var (
	repositoryOpenings = []repositoryLink{
		{rows: "public.projects naming_project", project: "naming_project.key", repository: "naming_project.default_repo"},
		{rows: "public.architecture_sources naming_source", project: "naming_source.project_key", repository: "lower(naming_source.repo)"},
		{rows: "public.spec_sources naming_spec", project: "naming_spec.project_key", repository: "lower(naming_spec.repo)"},
		{
			rows: "public.issues naming_issue", project: "naming_issue.project_key", repository: "lower(naming_issue.repo)",
			held: "naming_issue.repo is not null",
		},
	}
	repositoryNamings = append(slices.Clone(repositoryOpenings),
		repositoryLink{
			rows: "public.pull_request_heads naming_head", project: issueProject("naming_head.issue_key"), repository: "lower(naming_head.repo)",
			held: "naming_head.issue_key is not null",
		},
		repositoryLink{
			rows: "public.pull_request_heads naming_head", project: issueProject("naming_head.issue_key"), repository: "lower(naming_head.read_via)",
			held: "naming_head.issue_key is not null and naming_head.read_via is not null",
		},
		repositoryLink{
			rows: "public.delivery_pull_requests naming_delivery", project: issueProject("naming_delivery.issue_key"), repository: "lower(naming_delivery.repo)",
			held: "naming_delivery.issue_key is not null",
		},
		// A close and its head mostly spell the repository alike. The first lookup then spares the second, which reads each
		// head of the repository.
		repositoryLink{
			rows: "public.pull_request_closes naming_close", project: issueProject("naming_close.issue_key"), repository: "lower(naming_close.repo)",
			held: `naming_close.closed_at is null and naming_close.dropped_at is null
			and (exists (select from public.pull_request_heads naming_head where naming_head.repo = naming_close.repo and naming_head.number = naming_close.number)
				or exists (select from public.pull_request_heads naming_head where lower(naming_head.repo) = lower(naming_close.repo) and naming_head.number = naming_close.number))`,
		},
		repositoryLink{
			rows: "public.check_results naming_result", project: issueProject("naming_result.check_issue_key"), repository: "lower(naming_result.commit_repo)",
			held: "naming_result.commit_repo is not null",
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
		// The markers are distinct numbers of members, so the count alone finds a batch with an untold one, by the index
		// merge_bot_stagings_untold_members.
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
			held: gitHubRepositoryOfLink("naming_link.url") + " is not null",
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

const (
	viewerHiddenNamedRepositories = "dispatch_viewer_hidden_named_repositories"
	viewerClosedRepositories      = "dispatch_viewer_closed_repositories"
)
