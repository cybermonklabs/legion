-- pgmigrate:non-transactional
-- Paging one person's dismissed messages by id needs a login-leading index.
-- Build it concurrently so ordinary reads and writes continue during the build.
create index concurrently if not exists user_agent_thread_dismissed_login_message
  on public.user_agent_thread_dismissed (login, message_id);
