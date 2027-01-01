-- 20261231192801_comments_search_fastupdate.up.sql
--
-- A write of a comment no longer empties the queue of the index comments_search inside its own statement.
--
-- A GIN index with fastupdate on puts new words into a queue, and the write that takes the queue past
-- gin_pending_list_limit (4 MB) moves all of it into the index before it returns. On a copy of production that took
-- half a second to several seconds, for about one saved comment in 4,000, and the key fill stopped at such a row
-- because its transactions are shorter than that. With fastupdate off each write puts its own words into the index:
-- 2.5 ms for the insert of a comment of 100 words in place of 2.1 ms, and 24 ms for the slowest of 8,000.
--
-- Locks. The setting takes ACCESS EXCLUSIVE on the index until commit. Each statement on comments locks all indexes
-- of the table while it is planned, so it waits behind this one. That is why the index has a file, and so a
-- transaction, of its own, and why the wait ends after half a second: the runner then tries again.
--
-- What the queue holds now stays in it. No write reads or empties it any more, a read of the index still finds
-- those entries there, and the next vacuum of comments moves them. gin_clean_pending_list would move them here, but
-- for seconds on a cold index, and under this lock.
--
-- The release before works with the index as it is then, so a rollback is an image rollback.
set local lock_timeout = '500ms';

alter index public.comments_search set (fastupdate = off);
