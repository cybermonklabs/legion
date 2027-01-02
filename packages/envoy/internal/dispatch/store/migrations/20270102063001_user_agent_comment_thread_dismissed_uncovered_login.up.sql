-- pgmigrate:non-transactional
--
-- The index behind the read of a person's dismissals that leave an answer out (inboxsql.AgentDismissals).
-- Each Inbox read asks for them, and they are few or none, so it finds them without a read of the
-- person's other dismissals.
create index concurrently if not exists user_agent_comment_thread_dismissed_uncovered_login
    on public.user_agent_comment_thread_dismissed (login) where uncovered is not null;
