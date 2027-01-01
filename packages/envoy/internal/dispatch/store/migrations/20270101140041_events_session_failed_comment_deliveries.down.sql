-- 20270101140041_events_session_failed_comment_deliveries.down.sql: run it without --single-transaction.
drop index concurrently if exists events_session_failed_comment_deliveries;
