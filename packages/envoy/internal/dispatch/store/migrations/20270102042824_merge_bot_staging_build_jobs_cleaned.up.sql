-- merge_bot_stagings.build_jobs_cleaned_at: the database time at which a merge bot process found
-- that a build staging that ended left no Job to delete on the build service
-- (mergebotstore.Store.MarkBuildJobsCleaned). Null for a staging in flight, a staging tested on
-- GitHub, and an ended build staging whose Jobs the bot has not yet all deleted or refused. The
-- bot's cleanup at each staging step (mergebotstore.Store.BuildJobsToDelete) reads the build
-- journal of the build stagings where it is null alone, through merge_bot_stagings_build_jobs_open.
-- Rollout: a nullable column on a bot-only table. The release before this one names its columns in
-- every insert and reads none of this one, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases").
set local lock_timeout = '500ms';
alter table public.merge_bot_stagings add column build_jobs_cleaned_at timestamptz;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (build_jobs_cleaned_at) on public.merge_bot_stagings to dispatch_reader;
  end if;
end
$$;
