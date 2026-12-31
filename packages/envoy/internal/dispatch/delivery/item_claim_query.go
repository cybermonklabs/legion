package delivery

import (
	"strconv"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type itemClaimSources struct {
	repo, number, heads, deliveries, saved, words string
}

func storedItemClaimSources(repo, number string) itemClaimSources {
	return itemClaimSources{
		repo: repo, number: number, heads: "public.pull_request_heads",
		deliveries: "public.delivery_pull_requests", saved: "public.pull_request_items",
	}
}

const (
	itemClaimOwnSources     = `('branch', 'title_body', 'title', 'commit_message')`
	itemClaimDeliveryUnread = `(` + attributionInputsUnread + ` or attribution_commit_keys is null or attribution_commit_trailer_keys is null)`

	itemClaimInputsDiffer = `(h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')`
)

var (
	itemClaimInputsWhole = `(s.own_inputs->>'version')::integer = ` + strconv.Itoa(attributiontext.Version) + `
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'`

	itemClaimHeadColumns = `h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source,
        h.commit_keys, h.commit_trailer_keys, coalesce(` + itemClaimCommitsCurrent + `, false) as commits_current`

	itemClaimCommitsCurrent = `h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = ` + strconv.Itoa(attributiontext.Version)
)

func pullRequestItemClaimsQuery(source itemClaimSources) string {
	words, incomplete, incompleteCited := "", "", ""
	if source.words != "" {
		words = `
    union all
    select true, w.url, w.title_keys, w.cited_issues, w.branch_keys, w.commit_keys,
        w.body_trailer_keys, w.commit_trailer_keys, w.title_only_keys, w.head_repo
    from ` + source.words + ` w cross join norm n
    where regexp_replace(lower(w.repo), '\.git$', '') = n.repo and w.number = ` + source.number + ` and w.complete`
		incomplete = `
    union all
    select false, w.url, w.title_keys, w.cited_issues, w.branch_keys, w.commit_keys,
        w.body_trailer_keys, w.commit_trailer_keys, w.title_only_keys, w.head_repo
    from ` + source.words + ` w cross join norm n
    where regexp_replace(lower(w.repo), '\.git$', '') = n.repo and w.number = ` + source.number + ` and not w.complete`
		incompleteCited = `
        union all
        select w.cited_issues, false from ` + source.words + ` w cross join norm n
        where regexp_replace(lower(w.repo), '\.git$', '') = n.repo and w.number = ` + source.number + ` and not w.complete`
	}
	return `with norm as (
    select lower(` + source.repo + `) as repo
), heads as materialized (
    select ` + itemClaimHeadColumns + `
    from ` + source.heads + ` h cross join norm n
    where regexp_replace(lower(h.repo), '\.git$', '') = n.repo and h.number = ` + source.number + `
), deliveries as materialized (
    select n.repo, d.title, d.issue_key, d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
        d.attribution_commit_keys, d.attribution_body_trailer_keys, d.attribution_commit_trailer_keys,
        d.attribution_title_only_keys, d.attribution_head_repo,
        ` + itemClaimDeliveryUnread + ` as unread
    from ` + source.deliveries + ` d, norm n
    where regexp_replace(lower(d.repo), '\.git$', '') = n.repo and d.number = ` + source.number + `
), saved as materialized (
    select s.own_inputs, s.item_claims_gone_since is not null as refused,
        not exists (select from heads h where ` + itemClaimInputsDiffer + `) as present
    from ` + source.saved + ` s cross join norm n
    where s.repo = n.repo and s.number = ` + source.number + ` and ` + itemClaimInputsWhole + `
), elsewhere as materialized (
    -- What was read through another repository names its issues, and never counts as every word.
    select s.own_inputs->'elsewhere' as own_inputs
    from ` + source.saved + ` s cross join norm n
    where s.repo = n.repo and s.number = ` + source.number + ` and s.own_inputs ? 'elsewhere'
), kept as materialized (
    select i.own_issue_keys, i.own_claims_unread as unread, i.own_words_unread as words_unread, true as observed
    from public.pull_request_items i cross join norm n
    where i.repo = n.repo and i.number = ` + source.number + `
    union all
    select m.own_issue_keys, m.own_unread, m.own_words_unread, m.head_sha is not null
    from public.pull_request_item_claim_marks m cross join norm n
    where m.repo = n.repo and m.number = ` + source.number + `
), words as materialized (
    select false as present, d.url, d.attribution_title_keys as title_keys, d.attribution_cited_issues as cited_issues,
        d.attribution_branch_keys as branch_keys, d.attribution_commit_keys as commit_keys,
        d.attribution_body_trailer_keys as body_trailer_keys, d.attribution_commit_trailer_keys as commit_trailer_keys,
        d.attribution_title_only_keys as title_only_keys, d.attribution_head_repo as head_repo
    from deliveries d where not d.unread
    union all
    select s.present, s.own_inputs->>'url', parsed."TitleKeys", parsed."CitedIssues", parsed."BranchKeys", parsed."CommitKeys",
        parsed."BodyTrailerKeys", parsed."CommitTrailerKeys", parsed."TitleOnlyKeys", parsed."HeadRepo"
    from (select own_inputs, present from saved union all select own_inputs, false from elsewhere) s
    cross join lateral jsonb_to_record(s.own_inputs->'inputs') as parsed(
        "TitleKeys" text[], "CitedIssues" text[], "BranchKeys" text[], "CommitKeys" text[],
        "BodyTrailerKeys" text[], "CommitTrailerKeys" text[], "TitleOnlyKeys" text[], "HeadRepo" text)` + words + `
), spelled as materialized (
    select named.name as repo from norm n cross join lateral public.pull_request_repository_names(n.repo) named
), linked as materialized (
    select lk.issue_key
    from spelled n
    cross join lateral (` + refs.GitHubItemLinkIssueKeysSQL("n.repo", source.number) + `) lk
    union
    select b.issue_key
    from public.workflow_task_pull_requests b join spelled n on b.repo = n.repo
    where b.number = ` + source.number + `
), cited as materialized (
    select k.issue_key, bool_and(w.late) as late
    from norm n
    cross join (
        select cited_issues, false as late from words
        union all
        select attribution_cited_issues, true from deliveries where unread` + incompleteCited + `
    ) w
    cross join lateral unnest(public.pull_request_item_cited_keys(n.repo, w.cited_issues)) k(issue_key)
    group by k.issue_key
), stored as materialized (
    select
        exists (select from heads) as has_heads,
        exists (select from heads) or exists (select from deliveries) or exists (select from kept where observed) as observed,
        exists (select from words where present) as words_present,
        exists (select from words where present) or exists (select from saved where not refused)
            and not exists (select from kept where kept.unread or kept.words_unread) as words_read,
        exists (select from kept where kept.unread) as kept_unread,
        exists (select from deliveries) as has_deliveries,
        exists (select from kept where kept.words_unread) as kept_words_unread,
        exists (select from kept where kept.words_unread is false) as kept_words_read,
        case
            when exists (select from heads) then
                exists (select from heads where issue_key is not null and attribution_source in ` + itemClaimOwnSources + `)
            when exists (select from deliveries where issue_key is not null) then
                not exists (
                    select from deliveries d cross join norm n
                    where d.issue_key is not null and (
                        d.unread
                        or not exists (
                            select from public.pull_request_item_pick(
                                d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
                                d.attribution_commit_keys, n.repo, d.attribution_body_trailer_keys,
                                d.attribution_commit_trailer_keys, d.attribution_title_only_keys
                            ) p
                            where p.issue_key = d.issue_key
                                and p.source in ` + itemClaimOwnSources + `
                                and regexp_replace(lower(coalesce(d.attribution_head_repo, '')), '\.git$', '') = n.repo
                        )
                    )
                )
            else false
        end as own_decided
), decision as materialized (
    -- Its own words count only against a GitHub issue that the pull request cites.
    select s.*, exists (select from linked)
        or exists (select from heads where attribution_source in ('external_link', 'github_issue_link', 'task_binding'))
        or not s.own_decided and (exists (select from cited)
            or not s.has_heads and exists (select from deliveries where issue_key is not null)) as is_linked
    from stored s
), claim_words as materialized (
    select * from words
    union all
    -- A merged pull request without a head row has its title here alone, and until every word was read once, no later write takes
    -- back a key that the row stored. They add claims, and leave the words unread.
    select false, d.url, coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys, '{}'::text[]),
        d.attribution_cited_issues, d.attribution_branch_keys, d.attribution_commit_keys, d.attribution_body_trailer_keys,
        d.attribution_commit_trailer_keys, d.attribution_title_only_keys, d.attribution_head_repo
    from deliveries d
    cross join decision dec
    cross join lateral public.attribution_keys(d.repo, '', d.title, '', array[]::text[]) ak
    where d.unread and not (dec.has_heads and dec.words_read)` + incomplete + `
), raw_own (issue_key) as (
    select k.key
    from claim_words w
    cross join lateral unnest(
        coalesce(w.title_keys, '{}'::text[]) || coalesce(w.branch_keys, '{}'::text[])
        || coalesce(w.commit_keys, '{}'::text[]) || coalesce(w.body_trailer_keys, '{}'::text[])
        || coalesce(w.commit_trailer_keys, '{}'::text[]) || coalesce(w.title_only_keys, '{}'::text[])
    ) k(key)
    union
    select k.key
    from heads h
    cross join decision dec
    cross join lateral public.attribution_keys(h.repo, h.head_ref, h.title, '', array[]::text[]) ak
    -- GitHub cuts a long list of commits off. So until the head that stands was read whole, a push takes back no key that an
    -- older commit named.
    cross join lateral unnest(
        coalesce(ak.title_keys, '{}'::text[]) || coalesce(ak.branch_keys, '{}'::text[])
        || coalesce(h.commit_keys, '{}'::text[]) || coalesce(h.commit_trailer_keys, '{}'::text[])
    ) k(key)
    where not dec.words_present
    union
    select k.key
    from kept
    cross join decision dec
    cross join lateral unnest(kept.own_issue_keys) k(key)
    where not dec.has_heads or not dec.words_present
), own_named (issue_key) as (
    select distinct i.key
    from raw_own r
    join public.issues i on i.key = r.issue_key
), claimed (issue_key) as (
    select issue_key from heads where issue_key is not null
    union
    select issue_key from deliveries where issue_key is not null
    union
    select lk.issue_key from linked lk
    union
    select c.issue_key from cited c cross join decision dec
    where not dec.own_decided and not (c.late and dec.has_heads and dec.words_read)
    union
    select issue_key from own_named
)
select
    coalesce((select array_agg(distinct issue_key order by issue_key) from claimed where issue_key is not null), '{}'::text[]) as issue_keys,
    (not dec.words_read and dec.observed and dec.is_linked)
        or (not dec.has_heads and dec.kept_unread) as unread,
    dec.own_decided or exists (select from own_named) as own_claimed,
    case when dec.words_read then not dec.has_heads and dec.kept_words_unread
        else dec.observed and (dec.has_heads or dec.has_deliveries or dec.kept_words_unread or not dec.kept_words_read)
    end as words_unread,
    array(select r.issue_key from raw_own r
        where not exists (select from public.issues i where i.key = r.issue_key) order by r.issue_key) as unfound_issue_keys,
    array(select distinct ` + store.GitHubItemNamed("c.url") + ` from (
            select d.attribution_cited_issues as urls from deliveries d
            union all
            select array(select jsonb_array_elements_text(s.own_inputs->'inputs'->'CitedIssues'))
            from (select own_inputs from saved union all select own_inputs from elsewhere) s
            where jsonb_typeof(s.own_inputs->'inputs'->'CitedIssues') = 'array'
        ) cited cross join lateral unnest(cited.urls) c(url) where ` + store.GitHubItemOfLink("c.url") + ` is not null order by 1) as cited_addresses
from decision dec`
}
