-- 20261229072732_event_recipients_first_try.up.sql
--
-- When an event's copy for a role was first tried, and why its last try ended nothing. The outbox
-- stops trying the copy model.RoleMaxTryAge after that first try, and its comment gives both.
-- Only a role's row has them.
--
-- first_tried_at is when the outbox began the first try that could have sent the copy, null while none has. It is
-- written before the send, and taken back where the batch then sent nothing.
-- last_try_reason is why the newest try ended nothing, null where it gave no reason. Once it is
-- 'maybe_stored', nobody knows whether the role got the copy, and no later try writes over it.
-- open_try_at is when the try began whose end is not recorded, null while there is none. Where the process stopped
-- between its send and its record, the next reader finds it, and counts that try as 'maybe_stored'.
-- first_try_unknown says that an older build may have tried the copy with no record of when. The write
-- that appends an event sets it to false (recipients.Statement), and the outbox sets it on a row that
-- it inserts, by what its batch read of the event (recordBatch). It is true on an older build's row.
--
-- Expand only: columns with a constant default, which rewrite no row. A build before this one names
-- the columns that it writes and reads none of these. It goes on trying an event's copy with no limit,
-- so rolling back past this migration is an image rollback alone.
--
-- 20261229072733_role_copy_expiries_first_try adds the same columns to outbox_role_copy_expiries in a transaction of
-- its own: the end of a kept copy holds that table while its comment writes to this one.
alter table event_recipients
    add column first_tried_at timestamptz default null,
    add column last_try_reason text default null,
    add column first_try_unknown boolean not null default true,
    add column open_try_at timestamptz default null;

grant select (first_tried_at, last_try_reason, first_try_unknown, open_try_at) on event_recipients to dispatch_reader;
