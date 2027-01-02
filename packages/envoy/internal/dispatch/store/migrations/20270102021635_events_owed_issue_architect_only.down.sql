-- 20270102021635_events_owed_issue_architect_only.down.sql: run it without --single-transaction.
drop index concurrently if exists events_owed_issue_architect_only;
