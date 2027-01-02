-- 20270102150001_pull_request_former_heads_left.up.sql: nothing writes pull_request_former_heads from now on.
--
-- The release with 20270102081213 reads and writes the replaced commits in pull_request_item_heads alone, and triggers repeated
-- each write in pull_request_former_heads for the release before it. This file compares the two tables under a lock that keeps
-- the writes out and lets the reads through. It fails where they differ. Then pull_request_item_heads gets the triggers that
-- mark what a replaced commit owes, and the two functions that copied do nothing.
--
-- No .down.sql: pull_request_item_heads has each replaced commit, and no release that runs reads the other table.
set local lock_timeout = '1s';
lock table public.pull_request_former_heads, public.pull_request_item_heads in share row exclusive mode nowait;

do $$
declare
    v_rows bigint;
    v_apart text;
begin
    select count(*), string_agg(format('%s#%s %s', a.repo, a.number, a.head_sha), ', ' order by a.repo, a.number, a.head_sha) filter (where a.n <= 20)
    into v_rows, v_apart
    from (select f.*, row_number() over (order by f.repo, f.number, f.head_sha) as n from public.pull_request_former_heads_apart() f) a;
    if v_rows > 0 then
        raise exception 'the two records of replaced commits differ in % rows, the first of them: %', v_rows, v_apart;
    end if;
end
$$;

create trigger pull_request_item_heads_owe_insert after insert on public.pull_request_item_heads
    referencing new table as new_rows for each statement execute function public.pull_request_item_heads_owe();
create trigger pull_request_item_heads_owe_update after update on public.pull_request_item_heads
    referencing old table as old_rows new table as new_rows for each statement execute function public.pull_request_item_heads_owe();

create or replace function public.pull_request_item_heads_to_former() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    return null;
end
$$;
create or replace function public.pull_request_former_heads_to_items() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    return null;
end
$$;
