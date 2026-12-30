-- pgmigrate:non-transactional
-- GET /api/v2/me/marks pages one person's thread marks by thread id and counts them, each only
-- where the person can still read the thread's project. With the project in the index, the count
-- and the walk to the page read the index alone on the table's pages that vacuum has marked
-- all-visible, and also the row on the others.
-- Build it concurrently so replies and mark writes continue during the build.
create index concurrently if not exists user_threads_login_thread_project
  on user_threads (login, thread_id) include (project_key);
