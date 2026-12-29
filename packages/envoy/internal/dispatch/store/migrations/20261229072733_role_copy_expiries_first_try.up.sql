-- 20261229072733_role_copy_expiries_first_try.up.sql
--
-- The first try and the last reason of 20261229072732, for a copy that was kept for its role. The
-- row of the first keep takes them from the event's row of event_recipients when that keep expires,
-- since that row is deleted a day after the event is published. Each row then holds the reason of the
-- tries to keep its own copy again.
--
-- Expand only: columns with a constant default, which rewrite no row. A build before this one names
-- the columns that it writes and reads none of these, so rolling back past this migration is an image
-- rollback alone.
alter table outbox_role_copy_expiries
    add column first_tried_at timestamptz default null,
    add column last_try_reason text default null,
    add column first_try_unknown boolean not null default true;

grant select (first_tried_at, last_try_reason, first_try_unknown) on outbox_role_copy_expiries to dispatch_reader;
