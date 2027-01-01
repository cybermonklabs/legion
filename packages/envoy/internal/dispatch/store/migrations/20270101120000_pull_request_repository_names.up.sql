-- 20270101120000_pull_request_repository_names.up.sql: a pull request keeps its number when its repository is renamed, so the function that a
-- request asks judges it under every stored name of the repository, as the server does.
--
-- No request may read github_repository_observations, so the names come from a function of the owner.
set local lock_timeout = '500ms';

create or replace function public.pull_request_repository_names(p_repo text)
returns table (name text, present boolean)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with identities as materialized (select distinct on (named.name) named.name, o.repository_id
	from public.github_repository_observations o
	cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
	where named.name <> ''
	order by named.name, o.last_observed_at desc, o.repository_id desc
)
select p_repo, true
union all
select other.name, coalesce(other.name = (select lower(last.repository) from (select last.repository from (
		select repository from public.github_repository_observations
		where source = 'github_delivery' and repository_id = other.repository_id
		order by observed_at desc, source_key desc limit 1
	) last
	where not exists (
		select from public.github_repository_observations answered
		where answered.source = 'repository_authority_rest' and answered.repository_id = other.repository_id and not exists (
			select from public.github_repository_observations known
			where known.source = 'github_delivery' and known.repository_id = other.repository_id
				and lower(answered.queried_repository) in (lower(known.repository), lower(known.previous_repository))))) last), true)
from identities asked
join identities other on other.repository_id = asked.repository_id and other.name <> asked.name
where asked.name = p_repo
$$;

create or replace function public.pull_request_items_admission(p_repos text[], p_numbers integer[])
returns table (repo text, number integer, admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan as $$
with viewer as materialized (
	select seen.projects, public.dispatch_projects_cover_all(seen.projects) as every_project, public.dispatch_viewer_open() as open,
		coalesce(current_setting('dispatch.viewer_open', true) in ('true', 'false'), false) as bound
	from (select public.dispatch_viewer_projects() as projects offset 0) seen
), item_listed as materialized (
	select case n.name when r.repo then r.repo else regexp_replace(n.name, '\.git$', '') end as repo, p.number, p.place, n.present
	from (select distinct repo from (
		select regexp_replace(lower(l.repo), '\.git$', '') as repo, l.number, l.place
		from unnest(p_repos, p_numbers) with ordinality l(repo, number, place)
	) p) r
	cross join lateral public.pull_request_repository_names(r.repo) n
	join (
		select regexp_replace(lower(l.repo), '\.git$', '') as repo, l.number, l.place
		from unnest(p_repos, p_numbers) with ordinality l(repo, number, place)
	) p on p.repo = r.repo
), claims as materialized (
	select p.repo, p.number, p.place, p.present, held.*
	from item_listed p cross join lateral public.pull_request_item_current_claims(p.repo, p.number) held
), named as materialized (
	select r.repo, public.pull_request_repository_named_unseen(r.repo, (select v.projects from viewer v)) as unseen
	from (select distinct c.repo from claims c where c.words_unread or not c.observed) r
), judged as materialized (
	select c.place, c.words_unread, c.observed as observed, d.hidden, d.target_project_keys,
		case when d.unobserved_kind and not c.present then exists (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(c.repo)::text || '.git/pull/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/pull/' || (c.number)::text end, (c.repo)::text || '.git/issues/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/issues/' || (c.number)::text end]))
			else d.unobserved_kind end as unobserved_kind
	from claims c cross join viewer v cross join lateral (
with metadata as materialized (
		select coalesce((select array_agg(distinct i.project_key order by i.project_key)
				from unnest(c.issue_keys) k(key)
				join public.issues i on i.key = k.key), '{}'::text[]) as projects,
			c.observed as observed
	), decision as materialized (
		select not v.bound
				or not (m.projects <@ coalesce(v.projects, '{}'::text[]))
				or (c.unread and not v.every_project)
				or (m.observed and not v.open and (not c.own_claimed or c.words_unread))
				or (m.observed and c.words_unread and not v.every_project and coalesce((select n.unseen from named n where n.repo = c.repo), true)) as hidden,
			not m.observed and not v.every_project and (exists (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(c.repo)::text || '.git/pull/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/pull/' || (c.number)::text end, (c.repo)::text || '.git/issues/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/issues/' || (c.number)::text end])) or coalesce((select n.unseen from named n where n.repo = c.repo), true)) as unknown_kind,
			m.projects
		from metadata m
	)
	select d.hidden, not d.hidden and d.unknown_kind as unobserved_kind,
		case when d.hidden or d.unknown_kind then '{}'::text[]
			when c.unread then array['*']::text[] || d.projects
			else d.projects end as target_project_keys
	from decision d
) d
), gathered as materialized (
	select j.place, bool_or(j.hidden) as hidden, bool_or(j.unobserved_kind) as unobserved_kind, bool_or(j.observed) as observed,
		bool_or(j.observed and not j.words_unread) as words_read, bool_or(not j.observed and t.key is not null) as linked_elsewhere,
		array_remove(array_agg(distinct t.key collate "C" order by t.key collate "C"), null) as target_project_keys
	from judged j left join lateral unnest(j.target_project_keys) t(key) on true
	group by j.place
), item_uses as materialized (
	select u.place, u.hidden, not u.hidden and u.unobserved_kind as unobserved_kind,
		u.observed and not u.hidden as observed,
		case when u.hidden or u.unobserved_kind then '{}'::text[]
			when u.every_target and not '*' = any(u.target_project_keys) then array['*']::text[] || u.target_project_keys
			else u.target_project_keys end as target_project_keys
	from (select g.place, g.hidden or g.observed and g.unobserved_kind and not g.words_read as hidden,
			g.unobserved_kind and not g.observed as unobserved_kind, g.observed,
			g.observed and g.linked_elsewhere and not g.words_read as every_target, g.target_project_keys
		from gathered g) u
)
select l.repo, l.number, not (u.hidden or u.unobserved_kind), u.target_project_keys
from item_uses u join unnest(p_repos, p_numbers) with ordinality l(repo, number, place) on l.place = u.place
$$;

revoke all on function public.pull_request_repository_names(text) from public, dispatch_app, dispatch_row_limited;
grant execute on function public.pull_request_repository_names(text) to dispatch_app;
