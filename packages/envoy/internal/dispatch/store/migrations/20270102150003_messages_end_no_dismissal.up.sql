-- 20270102150003_messages_end_no_dismissal.up.sql: an answer that is stored as a message no longer deletes its
-- conversation's row of user_agent_thread_dismissed, which the next file drops.
--
-- Locks: ACCESS EXCLUSIVE on messages, for the time that it takes to drop one trigger.
--
-- No .down.sql: no release at or above the rollback floor stores a message.
set local lock_timeout = '1s';
drop trigger user_agent_thread_dismissed_clear on public.messages;
