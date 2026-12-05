-- 20261205102001_priority_members_fields_trigger.up.sql — the three deferred constraint triggers on
-- `issues` that keep the values 20261205102000 stores on `priority_members` equal to its issue's,
-- and keep no row of an issue that is gone, and the immediate twins of the two deferred triggers
-- 20261203101732 puts on `issues`, whose recompute takes the table's lock exclusive.
--
--   - `issues_priority_members_fields`: after an update that changes `project_key`, `status`,
--     `closed_at` or whether `claimed_by` is null, it writes the four onto that issue's rows.
--   - `issues_priority_members_pair`: after an update that changes `last_seq`, `last_event_at` or
--     `last_event_at_seq`, which every event append makes whichever build appends
--     (events/broker.go), it writes the three onto that issue's rows.
--   - `issues_priority_members_delete`: after a delete of an issue, it deletes that issue's rows.
--   - `issues_priority_members_insert_exclusive` and `issues_priority_members_parent_exclusive`:
--     on the same writes as `issues_priority_members_insert` and `issues_priority_members_parent`,
--     with their columns and their `when` conditions, they mark the transaction to take the lock
--     exclusive at its commit (priority_members_mark_exclusive).
--
-- What each writes, under which mode of `priority_members_lock`, and why no deadlock forms is
-- written once, in cmd/dispatch/README.md, "Database migrations", the paragraphs of
-- 20261205102000 to 20261205204952.
--
-- Locks and pre-deploy census: every statement here is a `set` or `create trigger`, so the
-- pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit` (catalog-only: no
-- row of any existing table is read or rewritten). `create trigger` takes SHARE ROW EXCLUSIVE on
-- `issues` (waits for writers only, never for readers), under a 500ms `lock_timeout` shorter than
-- `deadlock_timeout`, and this migration locks no other existing table, for the reason
-- 20261205102000 gives. Between 20261205102000 and this migration an update of the fields or the
-- pair fires neither trigger, so the fill (20261205102002) waits for every transaction older than
-- its progress row, which this migration's commit precedes.
set local lock_timeout = '500ms';

create constraint trigger issues_priority_members_fields
  after update of project_key, status, closed_at, claimed_by on issues
  deferrable initially deferred
  for each row
  when (old.project_key is distinct from new.project_key
        or old.status is distinct from new.status
        or old.closed_at is distinct from new.closed_at
        or (old.claimed_by is null) <> (new.claimed_by is null))
  execute function issues_priority_members_fields();

create constraint trigger issues_priority_members_pair
  after update of last_seq, last_event_at, last_event_at_seq on issues
  deferrable initially deferred
  for each row
  when (old.last_seq is distinct from new.last_seq
        or old.last_event_at is distinct from new.last_event_at
        or old.last_event_at_seq is distinct from new.last_event_at_seq)
  execute function issues_priority_members_pair();

create constraint trigger issues_priority_members_delete
  after delete on issues
  deferrable initially deferred
  for each row
  execute function issues_priority_members_delete();

create trigger issues_priority_members_insert_exclusive
  after insert on issues
  for each row
  when (new.parent_key is not null)
  execute function priority_members_mark_exclusive();

create trigger issues_priority_members_parent_exclusive
  after update of parent_key on issues
  for each row
  when (old.parent_key is distinct from new.parent_key)
  execute function priority_members_mark_exclusive();
