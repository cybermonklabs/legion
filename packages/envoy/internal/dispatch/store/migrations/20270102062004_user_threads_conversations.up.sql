-- pgmigrate:non-transactional
-- 20270102062004_user_threads_conversations.up.sql
--
-- A person's conversations with agents, the dismissed ones first and the newest dismissal first. It serves the page of the
-- dismissed conversations in its order. It also holds the two times of each conversation, so a list that compares the time of
-- every reply reads the person's rows from the index alone.
--
-- It is built concurrently, because every mark and every reply writes user_threads: the build takes SHARE UPDATE EXCLUSIVE,
-- for which no ordinary read or write waits. No row stands in it yet.
create index concurrently if not exists user_threads_conversations
    on public.user_threads (login, dismissed_at desc, thread_id desc) include (read_through, agent_session_id)
    where agent_session_id is not null;
