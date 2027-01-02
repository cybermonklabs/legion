-- pgmigrate:non-transactional
drop index concurrently if exists public.user_threads_passed_unread_replies;
