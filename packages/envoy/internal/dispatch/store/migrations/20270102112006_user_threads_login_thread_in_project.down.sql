-- pgmigrate:non-transactional
drop index concurrently if exists public.user_threads_login_thread_in_project;
