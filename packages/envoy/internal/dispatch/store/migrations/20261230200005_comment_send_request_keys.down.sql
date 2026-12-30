-- The rollback an operator runs by hand: it drops each direct post's request key, after which a
-- repeat of a keyed send stores the post again.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the table, so
-- the next upgrade grants that again.
drop table comment_send_request_keys;
delete from public.schema_migrations where version in (20261230200005, 20261230200120);
