-- 20261229101900_drop_issues_open_notify.up.sql
--
-- The bridge release sends each committed close or reopen on the room bus and rereads stored room
-- state every 10 seconds, so it can serve beside this release without the trigger.
--
-- Builds older than the bridge need the trigger and must stop before this migration runs.
--
-- Its own migration, so its transaction holds ACCESS EXCLUSIVE on issues alone, for a catalog-only
-- change, and never while it waits for another table's lock. Open transactions can delay the lock
-- and queue later readers and writers behind it, so the wait ends after 3 seconds and the runner
-- tries again.
--
-- The down file makes the trigger again: run it before a build older than the bridge serves.
set local lock_timeout = '3s';
drop trigger issues_open_notify on issues;
-- squawk-ignore ban-drop-function
drop function issues_open_notify();
delete from public.comments where false;
