-- 20261231192804_asks_open_approval_documents_fastupdate.up.sql
--
-- A write of an open approval no longer empties the queue of the index asks_open_approval_documents inside its own
-- statement.
--
-- A GIN index with fastupdate on puts new entries into a queue, and the write that takes the queue past
-- gin_pending_list_limit (4 MB) moves all of it into the index before it returns: 20261231192801 has the
-- measurements for comments. With fastupdate off each write puts its own entries into the index.
--
-- Locks. The setting takes ACCESS EXCLUSIVE on the index until commit. Each statement on asks locks all indexes of
-- the table while it is planned, so it waits behind this one. That is why the index has a file, and so a
-- transaction, of its own, and why the wait ends after half a second: the runner then tries again.
--
-- What the queue holds now stays in it. No write reads or empties it any more, a read of the index still finds
-- those entries there, and the next vacuum of asks moves them. gin_clean_pending_list would move them here, but for
-- seconds on a cold index, and under this lock.
--
-- The release before works with the index as it is then, so a rollback is an image rollback.
set local lock_timeout = '500ms';

alter index public.asks_open_approval_documents set (fastupdate = off);
