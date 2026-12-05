-- 20261205102001_priority_members_fields_trigger.up.sql — the two deferred constraint triggers on
-- `issues` that keep the values 20261205102000 stores on `priority_members` equal to its issue's.
--
-- `issues_priority_members_fields`: after an update of `issues` that changes `project_key`,
-- `status`, `closed_at` or whether `claimed_by` is null, it recomputes that issue's own rows
-- through `priority_members_recompute`, at the commit of the writer's transaction and under the
-- advisory lock every writer of the table takes, so it reads the issue as the transaction leaves
-- it and after every recompute committed before it (20261203101732 says why it is deferred and
-- locked). It recomputes no other issue's rows: a change of these fields moves no membership. The
-- two triggers 20261203101732 puts on `issues` write the values of every row they write, so an
-- insert and a move of `parent_key` need nothing of this one; a transaction that fires both
-- recomputes the issue twice, each time from the row as the transaction leaves it. A claim, a
-- release, a move of status and a close or reopen each fire it once, for one issue.
--
-- `issues_priority_members_pair`: after an update that changes `last_seq`, `last_event_at` or
-- `last_event_at_seq`, it writes the three onto that issue's rows, under the same lock at the same
-- commit (20261205102000 says why, and what it costs). Every event append's update of `issues`
-- (events/broker.go, QueueAppendWithLogins) changes `last_seq` and the pair, whichever build
-- appends, so it fires once for each append; so do 20261125144002's fill of the pair and a
-- release's append that leaves the pair as it was, which leave the rows holding what the issue
-- holds. An append names none of the four fields, so it fires no recompute.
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
