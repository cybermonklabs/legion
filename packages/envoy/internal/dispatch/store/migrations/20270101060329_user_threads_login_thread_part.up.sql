-- pgmigrate:non-transactional
-- GET /api/v2/me/marks counts one person's thread marks and pages them by thread id, each only where its row gives the
-- person a part in the thread (store.ProjectThreadPartSQL) and the person can still read the thread's project. With both
-- columns of the condition in the index, the count and the walk to the page read the index alone on the table's pages
-- that vacuum has marked all-visible, and also the row on the others.
create index concurrently if not exists user_threads_login_thread_part
    on public.user_threads (login, thread_id) include (project_key, read_through);
