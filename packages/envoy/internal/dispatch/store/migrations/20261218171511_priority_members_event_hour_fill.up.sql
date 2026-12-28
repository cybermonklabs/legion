-- 20261218171511_priority_members_event_hour_fill.up.sql — `newest_event_hour` on the rows of
-- `priority_members` stored before 20261218171510's trigger.
--
-- 20261218171510 held the table ACCESS EXCLUSIVE until it committed, so every write of a row either
-- committed before its trigger existed, and this update reads it, or fired the trigger. The update
-- writes each row whose pair names its last_seq and whose hour is null. The others keep a null hour,
-- which is their value. A second run finds no row to write.
--
-- It takes the table's advisory lock exclusive first, as each other writer of rows of more than one
-- issue does (priority_members_recompute, 20261203101732), so no event append holds one row of an
-- issue while it waits for another that this update wrote. Each append to an issue, a member or
-- not, and each event of a session whose origin has a title takes that lock at its commit
-- (20261206010101), so each waits for as long as one update of the table takes. The update runs
-- before 20261218171512 to 20261218171516 build their indexes, so it writes into none of them, and
-- before any process serves the read that uses the column.
--
-- Locks: ROW EXCLUSIVE on `priority_members`, which no read waits on, and the advisory lock, for
-- which it waits at most `lock_timeout`.
set local lock_timeout = '500ms';

select public.priority_members_lock();

update public.priority_members
set newest_event_hour = pg_catalog.date_bin('1 hour', last_event_at, timestamptz '2000-01-01 00:00:00+00')
where newest_event_hour is null and last_seq > 0 and last_event_at_seq = last_seq;
