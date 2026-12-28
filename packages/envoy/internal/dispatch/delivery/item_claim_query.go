package delivery

import (
	"strconv"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

	// itemClaimInputsDiffer is whether head h has other words than those that item s was read with. The digest tells of a
	// changed body, which a head row does not hold; the time of an event does not, since a label moves it too.
	itemClaimInputsDiffer = `(h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')`
)

var (
	// itemClaimInputsWhole is whether item s was read whole once, at its present head or a former one.
	itemClaimInputsWhole = `(s.own_inputs->>'version')::integer = ` + strconv.Itoa(attributiontext.Version) + `
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'`

	itemClaimHeadColumns = `h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source,
        case when ` + itemClaimCommitsCurrent + ` then h.commit_keys end as commit_keys,
        case when ` + itemClaimCommitsCurrent + ` then h.commit_trailer_keys end as commit_trailer_keys`

	itemClaimCommitsCurrent = `h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = ` + strconv.Itoa(attributiontext.Version)
)

// pullRequestItemClaimsQuery is what claims a pull request, and whether its words are unread. They are until they were
// all read once. After that a changed head keeps what the read words claim until its own words are read, and only what
// its row names itself comes and goes at once. A read that GitHub refuses makes the words unread again.
func pullRequestItemClaimsQuery(source itemClaimSources) string {
	words, incomplete := "", ""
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
	}
	return `with norm as (
    select regexp_replace(lower(` + source.repo + `), '\.git$', '') as repo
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
), kept as materialized (
    select i.own_issue_keys, i.own_claims_unread as unread, i.own_words_unread as words_unread, true as observed
    from public.pull_request_items i cross join norm n
    where i.repo = n.repo and i.number = ` + source.number + `
    union all
    select m.own_issue_keys, m.own_unread, m.own_words_unread, m.head_sha is not null
    from public.pull_request_item_claim_marks m cross join norm n
    where m.repo = n.repo and m.number = ` + source.number + `
), words as materialized (
    select true as present, d.url, d.attribution_title_keys as title_keys, d.attribution_cited_issues as cited_issues,
        d.attribution_branch_keys as branch_keys, d.attribution_commit_keys as commit_keys,
        d.attribution_body_trailer_keys as body_trailer_keys, d.attribution_commit_trailer_keys as commit_trailer_keys,
        d.attribution_title_only_keys as title_only_keys, d.attribution_head_repo as head_repo
    from deliveries d where not d.unread
    union all
    select s.present, s.own_inputs->>'url', parsed."TitleKeys", parsed."CitedIssues", parsed."BranchKeys", parsed."CommitKeys",
        parsed."BodyTrailerKeys", parsed."CommitTrailerKeys", parsed."TitleOnlyKeys", parsed."HeadRepo"
    from saved s
    cross join lateral jsonb_to_record(s.own_inputs->'inputs') as parsed(
        "TitleKeys" text[], "CitedIssues" text[], "BranchKeys" text[], "CommitKeys" text[],
        "BodyTrailerKeys" text[], "CommitTrailerKeys" text[], "TitleOnlyKeys" text[], "HeadRepo" text)
    where s.present or not exists (select from deliveries d where not d.unread)` + words + `
), linked as materialized (
    select lk.issue_key
    from norm n
    cross join lateral (` + refs.GitHubItemLinkIssueKeysSQL("n.repo", source.number) + `) lk
), decision as materialized (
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
        end as own_decided,
        (
            exists (select from heads where attribution_source in ('external_link', 'github_issue_link'))
            or (not exists (select from heads) and exists (select from deliveries where issue_key is not null))
            or exists (select from linked)
        ) as is_linked
), claim_words as materialized (
    select * from words
    union all
    -- A merged pull request without a head row has its title here alone. It adds a claim, and leaves the words unread.
    select false, d.url, coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys, '{}'::text[]),
        d.attribution_cited_issues, d.attribution_branch_keys, d.attribution_commit_keys, d.attribution_body_trailer_keys,
        d.attribution_commit_trailer_keys, d.attribution_title_only_keys, d.attribution_head_repo
    from deliveries d
    cross join decision dec
    cross join lateral public.attribution_keys(d.repo, '', d.title, '', array[]::text[]) ak
    where d.unread and not dec.has_heads` + incomplete + `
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
    where not dec.has_heads or not dec.words_read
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
    select k.issue_key
    from claim_words w
    cross join norm n
    cross join decision dec
    cross join lateral unnest(public.pull_request_item_cited_keys(n.repo, w.cited_issues)) k(issue_key)
    where not dec.own_decided and regexp_replace(lower(coalesce(w.head_repo, '')), '\.git$', '') = n.repo
    union
    select issue_key from own_named
)
select
    coalesce((select array_agg(distinct issue_key order by issue_key) from claimed where issue_key is not null), '{}'::text[]) as issue_keys,
    (not dec.own_decided and not dec.words_read and dec.observed and dec.is_linked)
        or (not dec.has_heads and dec.kept_unread) as unread,
    dec.own_decided or exists (select from own_named) as own_claimed,
    case when dec.words_read then not dec.has_heads and dec.kept_words_unread
        else dec.observed and (dec.has_heads or dec.has_deliveries or dec.kept_words_unread or not dec.kept_words_read)
    end as words_unread,
    array(select r.issue_key from raw_own r
        where not exists (select from public.issues i where i.key = r.issue_key) order by r.issue_key) as unfound_issue_keys,
    array(select distinct lower(c.url) from (
            select d.attribution_cited_issues as urls from deliveries d
            union all
            select array(select jsonb_array_elements_text(s.own_inputs->'inputs'->'CitedIssues')) from saved s
            where jsonb_typeof(s.own_inputs->'inputs'->'CitedIssues') = 'array'
        ) cited cross join lateral unnest(cited.urls) c(url) order by 1) as cited_addresses
from decision dec`
}
