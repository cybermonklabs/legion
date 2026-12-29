-- Each other pull request that the test of a departure may name. Null says that nobody knows them, which is what an
-- older build writes, so a reader who does not see every project then reads no test.
set local lock_timeout = '500ms';
-- The number of a pull request is an integer in every table.
-- squawk-ignore prefer-bigint-over-int
alter table public.merge_bot_staging_left add column named_pull_requests integer[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (named_pull_requests) on public.merge_bot_staging_left to dispatch_reader;
  end if;
end
$$;
