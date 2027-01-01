-- pgmigrate:non-transactional
-- GET /api/v2/me/marks counts one person's thread marks and pages them by thread id, each only where the person can
-- still read the thread's project. With the project in the index, the count and the walk to the page read the index
-- alone on the table's pages that vacuum has marked all-visible, and also the row on the others.
create index concurrently if not exists user_threads_login_thread_project
    on public.user_threads (login, thread_id) include (project_key);
