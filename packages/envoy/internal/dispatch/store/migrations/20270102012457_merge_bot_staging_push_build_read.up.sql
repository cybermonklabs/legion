-- merge_bot_staging_pushes.build_read_at: the database time of the last pass of any merge bot
-- process whose read of the push's build on the build service gave no error
-- (mergebotstore.Store.RecordBuildRead). A build push that no process read for 30 minutes after
-- its send or this time, and whose build journal holds no start of a Job, ends stalled. Null where
-- no process read the push's build, or the push is not sent.
-- Rollout: a nullable column on a bot-only table. The release before this one names its columns in
-- every insert and reads none of this one, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases").
set local lock_timeout = '500ms';
alter table public.merge_bot_staging_pushes add column build_read_at timestamptz;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (build_read_at) on public.merge_bot_staging_pushes to dispatch_reader;
  end if;
end
$$;
