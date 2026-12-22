-- replaces: 20261206095643_priority_members_rank_trigger.up.sql sha256:49ce05a76389a1848953d246329bcc5c29bbc2a130663095a41df8a4ac70c793
-- replaces: 20261206095643_priority_members_rank_trigger.up.sql sha256:2f46092ac6b5ea439e975c3778f097958bccdda76ea95d2dec74a2f7bf9c5d4a
-- 20261206095643_priority_members_rank_trigger.up.sql — the deferred constraint trigger on `issues`
-- that keeps the rank 20261206095642 stores on `priority_members` equal to its issue's.
--
--   - `issues_priority_members_rank`: after an update that changes `rank`, a write of the board's
--     order whichever build writes it, it writes the new rank onto that issue's rows in place
--     (issues_priority_members_rank, 20261206095642), under the table's lock in shared mode.
--
-- It is a trigger of its own rather than a fifth column of `issues_priority_members_fields`
-- (20261206010101), which watches four already: changing that trigger's columns means dropping it
-- and creating it again, and `drop trigger` takes ACCESS EXCLUSIVE on `issues`, which every read
-- of an issue waits behind.
-- `create trigger` takes SHARE ROW EXCLUSIVE alone. The creation time 20261206095642 stores beside
-- the rank is written when an issue is made and never changes, so no trigger keeps it.
--
-- Its function takes the lock shared, so it needs no immediate twin: a transaction whose first
-- trigger takes the lock shared and a later one exclusive is marked by the later one's twin, and
-- this trigger then takes it exclusive with the rest (priority_members_lock_shared, 20261206010100;
-- TestEveryTriggerThatTakesThePriorityMembersLockExclusiveHasAFlagTwin reads it as shared). What
-- each writer takes and why no deadlock forms is written once in
-- 20261206010101_priority_members_fields_trigger.up.sql, the common lock commentary.
--
-- Locks: every statement is a `set` or `create trigger`, so no existing row is read or rewritten.
-- `create trigger` takes SHARE ROW EXCLUSIVE on `issues` (waits for writers, never readers),
-- under this migration's `lock_timeout`, shorter than
-- `deadlock_timeout`, and this migration locks no other existing table, for the reason
-- 20261206010100 gives. Between 20261206095642 and this migration a write of the rank fires no
-- trigger, so the fill (20261206095644) waits for every transaction older than its progress row,
-- which this migration's commit precedes.
set local lock_timeout = '500ms';

create constraint trigger issues_priority_members_rank
  after update of rank on issues
  deferrable initially deferred
  for each row
  when (old.rank is distinct from new.rank)
  execute function issues_priority_members_rank();
