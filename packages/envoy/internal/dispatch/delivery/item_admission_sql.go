package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func pullRequestItemDecisionQuery(repo, number, claims, heads, deliveries, projects, everyProject, open, bound string) string {
	hiddenNames := `exists (
					with ` + store.RepositoryNamingSQL("array["+repo+", "+repo+" || '.git']") + `
					select from naming where not (project = any(coalesce((` + projects + `)::text[], '{}'::text[])))
				)`
	return `with metadata as materialized (
		select coalesce((select array_agg(distinct i.project_key order by i.project_key)
				from unnest(raw_claims.issue_keys) k(key)
				join public.issues i on i.key = k.key), '{}'::text[]) as projects,
			raw_claims.unread,
			raw_claims.own_claimed,
			raw_claims.words_unread,
			exists (select from public.pull_request_items i where i.repo = ` + repo + ` and i.number = ` + number + `)
				or exists (select from ` + heads + ` h where lower(h.repo) = ` + repo + ` and h.number = ` + number + `)
				or exists (select from ` + deliveries + ` d where lower(d.repo) = ` + repo + ` and d.number = ` + number + `) as observed,
			exists (` + refs.GitHubItemLinkIssueKeysSQL(repo, number) + `) as linked
		from ` + claims + ` raw_claims
	), decision as (
		select not (` + bound + `)
				or not (m.projects <@ coalesce((` + projects + `)::text[], '{}'::text[]))
				or (m.unread and not (` + everyProject + `))
				or (m.observed and not (` + open + `) and (not m.own_claimed or m.words_unread))
				or (m.observed and m.words_unread and not (` + everyProject + `) and ` + hiddenNames + `) as hidden,
			not m.observed and not (` + everyProject + `) and (m.linked or ` + hiddenNames + `) as unknown_kind,
			m.projects, m.unread
		from metadata m
	)
	select d.hidden, not d.hidden and d.unknown_kind as unobserved_kind,
		case when d.hidden or d.unknown_kind then '{}'::text[]
			when d.unread then array(select key from unnest(array['*']::text[] || d.projects) k(key) order by key collate "C")
			else d.projects end as target_project_keys,
		not d.hidden and not d.unknown_kind as admitted
	from decision d`
}

func pullRequestItemAdmissionSQL() string {
	return `create or replace function public.pull_request_item_admission(p_repo text, p_number integer)
returns table (admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with identity as (
	select regexp_replace(lower(p_repo), '\.git$', '') as repo, p_number as number
), viewer as materialized (
	select public.dispatch_viewer_projects() as projects,
		'*' = any(public.dispatch_viewer_projects()) as every_project,
		public.dispatch_viewer_open() as open,
		coalesce(current_setting('dispatch.viewer_open', true) in ('true', 'false'), false) as bound
)
select d.admitted, d.target_project_keys
from identity p cross join viewer v cross join lateral (
` + pullRequestItemDecisionQuery("p.repo", "p.number", "public.pull_request_item_claims(p.repo, p.number)",
		"public.pull_request_heads", "public.delivery_pull_requests", "v.projects", "v.every_project", "v.open", "v.bound") + `
) d
$$;
revoke all on function public.pull_request_item_admission(text, integer) from public, dispatch_app, dispatch_row_limited;
grant execute on function public.pull_request_item_admission(text, integer) to dispatch_app;
`
}

func pullRequestItemAdmissionPredicate(repo, number string) string {
	return `case when not (select public.dispatch_request_role()) then true
		when (select public.dispatch_viewer_open()) and not (select public.dispatch_privacy_active()) then true
		else (select admitted from public.pull_request_item_admission(` + repo + `, ` + number + `)) end`
}
