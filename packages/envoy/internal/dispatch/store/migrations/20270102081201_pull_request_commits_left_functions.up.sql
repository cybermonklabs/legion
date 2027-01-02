-- 20270102081201_pull_request_commits_left_functions.up.sql: the functions of the move of pull_request_former_heads into
-- pull_request_item_heads.
--
-- A commit can have several rows in pull_request_item_heads, one for each branch and repository name that it was seen with, and
-- each says the same of its time as a head. pull_request_former_heads_apart() lists the commits that the two tables do not tell
-- alike, with what the old one says. A commit of which only some rows have the times counts too.
--
-- copy_pull_request_former_heads copies one of ten parts: 0 to 7 of the pull requests that are not open, 8 and 9 of the open
-- ones. The head rows of a part stay locked until its copy is done, and each write of a replaced commit locks its head row
-- first. A head row that another write holds is left to 20270102081212.
--
-- pull_request_former_heads_to_items copies what an older build writes, and pull_request_item_heads_to_former what this one
-- writes. pull_request_heads_left_commits does at a close, a rename or a deletion what the foreign key and a trigger did for the
-- old table. A request may not read pull_request_item_heads, so pull_request_left_commit answers it about one commit of a pull
-- request that it has found by its own rights.

create function public.pull_request_item_heads_same_commit() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    if new.left_at is null then
        select i.left_at, i.left_event_at into new.left_at, new.left_event_at
        from public.pull_request_item_heads i
        where i.repo = new.repo and i.number = new.number and i.head_sha = new.head_sha limit 1;
    end if;
    return new;
end
$$;

create function public.pull_request_commit_left(p_repo text, p_number integer, p_sha text, p_event_at timestamptz, p_left_at timestamptz) returns void
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    v_repo text := regexp_replace(lower(p_repo), '\.git$', '');
begin
    update public.pull_request_item_heads i set left_at = p_left_at, left_event_at = p_event_at
    where i.repo = v_repo and i.number = p_number and i.head_sha = lower(p_sha)
        and (i.left_at, i.left_event_at) is distinct from (p_left_at, p_event_at);
    insert into public.pull_request_item_heads (repo, number, head_sha, read_via, left_at, left_event_at)
    select v_repo, p_number, lower(p_sha), coalesce((select regexp_replace(lower(h.read_via), '\.git$', '') from public.pull_request_heads h
            where h.number = p_number and lower(h.repo) = lower(p_repo) limit 1), ''), p_left_at, p_event_at
    where p_sha <> '' and p_repo <> '' and p_number > 0 and not exists (select from public.pull_request_item_heads i
        where i.repo = v_repo and i.number = p_number and i.head_sha = lower(p_sha))
    on conflict do nothing;
end
$$;

create function public.pull_request_former_heads_apart() returns table (repo text, number integer, head_sha text, event_at timestamptz, left_at timestamptz)
    language sql stable
    as $$
    select coalesce(f.repo, i.repo), coalesce(f.number, i.number), coalesce(f.head_sha, i.head_sha), f.event_at, f.left_at
    from (select regexp_replace(lower(o.repo), '\.git$', '') as repo, o.number, lower(o.head_sha) as head_sha, max(o.event_at) as event_at, max(o.left_at) as left_at
        from public.pull_request_former_heads o where o.head_sha <> '' group by 1, 2, 3) f
    full join (select distinct n.repo, n.number, n.head_sha, n.left_event_at, n.left_at from public.pull_request_item_heads n
        where exists (select from public.pull_request_item_heads m where m.repo = n.repo and m.number = n.number and m.head_sha = n.head_sha and m.left_at is not null)) i
        on i.repo = f.repo and i.number = f.number and i.head_sha = f.head_sha
    where (f.event_at, f.left_at) is distinct from (i.left_event_at, i.left_at)
$$;

create function public.copy_pull_request_former_heads(p_part integer) returns void
    language plpgsql
    as $$
declare
    v_repos text[];
    v_numbers integer[];
