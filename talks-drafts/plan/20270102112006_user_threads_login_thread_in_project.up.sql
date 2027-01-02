-- pgmigrate:non-transactional
-- 20270102112006_user_threads_login_thread_in_project.up.sql
--
-- GET /api/v2/me/marks counts one person's thread marks and pages them by thread id, each only where its row gives the
-- person a part in the thread. The condition is that of store.ProjectThreadPartSQL, so the count and the walk to the page
-- pass over no conversation with an agent, however many the person has. project_key is in the index for a person who does
-- not see every project.
--
-- It is built concurrently, for the reason that 20270102112003 gives.
create index concurrently if not exists user_threads_login_thread_in_project
    on public.user_threads (login, thread_id) include (project_key)
    where read_through is not null and project_key is not null;
