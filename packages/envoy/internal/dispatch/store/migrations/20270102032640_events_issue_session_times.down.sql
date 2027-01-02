-- 20270102032640_events_issue_session_times.down.sql: run it without --single-transaction.
drop index concurrently if exists events_issue_session_times;
