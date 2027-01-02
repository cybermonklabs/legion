-- 20270102120432_asks_declined_by.down.sql: run it without --single-transaction.
-- Without this index a person's declines are found by a read of every row of asks, and are the same.
drop index concurrently if exists asks_declined_by;
