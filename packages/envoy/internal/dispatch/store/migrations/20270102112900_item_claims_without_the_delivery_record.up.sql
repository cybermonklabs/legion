-- 20270102112900_item_claims_without_the_delivery_record.up.sql: the claims of a pull request no longer read delivery_pull_requests.
--
-- No release from this one on writes that table, and a later one drops it. So what each of its rows names and cites goes to the
-- marks of the item first, in the form that a deleted row left them: from this commit on, every read of the claims counts the
-- marks, and the server settles them into the item. A row that is not known to hold all its words, or whose own words did not
-- choose its issue, leaves the item unread. So no pull request becomes visible here to anybody who could not see it before.
--
-- A server of the release before still writes the table, beside this release or after a roll back. So the table keeps its
-- three triggers, and their function writes the same marks for each row that is stored. It reads no other row of the table.
--
-- The lock holds back the writes of the table, so that no row is stored between the marks and the new function. Reads go on.
set local lock_timeout = '500ms';
lock table public.delivery_pull_requests in share row exclusive mode;

select public.maintain_pull_request_item_claims((
    select jsonb_agg(jsonb_build_object(
        'repo', n.repo, 'number', d.number, 'head_sha', '',
        'own_issue_keys', array(
            select distinct k.key
            from public.pull_request_item_named_keys('', d.title) ak
            cross join lateral unnest(
                coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys, '{}'::text[]) || coalesce(d.attribution_branch_keys, '{}'::text[])
                || coalesce(d.attribution_commit_keys, '{}'::text[]) || coalesce(d.attribution_body_trailer_keys, '{}'::text[])
                || coalesce(d.attribution_commit_trailer_keys, '{}'::text[]) || coalesce(d.attribution_title_only_keys, '{}'::text[])
                || case when d.issue_key is null then '{}'::text[] else array[d.issue_key] end
            ) k(key)
            order by k.key
        ),
        'own_cited_issues', coalesce(d.attribution_cited_issues, '{}'::text[]),
        'own_unread', n.unread or d.issue_key is not null and not n.own_decided,
        'own_words_unread', case when n.unread or d.issue_key is not null and not n.own_decided
            or not exists (select from public.pull_request_items s
                where s.repo = n.repo and s.number = d.number and (s.own_inputs->>'version')::integer = 1
    and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
    and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
                    and s.item_claims_gone_since is null and not s.own_claims_unread and s.own_words_unread is not true) then true end))
    from public.delivery_pull_requests d
    cross join lateral (
        select regexp_replace(lower(d.repo), '\.git$', '') as repo, (d.attribution_inputs_stale or d.attribution_title_keys is null or d.attribution_body_trailer_keys is null
            or d.attribution_head_repo is null or d.attribution_title_only_keys is null or d.attribution_commit_keys is null
            or d.attribution_commit_trailer_keys is null) as unread,
            regexp_replace(lower(coalesce(d.attribution_head_repo, '')), '\.git$', '') = regexp_replace(lower(d.repo), '\.git$', '')
            and exists (
                select from public.pull_request_item_pick(
                    d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
                    d.attribution_commit_keys, regexp_replace(lower(d.repo), '\.git$', ''), d.attribution_body_trailer_keys,
                    d.attribution_commit_trailer_keys, d.attribution_title_only_keys
                ) p
                where p.issue_key = d.issue_key and p.source in ('branch', 'title_body', 'title', 'commit_message')
            ) as own_decided
    ) n
));

create or replace function public.settle_pull_request_item_claim_marks(p_repo text, p_number integer, p_writes jsonb default '[]') returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_repo text := lower(p_repo);
    v_seen_ids bigint[];
    v_writes jsonb;
    v_left text[];
    v_whole boolean;
