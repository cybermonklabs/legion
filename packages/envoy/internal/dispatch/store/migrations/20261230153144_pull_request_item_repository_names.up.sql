-- A pull request belongs to every issue that names it under any name of its repository, and to no issue whose claim is gone.
set local lock_timeout = '500ms';
lock table "public"."github_repository_observations",
  "public"."pull_request_items"
  in share row exclusive mode nowait;

create function public.github_repository_id(p_name text) returns bigint
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- A name can be used again after a rename, so it is the repository's that GitHub last gave it to.
select o.repository_id from public.github_repository_observations o
where p_name <> '' and array[lower(o.repository), lower(o.previous_repository), lower(o.queried_repository)] @> array[p_name]
order by o.last_observed_at desc, o.repository_id desc limit 1
$$;

create function public.pull_request_repository_names(p_repo text) returns table (name text, present boolean)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- The name that is asked for, and each other name of the same repository, with whether it is the present one. A repository
-- that GitHub never answered for has one name.
select p_repo, true
union all
select regexp_replace(other.name, '\.git$', ''),
    coalesce(other.name = (select lower(last.repository) from (select last.repository from (
		select repository from public.github_repository_observations
		where source = 'github_delivery' and repository_id = asked.id
		order by observed_at desc, source_key desc limit 1
	) last
	where not exists (
		select from public.github_repository_observations answered
		where answered.source = 'repository_authority_rest' and answered.repository_id = asked.id and not exists (
			select from public.github_repository_observations known
			where known.source = 'github_delivery' and known.repository_id = asked.id
				and lower(answered.queried_repository) in (lower(known.repository), lower(known.previous_repository))))) last), true)
from (select public.github_repository_id(p_repo) as id offset 0) asked
cross join lateral (
    select distinct named.name
    from public.github_repository_observations o cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
    where o.repository_id = asked.id and named.name not in ('', p_repo)
) other
where public.github_repository_id(other.name) = asked.id
$$;

create function public.github_item_address_repository(p_url text) returns text
language sql immutable strict parallel safe as $$
select regexp_replace((regexp_match(lower(p_url), '^(\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/)([^/?#]+/[^/?#]+)(/(?:issues|pull)/[1-9][0-9]*(?:[/?#\s].*)?)$'))[2], '\.git$', '')
$$;

create function public.github_item_address_forms(p_urls text[]) returns table (url text, form text)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- Each address in lower case, with itself and with the same address under each other name of its repository. The first form of
-- an address stands for all of them.
with given as materialized (
    select distinct lower(address) as url, regexp_match(lower(address), '^(\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/)([^/?#]+/[^/?#]+)(/(?:issues|pull)/[1-9][0-9]*(?:[/?#\s].*)?)$') as part from unnest(p_urls) address
), named as materialized (
    -- Few cited repositories were ever observed, and this count costs much less than a call for each. With exists, the planner
    -- hopes for an early match and reads every observation.
    select asked.repo, names.name
    from (
        select cited.repo from (select distinct regexp_replace(part[2], '\.git$', '') as repo from given where part is not null) cited
        where (select count(*) from public.github_repository_observations o where array[lower(o.repository), lower(o.previous_repository), lower(o.queried_repository)] @> array[cited.repo]) > 0
        offset 0
    ) asked
    cross join lateral public.pull_request_repository_names(asked.repo) names
)
select g.url, g.url from given g
union
select g.url, g.part[1] || n.name || g.part[3] from given g join named n on n.repo = regexp_replace(g.part[2], '\.git$', '')
$$;

