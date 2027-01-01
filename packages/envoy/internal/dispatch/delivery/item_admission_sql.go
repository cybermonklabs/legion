package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func pullRequestItemDecisionQuery(observed string) string {
	const namedUnseen = `coalesce((select n.unseen from named n where n.repo = c.repo), true)`
	return `with metadata as materialized (
		select coalesce((select array_agg(distinct i.project_key order by i.project_key)
				from unnest(c.issue_keys) k(key)
				join public.issues i on i.key = k.key), '{}'::text[]) as projects,
			` + observed + ` as observed
	), decision as materialized (
		select not v.bound
				or not (m.projects <@ coalesce(v.projects, '{}'::text[]))
				or (c.unread and not v.every_project)
				or (m.observed and not v.open and (not c.own_claimed or c.words_unread))
				or (m.observed and c.words_unread and not v.every_project and ` + namedUnseen + `) as hidden,
			not m.observed and not v.every_project and (exists (` + refs.GitHubItemLinkIssueKeysSQL("c.repo", "c.number") + `) or ` + namedUnseen + `) as unknown_kind,
			m.projects
		from metadata m
	)
	select d.hidden, not d.hidden and d.unknown_kind as unobserved_kind,
		case when d.hidden or d.unknown_kind then '{}'::text[]
			when c.unread then array['*']::text[] || d.projects
			else d.projects end as target_project_keys
	from decision d`
}

// pullRequestItemUsesSQL is the common table expressions that decide the pull requests asked, a relation of their lower-case
// repo, number and place, for viewer, a select of the projects it sees, every_project, open and bound. item_uses has one row
// for each place. A pull request is judged under each stored name of its repository, and what is hidden under one is
// hidden. That a project or an issue names the repository by a former name says nothing of what a pull request is, unless a
// link of that pull request stands under it.
func pullRequestItemUsesSQL(asked, viewer, relations, claims, observed string) string {
	return `viewer as materialized (
	` + viewer + `
), item_listed as materialized (
	select case n.name when r.repo then r.repo else regexp_replace(n.name, '\.git$', '') end as repo, p.number, p.place, n.present
	from (select distinct repo from ` + asked + `) r
	cross join lateral public.pull_request_repository_names(r.repo) n
	join ` + asked + ` on p.repo = r.repo
), ` + relations + `claims as materialized (
	select p.repo, p.number, p.place, p.present, held.*
	from item_listed p cross join lateral ` + claims + ` held
), named as materialized (
	select r.repo, public.pull_request_repository_named_unseen(r.repo, (select v.projects from viewer v)) as unseen
	from (select distinct c.repo from claims c where c.words_unread or not ` + observed + `) r
), judged as materialized (
	select c.place, c.words_unread, ` + observed + ` as observed, d.hidden, d.target_project_keys,
		case when d.unobserved_kind and not c.present then exists (` + refs.GitHubItemLinkIssueKeysSQL("c.repo", "c.number") + `)
			else d.unobserved_kind end as unobserved_kind
	from claims c cross join viewer v cross join lateral (
` + pullRequestItemDecisionQuery(observed) + `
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
)`
}

func pullRequestItemObserved(repo, number, heads, deliveries string) string {
	return `(exists (select from public.pull_request_items i where i.repo = ` + repo + ` and i.number = ` + number + `)
				or exists (select from ` + heads + ` h where regexp_replace(lower(h.repo), '\.git$', '') = ` + repo + ` and h.number = ` + number + `)
				or exists (select from ` + deliveries + ` d where regexp_replace(lower(d.repo), '\.git$', '') = ` + repo + ` and d.number = ` + number + `))`
}

func pullRequestItemAdmissionSQL() string {
	return `create or replace function public.pull_request_repository_named_unseen(p_repo text, p_projects text[]) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
select ` + store.RepositoryNamedByHiddenSQL("array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git']", "unseen.projects") + `
from (select array(select p.key from public.projects p
	where not exists (select from unnest(p_projects) seen(key) where seen.key = p.key)) as projects offset 0) unseen
$$;

create or replace function public.pull_request_item_current_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, observed boolean)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
	return query select i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread, true
		from public.pull_request_items i
		where i.repo = p_repo and i.number = p_number and not i.item_claims_unread
			and not exists (select from public.pull_request_item_claim_marks m where m.repo = i.repo and m.number = i.number);
	if not found then
		return query select c.issue_keys, c.unread, c.own_claimed, c.words_unread,
			` + pullRequestItemObserved("p_repo", "p_number", "public.pull_request_heads", "public.delivery_pull_requests") + `
		from public.pull_request_item_claims(p_repo, p_number) c;
	end if;
end $$;

create or replace function public.pull_request_repository_names(p_repo text)
returns table (name text, present boolean)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with identities as materialized (` + github.RepositoryIdentitiesSQLForNobody + `
)
select p_repo, true
union all
select other.name, coalesce(other.name = (select lower(last.repository) from (` + github.RepositoryNameNowSQLForNobody("other.repository_id") + `) last), true)
from identities asked
join identities other on other.repository_id = asked.repository_id and other.name <> asked.name
where asked.name = p_repo
$$;

create or replace function public.pull_request_items_admission(p_repos text[], p_numbers integer[])
returns table (repo text, number integer, admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan as $$
with ` + pullRequestItemUsesSQL(`(
		select regexp_replace(lower(l.repo), '\.git$', '') as repo, l.number, l.place
		from unnest(p_repos, p_numbers) with ordinality l(repo, number, place)
	) p`, `select seen.projects, public.dispatch_projects_cover_all(seen.projects) as every_project, public.dispatch_viewer_open() as open,
		coalesce(current_setting('dispatch.viewer_open', true) in ('true', 'false'), false) as bound
	from (select public.dispatch_viewer_projects() as projects offset 0) seen`, "", "public.pull_request_item_current_claims(p.repo, p.number)", "c.observed") + `
select l.repo, l.number, not (u.hidden or u.unobserved_kind), u.target_project_keys
from item_uses u join unnest(p_repos, p_numbers) with ordinality l(repo, number, place) on l.place = u.place
$$;

create or replace function public.pull_request_item_admission(p_repo text, p_number integer)
returns table (admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
select a.admitted, a.target_project_keys from public.pull_request_items_admission(array[p_repo], array[p_number]) a
$$;
revoke all on function
	public.pull_request_repository_named_unseen(text, text[]),
	public.pull_request_repository_names(text),
	public.pull_request_item_current_claims(text, integer),
	public.pull_request_items_admission(text[], integer[]),
	public.pull_request_item_admission(text, integer)
from public, dispatch_app, dispatch_row_limited;
grant execute on function
	public.pull_request_repository_names(text),
	public.pull_request_items_admission(text[], integer[]),
	public.pull_request_item_admission(text, integer)
to dispatch_app;
`
}
