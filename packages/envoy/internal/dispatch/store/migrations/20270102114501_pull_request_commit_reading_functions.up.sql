-- 20270102114501_pull_request_commit_reading_functions.up.sql: the functions of the move of the last stored reading of the commits into pull_request_items.
--
-- commit_reading_head, _base and _version say which reading it is. Its two lists stand in the item only where own_inputs does not
-- hold the same ones, and pull_request_item_reading_list gives them from either place. An event changes own_inputs and stores no
-- reading, because it does not know the base from GitHub's answer. Then pull_request_items_commit_reading takes the lists of the
-- stored reading out of the own_inputs that go.
--
-- store_pull_request_commit_keys stores a reading, and without a commit it forgets the stored one. It writes the head row, which
-- the release before reads, and pull_request_heads_reading_to_item copies each such write into the item until the old columns go.
-- Its caller has locked the head row, so the file that drops them waits for a call that still runs.
--
-- pull_request_commit_readings_apart() lists the pull requests for which the two places do not say the same.
--
-- copy_pull_request_commit_readings copies one of twenty parts, by the number modulo 20, and passes over a pull request that
-- another write holds. Without a part it takes each one, and its caller has locked both tables. An item that it makes gets a mark:
-- readers work its claims out until the worker has settled that mark.
create function public.pull_request_item_reading_list(p_head text, p_list text[], p_inputs jsonb, p_field text) returns text[]
    language sql immutable parallel safe
    as $$
    select case when p_list is not null then p_list
        when p_head is not null then array(select jsonb_array_elements_text(p_inputs->'inputs'->p_field))
        else '{}'::text[] end
$$;

create function public.pull_request_items_commit_reading() returns trigger
    language plpgsql
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    if new.commit_reading_head is null then
        new.commit_reading_base := null; new.commit_reading_version := null;
        new.commit_reading_keys := null; new.commit_reading_trailer_keys := null;
        return new;
    end if;
    if new.commit_reading_keys is null or new.commit_reading_trailer_keys is null then
        new.commit_reading_keys := public.pull_request_item_reading_list(old.commit_reading_head, old.commit_reading_keys, old.own_inputs, 'CommitKeys');
        new.commit_reading_trailer_keys := public.pull_request_item_reading_list(old.commit_reading_head, old.commit_reading_trailer_keys, old.own_inputs, 'CommitTrailerKeys');
    end if;
    if (new.commit_reading_head, new.commit_reading_base, new.commit_reading_version::text, to_jsonb(new.commit_reading_keys), to_jsonb(new.commit_reading_trailer_keys))
        is not distinct from (new.own_inputs->>'head_sha', new.own_inputs->>'base_ref', new.own_inputs->>'version',
            new.own_inputs->'inputs'->'CommitKeys', new.own_inputs->'inputs'->'CommitTrailerKeys') then
        new.commit_reading_keys := null; new.commit_reading_trailer_keys := null;
    end if;
    return new;
end
$$;

create function public.pull_request_heads_reading_to_item() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    if tg_op = 'DELETE' or tg_op = 'UPDATE' and (regexp_replace(lower(new.repo), '\.git$', ''), new.number) is distinct from (regexp_replace(lower(old.repo), '\.git$', ''), old.number) then
        update public.pull_request_items i set commit_reading_head = null
        where i.repo = regexp_replace(lower(old.repo), '\.git$', '') and i.number = old.number and i.commit_reading_head is not null;
    end if;
    if tg_op = 'DELETE' then
        return null;
    elsif new.commit_keys_head is null then
        update public.pull_request_items i set commit_reading_head = null
        where i.repo = regexp_replace(lower(new.repo), '\.git$', '') and i.number = new.number and i.commit_reading_head is not null;
        return null;
    end if;
    insert into public.pull_request_items (repo, number) values (regexp_replace(lower(new.repo), '\.git$', ''), new.number) on conflict do nothing;
    update public.pull_request_items i
    set commit_reading_head = new.commit_keys_head, commit_reading_base = new.commit_keys_base, commit_reading_version = new.commit_keys_version,
            commit_reading_keys = coalesce(new.commit_keys, '{}'), commit_reading_trailer_keys = coalesce(new.commit_trailer_keys, '{}')
    where i.repo = regexp_replace(lower(new.repo), '\.git$', '') and i.number = new.number;
    return null;
