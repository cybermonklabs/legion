-- The files in conflict of a conflict departure as the staging worker named them, and how many
-- files conflict, which is more than it names when its answer holds no more. The merge bot writes
-- both with a conflict departure (mergebotstore.Store.RecordStagingBuild and EndStaging), null on
-- every other departure, and the departure's tell lists the files from them. test still holds the
-- files joined with ", ".
-- Rollout: two nullable columns with no default, which rewrite no row and keep every insert and
-- update of the release before this one valid; that release never reads them, and its tells list
-- the files of test. The catalog change holds merge_bot_staging_left ACCESS EXCLUSIVE for its
-- catalog write.
set local lock_timeout = '500ms';
alter table merge_bot_staging_left add column files text[], add column file_count integer;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (files, file_count) on public.merge_bot_staging_left to dispatch_reader;
  end if;
end
$$;
