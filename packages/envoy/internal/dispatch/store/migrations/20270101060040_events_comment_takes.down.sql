-- 20270101060040_events_comment_takes.down.sql: run it without --single-transaction.
drop index concurrently if exists events_comment_takes;
