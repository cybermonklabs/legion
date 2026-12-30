-- 20261230022900_window_readiness_retry.up.sql: when the merge window's readiness repair asks GitHub
-- again about a pull request whose readiness its last read left incomplete.
--
-- readiness_retries counts the incomplete reads in a row since the pull request's last event, up to
-- the last step of the wait, and readiness_retry_at is the time of the next one. A complete read sets
-- them to 0 and null. The repair works out from both when the last read began, so an event that a
-- server of the release before stores also ends the wait.
--
-- That release writes neither column, and each read of it leaves them as they are. Its repair reads
-- without a wait, as before.
--
-- Locks: ACCESS EXCLUSIVE on pull_request_window_facts for this short transaction. A constant default
-- rewrites no row.
alter table public.pull_request_window_facts
  add column readiness_retry_at timestamptz,
  -- squawk-ignore prefer-bigint-over-int
  add column readiness_retries int not null default 0;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (readiness_retry_at, readiness_retries) on public.pull_request_window_facts to dispatch_reader;
  end if;
end
$$;
