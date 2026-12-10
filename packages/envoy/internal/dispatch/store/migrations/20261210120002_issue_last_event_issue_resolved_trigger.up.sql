-- 20261210120002_issue_last_event_issue_resolved_trigger.up.sql — the writer of the last_event_id
-- copy 20261210120000 adds to issue_resolved: the three deferred constraint triggers on
-- issue_last_event (20261203094524) that run issue_last_event_issue_resolved at the commit of each
-- write of an issue's row there, which copies its last_event_id onto the issue's row of
-- issue_resolved.
--
--   - issue_last_event_issue_resolved_insert: after an insert, every one.
--   - issue_last_event_issue_resolved_update: after an update of last_event_id that changes it,
--     whether it rises (an append, an insert trigger on events, the boot fill) or falls
--     (20261203094525's delete trigger, when an issue's newest event goes).
--   - issue_last_event_issue_resolved_delete: after a delete (20261203094525's delete and truncate
--     triggers, when an issue has no event left, and the cascade of an issue's delete), which nulls
--     the copy.
-- Three triggers rather than one, since a `when` may name neither old nor new on a trigger of
-- insert and delete together. Only the highest id an issue's row ever holds matters, and the
-- transaction that writes it fires issue_last_event_issue_resolved: an upsert that a higher id
-- overtook writes nothing (store.IssueLastEventOnConflict) and fires nothing. Two transactions that
-- write one issue's row wait on that row's lock, so the one that commits last writes the copy last.
--
-- Locks and pre-deploy census: `set` and `create trigger` alone, which the census exempts from
-- pgmigrate.CensusTableLimit. `create trigger` takes SHARE ROW EXCLUSIVE on issue_last_event,
-- which waits for every transaction that wrote a row of it before it, under a 500ms lock_timeout
-- shorter than deadlock_timeout, and the migration locks no other existing table (20261210120000
-- says why the tables are apart). So every row is either committed before the triggers, and written
-- by the boot fill (store.FillIssueResolvedValues), or written under them.
set local lock_timeout = '500ms';

create constraint trigger issue_last_event_issue_resolved_insert
  after insert on issue_last_event
  deferrable initially deferred
  for each row
  execute function issue_last_event_issue_resolved();

create constraint trigger issue_last_event_issue_resolved_update
  after update of last_event_id on issue_last_event
  deferrable initially deferred
  for each row
  when (old.last_event_id is distinct from new.last_event_id)
  execute function issue_last_event_issue_resolved();

create constraint trigger issue_last_event_issue_resolved_delete
  after delete on issue_last_event
  deferrable initially deferred
  for each row
  execute function issue_last_event_issue_resolved();
