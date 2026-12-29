-- A pull request of a renamed repository is judged under every name that GitHub gave the repository.
-- An issue of a private project can link it under one name, and its rows can be stored under another.
-- It replaces functions, and adds one trigger to github_repository_observations, a table of about a hundred rows. The fill
-- writes one row for each name and one mark for each renamed repository, whose pull requests the server then works off.
-- A name that went to another repository closes nothing that it had closed: links, and the claims of pull requests, are kept
-- for the repository that had it before.
-- A server of the release before works on: every function keeps its arguments and its columns. So an image rollback leaves
-- them in place, and no down migration is needed.
set local lock_timeout = '500ms';

create function public.github_addresses_of(p_url text) returns setof text
language sql stable parallel safe rows 2 as $$
select lower(p_url)
union
select replace(lower(p_url), '/' || cited.repo || '/', '/' || every.name || '/')
from (select substring(lower(p_url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') as repo) cited
cross join lateral public.repository_names_of(cited.repo) every(name)
where cited.repo is not null
$$;

-- Every address that a stored link stands for.
create function public.github_link_addresses_of(p_url text) returns setof text
language sql stable parallel safe rows 2 as $$
select address.url from public.github_addresses_of(p_url) address(url)
union
select replace(lower(p_url), '/' || substring(lower(p_url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') || '/', '/' || stood.name || '/')
from (
    select t.name from public.github_link_targets t where t.url = p_url and t.name <> ''
    union
    select own.name from public.github_link_targets t
    join public.github_repository_names own on own.repository_id = t.repository_id and not own.former
    where t.url = p_url and t.repository_id <> 0
) stood
$$;

-- The issues whose links stood for an item before a name went to another repository.
create function public.github_former_link_keys(p_repo text, p_number integer) returns setof text
language sql stable parallel safe rows 1 as $$
select l.issue_key
from (
    select t.url from public.github_repository_names own
    join public.github_link_targets t on t.repository_id = own.repository_id
    where own.name = (select regexp_replace(lower(p_repo), '\.git$', '')) and not own.former and t.number = p_number and t.repository_id <> 0
    union
    select t.url from public.repository_names_of(p_repo) every(name)
    join public.github_link_targets t on t.name = every.name
    where t.number = p_number and t.name <> ''
) stood
join public.issue_external_links l on l.url = stood.url
$$;

create function public.github_item_link_keys(p_repo text, p_number integer) returns setof text
language sql stable parallel safe rows 2 as $$
select linked.issue_key
from public.repository_names_of(p_repo) every(name)
cross join lateral (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(every.name)::text || '/pull/' || (p_number)::text, (every.name)::text || '/issues/' || (p_number)::text, (every.name)::text || '.git/pull/' || (p_number)::text, (every.name)::text || '.git/issues/' || (p_number)::text])) linked
union
select former.issue_key from public.github_former_link_keys(p_repo, p_number) former(issue_key)
$$;

create function public.github_cited_link_keys(p_url text) returns setof text
language sql stable parallel safe rows 2 as $$
select l.issue_key
from public.github_addresses_of(p_url) address(url)
join public.issue_external_links l on lower(l.url) = address.url
union
select former.issue_key
from (select substring(lower(p_url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') as repo, split_part(substring(lower(p_url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '/', 4) as number) cited
cross join lateral public.github_former_link_keys(cited.repo, case when length(cited.number) <= 9 then cited.number::integer end) former(issue_key)
where cited.number is not null
$$;

-- Keeps for each link what it stands for now beside its own address.
create function public.keep_github_link_targets(p_urls text[]) returns void
language sql security definer set search_path = pg_catalog, public, pg_temp as $$
insert into public.github_link_targets (url, number, repository_id, name)
select l.url, l.number::integer, target.repository_id, target.name
from (select l.url, regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$'), '\.git$', '') as repo,
            split_part(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '/', 4) as number
    from unnest(p_urls) l(url)
    where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null) l
join public.github_repository_names own on own.name = l.repo and not own.former
cross join lateral (
    select own.repository_id, ''
    union all
    select 0, other.name from public.github_repository_names other
    where other.repository_id = own.repository_id and not other.former and other.name <> own.name
) target(repository_id, name)
where length(l.number) <= 9
on conflict do nothing
$$;

-- Runs before p_name goes to another repository. Afterwards the name no longer leads to the other names of the first one.
create function public.keep_moving_repository_name(p_name text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_names text[] := array(select every.name from public.repository_names_of(p_name) every(name));
    v_id bigint := (select own.repository_id from public.github_repository_names own where own.name = p_name and not own.former);
begin
    insert into public.github_link_targets (url, number, repository_id, name)
    select stood.url, stood.number, target.repository_id, target.name
    from (
        select l.url, l.number::integer as number from (select l.url, regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$'), '\.git$', '') as repo,
            split_part(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '/', 4) as number
            from public.issue_external_links l where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
            and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = any(v_names || array(select name || '.git' from unnest(v_names) name))
            and length(split_part(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '/', 4)) <= 9) l
        union
        select t.url, t.number from public.github_link_targets t where t.repository_id = v_id and t.repository_id <> 0
        union
        select t.url, t.number from public.github_link_targets t where t.name = any(v_names) and t.name <> ''
    ) stood
    cross join (values (v_id, ''), (0, p_name)) target(repository_id, name)
    order by 1, 3, 4
    on conflict do nothing;
    insert into public.pull_request_item_former_claims as held (repo, number, issue_keys, words_read)
    select i.repo, i.number, i.item_claim_issue_keys, not i.item_claims_unread and not i.item_words_unread
    from public.pull_request_items i
    where i.repo = p_name
    union all
    select i.repo, i.number, i.item_claim_issue_keys, not i.item_claims_unread and not i.item_words_unread
    from public.pull_request_items i
    where i.repo = any(v_names) and i.repo <> p_name and not exists (select from public.pull_request_heads h
            where regexp_replace(lower(h.repo), '\.git$', '') = i.repo and h.number = i.number)
        and not exists (select from public.delivery_pull_requests d
            where regexp_replace(lower(d.repo), '\.git$', '') = i.repo and d.number = i.number)
    order by 1, 2
    on conflict (repo, number) do update
        set issue_keys = array(select distinct k.key from unnest(held.issue_keys || excluded.issue_keys) k(key) order by k.key),
            words_read = excluded.words_read;
end $$;

create or replace function public.pull_request_item_cited_keys(text, text[]) returns text[]
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- Every issue that links a cited GitHub issue counts: whatever repository its project uses, and for a pull request from a
-- fork. A citation can only hide a pull request, so a condition that attribution needs to choose one issue would open it here.
select coalesce(array_agg(distinct l.issue_key order by l.issue_key), '{}'::text[])
from unnest($2) cited(url)
    cross join lateral public.github_cited_link_keys(cited.url) l(issue_key)
$$;

create or replace function public.pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    cited_addresses text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with norm as (
    select n.repo from public.repository_names_of(p_repo) n(repo)
), heads as materialized (
    select h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source,
        case when h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = 1 then h.commit_keys end as commit_keys,
        case when h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = 1 then h.commit_trailer_keys end as commit_trailer_keys,
        coalesce(h.event_at < max(h.event_at) over (), false) as former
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
        not exists (select from heads h where not h.former and (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')) as present
    from public.pull_request_items s cross join norm n
    where s.repo = n.repo and s.number = p_number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
), kept as materialized (
    select i.own_issue_keys, i.own_claims_unread as unread, i.own_words_unread as words_unread, true as observed
    from public.pull_request_items i cross join norm n
    where i.repo = n.repo and i.number = p_number
    union all
    select m.own_issue_keys, m.own_unread, m.own_words_unread, m.head_sha is not null
    from public.pull_request_item_claim_marks m cross join norm n
    where m.repo = n.repo and m.number = p_number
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
    where s.present or not exists (select from deliveries d where not d.unread)
), former as materialized (
    -- A row under a name that went to another repository can be one of the repository before it. So what claims that
    -- repository's pull request by now claims the row too.
    select f.issue_keys || array(
            select k.key
            from public.github_repository_names lost
            join public.github_repository_names own on own.repository_id = lost.repository_id and not own.former
            join public.pull_request_items i on i.repo = own.name and i.number = f.number
            cross join lateral unnest(i.item_claim_issue_keys) k(key)
            where lost.name = f.repo and lost.former) as issue_keys,
        f.words_read, exists (select from public.github_repository_names moved where moved.name = n.repo and moved.former) as moved
    from public.pull_request_item_former_claims f join norm n on n.repo = f.repo
    where f.number = p_number
), linked as materialized (
    select lk.issue_key from public.github_item_link_keys(p_repo, p_number) lk(issue_key)
    union
    select b.issue_key
    from public.workflow_task_pull_requests b cross join norm n
    where b.repo = n.repo and b.number = p_number
), decision as materialized (
    select
        exists (select from heads) as has_heads,
        exists (select from heads) or exists (select from deliveries) or exists (select from kept where observed) as observed,
        exists (select from words where present) as words_present,
        exists (select from words where present) or exists (select from saved where not refused)
            and not exists (select from kept where kept.unread or kept.words_unread)
            or exists (select from former where former.words_read and not former.moved)
            and not exists (select from heads) and not exists (select from deliveries)
            and not exists (select from kept where kept.unread or kept.words_unread) as words_read,
        exists (select from kept where kept.unread) as kept_unread,
        exists (select from deliveries) as has_deliveries,
        exists (select from kept where kept.words_unread) as kept_words_unread,
        exists (select from kept where kept.words_unread is false) as kept_words_read,
        case
            when exists (select from heads) then
                exists (select from heads where not former and issue_key is not null and attribution_source in ('branch', 'title_body', 'title', 'commit_message'))
            when exists (select from deliveries where issue_key is not null) then
                not exists (
                    select from deliveries d
                    where d.issue_key is not null and (
                        d.unread
                        or not exists (
                            select from public.pull_request_item_pick(
                                d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
                                d.attribution_commit_keys, d.repo, d.attribution_body_trailer_keys,
                                d.attribution_commit_trailer_keys, d.attribution_title_only_keys
                            ) p
                            where p.issue_key = d.issue_key
                                and p.source in ('branch', 'title_body', 'title', 'commit_message')
                                and regexp_replace(lower(coalesce(d.attribution_head_repo, '')), '\.git$', '') in (select n.repo from norm n)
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
    cross join lateral public.attribution_keys(d.repo, '', d.title, '', array[]::text[]) ak
    where d.unread and not exists (select from heads h where regexp_replace(lower(h.repo), '\.git$', '') = d.repo)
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
    where not dec.words_present or h.former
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
    select k.key
    from former
    cross join decision dec
    cross join lateral unnest(former.issue_keys) k(key)
    where former.moved or not dec.has_heads or not dec.words_read
    union
    select k.issue_key
    from claim_words w
    cross join decision dec
    cross join lateral unnest(public.pull_request_item_cited_keys(p_repo, w.cited_issues)) k(issue_key)
    where not dec.own_decided and w.cited_issues <> '{}'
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
    array(select distinct address.url from (
            select d.attribution_cited_issues as urls from deliveries d
            union all
            select array(select jsonb_array_elements_text(s.own_inputs->'inputs'->'CitedIssues')) from saved s
            where jsonb_typeof(s.own_inputs->'inputs'->'CitedIssues') = 'array'
        ) cited cross join lateral unnest(cited.urls) c(url) cross join lateral public.github_addresses_of(c.url) address(url) order by 1) as cited_addresses
from decision dec
$$;

create or replace function public.settled_pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    cited_addresses text[])
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_unstored text[];
    v_uncited text[];
    c record;
begin
    select * into c from public.pull_request_item_claims(p_repo, p_number);
    v_unstored := array(
        select unnest(c.unfound_issue_keys)
        except
        select unnest(i.unfound_issue_keys) from public.pull_request_items i where i.repo = p_repo and i.number = p_number
    );
    v_uncited := array(
        select unnest(c.cited_addresses)
        except
        select unnest(i.cited_addresses) from public.pull_request_items i where i.repo = p_repo and i.number = p_number
    );
    -- An issue or a link that is being stored finds the keys and the addresses that the item stores. It cannot find one that
    -- this transaction is about to store.
    if v_unstored <> '{}' or v_uncited <> '{}' then
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct hashtext('issues ' || nullif(value, '')) as key from unnest(v_unstored) value order by key) named;
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct hashtext('issue_external_links ' || nullif(value, '')) as key from unnest(v_uncited) value order by key) named;
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct hashtext('github_repository_names ' || nullif(value, '')) as key from unnest((select array_agg(substring(lower(cited.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$')) from unnest(v_uncited) cited(url))) value order by key) named;
        if exists (select from public.issues i where i.key = any(v_unstored))
                or exists (select from public.issue_external_links l where lower(l.url) = any(v_uncited))
                or exists (select from unnest(v_uncited) cited(url) cross join lateral public.github_addresses_of(cited.url) address(url)
                    where address.url <> all(c.cited_addresses)) then
            select * into c from public.pull_request_item_claims(p_repo, p_number);
        end if;
    end if;
    return query select c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses;
end $$;

create or replace function public.settle_pull_request_item_claim_marks(p_repo text, p_number integer, p_writes jsonb default '[]') returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_repo text := regexp_replace(lower(p_repo), '\.git$', '');
    v_names text[];
    v_seen_ids bigint[];
    v_writes jsonb;
    v_claims text[];
begin
    if p_number = 0 then
        perform public.settle_repository_rename(v_repo);
        return;
    end if;
    perform pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || regexp_replace(lower(v_repo), '\.git$', '') || '#' || number::text, 0)) from (values (p_number)) pr(number);
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct hashtext('github_repository_names ' || nullif(value, '')) as key from unnest(array[v_repo]) value order by key) named;
    v_names := array(select every.name from public.repository_names_of(v_repo) every(name));
    select array_agg(m.id), coalesce(jsonb_agg(to_jsonb(m)), '[]'::jsonb) || p_writes into v_seen_ids, v_writes
    from public.pull_request_item_claim_marks m where m.repo = v_repo and m.number = p_number;
    if v_writes = '[]'::jsonb then
        return;
    end if;
    perform 1 from public.pull_request_heads h where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number
        order by h.repo for no key update;
    select i.item_claim_issue_keys into v_claims from public.pull_request_items i where i.repo = v_repo and i.number = p_number for no key update;
    perform 1 from public.delivery_pull_requests d where regexp_replace(lower(d.repo), '\.git$', '') = v_repo and d.number = p_number
        order by d.repo for no key update;
    -- A name that another repository took over keeps no item that only the one before it gave.
    if exists (select from public.github_repository_names own where own.name = v_repo and own.former)
            and not exists (select from public.pull_request_item_former_claims f
                where f.repo = v_repo and f.number = p_number and f.issue_keys <> '{}') then
        delete from public.pull_request_items i
        where i.repo = v_repo and i.number = p_number
            and i.own_inputs is null and i.own_issue_keys = '{}' and not i.own_claims_unread and i.own_words_unread is null
            and not (exists (select from jsonb_to_recordset(v_writes) w(head_sha text) where w.head_sha is not null)
            or exists (select from public.pull_request_heads h
                where regexp_replace(lower(h.repo), '\.git$', '') = any(v_names) and h.number = p_number)
            or exists (select from public.pull_request_former_heads f
                where regexp_replace(lower(f.repo), '\.git$', '') = any(v_names) and f.number = p_number)
            or exists (select from public.delivery_pull_requests d
                where regexp_replace(lower(d.repo), '\.git$', '') = any(v_names) and d.number = p_number)
            or exists (select from public.pull_request_items i where i.repo = any(v_names) and i.repo <> v_repo and i.number = p_number));
        if found then
            delete from public.pull_request_item_heads i where i.repo = v_repo and i.number = p_number;
        end if;
    end if;
    -- A new item takes its claims with its first keys. A later update of them would stamp every row about the pull request.
    -- A link or an issue can bring the first settlement. It gives the stored rows their claims, and the fill then passes
    -- over them, so it makes their item too.
    if not exists (select from public.pull_request_items i where i.repo = v_repo and i.number = p_number) then
        insert into public.pull_request_items (repo, number, item_claim_issue_keys, item_claims_unread, item_own_claimed, item_words_unread,
            unfound_issue_keys, cited_addresses, first_unread_at)
        select v_repo, p_number, c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses,
            (select min(w.first_unread_at) from jsonb_to_recordset(v_writes) w(first_unread_at timestamptz))
        from public.settled_pull_request_item_claims(v_repo, p_number) c
        where (exists (select from jsonb_to_recordset(v_writes) w(head_sha text) where w.head_sha is not null)
            or exists (select from public.pull_request_heads h
                where regexp_replace(lower(h.repo), '\.git$', '') = any(v_names) and h.number = p_number)
            or exists (select from public.pull_request_former_heads f
                where regexp_replace(lower(f.repo), '\.git$', '') = any(v_names) and f.number = p_number)
            or exists (select from public.delivery_pull_requests d
                where regexp_replace(lower(d.repo), '\.git$', '') = any(v_names) and d.number = p_number)
            or exists (select from public.pull_request_items i where i.repo = any(v_names) and i.repo <> v_repo and i.number = p_number))
        on conflict do nothing;
    end if;
    -- Each record of a commit stamps every row about it, so a former head adds none to a commit that has one.
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct v_repo, p_number, lower(w.head_sha), coalesce(w.head_ref, ''), through.repo
    from jsonb_to_recordset(v_writes) w(head_sha text, head_ref text, read_via text)
    cross join lateral public.repository_names_of(coalesce(w.read_via, '')) through(repo)
    where w.head_sha <> '' and (w.head_ref <> '' or not exists (select from public.pull_request_item_heads held
        where held.repo = v_repo and held.number = p_number and held.head_sha = lower(w.head_sha) and held.read_via = through.repo))
    on conflict do nothing;
    if cardinality(v_names) > 1 then
        -- A row about a commit names the repository as whoever wrote it did.
        insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
        select distinct v_repo, p_number, i.head_sha, i.head_ref, i.read_via
        from public.pull_request_item_heads i
        where i.repo = any(v_names) and i.repo <> v_repo and i.number = p_number
            and exists (select from public.pull_request_items held where held.repo = v_repo and held.number = p_number)
            and (i.head_ref <> '' or not exists (select from public.pull_request_item_heads held
                where held.repo = v_repo and held.number = p_number and held.head_sha = i.head_sha and held.read_via = i.read_via))
        on conflict do nothing;
    end if;
    -- The repository that a head is read through holds rows of its former commits too. So does a name that went to another
    -- repository: only the commit tells whose they are, as both can have a branch of one name.
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct i.repo, i.number, i.head_sha, case when through.lost then '' else i.head_ref end, through.read_via
    from public.pull_request_item_heads i
    cross join (
        select lost.name as read_via, true as lost
        from public.github_repository_names own
        join public.github_repository_names lost on lost.repository_id = own.repository_id and lost.former
        where own.name = v_repo and not own.former
        union all
        select distinct every.name, false
        from public.pull_request_heads h
        cross join lateral public.repository_names_of(h.read_via) every(name)
        where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number and h.read_via <> ''
    ) through
    where i.repo = v_repo and i.number = p_number
        and not exists (select from public.pull_request_item_heads held
            where held.repo = i.repo and held.number = i.number and held.head_sha = i.head_sha and held.read_via = through.read_via)
    on conflict do nothing;
    update public.pull_request_items i
    set own_issue_keys = array(select distinct k.key from (
            select unnest(i.own_issue_keys) as key
            union all
            select unnest(w.own_issue_keys) from jsonb_to_recordset(v_writes) w(own_issue_keys text[])
        ) k order by k.key),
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
        and exists (select from jsonb_to_recordset(v_writes) w(own_issue_keys text[], own_unread boolean, own_words_unread boolean)
            where cardinality(w.own_issue_keys) > 0 or w.own_unread or w.own_words_unread is not null);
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
    -- The rows that the repository stored under a name which it lost since then are judged by that name.
    insert into public.pull_request_item_claim_marks (repo, number)
    select lost.name, p_number
    from public.github_repository_names own
    join public.github_repository_names lost on lost.repository_id = own.repository_id and lost.former
    join public.pull_request_item_former_claims f on f.repo = lost.name and f.number = p_number
    join public.pull_request_items i on i.repo = own.name and i.number = p_number
    where own.name = v_repo and not own.former and i.item_claim_issue_keys is distinct from v_claims;
    delete from public.pull_request_item_claim_marks m where m.id = any(v_seen_ids);
end $$;

create or replace function public.maintain_pull_request_item_claims(p_writes jsonb, p_writer boolean default false) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_marked jsonb := '[]';
    r record;
begin
    if p_writer then
        v_marked := coalesce(nullif(current_setting('dispatch.pull_request_item_writers', true), ''), '[]')::jsonb;
    end if;
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct hashtext('github_repository_names ' || nullif(value, '')) as key from unnest((select array_agg(regexp_replace(lower(w.repo), '\.git$', '')) from jsonb_to_recordset(p_writes) w(repo text))) value order by key) named;
    -- What a removed row leaves stands with the item of its own name, where a later read of the words ends it.
    insert into public.pull_request_item_claim_marks (repo, number, head_sha, head_ref, read_via, own_issue_keys, own_unread, own_words_unread)
    select distinct every.name, w.number, w.head_sha, w.head_ref, w.read_via,
        case when every.name = n.repo then coalesce(w.own_issue_keys, '{}'::text[]) else '{}'::text[] end,
        every.name = n.repo and coalesce(w.own_unread, false), case when every.name = n.repo then w.own_words_unread end
    from jsonb_to_recordset(p_writes) w(repo text, number integer, head_sha text, head_ref text, read_via text,
        own_issue_keys text[], own_unread boolean, own_words_unread boolean)
    cross join lateral (select regexp_replace(lower(w.repo), '\.git$', '') as repo) n
    cross join lateral public.repository_names_of(n.repo) every(name)
    where n.repo <> '' and w.number > 0 and (every.name <> n.repo or not (v_marked ? (n.repo || '#' || w.number::text)));
    for r in
        select item.repo, item.number, item.writes
        from (
            select regexp_replace(lower(w.value->>'repo'), '\.git$', '') as repo, (w.value->>'number')::integer as number,
                jsonb_agg(w.value) as writes
            from jsonb_array_elements(p_writes) w(value)
            group by 1, 2
        ) item
        where v_marked ? (item.repo || '#' || item.number::text)
        order by hashtextextended('pull-request-link-read:' || regexp_replace(lower(item.repo), '\.git$', '') || '#' || number::text, 0)
    loop
        perform public.settle_pull_request_item_claim_marks(r.repo, r.number, r.writes);
    end loop;
end $$;

create or replace function public.fill_pull_request_item_claims(p_repo text, p_number integer) returns void
language sql security definer set search_path = pg_catalog, public, pg_temp as $$
-- The words of a stored head have been unread since its last event, however late the fill reaches it.
select public.settle_pull_request_item_claim_marks(p_repo, p_number, jsonb_build_array(jsonb_build_object('head_sha', '',
    'first_unread_at', coalesce((select min(h.event_at) from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = regexp_replace(lower(p_repo), '\.git$', '') and h.number = p_number), now()))));
insert into public.pull_request_item_claim_marks (repo, number, later)
select every.name, p_number, true from public.repository_names_of(p_repo) every(name)
where every.name <> regexp_replace(lower(p_repo), '\.git$', '')
$$;

create or replace function public.pull_request_heads_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_writes jsonb;
    v_removed jsonb;
begin
    if tg_op = 'INSERT' then
        select jsonb_agg(jsonb_build_object('repo', h.repo, 'number', h.number, 'head_sha', h.head_sha, 'head_ref', h.head_ref, 'read_via', h.read_via)) into v_writes from new_rows h;
    elsif tg_op = 'DELETE' then
        select jsonb_agg(to_jsonb(o)) into v_removed from old_rows o;
    else
        select jsonb_agg(jsonb_build_object('repo', h.repo, 'number', h.number, 'head_sha', h.head_sha, 'head_ref', h.head_ref, 'read_via', h.read_via)) into v_writes from (
            select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest from new_rows
            except
            select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest from old_rows
            union all
            -- Without an item, a replaced commit is known only here.
            select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest from (
                select *, max(head_sha) filter (where written) over (partition by repo, number) as head_after
                from (select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest, false as written from old_rows union all select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest, true from new_rows) h
            ) o
            where not o.written and o.head_sha <> '' and o.head_after <> o.head_sha
                and not exists (select from public.pull_request_items i
                where i.repo = regexp_replace(lower(o.repo), '\.git$', '') and i.number = o.number)
        ) h;
        select jsonb_agg(r.gone) into v_removed
        from (
            select apart.gone, bool_or(apart.gone is null) over (partition by apart.repo, apart.number, apart.same) as respelled
            from (
                select to_jsonb(o) as gone, regexp_replace(lower(coalesce(o.repo, n.repo)), '\.git$', '') as repo, coalesce(o.number, n.number) as number,
                    jsonb_build_array(coalesce(o.head_sha, n.head_sha)) as same
                from old_rows o full join new_rows n on n.repo = o.repo and n.number = o.number
                where o.repo is null or n.repo is null
            ) apart
        ) r
        where r.gone is not null and not r.respelled;
    end if;
    if v_removed is not null then
        v_writes := coalesce(v_writes, '[]'::jsonb) || (
        select jsonb_agg(jsonb_build_object('repo', h.repo, 'number', h.number, 'head_sha', h.head_sha, 'head_ref', h.head_ref, 'read_via', h.read_via) || jsonb_build_object(
            'own_issue_keys', array(
                select distinct i.key
                from public.attribution_keys(h.repo, h.head_ref, h.title, '', array[]::text[]) ak
                cross join lateral unnest(
                    case when n.own_decided then array[h.issue_key] else '{}'::text[] end
                    || coalesce(ak.title_keys, '{}'::text[]) || coalesce(ak.branch_keys, '{}'::text[])
                    || coalesce(h.commit_keys, '{}'::text[]) || coalesce(h.commit_trailer_keys, '{}'::text[])
                ) k(key)
                join public.issues i on i.key = k.key
                order by i.key
            ),
            'own_unread', n.words_unread and not n.own_decided and not (coalesce(h.attribution_complete, false) and h.issue_key is null
                and not exists (select from public.github_item_link_keys(n.repo, h.number))),
            'own_words_unread', n.words_unread))
        from (
            select h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source,
        case when h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = 1 then h.commit_keys end as commit_keys,
        case when h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = 1 then h.commit_trailer_keys end as commit_trailer_keys, h.read_via, h.attribution_complete
            from jsonb_populate_recordset(null::public.pull_request_heads, v_removed) h
        ) h
        cross join lateral (select regexp_replace(lower(h.repo), '\.git$', '') as repo) named
        cross join lateral (
            select named.repo, h.issue_key is not null and h.attribution_source in ('branch', 'title_body', 'title', 'commit_message') as own_decided,
                not exists (select from public.delivery_pull_requests d
                    where regexp_replace(lower(d.repo), '\.git$', '') = named.repo and d.number = h.number and not ((attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null or attribution_title_only_keys is null or attribution_inputs_stale) or attribution_commit_keys is null or attribution_commit_trailer_keys is null))
                and not exists (select from public.pull_request_items s
                    where s.repo = named.repo and s.number = h.number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
                        and (not (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest') or s.own_words_owed_head is not null and s.item_claims_gone_since is null
                            and not s.own_claims_unread and s.own_words_unread is not true)) as words_unread
        ) n);
    end if;
    perform public.maintain_pull_request_item_claims(v_writes, true);
    return null;
end $$;

create or replace function public.issue_external_links_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
-- The items are few at first, and a plan from then would read all of them for as long as a session keeps it.
set plan_cache_mode = force_custom_plan as $$
declare
    v_gone text[];
    v_made text[];
    v_urls text[];
    v_writes jsonb;
begin
    if tg_op = 'INSERT' then
        select array_agg(l.url) into v_made from new_rows l;
    elsif tg_op = 'DELETE' then
        select array_agg(l.url) into v_gone from old_rows l;
    else
        select array_agg(l.url) into v_made from (select issue_key, url from new_rows except select issue_key, url from old_rows) l;
        select array_agg(l.url) into v_gone from (select issue_key, url from old_rows except select issue_key, url from new_rows) l;
    end if;
    if v_gone is not null then
        select array_agg(distinct address.url) into v_urls
        from unnest(v_gone) gone(url) cross join lateral public.github_link_addresses_of(gone.url) address(url);
        delete from public.github_link_targets t where t.url = any(v_gone);
    end if;
    if v_made is not null then
        perform public.keep_github_link_targets(v_made);
        select v_urls || array_agg(distinct address.url) into v_urls
        from unnest(v_made) made(url) cross join lateral public.github_link_addresses_of(made.url) address(url);
    end if;
    with urls as materialized (
        select u.url, regexp_match(u.url, '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#]+)/(?:issues|pull)/([1-9][0-9]*)(?:[/?#\s].*)?$') as part from unnest(v_urls) u(url)
    ), affected (repo, number) as (
        select part[1] || '/' || part[2], part[3]::integer from urls where part is not null and length(part[3]) <= 9
        union
        select i.repo, i.number from public.pull_request_items i where i.cited_addresses <> '{}' and public.item_search_hashes(i.cited_addresses) && public.item_search_hashes(v_urls)
    )
    select jsonb_agg(jsonb_build_object('repo', repo, 'number', number)) into v_writes from affected;
    perform public.maintain_pull_request_item_claims(v_writes);
    return null;
end $$;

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
			exists (select from public.repository_names_of(p_repo) every(name)
				where exists (select from public.pull_request_items i where i.repo = every.name and i.number = p_number)
					or exists (select from public.pull_request_heads h where lower(h.repo) = every.name and h.number = p_number)
					or exists (select from public.delivery_pull_requests d where lower(d.repo) = every.name and d.number = p_number))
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
			not m.observed and not (v.every_project) and (exists (select from public.github_item_link_keys(c.repo, c.number)) or coalesce((select n.unseen from named n where n.repo = c.repo), true)) as unknown_kind,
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

create or replace function public.dispatch_viewer_hidden_named_repositories() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
	select case when public.dispatch_viewer_open() and public.dispatch_privacy_active() then array(
		with hidden as materialized (
			select array(select naming_project.key from public.projects naming_project
				where not exists (select from unnest((select public.dispatch_viewer_projects())::text[]) seen (key) where seen.key = naming_project.key)
				order by naming_project.key) as keys
		), named (repository) as (
			select distinct regexp_replace(naming.repository, '\.git$', '') from (
		select naming_project.default_repo from public.projects naming_project
		 where naming_project.default_repo is not null and naming_project.key = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_source.repo) from public.architecture_sources naming_source
		 where lower(naming_source.repo) is not null and naming_source.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_spec.repo) from public.spec_sources naming_spec
		 where lower(naming_spec.repo) is not null and naming_spec.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_issue.repo) from public.issues naming_issue where naming_issue.repo is not null order by lower(naming_issue.repo) limit 1)
				union all
				select (select lower(naming_issue.repo) from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) > walked.repository order by lower(naming_issue.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) = walked.repository and naming_issue.project_key = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_head.repo) from public.pull_request_heads naming_head where naming_head.issue_key is not null order by lower(naming_head.repo) limit 1)
				union all
				select (select lower(naming_head.repo) from public.pull_request_heads naming_head where naming_head.issue_key is not null and lower(naming_head.repo) > walked.repository order by lower(naming_head.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and lower(naming_head.repo) = walked.repository and split_part(naming_head.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_head.read_via) from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null order by lower(naming_head.read_via) limit 1)
				union all
				select (select lower(naming_head.read_via) from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null and lower(naming_head.read_via) > walked.repository order by lower(naming_head.read_via) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null and lower(naming_head.read_via) = walked.repository and split_part(naming_head.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_delivery.repo) from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null order by lower(naming_delivery.repo) limit 1)
				union all
				select (select lower(naming_delivery.repo) from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null and lower(naming_delivery.repo) > walked.repository order by lower(naming_delivery.repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null and lower(naming_delivery.repo) = walked.repository and split_part(naming_delivery.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select lower(naming_close.repo) from public.pull_request_closes naming_close
		 where naming_close.closed_at is null and naming_close.dropped_at is null
			and (exists (select from public.pull_request_heads naming_head where naming_head.repo = naming_close.repo and naming_head.number = naming_close.number)
				or exists (select from public.pull_request_heads naming_head where lower(naming_head.repo) = lower(naming_close.repo) and naming_head.number = naming_close.number)) and lower(naming_close.repo) is not null and split_part(naming_close.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select lower(naming_result.commit_repo) from public.check_results naming_result where naming_result.commit_repo is not null order by lower(naming_result.commit_repo) limit 1)
				union all
				select (select lower(naming_result.commit_repo) from public.check_results naming_result where naming_result.commit_repo is not null and lower(naming_result.commit_repo) > walked.repository order by lower(naming_result.commit_repo) limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.check_results naming_result where naming_result.commit_repo is not null and lower(naming_result.commit_repo) = walked.repository and split_part(naming_result.check_issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
		union all
		select lower(naming_stack.repo) from public.merge_window_stack_lending naming_stack
			join public.issues naming_lower on naming_lower.key = naming_stack.lower_issue
			join public.issues naming_lender on naming_lender.key = naming_stack.lender_issue
			cross join lateral (values (naming_lower.project_key), (naming_lender.project_key)) naming_endpoint (project)
		 where lower(naming_stack.repo) is not null and naming_endpoint.project = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_left.repo) from public.merge_bot_staging_left naming_left join public.issues naming_issue on naming_issue.key = naming_left.issue_key
		 where naming_left.told_at is null and lower(naming_left.repo) is not null and naming_issue.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select lower(naming_staging.repo) from public.merge_bot_stagings naming_staging
			cross join lateral jsonb_array_elements(case when jsonb_typeof(naming_staging.members) = 'array' then naming_staging.members else '[]' end) naming_member
			join public.issues naming_issue on naming_issue.key = naming_member -> 'rank' ->> 'issue_key'
		 where naming_staging.verdict in ('unknown', 'stalled') and cardinality(naming_staging.told_members) <
				case when jsonb_typeof(naming_staging.members) = 'array' then jsonb_array_length(naming_staging.members) else 0 end
			and not (naming_member ->> 'number')::int = any(naming_staging.told_members) and lower(naming_staging.repo) is not null and naming_issue.project_key = any((select hidden.keys from hidden)::text[])
		union all
		select walked.repository from (
			with recursive walked (repository) as (
				(select substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null order by substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') limit 1)
				union all
				select (select substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null and substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') > walked.repository order by substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') limit 1) from walked where walked.repository is not null
			)
			select walked.repository from walked where walked.repository is not null
		) walked
		where exists (select from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null and substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = walked.repository and split_part(naming_link.issue_key, '-', 1) = any((select hidden.keys from hidden)::text[]) offset 0)
			) naming (repository)
		)
		select named.repository from named
		union
		select every.name
		from public.pull_request_item_claim_marks renamed
		cross join lateral public.repository_names_of(renamed.repo) every (name)
		where renamed.number = 0 and cardinality((select hidden.keys from hidden)::text[]) > 0
	) else '{}'::text[] end
$$;

-- Settles each stored item to which another name of its repository gives a claim that somebody may not see. A name can bring a
-- link, an item or the address of a cited issue. Every other claim comes with the marks that the worker settles.
create function public.settle_renamed_item_claims(p_name text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_names text[] := array(select every.name from public.repository_names_of(p_name) every(name));
    v_hidden text[] := array(select p.key from public.projects p
        where p.visibility is distinct from 'public'
            or exists (select from public.people where member_kind = 'restricted')
            or (select asked.state from public.project_privacy_preparations asked
                where asked.project_key = p.key order by asked.revision desc limit 1) <> 'cancelled');
    v_repos text[];
    v_numbers bigint[];
    r record;
begin
    if v_hidden = '{}' then
        return;
    end if;
    with claims as (
        select i.number, k.key as issue_key
        from public.pull_request_items i cross join lateral unnest(i.item_claim_issue_keys) k(key)
        where i.repo = any(v_names) and split_part(k.key, '-', 1) = any(v_hidden)
        union
        select i.number, null from public.pull_request_items i where i.repo = any(v_names) and i.own_claims_unread
        union
        select l.number::integer, l.issue_key
        from (select l.issue_key, regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$'), '\.git$', '') as repo,
            split_part(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '/', 4) as number
            from public.issue_external_links l
            where split_part(l.issue_key, '-', 1) = any(v_hidden) and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
            and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = any(v_names || array(select name || '.git' from unnest(v_names) name))
            and length(split_part(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '/', 4)) <= 9) l
        union
        select t.number, l.issue_key
        from (select l.url, l.number, regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$'), '\.git$', '') as repo
            from (
                select t.url, t.number from public.github_repository_names own
                join public.github_link_targets t on t.repository_id = own.repository_id
                where own.name = any(v_names) and not own.former and t.repository_id <> 0
                union
                select t.url, t.number from public.github_link_targets t where t.name = any(v_names) and t.name <> ''
            ) l
            where regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$'), '\.git$', '') <> all(v_names)) t
        join public.issue_external_links l on l.url = t.url
        where split_part(l.issue_key, '-', 1) = any(v_hidden)
    ), lacking as (
        select i.repo, i.number
        from claims c join public.pull_request_items i on i.repo = any(v_names) and i.number = c.number
        where case when c.issue_key is null then not i.item_claims_unread else c.issue_key <> all(i.item_claim_issue_keys) end
        union
        select i.repo, i.number
        from public.issue_external_links l
        cross join lateral public.github_link_addresses_of(l.url) address(url)
        join public.pull_request_items i on i.cited_addresses <> '{}'
            and public.item_search_hashes(i.cited_addresses) && public.item_search_hashes(array[address.url])
        where split_part(l.issue_key, '-', 1) = any(v_hidden) and l.issue_key <> all(i.item_claim_issue_keys)
            and (i.repo = any(v_names) or substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = any(v_names))
    )
    select array_agg(repo), array_agg(number) into v_repos, v_numbers from lacking;
    -- Every lock of a pull request comes before the first lock of what its settlement reads.
    perform pg_advisory_xact_lock(named.key)
    from (select distinct hashtextextended('pull-request-link-read:' || regexp_replace(lower(item.repo), '\.git$', '') || '#' || number::text, 0) as key
        from unnest(v_repos, v_numbers) item(repo, number) order by key offset 0) named;
    perform public.lock_unfound_item_sources(v_repos, v_numbers);
    for r in select item.repo, item.number from unnest(v_repos, v_numbers) item(repo, number)
        order by hashtextextended('pull-request-link-read:' || regexp_replace(lower(item.repo), '\.git$', '') || '#' || number::text, 0)
    loop
        perform public.settle_pull_request_item_claim_marks(r.repo, r.number::integer, '[{}]');
    end loop;
end $$;

-- Works off the mark of a renamed repository: first it leaves the marks of the pull requests, and one of its own behind
-- them; once that one is reached and none before it is left, every name is judged.
create function public.settle_repository_rename(p_name text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_names text[];
    v_name text;
    v_ids bigint[];
    v_new boolean;
begin
    perform 1 from public.pull_request_item_claim_marks m where m.repo = p_name and m.number = 0 order by m.id for update;
    select array_agg(m.id), bool_or(not m.later) into v_ids, v_new
    from public.pull_request_item_claim_marks m where m.repo = p_name and m.number = 0;
    if v_ids is null then
        return;
    end if;
    v_names := array(select every.name from public.repository_names_of(p_name) every(name));
    if v_new then
        -- A write that read the names before the rename was known has judged by the old ones, and holds the lock of its
        -- repository until it ends. The rollback gives this lock back at once, so no later write waits for the rest.
        foreach v_name in array v_names loop
            begin
                perform pg_advisory_xact_lock(1397052244, hashtext('github_repository_names ' || nullif(v_name, '')));
                raise sqlstate 'DN001';
            exception when sqlstate 'DN001' then
            end;
        end loop;
        perform public.settle_renamed_item_claims(p_name);
        -- A link that is made from now on finds these by the address that they store.
        insert into public.pull_request_item_claim_marks (repo, number)
        select i.repo, i.number from public.pull_request_items i
        where i.cited_addresses <> '{}' and i.repo <> all(v_names)
            and exists (select from unnest(i.cited_addresses) cited(url) where substring(lower(cited.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = any(v_names));
        insert into public.pull_request_item_claim_marks (repo, number, later)
        select distinct h.repo, h.number, true from public.pull_request_item_heads h
        where h.read_via <> '' and h.read_via = any(v_names) and h.repo <> all(v_names);
        insert into public.pull_request_item_claim_marks (repo, number, later)
        select every.name, held.number, true
        from (
            select one.number, count(distinct one.repo) as names, bool_or(one.cites) as cites
            from (
                select i.repo, i.number, i.cited_addresses <> '{}' as cites from public.pull_request_items i where i.repo = any(v_names)
                union all
                select l.repo, l.number::integer, false
                from (select regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$'), '\.git$', '') as repo,
            split_part(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '/', 4) as number from public.issue_external_links l
                    where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
            and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = any(v_names || array(select name || '.git' from unnest(v_names) name))
            and length(split_part(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '/', 4)) <= 9) l
                union all
                select t.repo, t.number, false from (select l.url, l.number, regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$'), '\.git$', '') as repo
            from (
                select t.url, t.number from public.github_repository_names own
                join public.github_link_targets t on t.repository_id = own.repository_id
                where own.name = any(v_names) and not own.former and t.repository_id <> 0
                union
                select t.url, t.number from public.github_link_targets t where t.name = any(v_names) and t.name <> ''
            ) l
            where regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$'), '\.git$', '') <> all(v_names)) t
            ) one
            group by one.number
        ) held
        cross join unnest(v_names) every(name)
        where held.names > 1 or held.cites
            or every.name = any(array(select moved.name from public.github_repository_names moved
                where moved.name = any(v_names) and moved.former))
            or exists (select from public.github_repository_names own
                join public.github_repository_names lost on lost.repository_id = own.repository_id and lost.former
                where own.name = every.name and not own.former)
            or not exists (select from public.pull_request_items i where i.repo = every.name and i.number = held.number)
        order by held.number, every.name;
    elsif not exists (select from public.pull_request_item_claim_marks m
            where m.repo = any(v_names) and m.id < (select max(own.id) from unnest(v_ids) own(id)) and m.id <> all(v_ids)) then
        delete from public.pull_request_item_claim_marks m where m.id = any(v_ids);
        return;
    end if;
    insert into public.pull_request_item_claim_marks (repo, number, later) values (p_name, 0, true);
    delete from public.pull_request_item_claim_marks m where m.id = any(v_ids);
end $$;

create function public.github_repository_observations_names() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_changed text[];
    v_ids bigint[];
    v_renamed text[];
    v_name text;
begin
    -- The last observation to commit need not be the newest. One at a time, each sees those before it.
    perform pg_advisory_xact_lock(1397052244, hashtext('github_repository_observations ' || nullif('names', '')));
    select array_agg(known.name order by known.name), array_agg(known.repository_id order by known.name) into v_changed, v_ids
    from (select distinct on (named.name) named.name, o.repository_id
	from public.github_repository_observations o
	cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
	where named.name <> ''
	order by named.name, o.last_observed_at desc, o.repository_id desc) known
    where known.name in (lower(new.repository), lower(new.previous_repository), lower(new.queried_repository))
        and not exists (select from public.github_repository_names held
            where held.name = known.name and held.repository_id = known.repository_id and not held.former);
    if v_changed is null then
        return null;
    end if;
    for v_name in select held.name from public.github_repository_names held
        where held.name = any(v_changed) and not held.former order by held.name
    loop
        perform public.keep_moving_repository_name(v_name);
    end loop;
    update public.github_repository_names held set former = true where held.name = any(v_changed) and not held.former;
    insert into public.github_repository_names (name, repository_id)
    select changed.name, changed.repository_id from unnest(v_changed, v_ids) changed(name, repository_id) order by changed.name
    on conflict (name, repository_id) do update set former = false;
    select array_agg(one.name) into v_renamed from (
        select min(own.name) as name from public.github_repository_names own
        where own.name = any(v_changed) and not own.former
            and exists (select from public.github_repository_names other
                where other.name = own.name and other.former
                    or other.repository_id = own.repository_id and other.name <> own.name and not other.former)
        group by own.repository_id
    ) one;
    -- A repository that lost a name gets no claim by it. Its pull requests are still to record their commits under that name.
    insert into public.pull_request_item_claim_marks (repo, number)
    select name, 0 from unnest(v_renamed) name
    union
    select min(own.name), 0
    from public.github_repository_names lost
    join public.github_repository_names own on own.repository_id = lost.repository_id and not own.former
    where lost.name = any(v_changed) and lost.former
    group by own.repository_id
    having not (array_agg(own.name) && coalesce(v_renamed, '{}'));
    foreach v_name in array coalesce(v_renamed, '{}') loop
        perform public.settle_renamed_item_claims(v_name);
    end loop;
    return null;
end $$;

revoke all on function
    public.github_addresses_of(text),
    public.github_link_addresses_of(text),
    public.github_former_link_keys(text, integer),
    public.github_item_link_keys(text, integer),
    public.github_cited_link_keys(text),
    public.keep_github_link_targets(text[]),
    public.keep_moving_repository_name(text),
    public.settle_renamed_item_claims(text),
    public.settle_repository_rename(text),
    public.github_repository_observations_names()
from public, dispatch_app, dispatch_row_limited;

create trigger github_repository_observations_names after insert or update on public.github_repository_observations
    for each row execute function public.github_repository_observations_names();

insert into public.github_repository_names (name, repository_id, former)
select distinct named.name, o.repository_id, o.repository_id <> known.repository_id
from public.github_repository_observations o
cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
join (select distinct on (named.name) named.name, o.repository_id
	from public.github_repository_observations o
	cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
	where named.name <> ''
	order by named.name, o.last_observed_at desc, o.repository_id desc) known on known.name = named.name;
-- Nobody knows whether a link was stored before its name went to another repository. So each one stands for both.
insert into public.github_link_targets (url, number, repository_id, name)
select l.url, l.number::integer, l.repository_id, l.name
from (select l.url, regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$'), '\.git$', '') as repo,
            split_part(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '/', 4) as number, case when own.former then own.repository_id else 0 end as repository_id, case when own.former then '' else moved.name end as name
    from public.github_repository_names moved
    join public.github_repository_names own on own.repository_id = moved.repository_id and (own.name = moved.name or not own.former)
    join public.issue_external_links l on substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') in (own.name, own.name || '.git')
    where moved.former and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null) l
where length(l.number) <= 9
on conflict do nothing;
insert into public.pull_request_item_former_claims (repo, number, issue_keys, words_read)
select i.repo, i.number, i.item_claim_issue_keys, false from public.pull_request_items i
where i.repo in (select moved.name from public.github_repository_names moved where moved.former);
insert into public.pull_request_item_claim_marks (repo, number)
select min(own.name), 0 from public.github_repository_names own
where not own.former group by own.repository_id
having count(*) > 1 or bool_or(exists (select from public.github_repository_names moved
    where moved.former and (moved.name = own.name or moved.repository_id = own.repository_id)));
