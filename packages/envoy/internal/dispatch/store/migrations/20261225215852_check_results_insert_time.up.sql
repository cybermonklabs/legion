-- Record the time at insertion, after the writer takes the check's owner lock.
-- A transaction that waits for the lock can begin before another measurement is inserted.
alter table check_results alter column created_at set default clock_timestamp();
