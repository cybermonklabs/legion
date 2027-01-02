-- pgmigrate:non-transactional
-- 20270102112004_user_threads_uncovered.up.sql
--
-- A person's dismissals that leave a reply out. Each read of the Inbox asks for them (inboxsql.AgentDismissals), and they are
-- few or none, so it finds them without a read of the person's other rows.
--
-- It is built concurrently, for the reason that 20270102112003 gives. No row has a list yet.
create index concurrently if not exists user_threads_uncovered
    on public.user_threads (login) where uncovered is not null;