create function public.lock_external_link_addresses(p_urls text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set lock_timeout = '2000ms' as $$
-- A pull request that first cites an address holds a lock on it until it commits. A write that makes or removes links takes
-- the locks of all of them here before it changes one, in the order in which a pull request takes them.
declare
    v_repos text[] := array(select public.github_item_address_repository(url) from unnest(p_urls) url);
    v_address text;
begin
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('github_repository_observations ' || nullif(value, '')) as key from (select distinct value from unnest(v_repos) value) held order by value) named;
    for v_address in select distinct min(f.form) from public.github_item_address_forms(p_urls) f group by f.url order by 1 loop
        perform set_config('lock_timeout', greatest(1, 2000 - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
        perform pg_advisory_xact_lock(1397052244, hashtext('issue_external_links ' || nullif(v_address, '')));
    end loop;
end $$;

create table public.pull_request_item_renames (
    id bigint generated always as identity primary key,
    repository_id bigint not null,
    created_at timestamptz not null default now()
);
create index pull_request_item_renames_repository_id on public.pull_request_item_renames (repository_id);
alter table only public.pull_request_item_renames enable row level security;
create policy dispatch_row_security on public.pull_request_item_renames to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.pull_request_item_renames using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.pull_request_item_renames from public, dispatch_app, dispatch_row_limited;

create function public.github_repository_observations_item_names() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
-- Two observations of one repository that cross do not see each other, so each leaves a row, and the worker compares the names
-- once both are stored.
begin
    if tg_op = 'INSERT' then
        insert into public.pull_request_item_renames (repository_id)
        select distinct moved.id
        from (select distinct named.name from new_rows o cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name) where named.name <> '') touched
        cross join lateral (
            select public.github_repository_id(touched.name) as now, (
                select o.repository_id from (
                    select o.repository_id, o.last_observed_at from public.github_repository_observations o
                    where array[lower(o.repository), lower(o.previous_repository), lower(o.queried_repository)] @> array[touched.name]
                        and not exists (select from new_rows n where n.source = o.source and n.source_key = o.source_key)
                ) o order by o.last_observed_at desc, o.repository_id desc limit 1
            ) as before
        ) held
        cross join lateral (values (held.now), (held.before)) moved(id)
        where held.now is distinct from held.before and moved.id is not null;
    else
        insert into public.pull_request_item_renames (repository_id)
        select distinct moved.id
        from (select distinct named.name from (select * from new_rows union all select * from old_rows) o cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name) where named.name <> '') touched
        cross join lateral (
            select public.github_repository_id(touched.name) as now, (
                select o.repository_id from (
                    select o.repository_id, o.last_observed_at from public.github_repository_observations o
                    where array[lower(o.repository), lower(o.previous_repository), lower(o.queried_repository)] @> array[touched.name]
                        and not exists (select from new_rows n where n.source = o.source and n.source_key = o.source_key)
                    union all
                    select o.repository_id, o.last_observed_at from old_rows o where array[lower(o.repository), lower(o.previous_repository), lower(o.queried_repository)] @> array[touched.name]
                ) o order by o.last_observed_at desc, o.repository_id desc limit 1
            ) as before
        ) held
        cross join lateral (values (held.now), (held.before)) moved(id)
        where held.now is distinct from held.before and moved.id is not null;
    end if;
    if found then
        perform pg_notify('dispatch_item_claim_marks', '');
    end if;
    return null;
end $$;

create function public.pull_request_item_renamed(p_repo text, p_number integer) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- Each name asks the index of the observations. The planner cannot tell how many addresses an item cites, and would read every
-- observation for each of them.
select exists (
    select from (
        select p_repo as name
        union
        select public.github_item_address_repository(cited.url)
        from public.pull_request_items i cross join lateral unnest(i.cited_addresses) cited(url)
        where i.repo = p_repo and i.number = p_number
        offset 0
    ) held
    cross join lateral (select o.repository_id from public.github_repository_observations o where array[lower(o.repository), lower(o.previous_repository), lower(o.queried_repository)] @> array[held.name] offset 0) known
    where held.name <> '' and exists (select from public.pull_request_item_renames r where r.repository_id = known.repository_id)
)
$$;

create function public.pass_pull_request_item_rename(p_repository_id bigint) returns bigint[]
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
-- A save that read the names before the rename holds a lock on the name that it read until it commits. With a lock on every
-- name, no such save is left. This waits for none of them, so it can hold one while it asks for the next.
declare
    v_ids bigint[] := array(select r.id from public.pull_request_item_renames r where r.repository_id = p_repository_id);
    v_name text;
begin
    for v_name in select distinct regexp_replace(named.name, '\.git$', '')
        from public.github_repository_observations o
        cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
        where o.repository_id = p_repository_id and named.name <> '' order by 1 loop
        if not pg_try_advisory_xact_lock(1397052244, hashtext('github_repository_observations ' || nullif(v_name, ''))) then
            return null;
        end if;
    end loop;
    return v_ids;
end $$;

