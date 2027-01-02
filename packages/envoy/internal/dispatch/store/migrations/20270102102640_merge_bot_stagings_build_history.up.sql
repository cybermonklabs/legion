-- When the merge bot recorded a staging's build, and the members the staging started with where the
-- build left some out. mergebotstore.Store.RecordStagingBuild writes both with the build: built_at
-- on each build, and started_members, in the form of members, only on a build that leaves a member
-- out, null elsewhere. The read of the stagings active at a time before the build reads
-- started_members, the day reads of departures take a departed member's staged rank from it, and
-- the staging route reports built_at.
-- Rollout: two nullable columns with no default, which rewrite no row and keep every insert and
-- update of the release before this one valid; that release never reads them, and a build that it
-- records writes neither. The catalog change holds merge_bot_stagings ACCESS EXCLUSIVE for its
-- catalog write.
set local lock_timeout = '500ms';
alter table merge_bot_stagings add column built_at timestamptz, add column started_members jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (built_at, started_members) on public.merge_bot_stagings to dispatch_reader;
  end if;
end
$$;
