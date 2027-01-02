set local lock_timeout = '500ms';

create or replace function public.pull_request_items_admission(p_repos text[], p_numbers integer[])
returns table (repo text, number integer, admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan as $$
with viewer as materialized (
	select seen.projects, public.dispatch_projects_cover_all(seen.projects) as every_project, public.dispatch_viewer_open() as open,
		coalesce(current_setting('dispatch.viewer_open', true) in ('true', 'false'), false) as bound
	from (select public.dispatch_viewer_projects() as projects offset 0) seen
), listed as materialized (
	select p.repo as listed_repo, regexp_replace(lower(p.repo), '\.git$', '') as repo, p.number
	from unnest(p_repos, p_numbers) p(repo, number)
), claims as materialized (
	select l.listed_repo, l.repo, l.number, held.*
	from listed l cross join lateral public.pull_request_item_current_claims(l.repo, l.number) held
), named as materialized (
		select r.repo, public.pull_request_repository_named_unseen(r.repo, (select v.projects from viewer v)::text[]) as unseen
		from (select distinct c.repo from claims c where c.words_unread or not c.observed) r
	)
select c.listed_repo, c.number, d.admitted, d.target_project_keys
from claims c cross join viewer v cross join lateral (
with metadata as materialized (
		select coalesce((select array_agg(distinct i.project_key order by i.project_key)
				from unnest(c.issue_keys) k(key)
				join public.issues i on i.key = k.key), '{}'::text[]) as projects,
			c.observed as observed
	), decision as materialized (
		select not (v.bound)
				or not (m.projects <@ coalesce((v.projects)::text[], '{}'::text[]))
				or (c.unread and not (v.every_project))
				or (m.observed and not (v.open) and (not c.own_claimed or c.words_unread))
				or (m.observed and c.words_unread and not (v.every_project) and coalesce((select n.unseen from named n where n.repo = c.repo), true)) as hidden,
			not m.observed and not (v.every_project) and (exists (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(c.repo)::text || '.git/pull/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/pull/' || (c.number)::text end, (c.repo)::text || '.git/issues/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/issues/' || (c.number)::text end])) or coalesce((select n.unseen from named n where n.repo = c.repo), true)) as unknown_kind,
			m.projects
		from metadata m
	)
	select d.hidden, not d.hidden and d.unknown_kind as unobserved_kind,
		case when d.hidden or d.unknown_kind then '{}'::text[]
			when c.unread then array(select key from unnest(array['*']::text[] || d.projects) k(key) order by key collate "C")
			else d.projects end as target_project_keys,
		not d.hidden and not d.unknown_kind as admitted
	from decision d
) d
$$;

drop function public.pull_request_repository_names(text[]);
drop index public.github_repository_observations_names;
delete from public.schema_migrations where version = 20270102101500;
