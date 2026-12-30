package store

// RepositoryNameNowSQL is the owner/name that the last stored rename gave the repository with the id that is
// SQL. It gives no name where GitHub answered for the repository under one that no stored rename holds: a rename
// is missing then, and only GitHub knows which name is the last.
func RepositoryNameNowSQL(id string) string {
	return `select last.repository from (
		select repository from public.github_repository_observations
		where source = 'github_delivery' and repository_id = ` + id + `
		order by observed_at desc, source_key desc limit 1
	) last
	where not exists (
		select from public.github_repository_observations answered
		where answered.source = 'repository_authority_rest' and answered.repository_id = ` + id + ` and not exists (
			select from public.github_repository_observations known
			where known.source = 'github_delivery' and known.repository_id = ` + id + `
				and lower(answered.queried_repository) in (lower(known.repository), lower(known.previous_repository))))`
}

// RepositoryIdentitiesSQL is each stored owner/name, in lower case, with the id of the repository that
// GitHub last gave it to. A name can be used again after a rename, so two names are one repository only
// where their ids are equal.
const RepositoryIdentitiesSQL = `select distinct on (named.name) named.name, o.repository_id
	from public.github_repository_observations o
	cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
	where named.name <> ''
	order by named.name, o.last_observed_at desc, o.repository_id desc`
