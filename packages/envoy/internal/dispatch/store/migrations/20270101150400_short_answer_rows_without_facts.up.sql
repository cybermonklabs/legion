-- The server of the release before reads a short answer from its node, and goes on with a row that has null here. Its
-- command envoy-dispatch census --store does not: it stops with an error at such a row, and it reports each part without
-- a row in going_events. So do not run that release's command from the start of this release's rollout, nor after a
-- return to that release until an hour after the last answer that this release took.
--
-- alter table takes ACCESS EXCLUSIVE on going_requests, for a change of the catalog alone. Readers and writers queue
-- behind the wait for that lock, so the wait ends after 1.5 s, and the runner then tries again. The limit exceeds
-- deadlock_timeout, 1 s by default, because only then does PostgreSQL cancel a routine autovacuum that holds the lock back.
set local lock_timeout = '1500ms';
alter table public.going_requests
  alter column words drop not null,
  alter column created_at drop not null,
  alter column created_at drop default,
  alter column ends_at drop not null;