create function public.mark_pull_request_item_rename(p_repository_id bigint, p_ids bigint[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_custom_plan as $$
declare
    v_names text[] := array(select distinct regexp_replace(named.name, '\.git$', '')
        from public.github_repository_observations o
        cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
        where o.repository_id = p_repository_id and named.name <> '');
    v_urls text[];
begin
    if cardinality(v_names) > 1 then
        v_urls := array(
            select address.part[1] || named.name || address.part[3]
            from public.issue_external_links l
            cross join lateral (select regexp_match(lower(l.url), '^(\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/)([^/?#]+/[^/?#]+)(/(?:issues|pull)/[1-9][0-9]*(?:[/?#\s].*)?)$') as part) address
            cross join unnest(v_names) named(name)
            where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = any(v_names || array(select spelled || '.git' from unnest(v_names) spelled))
                and address.part is not null
        );
        insert into public.pull_request_item_claim_marks (repo, number)
        select i.repo, i.number from public.pull_request_items i where i.repo = any(v_names)
        union
        select regexp_replace(lower(h.repo), '\.git$', ''), h.number from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = any(v_names)
        union
        select regexp_replace(lower(d.repo), '\.git$', ''), d.number from public.delivery_pull_requests d
        where regexp_replace(lower(d.repo), '\.git$', '') = any(v_names)
        union
        select i.repo, i.number from public.pull_request_items i
        where i.cited_addresses <> '{}' and public.item_search_hashes(i.cited_addresses) && public.item_search_hashes(v_urls);
    end if;
    delete from public.pull_request_item_renames r where r.id = any(p_ids);
end $$;

create function public.pull_request_items_own_keys() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    -- Only a whole read of the present words ends what an earlier row left unread, and it takes the place of that row's keys.
    new.own_issue_keys := '{}';
    return new;
end $$;

revoke all on function
    public.github_repository_id(text),
    public.pull_request_repository_names(text),
    public.github_item_address_repository(text),
    public.github_item_address_forms(text[]),
    public.lock_external_link_addresses(text[]),
    public.github_repository_observations_item_names(),
    public.pull_request_item_renamed(text, integer),
    public.pass_pull_request_item_rename(bigint),
    public.mark_pull_request_item_rename(bigint, bigint[]),
    public.pull_request_items_own_keys()
from public, dispatch_app, dispatch_row_limited;
grant execute on function public.lock_external_link_addresses(text[]) to dispatch_app;

create trigger github_repository_observations_item_names_insert after insert on public.github_repository_observations
    referencing new table as new_rows for each statement execute function public.github_repository_observations_item_names();
create trigger github_repository_observations_item_names_update after update on public.github_repository_observations
    referencing old table as old_rows new table as new_rows for each statement execute function public.github_repository_observations_item_names();
create trigger pull_request_items_own_keys before update of own_claims_unread, own_words_unread on public.pull_request_items
    for each row when (old.own_claims_unread and not new.own_claims_unread or old.own_words_unread and not new.own_words_unread)
    execute function public.pull_request_items_own_keys();

insert into public.pull_request_item_renames (repository_id)
select o.repository_id
from public.github_repository_observations o cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
where named.name <> ''
group by o.repository_id having count(distinct named.name) > 1;

create or replace function public.pull_request_item_cited_keys(text, text[]) returns text[]
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- Every issue that links a cited GitHub issue counts: whatever repository its project uses, whether GitHub's id of that
-- repository is known or not, and for a pull request from a fork. A citation can only hide a pull request, so a condition
-- that attribution needs to choose one issue would open it here.
select coalesce(array_agg(distinct l.issue_key order by l.issue_key), '{}'::text[])
from public.github_item_address_forms($2) cited
    join public.issue_external_links l on lower(l.url) = cited.form
$$;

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
    select i.own_issue_keys, i.own_claims_unread as unread, i.own_words_unread as words_unread, true as observed
    from public.pull_request_items i cross join norm n
    where i.repo = n.repo and i.number = p_number
    union all
    select m.own_issue_keys, m.own_unread, m.own_words_unread, m.head_sha is not null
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
), spelled as materialized (
    select named.name as repo from norm n cross join lateral public.pull_request_repository_names(n.repo) named
), linked as materialized (
    select lk.issue_key
    from spelled n
    cross join lateral (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(n.repo)::text || '.git/pull/' || (p_number)::text, case when right((n.repo)::text, 4) <> '.git' then (n.repo)::text || '/pull/' || (p_number)::text end, (n.repo)::text || '.git/issues/' || (p_number)::text, case when right((n.repo)::text, 4) <> '.git' then (n.repo)::text || '/issues/' || (p_number)::text end])) lk
    union
    select b.issue_key
    from public.workflow_task_pull_requests b join spelled n on b.repo = n.repo
    where b.number = p_number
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
        end as own_decided,
        (
            exists (select from heads where attribution_source in ('external_link', 'github_issue_link', 'task_binding'))
            or (not exists (select from heads) and exists (select from deliveries where issue_key is not null))
            or exists (select from linked)
        ) as is_linked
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
    where d.unread and not (dec.has_heads and dec.words_read)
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
    -- Until every word was read once, a push takes back no key that an older commit named.
    cross join lateral unnest(
        coalesce(ak.title_keys, '{}'::text[]) || coalesce(ak.branch_keys, '{}'::text[])
        || case when h.commits_current or not dec.words_read then coalesce(h.commit_keys, '{}'::text[]) || coalesce(h.commit_trailer_keys, '{}'::text[]) else '{}'::text[] end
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
    where not dec.own_decided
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
from decision dec
$$;

create or replace function public.settled_pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    cited_addresses text[])
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_unstored text[];
    v_uncited text[];
    v_unnamed text[];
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
    v_unnamed := array(select public.github_item_address_repository(url) from unnest(v_uncited) url)
        || array(select p_repo where not exists (select from public.pull_request_items i where i.repo = p_repo and i.number = p_number));
    -- An issue, a link or a rename that is being stored finds the names, the keys and the addresses that the item stores. It
    -- cannot find one that this transaction is about to store, and this count can hold what another transaction has just undone.
    if v_unstored <> '{}' or v_uncited <> '{}' or v_unnamed <> '{}' then
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('github_repository_observations ' || nullif(value, '')) as key from (select distinct value from unnest(v_unnamed) value) held order by value) named;
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('issues ' || nullif(value, '')) as key from (select distinct value from unnest(v_unstored) value) held order by value) named;
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('issue_external_links ' || nullif(value, '')) as key from (select distinct value from unnest(array(select min(f.form) from public.github_item_address_forms(v_uncited) f group by f.url)) value) held order by value) named;
        select * into c from public.pull_request_item_claims(p_repo, p_number);
    end if;
    return query select c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses;
