-- merge_bot_merges.untold_layers: the pull requests of this merge whose issues are owed a notice, which
-- mergebotstore.UntoldMerges reads: the merge did not give the default branch the change that the
-- staging tested. A told notice leaves the array.
--
-- Rollout: a column with a constant default rewrites no row, and the release before this one names
-- its columns in every insert. It does not read the column. The way back is an image rollback alone,
-- once each repository in land mode has drained (merge-bot.md, "A repository leaves `land` through
-- `drain`"): the release before does not read a member that left a landing, and tries to merge it.
--
-- merge_bot_merges is a busy table (busy_tables.txt), so this file locks it alone, apart from
-- 20270101100535_merge_bot_landing_wait.
set local lock_timeout = '3s';
alter table public.merge_bot_merges add column untold_layers bigint[] not null default '{}'::bigint[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (untold_layers) on public.merge_bot_merges to dispatch_reader;
  end if;
end
$$;
