-- The rollback an operator runs by hand: it drops each direct post's request key, after which a
-- repeat of a keyed send stores the post again.
-- Run it after those of 20261230200106 and 20261230200104: their functions name the table, so while
-- their triggers stand, each write that fires one fails.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the table, so
-- the next upgrade grants that again.
drop table comment_send_request_keys;
delete from public.schema_migrations where version in (20261230200005, 20261230200120);
