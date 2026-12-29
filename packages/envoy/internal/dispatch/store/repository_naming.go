package store

import (
	"slices"
	"strings"
)

// repositoryLink is one way in which a project names a repository.
type repositoryLink struct {
	rows       string // the rows that hold the name, an item of FROM
	project    string // SQL of the project that a row names the repository for
	repository string // SQL of the repository in lower case
	held       string // the condition of a row that counts, "" where each does
	// The index of repository and project over the rows that count. A table without one is small, or an index holds the
	// few of its rows that count. The index of a relation of smallTableIndexFiles has no migration of its own.
	index, migration string
}

func (l repositoryLink) tableIndex() tableIndex {
	table, alias, _ := strings.Cut(strings.TrimPrefix(l.rows, "public."), " ")
	column := func(sql string) string { return strings.ReplaceAll(sql, alias+".", "") }
	return tableIndex{
		table, l.index, "((" + column(l.repository) + "), (" + column(l.project) + "))\n    where " + column(l.held),
		"Whether a hidden project names a repository must take one search of public." + table + ", however many rows name it.",
	}
}

// IssueProject is the project of the issue that key names. A key begins with the key of its project
// (issues_key_has_project_prefix), and each column that this reads is a foreign key of issues.
func IssueProject(key string) string { return "split_part(" + key + ", '-', 1)" }

// GitHubRepositoryOfLink is the owner and the name in the address of a GitHub repository or of a page below it, or null.
func GitHubRepositoryOfLink(url string) string {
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
			held: "naming_issue.repo is not null", index: "issues_repo_project", migration: "20261227134623",
		},
	}
	repositoryNamings = append(slices.Clone(repositoryOpenings),
		repositoryLink{
			rows: "public.pull_request_heads naming_head", project: IssueProject("naming_head.issue_key"), repository: "lower(naming_head.repo)",
			held: "naming_head.issue_key is not null", index: "pull_request_heads_repo_project", migration: "20261227134619",
		},
		repositoryLink{
			rows: "public.pull_request_heads naming_head", project: IssueProject("naming_head.issue_key"), repository: "lower(naming_head.read_via)",
			held:  "naming_head.issue_key is not null and naming_head.read_via is not null",
			index: "pull_request_heads_read_via_project", migration: "20261227134620",
		},
		repositoryLink{
			rows: "public.delivery_pull_requests naming_delivery", project: IssueProject("naming_delivery.issue_key"), repository: "lower(naming_delivery.repo)",
			held: "naming_delivery.issue_key is not null", index: "delivery_pull_requests_repo_project",
		},
		// A close and its head mostly spell the repository alike. The first lookup then spares the second, which reads each
		// head of the repository.
		repositoryLink{
			rows: "public.pull_request_closes naming_close", project: IssueProject("naming_close.issue_key"), repository: "lower(naming_close.repo)",
			held: `naming_close.closed_at is null and naming_close.dropped_at is null
			and (exists (select from public.pull_request_heads naming_head where naming_head.repo = naming_close.repo and naming_head.number = naming_close.number)
				or exists (select from public.pull_request_heads naming_head where lower(naming_head.repo) = lower(naming_close.repo) and naming_head.number = naming_close.number))`,
		},
		repositoryLink{
			rows: "public.check_results naming_result", project: IssueProject("naming_result.check_issue_key"), repository: "lower(naming_result.commit_repo)",
			held: "naming_result.commit_repo is not null", index: "check_results_commit_repo_project", migration: "20261227134622",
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
			rows: "public.issue_external_links naming_link", project: IssueProject("naming_link.issue_key"), repository: GitHubRepositoryOfLink("naming_link.url"),
			held:  GitHubRepositoryOfLink("naming_link.url") + " is not null",
			index: "issue_external_links_repository_project", migration: "20261227134624",
		},
	)
)

// where joins the conditions of a row that counts with others.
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

// pairs are the projects beside the repositories that they name by the link, those of repositories alone where it is
// not "". repositories is a SQL text[] expression.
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

