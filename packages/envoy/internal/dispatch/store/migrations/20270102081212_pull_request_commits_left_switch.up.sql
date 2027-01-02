-- 20270102081212_pull_request_commits_left_switch.up.sql: pull_request_item_heads holds which commits a push replaced.
--
-- The release before writes pull_request_former_heads, and the triggers copy each write in both directions until that table goes.
-- A writer locks the head row before it writes a replaced commit, and only exclusive keeps that lock out. Under it this file
-- copies what the parts left out, and compares the two tables.
--
-- To drop a trigger here would stop the reads of its table, so the old ones stay. pull_request_former_heads_close and the three
-- pull_request_former_heads_item_heads_… do nothing from now on. Three still work: check_scope_owe_former_head,
-- check_scope_owe_former_head_update and check_states_owe_former_head. They mark what a replaced commit owes, for the writes of
-- both releases. They have to move to pull_request_item_heads before the table goes.

set local lock_timeout = '1s';
lock table public.pull_request_heads, public.pull_request_former_heads, public.pull_request_item_heads in exclusive mode nowait;

alter table public.pull_request_item_heads validate constraint pull_request_item_heads_left_check;

do $$
declare
    v_apart text;
begin
    perform public.pull_request_commit_left(a.repo, a.number, a.head_sha, a.event_at, a.left_at) from public.pull_request_former_heads_apart() a;
    select string_agg(distinct a.repo || '#' || a.number, ', ') into v_apart from public.pull_request_former_heads_apart() a;
    if v_apart is not null then
        raise exception 'the two records of replaced commits disagree: %', v_apart;
    end if;
end
$$;
-- squawk-ignore ban-drop-function
drop function public.copy_pull_request_former_heads(integer);

create trigger pull_request_item_heads_same_commit before insert on public.pull_request_item_heads
    for each row execute function public.pull_request_item_heads_same_commit();
create trigger pull_request_item_heads_to_former_insert after insert on public.pull_request_item_heads
    for each row when (new.left_at is not null) execute function public.pull_request_item_heads_to_former();
create trigger pull_request_item_heads_to_former_update after update of left_at, left_event_at on public.pull_request_item_heads
    for each row when ((new.left_at, new.left_event_at) is distinct from (old.left_at, old.left_event_at))
    execute function public.pull_request_item_heads_to_former();
create trigger pull_request_former_heads_to_items after insert or delete or update on public.pull_request_former_heads
    for each row execute function public.pull_request_former_heads_to_items();
create trigger pull_request_heads_left_commits_delete after delete on public.pull_request_heads
    for each row execute function public.pull_request_heads_left_commits();
create trigger pull_request_heads_left_commits_update after update of repo, state on public.pull_request_heads
    for each row when (new.repo is distinct from old.repo or new.state = 'closed') execute function public.pull_request_heads_left_commits();

create or replace function public.pull_request_former_heads_close() returns trigger
    language plpgsql
    as $$
begin
    return null;
end
$$;
create or replace function public.pull_request_former_heads_item_heads() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    return null;
end
$$;

create or replace function public.pull_request_items_item_heads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct new.repo, new.number, lower(h.head_sha), coalesce(h.head_ref, ''), regexp_replace(lower(coalesce(h.read_via, '')), '\.git$', '')
    from public.pull_request_heads h
    where regexp_replace(lower(h.repo), '\.git$', '') = new.repo and h.number = new.number and h.head_sha <> ''
    on conflict do nothing;
    return null;
end $$;

create or replace function public.check_states_owe_commit(p_repo text, p_sha text) returns void
    language plpgsql
    as $$
declare
    spellings text[] := check_states_repo_spellings(p_repo);
begin
    perform check_states_owe_ci_pull_request(at_commit.repo, at_commit.number)
    from (
        select h.repo, h.number from pull_request_heads h
        where lower(h.repo) = any(spellings) and h.head_sha = p_sha and h.state = 'open'
        union
        select h.repo, h.number from pull_request_heads h
        where h.head_sha = p_sha and h.read_via is not null and lower(h.read_via) = any(spellings) and h.state = 'open'
        union
        select h.repo, h.number from pull_request_item_heads i
        join pull_request_heads h on lower(h.repo) = i.repo and h.number = i.number
        where i.left_at is not null and i.head_sha = p_sha and i.repo = any(spellings)
        union
        select h.repo, h.number from pull_request_item_heads i
        join pull_request_heads h on lower(h.repo) = i.repo and h.number = i.number
        where i.left_at is not null and i.head_sha = p_sha and i.read_via <> '' and i.read_via = any(spellings)
    ) at_commit;
end
$$;

create or replace function public.check_states_rekey_former_heads(p_old_repo text, p_new_repo text, p_number integer) returns void
    language plpgsql
    as $$
declare
    cutoff timestamptz;
begin
    if p_old_repo = p_new_repo then
        return;
    end if;
    select greatest(s.opened_at, o.opened_at,
            case when s.state <> 'merged' then s.closed_at end,
            case when o.state <> 'merged' then o.closed_at end)
        into cutoff
        from pull_request_heads s, pull_request_heads o
        where s.repo = p_new_repo and s.number = p_number
            and o.repo = p_old_repo and o.number = p_number;
    if not found then
        return;
    end if;
    update pull_request_heads s
        set closed_at = greatest(s.closed_at, o.closed_at),
            opened_at = greatest(s.opened_at, o.opened_at)
        from pull_request_heads o
        where s.repo = p_new_repo and s.number = p_number
            and o.repo = p_old_repo and o.number = p_number;
    perform pull_request_commit_left(p_new_repo, p_number, later.head_sha, later.left_event_at, later.left_at)
    from (
        select i.head_sha, max(i.left_event_at) as left_event_at, max(i.left_at) as left_at from pull_request_item_heads i
        where i.repo in (regexp_replace(lower(p_old_repo), '\.git$', ''), regexp_replace(lower(p_new_repo), '\.git$', ''))
            and i.number = p_number and i.left_at is not null
        group by i.head_sha
    ) later;
    update pull_request_item_heads i set left_at = null, left_event_at = null
    where i.repo = regexp_replace(lower(p_new_repo), '\.git$', '') and i.number = p_number and i.left_at is not null
        and cutoff is not null and (i.left_event_at is null or i.left_event_at <= cutoff);
end
$$;

CREATE OR REPLACE FUNCTION public.settle_pull_request_item_claim_marks(p_repo text, p_number integer, p_writes jsonb DEFAULT '[]'::jsonb)
 RETURNS void
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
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
    perform 1 from public.delivery_pull_requests d where regexp_replace(lower(d.repo), '\.git$', '') = v_repo and d.number = p_number
        order by d.repo collate "C" for no key update;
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
            or exists (select from public.delivery_pull_requests d
                where regexp_replace(lower(d.repo), '\.git$', '') = v_repo and d.number = p_number))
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
end $function$;
