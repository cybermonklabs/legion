package store

const gitHubRepositoryLinkPattern = `^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#\s]+)(?:[/?#\s].*)?$`

// among restricts a name to repositories, a SQL text[] expression. Without one it takes every name that is there.
func among(repository, repositories string) string {
	if repositories == "" {
		return repository + " is not null"
	}
	return repository + " = any((" + repositories + ")::text[])"
}

func repositoryOpeningArms(repositories string) string {
	return `
		select naming_project.key, naming_project.default_repo from public.projects naming_project
		where ` + among("naming_project.default_repo", repositories) + `
		union all
		select naming_source.project_key, lower(naming_source.repo) from public.architecture_sources naming_source
		where ` + among("lower(naming_source.repo)", repositories) + `
		union all
		select naming_spec.project_key, lower(naming_spec.repo) from public.spec_sources naming_spec
		where ` + among("lower(naming_spec.repo)", repositories) + `
		union all
		select naming_issue.project_key, lower(naming_issue.repo) from public.issues naming_issue
		where ` + among("lower(naming_issue.repo)", repositories)
}

// RepositoryOpeningSQL returns the CTE opening (project, repository): each project beside a repository that it holds as
// its default repository, a source or an issue's repository. It reads repositories as RepositoryNamingSQL does.
func RepositoryOpeningSQL(repositories string) string {
	return "opening (project, repository) as (" + repositoryOpeningArms(repositories) + "\n\t)"
}

// RepositoryNamingSQL returns the CTE naming (project, repository): each project beside a repository that it names by
// any live link. repositories is a SQL text[] expression of lower-case names, the first without a .git suffix, which can
// read the query around the CTE; "" reads every repository. A name keeps the .git suffix that its row stores.
func RepositoryNamingSQL(repositories string) string {
	link := among("naming_address.part[1] || '/' || naming_address.part[2]", repositories)
	if repositories != "" {
		link += " and strpos(lower(naming_link.url), '/' || ((" + repositories + ")::text[])[1]) > 0"
	}
	return "naming (project, repository) as (" + repositoryOpeningArms(repositories) + `
		union all
		select naming_issue.project_key, lower(naming_head.repo)
		from public.pull_request_heads naming_head join public.issues naming_issue on naming_issue.key = naming_head.issue_key
		where ` + among("lower(naming_head.repo)", repositories) + `
		union all
		select naming_issue.project_key, lower(naming_head.read_via)
		from public.pull_request_heads naming_head join public.issues naming_issue on naming_issue.key = naming_head.issue_key
		where ` + among("lower(naming_head.read_via)", repositories) + `
		union all
		select naming_issue.project_key, lower(naming_delivery.repo)
		from public.delivery_pull_requests naming_delivery join public.issues naming_issue on naming_issue.key = naming_delivery.issue_key
		where ` + among("lower(naming_delivery.repo)", repositories) + `
		union all
		select naming_issue.project_key, lower(naming_close.repo)
		from public.pull_request_closes naming_close
			join public.pull_request_heads naming_head on lower(naming_head.repo) = lower(naming_close.repo) and naming_head.number = naming_close.number
			join public.issues naming_issue on naming_issue.key = naming_close.issue_key
		where ` + among("lower(naming_close.repo)", repositories) + ` and naming_close.closed_at is null and naming_close.dropped_at is null
		union all
		select naming_issue.project_key, lower(naming_result.commit_repo)
		from public.check_results naming_result join public.issues naming_issue on naming_issue.key = naming_result.check_issue_key
		where ` + among("lower(naming_result.commit_repo)", repositories) + `
		union all
		select naming_endpoint.project, lower(naming_stack.repo)
		from public.merge_window_stack_lending naming_stack
			join public.issues naming_lower on naming_lower.key = naming_stack.lower_issue
			join public.issues naming_lender on naming_lender.key = naming_stack.lender_issue
			cross join lateral (values (naming_lower.project_key), (naming_lender.project_key)) naming_endpoint (project)
		where ` + among("lower(naming_stack.repo)", repositories) + `
		union all
		select naming_issue.project_key, lower(naming_left.repo)
		from public.merge_bot_staging_left naming_left join public.issues naming_issue on naming_issue.key = naming_left.issue_key
		where ` + among("lower(naming_left.repo)", repositories) + ` and naming_left.told_at is null
		union all
		select naming_issue.project_key, lower(naming_staging.repo)
		from public.merge_bot_stagings naming_staging
			cross join lateral jsonb_array_elements(case when jsonb_typeof(naming_staging.members) = 'array' then naming_staging.members else '[]' end) naming_member
			join public.issues naming_issue on naming_issue.key = naming_member -> 'rank' ->> 'issue_key'
		where ` + among("lower(naming_staging.repo)", repositories) + ` and naming_staging.verdict in ('unknown', 'stalled')
			and not (naming_member ->> 'number')::int = any(naming_staging.told_members)
		union all
		select naming_issue.project_key, naming_address.part[1] || '/' || naming_address.part[2]
		from public.issue_external_links naming_link
			join public.issues naming_issue on naming_issue.key = naming_link.issue_key
			cross join lateral (select regexp_match(lower(naming_link.url), '` + gitHubRepositoryLinkPattern + `') as part offset 0) naming_address
		where ` + link + `
	)`
}

const (
	viewerHiddenNamedRepositories = "dispatch_viewer_hidden_named_repositories"
	viewerClosedRepositories      = "dispatch_viewer_closed_repositories"
)

func hiddenNamedRepositories(projects string) string {
	return `
		with ` + RepositoryNamingSQL("") + `
		select distinct regexp_replace(naming.repository, '\.git$', '') from naming
		where (naming.project = any((` + projects + `)::text[])) is not true`
}

func closedRepositories(hiddenNamed, projects string) string {
	return `
		with ` + RepositoryOpeningSQL("") + `
		select named.repository from unnest(` + hiddenNamed + `) named(repository)
		except
		select regexp_replace(opening.repository, '\.git$', '') from opening
		where opening.project = any((` + projects + `)::text[])`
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
	return repositoriesGiven(open, hiddenNamedRepositories(projects))
}

// ClosedRepositoriesSQL returns, as HiddenNamedRepositoriesSQL does, those that no project of projects opens.
func ClosedRepositoriesSQL(projects, open string) string {
	return repositoriesGiven(open, closedRepositories("array("+hiddenNamedRepositories(projects)+")", projects))
}

// viewerRepositoriesSQL renders the owner-run functions that answer both lists for the viewer of the transaction. The
// first test leaves every arm unread for a viewer that neither concerns.
func viewerRepositoriesSQL() string {
	const projects = "select public.dispatch_viewer_projects()"
	function := func(name, repositories string) string {
		signature := "function public." + name + "()"
		return "create " + signature + ` returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
	select case when public.dispatch_viewer_open() and public.dispatch_privacy_active() then array(` + repositories + `
	) else '{}'::text[] end
$$;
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
	return function(viewerHiddenNamedRepositories, hiddenNamedRepositories(projects)) +
		function(viewerClosedRepositories, closedRepositories("public."+viewerHiddenNamedRepositories+"()", projects))
}

func viewerRepositoriesDownSQL() string {
	return "drop function public." + viewerClosedRepositories + "();\ndrop function public." + viewerHiddenNamedRepositories + "();\n"
}
