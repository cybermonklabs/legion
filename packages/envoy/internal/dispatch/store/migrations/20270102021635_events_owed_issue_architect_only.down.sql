-- 20270102021635_events_owed_issue_architect_only.down.sql: run it without --single-transaction.
drop index concurrently if exists event_delivery_state_owed_issue_architect_only;
