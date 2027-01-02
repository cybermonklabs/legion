-- 20261231192802_messages_search_fastupdate.down.sql
--
-- The rollback an operator runs by hand. The index messages_search queues new entries again, and the write that
-- fills the queue empties it. It deletes this migration's version row, so the next start of a build that holds the
-- migration turns the queue off again.
alter index public.messages_search reset (fastupdate);
delete from public.schema_migrations where version = 20261231192802;
