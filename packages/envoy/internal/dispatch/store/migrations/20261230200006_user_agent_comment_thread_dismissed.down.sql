-- The rollback an operator runs by hand, after those of 20261230200007, 20261230200106 and
-- 20261230200104: the bridge's functions name the table, so while its triggers stand, each write
-- that fires one fails. It drops every dismissal of a
-- direct conversation whose root is a comment, so each such conversation is back in its person's
-- Inbox.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the table, so
-- the next upgrade grants that again.
drop table user_agent_comment_thread_dismissed;
delete from public.schema_migrations where version in (20261230200006, 20261230200120);
