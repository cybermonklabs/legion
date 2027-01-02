-- merge_bot_stagings.landing_wait: what the landing in flight waits for, or null: the reason, the pull
-- request where the wait is for one, and when the wait began (mergebot.LandingHold). The merge bot
-- writes it and the staging page shows it.
--
-- Rollout: a column that is null rewrites no row, and the release before this one names its columns
-- in every insert. It does not read the column. The way back is an image rollback alone, once each
-- repository in land mode has drained (merge-bot.md, "A repository leaves `land` through `drain`"):
-- the release before does not read a member that left a landing, and tries to merge it.
--
-- merge_bot_stagings is a busy table (busy_tables.txt), so this file locks it alone, and
-- 20270101100536_merge_bot_untold_layers adds the column of merge_bot_merges.
set local lock_timeout = '3s';
alter table public.merge_bot_stagings add column landing_wait jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (landing_wait) on public.merge_bot_stagings to dispatch_reader;
  end if;
end
$$;
