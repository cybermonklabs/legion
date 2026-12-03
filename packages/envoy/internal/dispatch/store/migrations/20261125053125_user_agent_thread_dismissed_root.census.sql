-- 20261125053125 creates user_agent_thread_dismissed_owed with its index, attaches
-- message_direct_roots_record to messages and user_agent_thread_dismissed_root to
-- user_agent_thread_dismissed (both SHARE ROW EXCLUSIVE), replaces user_agent_thread_dismissed_clear,
-- and populates message_direct_roots from messages (read with ACCESS SHARE) and
-- user_agent_thread_dismissed. No check is added and no row of messages or
-- user_agent_thread_dismissed is rewritten or refused, so the count is 0 whatever either table
-- holds.
select 0;
