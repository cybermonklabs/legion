-- 20270102061501_user_threads_login_snoozed.down.sql: run it without --single-transaction.
drop index concurrently if exists user_threads_login_snoozed;
