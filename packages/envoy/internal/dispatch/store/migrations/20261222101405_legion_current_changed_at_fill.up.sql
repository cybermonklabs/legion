-- 20261222101405_legion_current_changed_at_fill.up.sql
--
-- Fills legion_current.changed_at (20261222063004_legion_current_changed_at) for the rows it
-- already held when that migration committed: the moment each field took its value, where an
-- earlier row of the field shows that the value changed.
--
-- The rule rests on the intake's invariant: legion_observations holds a row of a field only where
-- its value moved, one row per value it took. Both of the intake's writers insert a row only where
-- the value is distinct from legion_current's (legion's recordObservations, a whole read, and
-- recordEvents, a batch of state events, each comparing the field's newest value with Postgres's
-- jsonb comparison), and recordEvents writes each field once per batch, at its last value. So a
-- field's newest row, the one legion_current holds, is distinct from the row before it wherever
-- there is one, and the newest change of the field, which the rule of 20261222063004 takes (the
-- newest row whose value is distinct from the row before it, at coalesce(changed_at,
-- observed_at)), is that newest row, at its observed_at: legion_observations.changed_at is new and
-- null on every row written before that migration, and a row written after it moved its field's
-- legion_current row through the trigger, which set changed_at there already. A field with no
-- earlier row has no change Dispatch saw, and stays null, its start not seen. Where a row repeats
-- the value before it, which no writer of this module writes, the two rules differ: this one takes
-- the repeat's moment, and the history's rule the first row of the run.
--
-- So the fill reads no history but the one probe of each field it fills: whether the field has a
-- row older than legion_current's, through legion_observations_point (project, issue_key, field,
-- observed_at), a scalar subquery per row that stops at the first index entry it finds, so it reads
-- no other field's rows and none of the field's but one, whatever the history holds. It fills only
-- the rows whose changed_at is null: one the trigger has written since 20261222063004 committed
-- holds its own.
--
-- Locks: ROW EXCLUSIVE on legion_current and ACCESS SHARE on legion_observations, and a row lock on
-- each row it fills until its commit; no ACCESS EXCLUSIVE, which 20261222063004 took and released
-- in a transaction of its own. A read of either table waits for nothing: ROW EXCLUSIVE conflicts
-- with no read's lock, and a read sees the rows as they stood before the fill until it commits.
-- The fill takes the observations' lock first (legion.ObservationsLockKey, the transaction
-- advisory lock (6901, 0) every insert of this build into legion_observations takes before it
-- writes), so an intake write of this build waits for that lock until the fill commits, and never
-- for a row the fill holds while the fill waits for one it holds: the two take turns rather than
-- lock each other's rows in two orders. A write of the build before this one takes no such lock;
-- it waits only where its trigger's upsert meets a row the fill has filled, until the fill commits.
select pg_advisory_xact_lock(6901, 0);

update legion_current kept
   set changed_at = kept.observed_at
 where kept.changed_at is null
   and (
     select true
     from legion_observations earlier
     where earlier.project = kept.project and earlier.issue_key = kept.issue_key
       and earlier.field = kept.field and earlier.observed_at < kept.observed_at
     limit 1
   );
