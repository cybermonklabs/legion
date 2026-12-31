-- merge_bot_staging_pushes.cancel_reason: the reason of the push that the bot sends after this
-- push, stored with this push's first lost work (mergebot.PushOutsideCancel or
-- mergebot.PushRunsAgain). A recovery that stopped after it stored its lost work and before its
-- next push finishes from the stored rows, so the next push keeps the reason the bot chose when it
-- stored them. Null where the push has no lost work, or where an earlier build stored it: such
-- rows read as an outside cancel's, which counts towards the staging's limit of lost runs.
-- merge_bot_staging_pushes.cancel_named_pull_requests: the pull requests that the departures of
-- that recovery's third end name, as merge_bot_staging_left.named_pull_requests holds them: empty
-- for a run that ended with no job to name, null where they are not known, as for lost work an
-- earlier build stored. Both belong to the one recovery of a push, so they stand on the push and
-- not on each row of its lost work.
-- merge_bot_staging_pushes.timed_out: the jobs of the push's run that GitHub ended at their time
-- limit, as the jobs read that confirmed it named them, stored with the run's end. A later read
-- that cannot read a job's annotations shows the job cancelled; the bot reads these names as its
-- timeout, so failed test work in a cancelled run stays a result. Null where no read confirmed one.
-- merge_bot_staging_cancels_refuse_timed_out: a push with a stored timeout takes no lost work.
-- This release's store refuses that itself; the trigger also refuses the insert of a pod of the
-- release before this one, which read the push before its timeout was stored and would then send
-- the next push. That pod's step ends with the error and sends nothing. Every writer of either
-- table holds the staging's row lock (mergebotstore transition), so the trigger's read sees a
-- timeout stored before it. The function reads only bot-only tables that no row policy covers, so
-- it runs with the writer's rights, and PUBLIC may not execute it.
-- Rollout: three nullable columns on a bot-only table, so no row is rewritten and nothing is locked
-- past the catalog change. The release before this one names its columns in every insert and
-- reads none of the three, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). It locks both tables at once and never
-- waits for them, the form that section gives a migration that locks several tables. After an image
-- rollback, the earlier release stores no timeout, so the trigger refuses none of its writes but
-- lost work for a push that this release timed out; that push holds the completion stamped with its
-- timeout, and the earlier release's 30-minute stall rule ends its staging.
set local lock_timeout = '3s';
lock table public.merge_bot_staging_cancels, public.merge_bot_staging_pushes in access exclusive mode nowait;
-- The number of a pull request is an integer in every table.
-- squawk-ignore prefer-bigint-over-int
alter table public.merge_bot_staging_pushes add column cancel_reason text, add column cancel_named_pull_requests integer[], add column timed_out text[];
create function public.merge_bot_staging_cancels_refuse_timed_out() returns trigger language plpgsql as $$
begin
  if exists (select from public.merge_bot_staging_pushes p where p.repo = new.repo and p.staging = new.staging and p.n = new.n and p.timed_out is not null) then
    raise exception 'merge bot staging % push % holds a stored timeout, so it takes no lost work', new.staging, new.n using errcode = 'check_violation';
  end if;
  return new;
end
$$;
revoke execute on function public.merge_bot_staging_cancels_refuse_timed_out() from public;
create trigger merge_bot_staging_cancels_refuse_timed_out before insert on public.merge_bot_staging_cancels
  for each row execute function public.merge_bot_staging_cancels_refuse_timed_out();
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (cancel_reason, cancel_named_pull_requests, timed_out) on public.merge_bot_staging_pushes to dispatch_reader;
  end if;
end
$$;