end
$$;

create function public.store_pull_request_commit_keys(p_repo text, p_number integer, p_head text, p_base text, p_keys text[], p_trailer_keys text[], p_version integer) returns void
    language plpgsql
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    update public.pull_request_heads h
    set commit_keys_head = p_head, commit_keys_base = p_base, commit_keys = p_keys, commit_trailer_keys = p_trailer_keys, commit_keys_version = p_version
    where h.repo = p_repo and h.number = p_number and (p_head is null or h.head_sha = p_head and h.base_ref = p_base);
end
$$;

create function public.pull_request_commit_readings_apart() returns table (repo text, number integer)
    language sql stable security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
    select h.item, h.number
    from (select regexp_replace(lower(h.repo), '\.git$', '') as item, h.* from public.pull_request_heads h where h.commit_keys_head is not null) h
    left join public.pull_request_items i on i.repo = h.item and i.number = h.number
    group by h.item, h.number
    having not bool_and((i.commit_reading_head, i.commit_reading_base, i.commit_reading_version, public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_keys, i.own_inputs, 'CommitKeys'), public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_trailer_keys, i.own_inputs, 'CommitTrailerKeys'))
        is not distinct from (h.commit_keys_head, h.commit_keys_base, h.commit_keys_version, coalesce(h.commit_keys, '{}'), coalesce(h.commit_trailer_keys, '{}')))
    union all
    select i.repo, i.number from public.pull_request_items i
    where i.commit_reading_head is not null and not exists (select from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = i.repo and h.number = i.number and h.commit_keys_head is not null)
$$;

create function public.copy_pull_request_commit_readings(p_part integer) returns integer
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    v_repos text[];
    v_numbers integer[];
    v_made jsonb;
begin
    with picked as materialized (
        select a.repo, a.number from public.pull_request_commit_readings_apart() a where p_part is null or a.number % 20 = p_part order by a.repo, a.number
    ), free as materialized (
        select p.repo, p.number from picked p where p_part is null or pg_try_advisory_xact_lock(hashtextextended('pull-request-link-read:' || regexp_replace(lower(p.repo), '\.git$', '') || '#' || p.number, 0))
    ), held as materialized (
        select h.repo, h.number from public.pull_request_heads h join free f on f.repo = regexp_replace(lower(h.repo), '\.git$', '') and f.number = h.number
        where h.commit_keys_head is not null for no key update of h skip locked
    )
    select array_agg(h.repo), array_agg(h.number) into v_repos, v_numbers from held h;
    with made as (
        insert into public.pull_request_items (repo, number, first_unread_at)
        select regexp_replace(lower(h.repo), '\.git$', ''), h.number, min(h.event_at) from unnest(v_repos, v_numbers) p(repo, number)
        join public.pull_request_heads h on h.repo = p.repo and h.number = p.number group by 1, 2
        on conflict do nothing returning repo, number
    )
    select jsonb_agg(jsonb_build_object('repo', m.repo, 'number', m.number, 'head_sha', '')) into v_made from made m;
    if v_made is not null then
        perform public.maintain_pull_request_item_claims(v_made, true);
    end if;
    update public.pull_request_items i
    set commit_reading_head = h.commit_keys_head, commit_reading_base = h.commit_keys_base, commit_reading_version = h.commit_keys_version,
            commit_reading_keys = coalesce(h.commit_keys, '{}'), commit_reading_trailer_keys = coalesce(h.commit_trailer_keys, '{}')
    from unnest(v_repos, v_numbers) p(repo, number)
    join public.pull_request_heads h on h.repo = p.repo and h.number = p.number
    where i.repo = regexp_replace(lower(h.repo), '\.git$', '') and i.number = h.number;
    return coalesce(cardinality(v_repos), 0);
end
$$;

revoke all on function public.pull_request_items_commit_reading(), public.pull_request_heads_reading_to_item(),
    public.pull_request_commit_readings_apart(), public.copy_pull_request_commit_readings(integer),
    public.store_pull_request_commit_keys(text, integer, text, text, text[], text[], integer) from public;
