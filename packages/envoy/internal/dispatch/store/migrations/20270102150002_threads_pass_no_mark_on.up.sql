-- 20270102150002_threads_pass_no_mark_on.up.sql: a write of user_threads no longer goes on to
-- user_agent_comment_thread_dismissed, which a later file drops, and to user_agent_reply_read, which a later release drops.
-- No release from the rollback floor on reads the first, and this one moves read_through as far as the second reaches
-- (read-replies-fold).
--
-- Locks: ACCESS EXCLUSIVE on user_threads, for the time that it takes to drop three triggers.
--
-- No .down.sql: no release at or above the rollback floor needs these triggers.
set local lock_timeout = '1s';
drop trigger user_threads_to_conversation_dismissal on public.user_threads;
drop trigger user_threads_to_reply_read_insert on public.user_threads;
drop trigger user_threads_to_reply_read_update on public.user_threads;
