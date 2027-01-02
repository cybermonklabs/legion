-- The rollback an operator runs by hand: no announcement then says that its build reads no message
-- table, so no release drops one.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the column, so
-- the next upgrade grants that again.
alter table server_build_announcements drop column reads_no_message_table;
delete from public.schema_migrations where version in (20261230200013, 20261230200120);
