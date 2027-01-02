-- 20270102114523_pull_request_commit_reading_switch.up.sql: the claims of a pull request take the keys of its commits from pull_request_items.
--
-- The release before writes the reading into pull_request_heads, and a trigger copies each such write until those columns go. A
-- writer of a head row locks it with a read first, and only exclusive keeps that read out. Under it this file copies what the
-- parts left out, and compares the two places.
set local lock_timeout = '1s';
lock table public.pull_request_heads, public.pull_request_items in exclusive mode nowait;

update public.pull_request_items i set commit_reading_head = null
where i.commit_reading_head is not null and not exists (select from public.pull_request_heads h
    where regexp_replace(lower(h.repo), '\.git$', '') = i.repo and h.number = i.number and h.commit_keys_head is not null);
select public.copy_pull_request_commit_readings(null);
-- squawk-ignore ban-drop-function
drop function public.copy_pull_request_commit_readings(integer);

do $$
declare
    v_apart text;
begin
    select string_agg(a.repo || '#' || a.number, ', ') into v_apart from public.pull_request_commit_readings_apart() a;
    if v_apart is not null then
        raise exception 'the item and the head row say different readings of the commits: %', v_apart;
    end if;
end
$$;

create trigger pull_request_heads_reading_to_item_insert after insert on public.pull_request_heads
    for each row when (new.commit_keys_head is not null) execute function public.pull_request_heads_reading_to_item();
create trigger pull_request_heads_reading_to_item_delete after delete on public.pull_request_heads
    for each row when (old.commit_keys_head is not null) execute function public.pull_request_heads_reading_to_item();
create trigger pull_request_heads_reading_to_item_update
    after update of repo, number, commit_keys_head, commit_keys_base, commit_keys_version, commit_keys, commit_trailer_keys on public.pull_request_heads
    for each row when (
        (new.repo, new.number, new.commit_keys_head, new.commit_keys_base, new.commit_keys_version, new.commit_keys, new.commit_trailer_keys)
        is distinct from (old.repo, old.number, old.commit_keys_head, old.commit_keys_base, old.commit_keys_version, old.commit_keys, old.commit_trailer_keys))
    execute function public.pull_request_heads_reading_to_item();

