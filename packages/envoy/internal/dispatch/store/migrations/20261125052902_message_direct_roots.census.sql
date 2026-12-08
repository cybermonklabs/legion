-- 20261125052902 creates message_direct_roots and its partial index message_direct_roots_live on
-- that empty table, with a foreign key to messages(id) that takes SHARE ROW EXCLUSIVE on messages
-- (never ACCESS EXCLUSIVE) and reads, rewrites and refuses no existing row, so the count is 0
-- whatever messages holds.
select 0;
