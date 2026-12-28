-- The rows stay; the release before this one does not read them. Run this file before
-- 20261228073430_issue_cancelled_closes.down.sql, which drops the table this trigger writes.
drop trigger events_issue_cancelled_closes on events;
drop function issue_cancelled_closes_write();
