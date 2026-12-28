-- 20261228073430_issue_cancelled_closes.up.sql — the issues whose newest close was a
-- cancellation.
--
-- A row holds the issue and the seq of its newest issue.closed event, when that event's
-- close.disposition is cancelled. An issue whose newest close is of another disposition, or that
-- has no close, has no row. The trigger of 20261228073539_issue_cancelled_closes_fill writes the
-- rows in the transaction that appends each issue.closed event, and that migration fills the rows
-- of the closes that came before it. The API answers a done issue's cancelled_close_seq from this
-- table (api's cancelledCloseSequence), so an issue read and an issue listing read no event.
--
-- It is a table of its own, and not a column of issues, because adding a column takes ACCESS
-- EXCLUSIVE on issues, and while that lock waits every read of an issue waits behind it
-- (TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation).
--
-- The foreign key takes SHARE ROW EXCLUSIVE on issues to this transaction's end. That lock holds
-- off issue writes and no issue read. The runner bounds the wait at pgmigrate.FirstLockTimeout
-- (pgmigrate/doc.go). A delete of an issue deletes its row. The release before this one does not
-- read the table and serves on this schema unchanged.
create table issue_cancelled_closes (
    issue_key text primary key references issues (key) on delete cascade,
    seq bigint not null
);
