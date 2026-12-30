package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func pullRequestItemDecisionQuery(observed, projects, everyProject, open, bound string) string {
	const namedUnseen = `coalesce((select n.unseen from named n where n.repo = c.repo), true)`
	return `with metadata as materialized (
		select coalesce((select array_agg(distinct i.project_key order by i.project_key)
				from unnest(c.issue_keys) k(key)
				join public.issues i on i.key = k.key), '{}'::text[]) as projects,
			` + observed + ` as observed
	), decision as materialized (
		select not (` + bound + `)
				or not (m.projects <@ coalesce((` + projects + `)::text[], '{}'::text[]))
				or (c.unread and not (` + everyProject + `))
				or (m.observed and not (` + open + `) and (not c.own_claimed or c.words_unread))
				or (m.observed and c.words_unread and not (` + everyProject + `) and ` + namedUnseen + `) as hidden,
			not m.observed and not (` + everyProject + `) and (exists (` + refs.GitHubItemLinkIssueKeysSQL("c.repo", "c.number") + `) or ` + namedUnseen + `) as unknown_kind,
			m.projects
		from metadata m
	)
	select d.hidden, not d.hidden and d.unknown_kind as unobserved_kind,
		case when d.hidden or d.unknown_kind then '{}'::text[]
			when c.unread then array(select key from unnest(array['*']::text[] || d.projects) k(key) order by key collate "C")
			else d.projects end as target_project_keys,
		not d.hidden and not d.unknown_kind as admitted
	from decision d`
}

func pullRequestItemNamedSQL(observed, projects string) string {
	return `named as materialized (
		select r.repo, public.pull_request_repository_named_unseen(r.repo, (` + projects + `)::text[]) as unseen
		from (select distinct c.repo from claims c where c.words_unread or not ` + observed + `) r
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
declare
	v_stored boolean := false;
begin
	if not exists (select from public.pull_request_item_renames) or not public.pull_request_item_renamed(p_repo, p_number) then
		return query select i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread, true
			from public.pull_request_items i
			where i.repo = p_repo and i.number = p_number and not i.item_claims_unread
				and not exists (select from public.pull_request_item_claim_marks m where m.repo = i.repo and m.number = i.number);
		v_stored := found;
	end if;
	if not v_stored then
		return query select c.issue_keys, c.unread, c.own_claimed, c.words_unread,
			` + pullRequestItemObserved("p_repo", "p_number", "public.pull_request_heads", "public.delivery_pull_requests") + `
		from public.pull_request_item_claims(p_repo, p_number) c;
	end if;
end $$;

create or replace function public.pull_request_items_admission(p_repos text[], p_numbers integer[])
returns table (repo text, number integer, admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan as $$
with viewer as materialized (
	select seen.projects, public.dispatch_projects_cover_all(seen.projects) as every_project, public.dispatch_viewer_open() as open,
		coalesce(current_setting('dispatch.viewer_open', true) in ('true', 'false'), false) as bound
	from (select public.dispatch_viewer_projects() as projects offset 0) seen
), asked as materialized (
	select p.place, p.repo as listed_repo, regexp_replace(lower(p.repo), '\.git$', '') as repo, p.number
	from unnest(p_repos, p_numbers) with ordinality p(repo, number, place)
), spelled as materialized (
	select a.repo, named.name, named.present
	from (select distinct repo from asked) a cross join lateral public.pull_request_repository_names(a.repo) named
), claims as materialized (
	select a.place, a.listed_repo, s.name as repo, s.present, a.number, held.*
	from asked a join spelled s on s.repo = a.repo
	cross join lateral public.pull_request_item_current_claims(s.name, a.number) held
), ` + pullRequestItemNamedSQL("c.observed", "select v.projects from viewer v") + `, judged as materialized (
	select c.place, c.listed_repo, c.number, c.observed, c.observed and not c.words_unread as words_read, d.hidden,
		case when d.unobserved_kind and not c.present then exists (` + refs.GitHubItemLinkIssueKeysSQL("c.repo", "c.number") + `)
			else d.unobserved_kind end as unknown_kind,
		d.target_project_keys
	from claims c cross join viewer v cross join lateral (
` + pullRequestItemDecisionQuery("c.observed", "v.projects", "v.every_project", "v.open", "v.bound") + `
	) d
), folded as (
	-- A name that hides the pull request hides it under each other name, and an unread one stays unread under all of them.
	select j.place, j.listed_repo, j.number,
		not bool_or(j.hidden) and not (bool_or(j.unknown_kind) and not bool_or(j.words_read)) as admitted,
		bool_or(j.observed) and bool_or(not j.observed and j.target_project_keys <> '{}') and not bool_or(j.words_read) as linked_unread
	from judged j group by j.place, j.listed_repo, j.number
)
select f.listed_repo, f.number, f.admitted,
	case when f.admitted then array(
		select key from (
			select key from judged j cross join lateral unnest(j.target_project_keys) key where j.place = f.place
			union
			select '*' where f.linked_unread
		) targets order by key collate "C")
	else '{}'::text[] end
from folded f
$$;

create or replace function public.pull_request_item_admission(p_repo text, p_number integer)
returns table (admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
select a.admitted, a.target_project_keys from public.pull_request_items_admission(array[p_repo], array[p_number]) a
$$;
revoke all on function
	public.pull_request_repository_named_unseen(text, text[]),
	public.pull_request_item_current_claims(text, integer),
	public.pull_request_items_admission(text[], integer[]),
	public.pull_request_item_admission(text, integer)
from public, dispatch_app, dispatch_row_limited;
grant execute on function
	public.pull_request_items_admission(text[], integer[]),
	public.pull_request_item_admission(text, integer)
to dispatch_app;
`
}

func pullRequestItemAdmissionPredicate(repo, number, candidates string) string {
	return `case when not (select public.dispatch_request_role()) then true
		when (select public.dispatch_viewer_open()) and not (select public.dispatch_privacy_active()) then true
		else (` + repo + `, ` + number + `) in (
			select a.repo, a.number
			from (select array_agg(c.repo) as repos, array_agg(c.number) as numbers from (` + candidates + `) c(repo, number)) listed
			cross join lateral public.pull_request_items_admission(listed.repos, listed.numbers) a
			where a.admitted) end`
}
