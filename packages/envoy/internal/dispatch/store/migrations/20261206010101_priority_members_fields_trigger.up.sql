-- 20261206010101_priority_members_fields_trigger.up.sql — the three deferred constraint triggers on
-- replaces: 20261206010101_priority_members_fields_trigger.up.sql sha256:d94c2f9e701db84ac90696cdf32c315f5eed7a89f33fe1b58a2fdb4e6b9012ef
-- `issues` that keep the values 20261206010100 stores on `priority_members` equal to its issue's,
-- and keep no row of an issue that is gone, the immediate twins of the four deferred triggers
-- 20261203101732 and 20261205103100 put on `issues`, whose recomputes take the table's lock
-- exclusive, and the function of `events_session_title` that takes the lock before the session's
-- title row.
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
--     exclusive at its commit (priority_members_mark_exclusive, 20261206010000).
--     `issues_issue_resolved_insert_exclusive` and `issues_issue_resolved_update_exclusive` mark it
--     so on the same writes as `issues_issue_resolved_insert` and `issues_issue_resolved_update`
--     (20261205103100), whose `issue_resolved_recompute` takes the same lock exclusive.
--   - `events_session_title` (20261117100015) is replaced by the same function that first takes
--     the lock as the three triggers above take it (priority_members_lock_shared), and only then
--     upserts the session's row of `session_titles`, so no transaction holds a session's title row
--     while it waits for the lock.
--
-- The title's function is replaced here, in the transaction that creates the first triggers that
-- take the lock shared and the last twins, and not before it. Before this commit no trigger takes
-- the lock shared and the title takes no lock, as before this release. A title that took the lock
-- before the twins on `issues` existed would take it shared in a transaction whose recompute,
-- queued after the title (an append, then a child made under a member), then asks for it
-- exclusive, and two such transactions, or one beside a comment of the same session, deadlock.
-- The twins on `priority_tuples` and on `issue_components` are 20261206010000's and
-- 20261206010001's, which sort before this migration, so from this commit on every trigger that
-- takes the lock exclusive has its twin, and every stop of the deploy keeps the lock's order. What
-- each writes, under which mode of `priority_members_lock`, and why no deadlock forms is written
-- once, in the header of 20261206010103_issues_in_flight.up.sql.
--
-- Locks and pre-deploy census: every statement here is a `set`, `create trigger` or
-- `create function`, so the pre-deploy census exempts this migration from
-- `pgmigrate.CensusTableLimit` (catalog-only: no row of any existing table is read or rewritten).
-- `create trigger` takes SHARE ROW EXCLUSIVE on `issues` (waits for writers only, never for
-- readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this migration locks
-- no other existing table, for the reason 20261206010100 gives; `create or replace function` locks
-- the function alone, not `events`, whose trigger keeps its definition and calls the new body from
-- the next firing on. Between 20261206010100 and this migration an update of the fields or the
-- pair fires neither trigger, so the fill (20261206010102) waits for every transaction older than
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

create trigger issues_issue_resolved_insert_exclusive
  after insert on issues
  for each row
  execute function priority_members_mark_exclusive();

create trigger issues_issue_resolved_update_exclusive
  after update of parent_key, project_key, priority, repo on issues
  for each row
  when (old.parent_key is distinct from new.parent_key
     or old.project_key is distinct from new.project_key
     or old.priority is distinct from new.priority
     or old.repo is distinct from new.repo)
  execute function priority_members_mark_exclusive();

create or replace function events_session_title() returns trigger language plpgsql as $$
begin
  perform public.priority_members_lock_shared();
  insert into session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$$;
