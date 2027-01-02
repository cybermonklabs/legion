-- replaces: 20261230145409_merge_bot_recovery_reason_and_timeouts.up.sql sha256:5cac01e36ea6d890d51cbfb0d3a9254e351257dbf0cb43a8509c5728a22dd7a7
-- Edited before any release ran it (legion-envoy-v76.0.0 holds no copy of this file): the edit lowers
-- its set local lock_timeout from '3s' to '500ms', so a try waits at most 500 ms for a lock and holds the reads
-- and writes queued behind its ACCESS EXCLUSIVE request no longer; the runner tries again after
-- its pause. A database that ran the first text holds the same schema.
-- merge_bot_staging_pushes.cancel_reason and cancel_named_pull_requests: the reason of the next push
-- (mergebot.PushOutsideCancel or mergebot.PushRunsAgain) and the pull requests that a third such
-- end's departures name, stored once with the push's first lost work, so a recovery that stops
-- before its next push finishes from them. Null where the push has no lost work or an earlier build
-- stored it; such lost work reads as an outside cancel's.
-- merge_bot_staging_pushes.timed_out: the jobs of the push's run that GitHub ended at their time
-- limit, stored with the run's end. Null where no jobs read confirmed one.
-- Rollout: three nullable columns on a bot-only table. The release before this one names its
-- columns in every insert and reads none of the three, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases").
set local lock_timeout = '500ms';
-- The number of a pull request is an integer in every table.
-- squawk-ignore prefer-bigint-over-int
alter table public.merge_bot_staging_pushes add column cancel_reason text, add column cancel_named_pull_requests integer[], add column timed_out text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (cancel_reason, cancel_named_pull_requests, timed_out) on public.merge_bot_staging_pushes to dispatch_reader;
  end if;
end
$$;