begin
    select array_agg(held.repo), array_agg(held.number) into v_repos, v_numbers from (
        select h.repo, h.number from public.pull_request_heads h
        where p_part = case when h.state = 'open' then 8 + h.number % 2 else h.number % 8 end
            and exists (select from public.pull_request_former_heads f where f.repo = h.repo and f.number = h.number)
        for no key update of h skip locked) held;
    create temporary table copied_former_heads on commit drop as
    select regexp_replace(lower(f.repo), '\.git$', '') as repo, f.number, lower(f.head_sha) as head_sha,
        max(f.left_at) as left_at, max(f.event_at) as left_event_at, max(regexp_replace(lower(coalesce(h.read_via, '')), '\.git$', '')) as read_via
    from unnest(v_repos, v_numbers) p(repo, number)
    join public.pull_request_former_heads f on f.repo = p.repo and f.number = p.number
    join public.pull_request_heads h on h.repo = p.repo and h.number = p.number
    where f.head_sha <> ''
    group by 1, 2, 3;
    update public.pull_request_item_heads i set left_at = c.left_at, left_event_at = c.left_event_at
    from copied_former_heads c
    where i.repo = c.repo and i.number = c.number and i.head_sha = c.head_sha and (i.left_at, i.left_event_at) is distinct from (c.left_at, c.left_event_at);
    insert into public.pull_request_item_heads (repo, number, head_sha, read_via, left_at, left_event_at)
    select c.repo, c.number, c.head_sha, c.read_via, c.left_at, c.left_event_at from copied_former_heads c
    where not exists (select from public.pull_request_item_heads i where i.repo = c.repo and i.number = c.number and i.head_sha = c.head_sha)
    on conflict do nothing;
    drop table copied_former_heads;
end
$$;

create function public.pull_request_former_heads_to_items() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    if tg_op = 'DELETE' or tg_op = 'UPDATE' and (new.repo, new.number, new.head_sha) is distinct from (old.repo, old.number, old.head_sha) then
        update public.pull_request_item_heads i set left_at = null, left_event_at = null
        where i.repo = regexp_replace(lower(old.repo), '\.git$', '') and i.number = old.number and i.head_sha = lower(old.head_sha) and i.left_at is not null;
    end if;
    if tg_op <> 'DELETE' then
        perform public.pull_request_commit_left(new.repo, new.number, new.head_sha, new.event_at, new.left_at);
    end if;
    return null;
end
$$;

create function public.pull_request_item_heads_to_former() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    if new.left_at is null then
        delete from public.pull_request_former_heads f using public.pull_request_heads h
        where h.number = new.number and regexp_replace(lower(h.repo), '\.git$', '') = new.repo
            and f.repo = h.repo and f.number = h.number and lower(f.head_sha) = new.head_sha;
    else
        insert into public.pull_request_former_heads as f (repo, number, head_sha, event_at, left_at)
        select h.repo, h.number, new.head_sha, new.left_event_at, new.left_at from public.pull_request_heads h
        where h.number = new.number and regexp_replace(lower(h.repo), '\.git$', '') = new.repo
        on conflict (repo, number, head_sha) do update set event_at = excluded.event_at, left_at = excluded.left_at
        where (f.event_at, f.left_at) is distinct from (excluded.event_at, excluded.left_at);
    end if;
    return null;
end
$$;

create function public.pull_request_heads_left_commits() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    if tg_op = 'UPDATE' and new.repo is distinct from old.repo then
        perform public.pull_request_commit_left(new.repo, new.number, left_commit.head_sha, left_commit.left_event_at, left_commit.left_at)
        from (select distinct i.head_sha, i.left_event_at, i.left_at from public.pull_request_item_heads i
            where i.repo = regexp_replace(lower(old.repo), '\.git$', '') and i.number = old.number and i.left_at is not null) left_commit
        where regexp_replace(lower(new.repo), '\.git$', '') <> regexp_replace(lower(old.repo), '\.git$', '');
    end if;
    update public.pull_request_item_heads i set left_at = null, left_event_at = null
    where i.repo = regexp_replace(lower(old.repo), '\.git$', '') and i.number = old.number and i.left_at is not null
        and (tg_op = 'DELETE' or new.state = 'closed' or i.repo <> regexp_replace(lower(new.repo), '\.git$', ''));
    return null;
end
$$;

create function public.pull_request_left_commit(p_repo text, p_number integer, p_sha text) returns boolean
    language sql stable security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
    select exists (select from public.pull_request_item_heads i
        where i.repo = regexp_replace(lower(p_repo), '\.git$', '') and i.number = p_number and i.head_sha = lower(p_sha) and i.left_at is not null)
$$;

revoke all on function public.pull_request_item_heads_same_commit() from public;
revoke all on function public.pull_request_left_commit(text, integer, text) from public;
grant execute on function public.pull_request_left_commit(text, integer, text) to dispatch_app;
revoke all on function public.pull_request_commit_left(text, integer, text, timestamptz, timestamptz) from public;
revoke all on function public.pull_request_former_heads_to_items() from public;
revoke all on function public.pull_request_item_heads_to_former() from public;
revoke all on function public.pull_request_heads_left_commits() from public;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (left_at, left_event_at) on public.pull_request_item_heads to dispatch_reader;
    end if;
end
$$;
