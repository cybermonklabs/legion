-- 20261228052506_role_copy_first_try.up.sql
--
-- When an event's copy for a role was first tried, and why its last try ended nothing. The outbox
-- stops trying the copy model.RoleEventMaxTryAge after that first try, and its comment gives both.
--
-- first_tried_at is when the first try left that ended without an outcome, null while none has.
-- last_try_reason is why the newest such try ended nothing, null where it gave no reason. Once it is
-- 'maybe_stored', nobody knows whether the role got the copy, and no later try writes over it.
-- first_try_unknown says that an older build may have tried the copy with no record of when. The write
-- that appends an event sets it to false (recipients.Statement), so it is true on the row of every
-- other writer, an older build's among them.
--
-- In event_recipients only a role's row has a first try. A row of outbox_role_copy_expiries takes the
-- first try and the doubt of its event's recipient row when the first kept copy expires, since that
-- row is deleted a day after the event is published. So the row of the first keep holds the first try,
-- and each row the reason of the tries to keep its copy again.
--
-- Expand only: columns with a constant default, which rewrite no row. A build before this one names
-- the columns that it writes and reads none of these. It goes on trying an event's copy with no limit,
-- so rolling back past this migration is an image rollback alone.
alter table event_recipients
    add column first_tried_at timestamptz,
    add column last_try_reason text,
    add column first_try_unknown boolean not null default true;

alter table outbox_role_copy_expiries
    add column first_tried_at timestamptz,
    add column last_try_reason text,
    add column first_try_unknown boolean not null default true;
