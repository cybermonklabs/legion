//go:build testhooks

package store

const (
	viewerHiddenNamedRepositories = "dispatch_viewer_hidden_named_repositories"
	viewerClosedRepositories      = "dispatch_viewer_closed_repositories"

	hiddenProjectKeys = "(select hidden.keys from hidden)::text[]"
)

// names selects the repositories that a project of hidden names by the link, or one outside hidden where seen is set. Over an
// index it takes one search for the next repository and one for a project that names it: a repository has tens of thousands of
// rows, and a table few repositories.
func (l repositoryLink) names(seen bool) string {
	names := l.project + " = any(" + hiddenProjectKeys + ")"
	if seen {
		names = l.project + " <> all(" + hiddenProjectKeys + ")"
	}
	if !l.indexed {
		return "\n\t\tselect " + l.repository + " from " + l.rows + "\n\t\t" + l.where(l.repository+" is not null", names)
	}
	if seen {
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

// everyNameOf selects, in lower case and without a .git suffix, each name that links give a repository and each other name
// that GitHub gave the same one: a row keeps the name that it was stored with.
func everyNameOf(links []repositoryLink, seen bool) string {
	return `
			select distinct regexp_replace(coalesce(known.name, given.name), '\.git$', '') from (
				select distinct regexp_replace(repository, '\.git$', '') as name from (` +
		armsOf(links, func(l repositoryLink) string { return l.names(seen) }) + `
				) linked (repository)
			) given left join lateral (
				select other.name from repository_identities asked join repository_identities other on other.repository_id = asked.repository_id
				where asked.name = given.name
			) known on true`
}

func repositoriesOfHidden(selected string) string {
	return `
		with hidden as materialized (
			select array(select naming_project.key from public.projects naming_project
				where not exists (select from unnest((select public.dispatch_viewer_projects())::text[]) seen (key) where seen.key = naming_project.key)
				order by naming_project.key) as keys
		), repository_identities as materialized (` + RepositoryIdentitiesSQLForNobody + `
		)` + selected
}

// repositoryListsSQL renders the two functions by which the source rule of a row finds the repositories of a viewer: those
// that a project hidden from the viewer names, and of these the ones that no project of theirs opens. Both are empty while
// nothing is private, and for a limited member, whom the source rule admits to no row by its repository.
func repositoryListsSQL() string {
	list := func(name, repositories string) string {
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
	named := everyNameOf(repositoryNamings, false)
	return "-- Two functions of the owner answer which repositories the source rule closes to a viewer.\n" +
		list(viewerHiddenNamedRepositories, repositoriesOfHidden(named)) +
		list(viewerClosedRepositories, repositoriesOfHidden(named+`
		except`+everyNameOf(repositoryOpenings, true)))
}

func repositoryListsDownSQL() string {
	return "drop function public." + viewerClosedRepositories + "();\ndrop function public." + viewerHiddenNamedRepositories + "();\n"
}
