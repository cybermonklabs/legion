-- merge_bot_stagings.full_page_owed_at: the database time of the transaction that ended the staging
-- because the build service was full (mergebotstore.Store.EndFullStaging). From then on the staging
-- owes the merge bot's ERROR line "dispatch: merge bot: the build service is full"
-- (mergebot.BuildServiceFullMessage). Null for every other end, and for a staging in flight.
-- merge_bot_stagings.full_paged_at: the database time of the transaction that gave that line
-- (mergebotstore.Store.PageFullStagings). The transaction logs the line before it commits, so a
-- line whose transaction does not commit is given again by a later pass of any merge bot process.
-- Null until then.
-- Rollout: two nullable columns on a bot-only table. The release before this one names its columns
-- in every insert and update and reads none of these, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). The change of the catalog holds
-- merge_bot_stagings in ACCESS EXCLUSIVE for a moment; a try waits at most 500 ms for that lock, and
-- the runner tries again after a timeout.
set local lock_timeout = '500ms';
alter table public.merge_bot_stagings add column full_page_owed_at timestamptz, add column full_paged_at timestamptz;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (full_page_owed_at, full_paged_at) on public.merge_bot_stagings to dispatch_reader;
  end if;
end
$$;