begin
    perform pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower(v_repo) || '#' || number::text, 0)) from (values (p_number)) pr(number);
    select array_agg(m.id), coalesce(jsonb_agg(to_jsonb(m)), '[]'::jsonb) || p_writes into v_seen_ids, v_writes
    from public.pull_request_item_claim_marks m where m.repo = v_repo and m.number = p_number;
    if v_writes = '[]'::jsonb then
        return;
    end if;
    perform 1 from public.pull_request_heads h where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number
        order by h.repo collate "C" for no key update;
    perform 1 from public.pull_request_items i where i.repo = v_repo and i.number = p_number for no key update;
    -- The first settlement of a new item reads none of the keys that p_writes leaves, and can lock an address. Every key is
    -- locked before an address.
    v_left := array(
        select named.key
        from jsonb_to_recordset(p_writes) w(own_issue_keys text[])
        cross join lateral unnest(w.own_issue_keys) named(key)
        where not exists (select from public.issues i where i.key = named.key)
            and not exists (select from public.pull_request_items i where i.repo = v_repo and i.number = p_number)
    );
    if v_left <> '{}' then
        v_left := v_left || (select c.unfound_issue_keys from public.pull_request_item_claims(v_repo, p_number) c);
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct ((hashtext('issues') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(v_left) value order by key) named;
    end if;
    -- A new item takes its claims with its first keys. A later update of them would stamp every row about the pull request.
    -- A link or an issue can bring the first settlement. It gives the stored rows their claims, and the fill then passes
    -- over them, so it makes their item too.
    insert into public.pull_request_items (repo, number, item_claim_issue_keys, item_claims_unread, item_own_claimed, item_words_unread,
        unfound_issue_keys, cited_addresses, first_unread_at)
    select v_repo, p_number, c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses,
        (select min(w.first_unread_at) from jsonb_to_recordset(v_writes) w(first_unread_at timestamptz))
    from public.settled_pull_request_item_claims(v_repo, p_number) c
    where (exists (select from jsonb_to_recordset(v_writes) w(head_sha text) where w.head_sha is not null)
            or exists (select from public.pull_request_heads h
                where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number)
            or exists (select from public.pull_request_former_heads f
                where regexp_replace(lower(f.repo), '\.git$', '') = v_repo and f.number = p_number))
        and not exists (select from public.pull_request_items i where i.repo = v_repo and i.number = p_number)
    on conflict do nothing;
    -- Each record of a commit stamps every row about it, so a former head adds none to a commit that has one.
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct v_repo, p_number, lower(w.head_sha), coalesce(w.head_ref, ''), through.repo
    from jsonb_to_recordset(v_writes) w(head_sha text, head_ref text, read_via text)
    cross join lateral (select regexp_replace(lower(coalesce(w.read_via, '')), '\.git$', '') as repo) through
    where w.head_sha <> '' and (w.head_ref <> '' or not exists (select from public.pull_request_item_heads held
        where held.repo = v_repo and held.number = p_number and held.head_sha = lower(w.head_sha) and held.read_via = through.repo))
    on conflict do nothing;
    -- The repository that a head is read through holds rows of its former commits too.
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct i.repo, i.number, i.head_sha, i.head_ref, through.read_via
    from public.pull_request_item_heads i
    cross join (
        select distinct regexp_replace(lower(h.read_via), '\.git$', '') as read_via
        from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number and h.read_via <> ''
    ) through
    where i.repo = v_repo and i.number = p_number
        and not exists (select from public.pull_request_item_heads held
            where held.repo = i.repo and held.number = i.number and held.head_sha = i.head_sha and held.read_via = through.read_via)
    on conflict do nothing;
    -- The write that left these keys and citations can be the one that read the pull request whole.
    v_whole := exists (
            select from public.pull_request_items s
            join public.pull_request_heads h on regexp_replace(lower(h.repo), '\.git$', '') = s.repo and h.number = s.number
            where s.repo = v_repo and s.number = p_number and not s.own_claims_unread and s.own_words_unread is not true and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
            group by s.repo having not bool_or((h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')))
        and not exists (select from jsonb_to_recordset(v_writes) w(own_unread boolean, own_words_unread boolean) where w.own_unread or w.own_words_unread);
    update public.pull_request_items i
    set own_issue_keys = case when v_whole then '{}'::text[]
            else array(select distinct k.key from (
                select unnest(i.own_issue_keys) as key
                union all
                select unnest(w.own_issue_keys) from jsonb_to_recordset(v_writes) w(own_issue_keys text[])
            ) k order by k.key) end,
        own_cited_issues = case when v_whole then '{}'::text[]
            else array(select distinct c.url from (
                select unnest(i.own_cited_issues) as url
                union all
                select unnest(w.own_cited_issues) from jsonb_to_recordset(v_writes) w(own_cited_issues text[])
            ) c order by c.url) end,
        own_claims_unread = i.own_claims_unread
            or exists (select from jsonb_to_recordset(v_writes) w(own_unread boolean) where w.own_unread),
        own_words_unread = case
            when exists (select from jsonb_to_recordset(v_writes) w(own_words_unread boolean) where w.own_words_unread) then true
            when exists (select from jsonb_to_recordset(v_writes) w(own_words_unread boolean) where w.own_words_unread is false) then coalesce(i.own_words_unread, false)
            else i.own_words_unread end,
        item_claims_gone_since = case
            when exists (select from jsonb_to_recordset(v_writes) w(own_unread boolean) where w.own_unread) then null
            else i.item_claims_gone_since end,
        item_claims_retry_after = case
            when exists (select from jsonb_to_recordset(v_writes) w(own_unread boolean) where w.own_unread) then null
            else i.item_claims_retry_after end
    where i.repo = v_repo and i.number = p_number
        and exists (select from jsonb_to_recordset(v_writes) w(own_issue_keys text[], own_cited_issues text[], own_unread boolean, own_words_unread boolean)
            where cardinality(w.own_issue_keys) > 0 or cardinality(w.own_cited_issues) > 0 or w.own_unread or w.own_words_unread is not null);
    with owed as (
        select (array_agg(h.head_sha order by h.repo) filter (where (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')))[1] as head_sha
        from public.pull_request_items s
        join public.pull_request_heads h on regexp_replace(lower(h.repo), '\.git$', '') = s.repo and h.number = s.number
        where s.repo = v_repo and s.number = p_number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
        group by s.repo
    )
    update public.pull_request_items i set own_words_owed_head = owed.head_sha, item_claims_retry_after = null
    from owed where i.repo = v_repo and i.number = p_number and i.own_words_owed_head is distinct from owed.head_sha;
    perform public.refresh_pull_request_item_claims(v_repo, p_number);
    delete from public.pull_request_item_claim_marks m where m.id = any(v_seen_ids);
end $$;

create or replace function public.pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    cited_addresses text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with norm as (
    select lower(p_repo) as repo
), heads as materialized (
    select h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source,
        h.commit_keys, h.commit_trailer_keys, coalesce(h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = 1, false) as commits_current
    from public.pull_request_heads h cross join norm n
    where regexp_replace(lower(h.repo), '\.git$', '') = n.repo and h.number = p_number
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
    select i.own_issue_keys, i.own_cited_issues, i.own_claims_unread as unread, i.own_words_unread as words_unread, true as observed
    from public.pull_request_items i cross join norm n
    where i.repo = n.repo and i.number = p_number
    union all
    select m.own_issue_keys, m.own_cited_issues, m.own_unread, m.own_words_unread, m.head_sha is not null
    from public.pull_request_item_claim_marks m cross join norm n
    where m.repo = n.repo and m.number = p_number
), words as materialized (
    select s.present, s.own_inputs->>'url' as url, parsed."TitleKeys" as title_keys, parsed."CitedIssues" as cited_issues,
        parsed."BranchKeys" as branch_keys, parsed."CommitKeys" as commit_keys, parsed."BodyTrailerKeys" as body_trailer_keys,
        parsed."CommitTrailerKeys" as commit_trailer_keys, parsed."TitleOnlyKeys" as title_only_keys, parsed."HeadRepo" as head_repo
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
        select own_cited_issues, true from kept
    ) w
    cross join lateral unnest(public.pull_request_item_cited_keys(n.repo, w.cited_issues)) k(issue_key)
    group by k.issue_key
), stored as materialized (
    select
        exists (select from heads) as has_heads,
        exists (select from heads) or exists (select from kept where observed) as observed,
        exists (select from words where present) as words_present,
        exists (select from words where present) or exists (select from saved where not refused)
            and not exists (select from kept where kept.unread or kept.words_unread) as words_read,
        exists (select from kept where kept.unread) as kept_unread,
        exists (select from kept where kept.words_unread) as kept_words_unread,
        exists (select from kept where kept.words_unread is false) as kept_words_read,
        exists (select from heads where issue_key is not null and attribution_source in ('branch', 'title_body', 'title', 'commit_message')) as own_decided
), decision as materialized (
    -- The words that chose its issue can name others too. So until all of them were read, they lift neither a link nor a
    -- linked GitHub issue that the pull request cites.
    select s.*, exists (select from linked) or exists (select from cited)
        or exists (select from heads where attribution_source in ('external_link', 'github_issue_link', 'task_binding')) as is_linked
    from stored s
), claim_words as materialized (
    select * from words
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
        else dec.observed and (dec.has_heads or dec.kept_words_unread or not dec.kept_words_read)
    end as words_unread,
    array(select r.issue_key from raw_own r
        where not exists (select from public.issues i where i.key = r.issue_key) order by r.issue_key) as unfound_issue_keys,
    array(select distinct regexp_replace(substring(lower(c.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '\.git(/(?:issues|pull)/[0-9]+)$', '\1') from (
            select kept.own_cited_issues as urls from kept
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
            cross join lateral unnest(i.own_issue_keys) key
            union all
            select pulls.repo, pulls.number, key
            from pulls join public.pull_request_heads h on regexp_replace(lower(h.repo), '\.git$', '') = pulls.repo and h.number = pulls.number
            cross join lateral unnest(coalesce(h.commit_keys, '{}'::text[]) || coalesce(h.commit_trailer_keys, '{}'::text[])) key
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

create or replace function public.refresh_pull_request_item_claims(p_repo text, p_number integer) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_repo text := lower(p_repo);
    v_keys text[];
    v_unread boolean;
    v_own_claimed boolean;
    v_words_unread boolean;
    v_unfound text[];
    v_cited text[];
begin
    if v_repo is null or v_repo = '' or p_number is null or p_number < 1 then
        return;
    end if;
    select c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses
    into v_keys, v_unread, v_own_claimed, v_words_unread, v_unfound, v_cited
    from public.settled_pull_request_item_claims(v_repo, p_number) c;

    update public.pull_request_heads h
    set item_claim_issue_keys = v_keys, item_claims_unread = v_unread,
        item_own_claimed = v_own_claimed, item_words_unread = v_words_unread
    where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number
        and (h.item_claim_issue_keys is distinct from v_keys or h.item_claims_unread is distinct from v_unread
            or h.item_own_claimed is distinct from v_own_claimed or h.item_words_unread is distinct from v_words_unread);

    update public.pull_request_items i
    set unfound_issue_keys = v_unfound, cited_addresses = v_cited
    where i.repo = v_repo and i.number = p_number
        and (i.unfound_issue_keys is distinct from v_unfound or i.cited_addresses is distinct from v_cited);

    update public.pull_request_items i
    set item_claim_issue_keys = v_keys, item_claims_unread = v_unread,
        item_own_claimed = v_own_claimed, item_words_unread = v_words_unread
    where i.repo = v_repo and i.number = p_number
        and (i.item_claim_issue_keys is distinct from v_keys or i.item_claims_unread is distinct from v_unread
            or i.item_own_claimed is distinct from v_own_claimed or i.item_words_unread is distinct from v_words_unread);
end $$;

create or replace function public.delivery_pull_requests_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_rows jsonb;
begin
    -- Only a server of the release before writes this table, and nothing reads it. So the item gets what each written row names
    -- and cites, and keeps it after the row is deleted, until a whole read.
    if tg_op = 'INSERT' then
        select jsonb_agg(to_jsonb(d)) into v_rows from new_rows d;
    elsif tg_op = 'UPDATE' then
        select jsonb_agg(to_jsonb(d)) into v_rows from (
            select repo, number, title, url, issue_key, attribution_title_keys, attribution_cited_issues, attribution_branch_keys,
                attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys,
                attribution_head_repo, attribution_inputs_stale from new_rows
            except
            select repo, number, title, url, issue_key, attribution_title_keys, attribution_cited_issues, attribution_branch_keys,
                attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys,
                attribution_head_repo, attribution_inputs_stale from old_rows
        ) d;
    end if;
    if v_rows is not null then
        perform public.maintain_pull_request_item_claims((
        select jsonb_agg(jsonb_build_object(
            'repo', n.repo, 'number', d.number, 'head_sha', '',
            'own_issue_keys', array(
                select distinct k.key
                from public.pull_request_item_named_keys('', d.title) ak
                cross join lateral unnest(
                    coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys, '{}'::text[]) || coalesce(d.attribution_branch_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_keys, '{}'::text[]) || coalesce(d.attribution_body_trailer_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_trailer_keys, '{}'::text[]) || coalesce(d.attribution_title_only_keys, '{}'::text[])
                    || case when d.issue_key is null then '{}'::text[] else array[d.issue_key] end
                ) k(key)
                order by k.key
            ),
            'own_cited_issues', coalesce(d.attribution_cited_issues, '{}'::text[]),
            'own_unread', n.unread or d.issue_key is not null and not n.own_decided,
            'own_words_unread', case when n.unread or d.issue_key is not null and not n.own_decided
                or not exists (select from public.pull_request_items s
                    where s.repo = n.repo and s.number = d.number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
                        and s.item_claims_gone_since is null and not s.own_claims_unread and s.own_words_unread is not true) then true end))
        from jsonb_populate_recordset(null::public.delivery_pull_requests, v_rows) d
        cross join lateral (
            select regexp_replace(lower(d.repo), '\.git$', '') as repo, (d.attribution_inputs_stale or d.attribution_title_keys is null or d.attribution_body_trailer_keys is null
                or d.attribution_head_repo is null or d.attribution_title_only_keys is null or d.attribution_commit_keys is null
                or d.attribution_commit_trailer_keys is null) as unread,
                regexp_replace(lower(coalesce(d.attribution_head_repo, '')), '\.git$', '') = regexp_replace(lower(d.repo), '\.git$', '')
                and exists (
                    select from public.pull_request_item_pick(
                        d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
                        d.attribution_commit_keys, regexp_replace(lower(d.repo), '\.git$', ''), d.attribution_body_trailer_keys,
                        d.attribution_commit_trailer_keys, d.attribution_title_only_keys
                    ) p
                    where p.issue_key = d.issue_key and p.source in ('branch', 'title_body', 'title', 'commit_message')
                ) as own_decided
        ) n), true);
    end if;
    return null;
end $$;

create or replace function public.refresh_issue_pull_request_item_claims(p_keys text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
-- The items are few at first, and a plan from then would read all of them for as long as a session keeps it.
set plan_cache_mode = force_custom_plan as $$
declare
    v_keys text[];
    v_writes jsonb;
begin
    with recursive subtree (key) as (
        select distinct k from unnest(p_keys) k where k is not null
        union
        select i.key from public.issues i join subtree s on i.parent_key = s.key
    )
    select array_agg(key) into v_keys from subtree;
    if v_keys is null then
        return;
    end if;
    -- One search for all keys compares each row that it finds with every key, which takes minutes for a subtree of thousands.
    -- The pattern of an address costs more than the searches, so it runs once for each link.
    with named as materialized (
        select public.item_search_hashes(array[key]) as hashes from unnest(v_keys) k(key)
    ), linked as materialized (
        select distinct public.item_search_hashes(array[address.item]) as hashes
        from public.issue_external_links l cross join lateral (select regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '\.git(/(?:issues|pull)/[0-9]+)$', '\1') as item offset 0) address
        where l.issue_key = any(v_keys) and address.item is not null
    ), affected (repo, number) as (
        select regexp_replace(lower(h.repo), '\.git$', ''), h.number from public.pull_request_heads h where h.issue_key = any(v_keys)
        union
        select regexp_replace(lower(h.repo), '\.git$', ''), h.number from named n join public.pull_request_heads h
            on public.item_search_hashes(h.item_claim_issue_keys || h.commit_keys || h.commit_trailer_keys) && n.hashes
        union
        select i.repo, i.number from named n join public.pull_request_items i
            on public.item_search_hashes(i.own_issue_keys || i.item_claim_issue_keys) && n.hashes
        union
        select i.repo, i.number from linked l join public.pull_request_items i
            on i.cited_addresses <> '{}' and public.item_search_hashes(i.cited_addresses) && l.hashes
    )
    select jsonb_agg(jsonb_build_object('repo', repo, 'number', number)) into v_writes from affected;
    perform public.maintain_pull_request_item_claims(v_writes);
end $$;

create or replace function public.projects_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    -- No item depends on a setting of a project. Only the old delivery record did, and this trigger goes with it.
    return null;
end $$;

create or replace function public.pull_request_repository_named_unseen(p_repo text, p_projects text[]) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
select (exists (select from public.projects naming_project where naming_project.default_repo = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_project.key = any((unseen.projects)::text[]))
		or exists (select from public.architecture_sources naming_source where lower(naming_source.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_source.project_key = any((unseen.projects)::text[]))
		or exists (select from public.spec_sources naming_spec where lower(naming_spec.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_spec.project_key = any((unseen.projects)::text[]))
		or exists (select from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_issue.project_key = any((unseen.projects)::text[]))
		or exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and lower(naming_head.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_head.issue_key, '-', 1) = any((unseen.projects)::text[]))
		or exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null and lower(naming_head.read_via) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_head.issue_key, '-', 1) = any((unseen.projects)::text[]))
		or exists (select from public.pull_request_closes naming_close where naming_close.closed_at is null and naming_close.dropped_at is null
			and (exists (select from public.pull_request_heads naming_head where naming_head.repo = naming_close.repo and naming_head.number = naming_close.number)
				or exists (select from public.pull_request_heads naming_head where lower(naming_head.repo) = lower(naming_close.repo) and naming_head.number = naming_close.number)) and lower(naming_close.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_close.issue_key, '-', 1) = any((unseen.projects)::text[]))
		or exists (select from public.check_results naming_result where naming_result.commit_repo is not null and lower(naming_result.commit_repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_result.check_issue_key, '-', 1) = any((unseen.projects)::text[]))
		or exists (select from public.merge_window_stack_lending naming_stack
			join public.issues naming_lower on naming_lower.key = naming_stack.lower_issue
			join public.issues naming_lender on naming_lender.key = naming_stack.lender_issue
			cross join lateral (values (naming_lower.project_key), (naming_lender.project_key)) naming_endpoint (project) where lower(naming_stack.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_endpoint.project = any((unseen.projects)::text[]))
		or exists (select from public.merge_bot_staging_left naming_left join public.issues naming_issue on naming_issue.key = naming_left.issue_key where naming_left.told_at is null and lower(naming_left.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_issue.project_key = any((unseen.projects)::text[]))
		or exists (select from public.merge_bot_stagings naming_staging
			cross join lateral jsonb_array_elements(case when jsonb_typeof(naming_staging.members) = 'array' then naming_staging.members else '[]' end) naming_member
			join public.issues naming_issue on naming_issue.key = naming_member -> 'rank' ->> 'issue_key' where naming_staging.verdict in ('unknown', 'stalled') and cardinality(naming_staging.told_members) <
				case when jsonb_typeof(naming_staging.members) = 'array' then jsonb_array_length(naming_staging.members) else 0 end
			and not (naming_member ->> 'number')::int = any(naming_staging.told_members) and lower(naming_staging.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_issue.project_key = any((unseen.projects)::text[]))
		or exists (select from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null and substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_link.issue_key, '-', 1) = any((unseen.projects)::text[])))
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
			(exists (select from public.pull_request_items i where i.repo = p_repo and i.number = p_number)
				or exists (select from public.pull_request_heads h where regexp_replace(lower(h.repo), '\.git$', '') = p_repo and h.number = p_number)
				or exists (select from public.pull_request_item_claim_marks m where m.repo = p_repo and m.number = p_number and m.head_sha is not null))
		from public.pull_request_item_claims(p_repo, p_number) c;
	end if;
end $$;