// RepositoryOpeningSQL returns the CTE opening (project, repository): each project beside a repository that it holds as
// its default repository, a source or an issue's repository. It reads repositories as RepositoryNamingSQL does.
func RepositoryOpeningSQL(repositories string) string {
	return "opening (project, repository) as (" +
		armsOf(repositoryOpenings, func(l repositoryLink) string { return l.pairs(repositories) }) + "\n\t)"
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

const (
	viewerHiddenNamedRepositories = "dispatch_viewer_hidden_named_repositories"
	viewerClosedRepositories      = "dispatch_viewer_closed_repositories"

	hiddenProjectKeys = "(select hidden.keys from hidden)::text[]"
)

// names are the repositories that a project of hidden names by the link, or one outside hidden where seen is set. Where
// an index holds the rows, one probe finds the next repository and one asks whether such a project names it: a
// repository has tens of thousands of rows, and a table few repositories.
func (l repositoryLink) names(seen bool) string {
	names := l.project + " = any(" + hiddenProjectKeys + ")"
	if seen {
		names = l.project + " <> all(" + hiddenProjectKeys + ")"
	}
	if l.index == "" {
		return "\n\t\tselect " + l.repository + " from " + l.rows + "\n\t\t" + l.where(l.repository+" is not null", names)
	}
	if seen {
		// Most rows are of a seen project, so the planner would read the table from its start until it meets one. Only
		// the index gives this order.
		names += " order by " + l.project
	}
	next := func(after string) string {
		return "select " + l.repository + " from " + l.rows + " where " + l.held + after + " order by " + l.repository + " limit 1"
	}
	return `
		select walked.repository from (
			with recursive walked (repository) as (
				(` + next("") + `)
				union all
				select (` + next(" and "+l.repository+" > walked.repository") + `) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from ` + l.rows + l.where(l.repository+" = walked.repository", names) + ` offset 0)`
}

func hiddenNamingArms() string {
	return armsOf(repositoryNamings, func(l repositoryLink) string { return l.names(false) })
}

func seenOpeningArms() string {
	return armsOf(repositoryOpenings, func(l repositoryLink) string { return l.names(true) })
}

// namedByHidden are the CTEs hidden, the projects outside projects, and named, the repositories that they name. The keys
// are in order because each probe of an index sorts them, which costs little once they are.
func namedByHidden(projects string) string {
	return `
		with hidden as materialized (
			select array(select naming_project.key from public.projects naming_project
				where not exists (select from unnest((` + projects + `)::text[]) seen (key) where seen.key = naming_project.key)
				order by naming_project.key) as keys
		), named (repository) as (
			select distinct regexp_replace(naming.repository, '\.git$', '') from (` + hiddenNamingArms() + `
			) naming (repository)
		)`
}

func hiddenNamedRepositories(projects string) string {
	return namedByHidden(projects) + `
		select named.repository from named`
}

// hiddenOrRenamedRepositories adds to hiddenNamedRepositories each name of a repository whose rename is still being worked
// off. A row under one of its names may be about a pull request that a hidden project names under another, and has no item
// yet that says so.
func hiddenOrRenamedRepositories(projects string) string {
	return hiddenNamedRepositories(projects) + `
		union
		select every.name
		from public.pull_request_item_claim_marks renamed
		cross join lateral public.repository_names_of(renamed.repo) every (name)
		where renamed.number = 0 and cardinality(` + hiddenProjectKeys + `) > 0`
}

func closedRepositories(projects string) string {
	return namedByHidden(projects) + `
		select named.repository from named
		except
		select regexp_replace(opening.repository, '\.git$', '') from (` + seenOpeningArms() + `
		) opening (repository)`
}

// repositoriesGiven are none where the source rule cannot close a repository, so that no arm is read. The naming rows
// of a request's own role leave out those of hidden projects, and a null list there refuses every row that it judges.
func repositoriesGiven(open, repositories string) string {
	return "(select case when not coalesce((" + open + ")::boolean, false) or not public.dispatch_privacy_active() then '{}'::text[]" +
		" when current_user = '" + RequestRole + "' then null::text[] else array(" + repositories + "\n\t) end)"
}

// HiddenNamedRepositoriesSQL returns, as a text[], the repositories that a project outside projects names, for a
// RowSecurityViewer that is no viewer of the transaction. projects is a SQL text[] and open a SQL boolean. The statement
// must run as the owner of the tables.
func HiddenNamedRepositoriesSQL(projects, open string) string {
	return repositoriesGiven(open, hiddenOrRenamedRepositories(projects))
}

// ClosedRepositoriesSQL returns, as HiddenNamedRepositoriesSQL does, those that no project of projects opens.
func ClosedRepositoriesSQL(projects, open string) string {
	return repositoriesGiven(open, closedRepositories(projects))
}

// viewerRepositoriesSQL renders the owner-run functions that answer both lists for the viewer of the transaction. The
// first test leaves every arm unread for a viewer that neither concerns.
func viewerRepositoriesSQL() string {
	function := func(name, repositories string) string {
		signature := "function public." + name + "()"
		return "create " + viewerRepositoriesFunction(name, repositories) + `
revoke all on ` + signature + ` from public, dispatch_row_limited;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on ` + signature + ` from dispatch_reader;
  end if;
end
$$;
grant execute on ` + signature + ` to dispatch_app;
`
	}
	return function(viewerHiddenNamedRepositories, hiddenNamedRepositories(viewerProjects)) +
		function(viewerClosedRepositories, closedRepositories(viewerProjects))
}

const viewerProjects = "select public.dispatch_viewer_projects()"

func viewerRepositoriesFunction(name, repositories string) string {
	return "function public." + name + `() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
	select case when public.dispatch_viewer_open() and public.dispatch_privacy_active() then array(` + repositories + `
	) else '{}'::text[] end
$$;`
}

// ViewerHiddenNamedRepositoriesSQL replaces the function that viewerRepositoriesSQL made before there were kept names.
func ViewerHiddenNamedRepositoriesSQL() string {
	return "create or replace " + viewerRepositoriesFunction(viewerHiddenNamedRepositories, hiddenOrRenamedRepositories(viewerProjects)) + "\n"
}

func viewerRepositoriesDownSQL() string {
	return "drop function public." + viewerClosedRepositories + "();\ndrop function public." + viewerHiddenNamedRepositories + "();\n"
}

// RepositoryLinkIndexMigrations renders the indexes of repository and project whose build must not hold up the writers of
// their relation, and that of the GitHub item of a link, each in a migration of its own.
func RepositoryLinkIndexMigrations() []RowSecurityMigration {
	var migrations []RowSecurityMigration
	concurrent := func(version string, index tableIndex) {
		migrations = append(migrations, RowSecurityMigration{
			Name: version + "_" + index.name,
			Up: "-- pgmigrate:non-transactional\n-- " + index.why + "\ncreate index concurrently if not exists " + index.name +
				"\n    on public." + index.table + " " + index.on + ";\n",
			Down: "drop index concurrently if exists public." + index.name + ";\n",
		})
	}
	for _, link := range repositoryNamings {
		if link.migration != "" {
			concurrent(link.migration, link.tableIndex())
		}
	}
	concurrent("20261227134625", tableIndex{
		"issue_external_links", "issue_external_links_item",
		"((" + GitHubItemOfLink("url") + "))\n    where " + GitHubItemOfLink("url") + " is not null",
		"Each settled pull request asks which issues link it, and must not read every link for that.",
	})
	return migrations
}