end $$;

create or replace function public.lock_unfound_item_sources(p_repos text[], p_numbers bigint[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_unstored text[];
    v_uncited text[];
    v_unnamed text[];
begin
    with claimed as materialized (
        select item.repo, item.number, c.unfound_issue_keys, c.cited_addresses
        from (select distinct regexp_replace(lower(given.repo), '\.git$', '') as repo, given.number::integer as number
            from unnest(p_repos, p_numbers) given(repo, number)) item
        cross join lateral public.pull_request_item_claims(item.repo, item.number) c
    )
    select array(select key from claimed cross join lateral unnest(claimed.unfound_issue_keys) key
            where not exists (select from public.pull_request_items i
                where i.repo = claimed.repo and i.number = claimed.number and key = any(i.unfound_issue_keys))),
        array(select url from claimed cross join lateral unnest(claimed.cited_addresses) url
            where not exists (select from public.pull_request_items i
                where i.repo = claimed.repo and i.number = claimed.number and url = any(i.cited_addresses))),
        array(select claimed.repo from claimed
            where not exists (select from public.pull_request_items i where i.repo = claimed.repo and i.number = claimed.number))
    into v_unstored, v_uncited, v_unnamed;
    v_unnamed := v_unnamed || array(select public.github_item_address_repository(url) from unnest(v_uncited) url);
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('github_repository_observations ' || nullif(value, '')) as key from (select distinct value from unnest(v_unnamed) value) held order by value) named;
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('issues ' || nullif(value, '')) as key from (select distinct value from unnest(v_unstored) value) held order by value) named;
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('issue_external_links ' || nullif(value, '')) as key from (select distinct value from unnest(array(select min(f.form) from public.github_item_address_forms(v_uncited) f group by f.url)) value) held order by value) named;
end $$;

create or replace function public.issue_external_links_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.issue_external_links held where held.url = new.url) then
        perform public.lock_external_link_addresses(array[new.url]);
    end if;
    return new;
end $$;

create or replace function public.issue_external_links_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
-- The items are few at first, and a plan from then would read all of them for as long as a session keeps it.
set plan_cache_mode = force_custom_plan as $$
declare
    v_urls text[];
    v_writes jsonb;
