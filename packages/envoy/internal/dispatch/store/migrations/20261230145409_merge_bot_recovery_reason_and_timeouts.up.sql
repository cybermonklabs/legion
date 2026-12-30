-- merge_bot_staging_cancels.reason: the reason of the push that the bot sends after the push whose
-- lost work a row stores (mergebot.PushOutsideCancel or mergebot.PushRunsAgain). A recovery that
-- stopped after it stored its lost work and before its next push finishes from these rows, so the
-- next push keeps the reason the bot chose when it stored them. An earlier build stores no reason:
-- its rows read as an outside cancel's, which counts towards the staging's limit of lost runs.
-- merge_bot_staging_cancels.named_pull_requests: the pull requests that the departures of that
-- recovery's third end name, as merge_bot_staging_left.named_pull_requests holds them: empty for
-- a run that ended with no job to name, null where they are not known, as in a row an earlier
-- build stored.
-- merge_bot_staging_pushes.timed_out: the jobs of the push's run that GitHub ended at their time
-- limit, as the jobs read that confirmed it named them, stored with the run's end. A later read
-- that cannot read a job's annotations shows the job cancelled; the bot reads these names as its
-- timeout, so failed test work in a cancelled run stays a result. Null where no read confirmed one.
-- Rollout: three columns on bot-only tables, one with a constant default, so no row is rewritten
-- and nothing is locked past the catalog change. The release before this one names its columns in
-- every insert and reads none of the three, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). It locks both tables at once and never
-- waits for them, the form that section gives a migration that locks several tables.
set local lock_timeout = '3s';
lock table public.merge_bot_staging_cancels, public.merge_bot_staging_pushes in access exclusive mode nowait;
alter table public.merge_bot_staging_cancels add column reason text not null default 'outside_cancel';
-- The number of a pull request is an integer in every table.
-- squawk-ignore prefer-bigint-over-int
alter table public.merge_bot_staging_cancels add column named_pull_requests integer[];
alter table public.merge_bot_staging_pushes add column timed_out text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (reason, named_pull_requests) on public.merge_bot_staging_cancels to dispatch_reader;
    grant select (timed_out) on public.merge_bot_staging_pushes to dispatch_reader;
  end if;
end
$$;