create or replace function public.pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    cited_addresses text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with norm as (
    select lower(p_repo) as repo
), heads as materialized (
    select h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source
    from public.pull_request_heads h cross join norm n
    where regexp_replace(lower(h.repo), '\.git$', '') = n.repo and h.number = p_number
), deliveries as materialized (
    select n.repo, d.title, d.issue_key, d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
        d.attribution_commit_keys, d.attribution_body_trailer_keys, d.attribution_commit_trailer_keys,
        d.attribution_title_only_keys, d.attribution_head_repo,
        ((attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null or attribution_title_only_keys is null or attribution_inputs_stale) or attribution_commit_keys is null or attribution_commit_trailer_keys is null) as unread
    from public.delivery_pull_requests d, norm n
    where regexp_replace(lower(d.repo), '\.git$', '') = n.repo and d.number = p_number
), saved as materialized (
    select s.own_inputs, s.item_claims_gone_since is not null as refused,
        not exists (select from heads h where (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')) as present
    from public.pull_request_items s cross join norm n
    where s.repo = n.repo and s.number = p_number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
), kept as materialized (
    -- GitHub cuts a long list of commits off. So until the head that stands was read whole, a push takes back no key that an
    -- older commit named.
    select i.own_issue_keys || public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_keys, i.own_inputs, 'CommitKeys') || public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_trailer_keys, i.own_inputs, 'CommitTrailerKeys') as own_issue_keys, i.own_cited_issues, i.own_claims_unread as unread, i.own_words_unread as words_unread, true as observed
    from public.pull_request_items i cross join norm n
    where i.repo = n.repo and i.number = p_number
    union all
    select m.own_issue_keys, m.own_cited_issues, m.own_unread, m.own_words_unread, m.head_sha is not null
    from public.pull_request_item_claim_marks m cross join norm n
    where m.repo = n.repo and m.number = p_number
), words as materialized (
    select false as present, d.url, d.attribution_title_keys as title_keys, d.attribution_cited_issues as cited_issues,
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
), linked as materialized (
    select lk.issue_key
    from norm n
    cross join lateral (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(n.repo)::text || '.git/pull/' || (p_number)::text, case when right((n.repo)::text, 4) <> '.git' then (n.repo)::text || '/pull/' || (p_number)::text end, (n.repo)::text || '.git/issues/' || (p_number)::text, case when right((n.repo)::text, 4) <> '.git' then (n.repo)::text || '/issues/' || (p_number)::text end])) lk
    union
    select b.issue_key
    from public.workflow_task_pull_requests b cross join norm n
    where b.repo = n.repo and b.number = p_number
), cited as materialized (
    select k.issue_key, bool_and(w.late) as late
    from norm n
    cross join (
        select cited_issues, false as late from words
        union all
        select attribution_cited_issues, true from deliveries where unread
        union all
        select own_cited_issues, true from kept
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
                exists (select from heads where issue_key is not null and attribution_source in ('branch', 'title_body', 'title', 'commit_message'))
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
                                and p.source in ('branch', 'title_body', 'title', 'commit_message')
                                and regexp_replace(lower(coalesce(d.attribution_head_repo, '')), '\.git$', '') = n.repo
                        )
                    )
                )
            else false
        end as own_decided
), decision as materialized (
    -- The words that chose its issue can name others too. So until all of them were read, they lift neither a link nor a
    -- linked GitHub issue that the pull request cites.
    select s.*, exists (select from linked) or exists (select from cited)
        or exists (select from heads where attribution_source in ('external_link', 'github_issue_link', 'task_binding'))
        or not s.own_decided and not s.has_heads and exists (select from deliveries where issue_key is not null) as is_linked
    from stored s
), claim_words as materialized (
    select * from words
    union all
    -- A merged pull request without a head row has its title here alone, and until the head that stands was read whole, no later
    -- write takes back a key that the row stored. They add claims, and leave the words unread.
    select false, d.url, coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys, '{}'::text[]),
        d.attribution_cited_issues, d.attribution_branch_keys, d.attribution_commit_keys, d.attribution_body_trailer_keys,
        d.attribution_commit_trailer_keys, d.attribution_title_only_keys, d.attribution_head_repo
    from deliveries d
    cross join decision dec
    cross join lateral public.pull_request_item_named_keys('', d.title) ak
    where d.unread and not (dec.has_heads and dec.words_present)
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
    cross join lateral public.pull_request_item_named_keys(h.head_ref, h.title) ak
    cross join lateral unnest(coalesce(ak.title_keys, '{}'::text[]) || coalesce(ak.branch_keys, '{}'::text[])) k(key)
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
    where not dec.own_decided and not (c.late and dec.has_heads and dec.words_present)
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
    array(select distinct regexp_replace(substring(lower(c.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '\.git(/(?:issues|pull)/[0-9]+)$', '\1') from (
            select d.attribution_cited_issues as urls from deliveries d
            union all
            select kept.own_cited_issues from kept
            union all
            select array(select jsonb_array_elements_text(s.own_inputs->'inputs'->'CitedIssues')) from saved s
            where jsonb_typeof(s.own_inputs->'inputs'->'CitedIssues') = 'array'
        ) cited cross join lateral unnest(cited.urls) c(url) where substring(lower(c.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null order by 1) as cited_addresses
from decision dec
$$;

create or replace function public.lock_unfound_item_sources(p_repos text[], p_numbers bigint[], p_keys text[], p_addresses text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_unstored text[];
    v_uncited text[];
begin
    with pulls as materialized (
        select distinct regexp_replace(lower(given.repo), '\.git$', '') as repo, given.number::integer as number
        from unnest(p_repos, p_numbers) given(repo, number)
    ), marked as materialized (
        select m.repo, m.number, m.own_issue_keys
        from pulls join public.pull_request_item_claim_marks m on m.repo = pulls.repo and m.number = pulls.number
    ), claimed as materialized (
        -- An item without a mark stores what its claims name.
        select c.unfound_issue_keys, c.cited_addresses
        from pulls cross join lateral public.pull_request_item_claims(pulls.repo, pulls.number) c
        where not exists (select from public.pull_request_items i where i.repo = pulls.repo and i.number = pulls.number)
            or exists (select from marked m where m.repo = pulls.repo and m.number = pulls.number)
    ), held(key) as (
        -- The claims leave these out while the head that stands counts as read whole, and the write that comes can end that.
        select stored.key
        from (
            select marked.repo, marked.number, key from marked cross join lateral unnest(marked.own_issue_keys) key
            union all
            select i.repo, i.number, key
            from pulls join public.pull_request_items i on i.repo = pulls.repo and i.number = pulls.number
            cross join lateral unnest(i.own_issue_keys || public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_keys, i.own_inputs, 'CommitKeys') || public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_trailer_keys, i.own_inputs, 'CommitTrailerKeys')) key
            union all
            select pulls.repo, pulls.number, key
            from pulls join public.delivery_pull_requests d on regexp_replace(lower(d.repo), '\.git$', '') = pulls.repo and d.number = pulls.number
            cross join lateral public.pull_request_item_named_keys('', d.title) ak
            cross join lateral unnest(coalesce(ak.title_keys, '{}'::text[])
                    || coalesce(d.attribution_title_keys, '{}'::text[]) || coalesce(d.attribution_branch_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_keys, '{}'::text[]) || coalesce(d.attribution_body_trailer_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_trailer_keys, '{}'::text[]) || coalesce(d.attribution_title_only_keys, '{}'::text[])) key
        ) stored
        where not exists (select from public.pull_request_items i
            where i.repo = stored.repo and i.number = stored.number and stored.key = any(i.unfound_issue_keys))
    ), named(key) as (
        select unnest(claimed.unfound_issue_keys) from claimed
        union
        select held.key from held where not exists (select from public.issues i where i.key = held.key)
    ), cited(address) as (
        select unnest(claimed.cited_addresses) from claimed
        union
        select unnest(p_addresses)
    )
    -- A write can take a key away with one word and bring it back with the next, so the item that stores it does not spare the lock.
    select array(select given.key from unnest(p_keys) given(key) where not exists (select from public.issues i where i.key = given.key)
            union
            select named.key from named where exists (select from pulls where not exists (select from public.pull_request_items i
            where i.repo = pulls.repo and i.number = pulls.number and named.key = any(i.unfound_issue_keys)))),
        array(select cited.address from cited where exists (select from pulls where not exists (select from public.pull_request_items i
            where i.repo = pulls.repo and i.number = pulls.number and cited.address = any(i.cited_addresses))))
    into v_unstored, v_uncited;
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct ((hashtext('issues') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(v_unstored) value order by key) named;
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct ((hashtext('issue_external_links') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(v_uncited) value order by key) named;
end $$;
