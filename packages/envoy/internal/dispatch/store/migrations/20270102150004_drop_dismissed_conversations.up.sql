-- 20270102150004_drop_dismissed_conversations.up.sql: drops the two older tables of dismissed conversations, with the
-- functions of their triggers and of those that the two files before this one dropped. user_threads holds what they held.
--
-- Their rows in key_fills go too: no release knows them any more, so nothing would end one that a restore opened again.
--
-- Locks: ACCESS EXCLUSIVE on both tables, which it takes at once or not at all, and the runner tries it again. No foreign
-- key reaches another table.
--
-- No .down.sql: no release at or above the rollback floor names these tables.
set local lock_timeout = '1s';
lock table public.user_agent_comment_thread_dismissed, public.user_agent_thread_dismissed in access exclusive mode nowait;

-- The release that brought 20270102112005_conversations_agree stopped using user_agent_comment_thread_dismissed.
-- squawk-ignore ban-drop-table
drop table public.user_agent_comment_thread_dismissed;

-- The release that brought 20270102112005_conversations_agree stopped using user_agent_thread_dismissed.
-- squawk-ignore ban-drop-table
drop table public.user_agent_thread_dismissed;

-- squawk-ignore ban-drop-function
drop function public.user_threads_to_conversation_dismissal();
-- squawk-ignore ban-drop-function
drop function public.user_threads_to_reply_read();
-- squawk-ignore ban-drop-function
drop function public.user_threads_of_conversation_dismissal();
-- squawk-ignore ban-drop-function
drop function public.user_agent_thread_dismissed_clear();
-- squawk-ignore ban-drop-function
drop function public.write_comment_dismissal_of_message();
-- squawk-ignore ban-drop-function
drop function public.user_agent_thread_dismissed_row_security_stamp();
-- squawk-ignore ban-drop-function
drop function public.user_agent_comment_thread_dismissed_row_security_stamp();

delete from public.key_fills where table_name in ('user_agent_comment_thread_dismissed', 'user_agent_thread_dismissed');
