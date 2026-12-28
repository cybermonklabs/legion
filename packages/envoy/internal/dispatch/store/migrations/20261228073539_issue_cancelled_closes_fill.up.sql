-- 20261228073539_issue_cancelled_closes_fill.up.sql — the trigger that writes
-- issue_cancelled_closes (20261228073430) in the transaction that appends each issue.closed
-- event, and the fill of the closes that came before it.
--
-- The trigger events_issue_cancelled_closes runs after each insert of an issue.closed event into
-- events. When the event's close.disposition is cancelled, it writes the issue's row with the
-- event's seq. Otherwise it deletes the issue's row, which an ordinary close of an issue with no
-- row leaves as it is.
--
-- It is a trigger, and not a step of the append in events/broker.go, because a trigger holds every
-- writer of events to the rule, the release before this one included. That release writes no
-- cancelled close. But during a roll, or after a rollback to it, it can reopen an issue that this
-- release closed as cancelled and close it again, and its append runs the trigger, which deletes
-- the row. With the write in the broker, that release's close would leave the row, and this
-- release would answer a completed issue as cancelled.
--
-- The fill writes a row for each issue whose newest issue.closed event is a cancelled close. Only
-- the close route (POST /api/v2/issues/{key}/close) writes a cancelled close, and in the same
-- transaction it records an issue_close_requests row of outcome closed that holds the close's
-- reason (api's queueClosed). No other close of that table holds a reason. So the fill reads only
-- the issues those rows name, and each one's newest issue.closed event through
-- events_issue_state, and does not scan events.
--
-- Creating the trigger takes SHARE ROW EXCLUSIVE on events to this transaction's end, so no event
-- is appended between the fill's read and its commit, and each close after the commit runs the
-- trigger. That lock holds off event appends and no event read while the fill runs. The fill
-- reads one range of events_issue_state for each issue that such a close request names. It locks
-- issues only in ROW SHARE, for its foreign key, which no issue write waits on. The runner bounds
-- the first lock wait at pgmigrate.FirstLockTimeout and the later ones at pgmigrate.LockTimeout
-- (pgmigrate/doc.go). Rolling back the image needs no schema rollback: the release before this one
-- does not read the table, and the trigger keeps it right for that release's closes.
create function issue_cancelled_closes_write() returns trigger language plpgsql as $$
begin
    if new.payload #>> '{close,disposition}' = 'cancelled' then
        insert into issue_cancelled_closes (issue_key, seq) values (new.issue_key, new.seq)
        on conflict (issue_key) do update set seq = excluded.seq;
    else
        delete from issue_cancelled_closes where issue_key = new.issue_key;
    end if;
    return null;
end $$;

create trigger events_issue_cancelled_closes after insert on events
    for each row when (new.type = 'issue.closed' and new.issue_key is not null)
    execute function issue_cancelled_closes_write();

insert into issue_cancelled_closes (issue_key, seq)
select requested.issue_key, newest.seq
from (
    select distinct issue_key from issue_close_requests where outcome = 'closed' and reason <> ''
) requested
cross join lateral (
    select e.seq, e.payload #>> '{close,disposition}' as disposition
    from events e
    where e.issue_key = requested.issue_key and e.type = 'issue.closed'
    order by e.seq desc
    limit 1
) newest
where newest.disposition = 'cancelled'
on conflict (issue_key) do update set seq = excluded.seq;
