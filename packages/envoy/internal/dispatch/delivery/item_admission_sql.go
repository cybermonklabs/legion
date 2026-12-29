package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pullRequestItemDecisionQuery decides one row c of the CTE claims, beside the CTE of pullRequestItemNamedSQL. observed
// is a SQL condition on c. Its links and the names of its repository cost most, so only a pull request that needs them
// reads them.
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
			not m.observed and not (` + everyProject + `) and (exists (` + itemLinksUnderEveryName("c.repo", "c.number") + `) or ` + namedUnseen + `) as unknown_kind,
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

// pullRequestItemNamedSQL is the CTE named: each repository of claims whose names a decision may need, and whether a
// project outside projects names it.
func pullRequestItemNamedSQL(observed, projects string) string {
	return `named as materialized (
		select r.repo, public.pull_request_repository_named_unseen(r.repo, (` + projects + `)::text[]) as unseen
		from (select distinct c.repo from claims c where c.words_unread or not ` + observed + `) r
	)`
}

// itemLinksUnderEveryName is the links that stand for one item, under any name of its repository.
func itemLinksUnderEveryName(repo, number string) string {
	return `select from public.github_item_link_keys(` + repo + `, ` + number + `)`
}

// itemObservedUnderEveryName is whether Dispatch holds a record of the pull request under any name of its repository.
func itemObservedUnderEveryName(repo, number, heads, deliveries string) string {
	return `exists (select from public.repository_names_of(` + repo + `) every(name)
				where exists (select from public.pull_request_items i where i.repo = every.name and i.number = ` + number + `)
					or exists (select from ` + heads + ` h where lower(h.repo) = every.name and h.number = ` + number + `)
					or exists (select from ` + deliveries + ` d where lower(d.repo) = every.name and d.number = ` + number + `))`
}

// pull_request_item_current_claims is plpgsql so that a call with stored claims never starts the statement that works
// them out. Every change of what that statement reads leaves a mark or the refreshed claims in its own transaction, so
// stored claims without a mark are the claims. A row queued for its first read has none yet and says so by
// item_claims_unread. A release that raises attributiontext.Version changes the statement but no stored row, so its
// migration marks every item. A later mark leaves the stored claims in force: the rename that left it has settled each item
// that it gave a claim which somebody may not see.
//
// pull_request_items_admission keeps one plan. Postgres would plan it anew for each array, which costs more than the
// decision of a short list.
func pullRequestItemAdmissionSQL() string {
	return `create or replace function public.pull_request_repository_named_unseen(p_repo text, p_projects text[]) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
select ` + store.RepositoryNamedByHiddenSQL("array[p_repo, p_repo || '.git']", "unseen.projects") + `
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
			and not exists (select from public.pull_request_item_claim_marks m where m.repo = i.repo and m.number = i.number and not m.later);
	if not found then
		return query select c.issue_keys, c.unread, c.own_claimed, c.words_unread,
			` + itemObservedUnderEveryName("p_repo", "p_number", "public.pull_request_heads", "public.delivery_pull_requests") + `
		from public.pull_request_item_claims(p_repo, p_number) c;
	end if;
end $$;

create or replace function public.pull_request_items_admission(p_repos text[], p_numbers integer[])
returns table (repo text, number integer, admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan as $$
with viewer as materialized (
	select seen.projects, '*' = any(seen.projects) as every_project, public.dispatch_viewer_open() as open,
		coalesce(current_setting('dispatch.viewer_open', true) in ('true', 'false'), false) as bound
	from (select public.dispatch_viewer_projects() as projects offset 0) seen
), listed as materialized (
	select p.repo as listed_repo, regexp_replace(lower(p.repo), '\.git$', '') as repo, p.number
	from unnest(p_repos, p_numbers) p(repo, number)
), claims as materialized (
	select l.listed_repo, l.repo, l.number, held.*
	from listed l cross join lateral public.pull_request_item_current_claims(l.repo, l.number) held
), ` + pullRequestItemNamedSQL("c.observed", "select v.projects from viewer v") + `
select c.listed_repo, c.number, d.admitted, d.target_project_keys
from claims c cross join viewer v cross join lateral (
` + pullRequestItemDecisionQuery("c.observed", "v.projects", "v.every_project", "v.open", "v.bound") + `
) d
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

// pullRequestItemAdmissionPredicate admits a row of candidates, a query of every repo and number that the statement
// can ask about. It must not name an outer row, or the whole list is decided again for each one.
func pullRequestItemAdmissionPredicate(repo, number, candidates string) string {
	return `case when not (select public.dispatch_request_role()) then true
		when (select public.dispatch_viewer_open()) and not (select public.dispatch_privacy_active()) then true
		else (` + repo + `, ` + number + `) in (
			select a.repo, a.number
			from (select array_agg(c.repo) as repos, array_agg(c.number) as numbers from (` + candidates + `) c(repo, number)) listed
			cross join lateral public.pull_request_items_admission(listed.repos, listed.numbers) a
			where a.admitted) end`
}
