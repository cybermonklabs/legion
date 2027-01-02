-- 20270101224715_events_issue_session_times.down.sql: run it without --single-transaction.
drop index concurrently if exists events_issue_session_times;
