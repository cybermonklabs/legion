-- replaces: 20261230110130_merge_bot_staging_departure_issues.up.sql sha256:9de3fd6e012b816bb3d05749e4338e8ccf7ef2ea8bf31e8e57e2feb085524c1d
-- Edited before any release ran it (legion-envoy-v76.0.0 holds no copy of this file): the edit adds
-- set local lock_timeout = '500ms', so a try waits at most 500 ms for a lock and holds the reads
-- and writes queued behind its ACCESS EXCLUSIVE request no longer; the runner tries again after
-- its pause. A database that ran the first text holds the same schema.
-- The issue each member's notice tells after an unknown or stalled ending, keyed by the member's
-- pull request number, where it is not the claim the member was staged with: the claim the
-- latest evaluation knew at the staged head when the staging ended. An empty value tells no
-- issue. A member with no entry tells its staged claim. mergebotstore.Store.EndUnknownStaging and
-- EndStalledStaging write it with the verdict, and the untold-notice query reads it.
-- Rollout: a column with a constant default, which rewrites no row and keeps every insert and
-- update of the release before this one valid; that release never reads it, and its notices tell
-- the staged claims. The catalog change holds merge_bot_stagings ACCESS EXCLUSIVE for its catalog
-- write.
set local lock_timeout = '500ms';
alter table merge_bot_stagings add column departure_issues jsonb not null default '{}'::jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (departure_issues) on public.merge_bot_stagings to dispatch_reader;
  end if;
end
$$;
