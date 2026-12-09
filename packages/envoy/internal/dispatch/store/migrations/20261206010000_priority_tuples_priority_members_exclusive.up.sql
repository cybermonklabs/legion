-- replaces: 20261206010000_priority_tuples_priority_members_exclusive.up.sql sha256:d60b0c518b211e23b19d02bcb8df98e487c5f063bba1b42e8ed341eac1257285
-- 20261206010000_priority_tuples_priority_members_exclusive.up.sql — the immediate twin of
-- `priority_tuples_priority_members` (20261203101733), whose recompute takes
-- `priority_members_lock` exclusive, and `priority_members_mark_exclusive`, the function of every
-- such twin.
--
--   - `priority_members_mark_exclusive`: on the write that queues a deferred trigger whose function
--     takes the lock exclusive, it records for the rest of the transaction alone (set_config's
--     is_local) that its commit takes the lock exclusive. 20261206010001 creates the twins on
--     `issue_components` with it, and 20261206010101 the twins on `issues`.
--   - `priority_tuples_priority_members_exclusive`: on the same writes as
--     `priority_tuples_priority_members`, with its `when` condition, it marks the transaction.
--
-- It sorts before the stored fields' migrations so that every twin exists by the commit of
-- 20261206010101, which creates the triggers that take the lock shared and makes
-- `events_session_title` take it before the session's title row: from that commit on, the first
-- trigger of a marked transaction takes the lock exclusive, and before it no trigger takes the lock
-- shared and the title takes no lock, as before this release. So no stop of the deploy, where the
-- release before serves between two migrations, lets a commit raise a shared hold to exclusive or
-- hold a session's title row while it waits for the lock. Until 20261206010100 defines
-- `priority_members_lock_shared`, nothing reads the setting this twin writes. Why each rule is
-- needed is owned by the lock commentary in
-- 20261206010101_priority_members_fields_trigger.up.sql.
--
-- Locks and pre-deploy census: every statement here is a `set`, `create function` or
-- `create trigger`, so the pre-deploy census exempts this migration from
-- `pgmigrate.CensusTableLimit` (catalog-only: no row of any existing table is read or rewritten).
-- `create trigger` takes SHARE ROW EXCLUSIVE on `priority_tuples` (waits for writers only, never
-- for readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this migration
-- locks no other existing table: a priority write locks `priority_tuples` and then `issues`, and an
-- issue write `issues` and then `priority_tuples` (20261203101733 gives the rule).
--
-- Its census answers `0`.

set local lock_timeout = '500ms';

create or replace function priority_members_mark_exclusive() returns trigger language plpgsql as $$
begin
  perform pg_catalog.set_config('dispatch.priority_members_exclusive', 'on', true);
  return null;
end $$;

create trigger priority_tuples_priority_members_exclusive
  after insert on priority_tuples
  for each row
  when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function priority_members_mark_exclusive();
