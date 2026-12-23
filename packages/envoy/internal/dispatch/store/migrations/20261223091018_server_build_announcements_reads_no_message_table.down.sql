-- The rollback an operator runs by hand: no announcement then says that its build reads no message
-- table, so no release drops one.
alter table server_build_announcements drop column reads_no_message_table;