begin
    if tg_op = 'INSERT' then
        select array_agg(distinct lower(l.url)) into v_urls from new_rows l;
    elsif tg_op = 'DELETE' then
        select array_agg(distinct lower(l.url)) into v_urls from old_rows l;
    else
        select array_agg(distinct lower(l.url)) into v_urls from (
            (select issue_key, url from new_rows except select issue_key, url from old_rows)
            union all
            (select issue_key, url from old_rows except select issue_key, url from new_rows)
        ) l;
    end if;
    if v_urls is null then
        return null;
    end if;
    -- A pull request that first cites an address while its link goes has counted the link, and is found once it is stored. A
    -- new link holds these locks since before its row was stored.
    if tg_op <> 'INSERT' then
        perform public.lock_external_link_addresses(v_urls);
    end if;
    v_urls := array(select distinct f.form from public.github_item_address_forms(v_urls) f);
    with urls as materialized (
        select u.url, regexp_match(u.url, '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#]+)/(?:issues|pull)/([1-9][0-9]*)(?:[/?#\s].*)?$') as part from unnest(v_urls) u(url)
    ), direct (repo, number) as (
        select regexp_replace(part[1] || '/' || part[2], '\.git$', ''),
            case when pg_input_is_valid(part[3], 'integer') then part[3]::integer end
        from urls where part is not null
    ), affected (repo, number) as (
        select repo, number from direct where number > 0
        union
        select i.repo, i.number from public.pull_request_items i where i.cited_addresses <> '{}' and public.item_search_hashes(i.cited_addresses) && public.item_search_hashes(v_urls)
    )
    select jsonb_agg(jsonb_build_object('repo', repo, 'number', number)) into v_writes from affected;
    perform public.maintain_pull_request_item_claims(v_writes);
    return null;
end $$;

create or replace function public.workflow_task_pull_requests_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_repos text[];
    v_writes jsonb;
begin
    if tg_op = 'INSERT' then
        select array_agg(distinct b.repo) into v_repos from new_rows b;
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('github_repository_observations ' || nullif(value, '')) as key from (select distinct value from unnest(v_repos) value) held order by value) named;
        select jsonb_agg(jsonb_build_object('repo', named.name, 'number', b.number)) into v_writes
        from new_rows b cross join lateral public.pull_request_repository_names(b.repo) named;
    elsif tg_op = 'DELETE' then
        select array_agg(distinct b.repo) into v_repos from old_rows b;
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('github_repository_observations ' || nullif(value, '')) as key from (select distinct value from unnest(v_repos) value) held order by value) named;
        select jsonb_agg(jsonb_build_object('repo', named.name, 'number', b.number)) into v_writes
        from old_rows b cross join lateral public.pull_request_repository_names(b.repo) named;
    else
        select array_agg(b.repo) into v_repos from (select repo from new_rows union select repo from old_rows) b;
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select hashtext('github_repository_observations ' || nullif(value, '')) as key from (select distinct value from unnest(v_repos) value) held order by value) named;
        select jsonb_agg(jsonb_build_object('repo', named.name, 'number', b.number)) into v_writes from (
            (select repo, number, issue_key from new_rows except select repo, number, issue_key from old_rows)
            union all
            (select repo, number, issue_key from old_rows except select repo, number, issue_key from new_rows)
        ) b cross join lateral public.pull_request_repository_names(b.repo) named;
    end if;
    perform public.maintain_pull_request_item_claims(v_writes);
    return null;
end $$;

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
			(exists (select from public.pull_request_items i where i.repo = p_repo and i.number = p_number)
				or exists (select from public.pull_request_heads h where regexp_replace(lower(h.repo), '\.git$', '') = p_repo and h.number = p_number)
				or exists (select from public.delivery_pull_requests d where regexp_replace(lower(d.repo), '\.git$', '') = p_repo and d.number = p_number))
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
), named as materialized (
		select r.repo, public.pull_request_repository_named_unseen(r.repo, (select v.projects from viewer v)::text[]) as unseen
		from (select distinct c.repo from claims c where c.words_unread or not c.observed) r
	), judged as materialized (
	select c.place, c.listed_repo, c.number, c.observed, c.observed and not c.words_unread as words_read, d.hidden,
		case when d.unobserved_kind and not c.present then exists (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(c.repo)::text || '.git/pull/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/pull/' || (c.number)::text end, (c.repo)::text || '.git/issues/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/issues/' || (c.number)::text end]))
			else d.unobserved_kind end as unknown_kind,
		d.target_project_keys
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
			not m.observed and not (v.every_project) and (exists (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(c.repo)::text || '.git/pull/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/pull/' || (c.number)::text end, (c.repo)::text || '.git/issues/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/issues/' || (c.number)::text end])) or coalesce((select n.unseen from named n where n.repo = c.repo), true)) as unknown_kind,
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
