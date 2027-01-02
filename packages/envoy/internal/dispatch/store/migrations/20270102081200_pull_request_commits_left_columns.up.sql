-- 20270102081200_pull_request_commits_left_columns.up.sql: each commit of a pull request gets the time when a push replaced it.
--
-- pull_request_former_heads holds that time so far. left_event_at is the time of the push's event at GitHub, and left_at the time
-- of its write here. left_at is null where no push replaced the commit.

set local lock_timeout = '1s';
alter table public.pull_request_item_heads
    add column left_at timestamptz,
    add column left_event_at timestamptz,
    add constraint pull_request_item_heads_left_check check (left_event_at is null or left_at is not null) not valid;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (left_at, left_event_at) on public.pull_request_item_heads to dispatch_reader;
    end if;
end
$$;
