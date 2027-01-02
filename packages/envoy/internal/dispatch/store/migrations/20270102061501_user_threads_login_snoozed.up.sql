-- pgmigrate:non-transactional
-- 20270102061501_user_threads_login_snoozed.up.sql
--
-- The snoozes of one person. A read of questions asks for them on each page, and few rows of user_threads hold one.
create index concurrently if not exists user_threads_login_snoozed
    on public.user_threads (login, thread_id) include (snoozed_until)
    where snoozed_until is not null;
