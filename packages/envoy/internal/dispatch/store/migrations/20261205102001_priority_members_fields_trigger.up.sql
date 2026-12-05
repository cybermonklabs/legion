-- 20261205102001_priority_members_fields_trigger.up.sql — the three deferred constraint triggers on
-- `issues` that keep the values 20261205102000 stores on `priority_members` equal to its issue's,
-- and keep no row of an issue that is gone.
--
-- `issues_priority_members_fields`: after an update of `issues` that changes `project_key`,
-- `status`, `closed_at` or whether `claimed_by` is null, it writes the four onto that issue's rows,
-- at the commit of the writer's transaction and under the advisory lock every writer of the table
-- takes, so it writes after every recompute committed before it (20261203101732 says why it is
-- deferred and locked). It writes no other issue's rows, and inserts and deletes none: a change of
-- these fields moves no membership. Each update that changes one of them fires it once for the
-- issue, and the firings run at the commit in the order of the updates, so the last one writes the
-- values the transaction leaves. The two triggers 20261203101732 puts on `issues` write the values
-- of every row they write, from the issue as the transaction leaves it, so an insert and a move of
-- `parent_key` need nothing of this one. A claim, a release, a move of status and a close or
-- reopen each fire it once, for one issue.
--
-- `issues_priority_members_pair`: after an update that changes `last_seq`, `last_event_at` or
-- `last_event_at_seq`, it writes the three onto that issue's rows, under the same lock at the same
-- commit (20261205102000 says why, and what it costs). Every event append's update of `issues`
-- (events/broker.go, QueueAppendWithLogins) changes `last_seq` and the pair, whichever build
-- appends, so it fires once for each append; so do 20261125144002's fill of the pair and a
-- release's append that leaves the pair as it was, which leave the rows holding what the issue
-- holds. An append names none of the four fields, so it fires only this one.
--
-- `issues_priority_members_delete`: after a delete of an issue, it deletes that issue's rows, under
-- the same lock at the same commit, so a recompute that read the issue before the delete committed
-- has committed before it deletes, and one after it reads no issue to write rows for.
--
-- Locks and pre-deploy census: every statement here is a `set` or `create trigger`, so the
-- pre-deploy census exempts this migration from `pgmigrate.CensusTableLimit` (catalog-only: no
-- row of any existing table is read or rewritten). `create constraint trigger` takes SHARE ROW
-- EXCLUSIVE on `issues` (waits for writers only, never for readers), under a 500ms `lock_timeout`
-- shorter than `deadlock_timeout`, and this migration locks no other existing table, for the
-- reason 20261205102000 gives. Between 20261205102000 and this migration an update of the fields or
-- the pair fires neither trigger, so the fill (20261205102002) waits for every transaction older
-- than its progress row, which this migration's commit precedes.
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
