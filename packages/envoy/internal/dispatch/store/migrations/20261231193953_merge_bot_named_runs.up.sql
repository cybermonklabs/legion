-- merge_bot_staging_pushes.named: the targets of a named-test run (mergebot.StagingPush.Named),
-- which tests only them at the staging's commit, as the second run of a failed group's failed
-- tests (R5) does. Null for a run of the full list.
-- merge_bot_staging_pushes.named_of: the push whose failed tests the named-test run runs once more.
-- Null where named is null.
-- Rollout: two nullable columns on a bot-only table. The release before this one names its
-- columns in every insert and reads neither, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). That release reads a named push as a
-- full run: its plan check refuses the named plan, and the push ends with no result.
set local lock_timeout = '3s';
alter table public.merge_bot_staging_pushes add column named text[], add column named_of bigint;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (named, named_of) on public.merge_bot_staging_pushes to dispatch_reader;
  end if;
end
$$;
