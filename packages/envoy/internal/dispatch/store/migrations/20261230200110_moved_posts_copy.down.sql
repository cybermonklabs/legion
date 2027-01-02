-- 20261230200110_moved_posts_copy.down.sql
--
-- Drops the copy's record. The comments the copy made stay: later writes of either build may have
-- changed them since.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the table, so
-- the next upgrade grants that again.
drop table moved_posts_copy;
delete from public.schema_migrations where version in (20261230200110, 20261230200120);
