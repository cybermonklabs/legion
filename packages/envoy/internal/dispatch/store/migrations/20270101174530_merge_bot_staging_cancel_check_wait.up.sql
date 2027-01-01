-- merge_bot_staging_pushes.cancel_check_wait: the check wait configured when the merge bot stored
-- the push's first lost work (mergebot.Bot.CheckWait, the deployment's
-- DISPATCH_MERGE_BOT_CHECK_WAIT, or mergebot.CheckWait where that is zero), rounded up to a whole
-- microsecond, so it is never shorter than the bot's wait. The bot waits twice that wait only
-- before it gives up on a listed check that has not reported; it records the same wait when it
-- stores lost work for another reason, such as a run that ended with no result.
-- mergebotstore.Store.ObserveCancels writes it once, with the push's cancel_reason and
-- cancel_named_pull_requests, and a resumed recovery keeps it, whatever wait the deployment sets
-- later. Null only where the push has no lost work or a release before this one stored it.
-- Rollout: a nullable column on a bot-only table, which rewrites no row. The release before this
-- one names its columns in every insert and update and never reads this one, so it rolls beside
-- this one (internal/dispatch/store/README.md, "Rolling releases"); lost work it stores keeps a
-- null wait. The catalog change holds merge_bot_staging_pushes ACCESS EXCLUSIVE for its catalog
-- write.
set local lock_timeout = '500ms';
alter table public.merge_bot_staging_pushes add column cancel_check_wait interval;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (cancel_check_wait) on public.merge_bot_staging_pushes to dispatch_reader;
  end if;
end
$$;
