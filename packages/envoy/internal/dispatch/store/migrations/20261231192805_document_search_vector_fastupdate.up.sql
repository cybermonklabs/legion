-- 20261231192805_document_search_vector_fastupdate.up.sql
--
-- A save of a document no longer empties the queue of the index document_search_vector inside its own statement.
--
-- A GIN index with fastupdate on puts new words into a queue, and the write that takes the queue past
-- gin_pending_list_limit (4 MB) moves all of it into the index before it returns. With fastupdate off each save puts
-- its own words into the index. Each version of a document writes all of the document's words again, so a long
-- document pays more. Measured on an index of 20,000 documents that was in memory (55 MB), the write of the row of
-- document_search:
--
--     words    usual save, queue on / off    longest save, queue on / off
--     100      0.2 / 0.6 ms                  95 / 73 ms
--     1,000    0.5 / 4.3 ms                  491 / 144 ms
--     5,000    1.7 / 19 ms                   743 / 122 ms
--     20,000   7 / 60 ms                     743 / 189 ms
--
-- A search at a past time reads this index, and a read of a GIN index reads its whole queue. It no longer has to.
--
-- Locks. The setting takes ACCESS EXCLUSIVE on the index until commit. Each statement on document_search locks all
-- indexes of the table while it is planned, so it waits behind this one. That is why the index has a file, and so a
-- transaction, of its own, and why the wait ends after half a second: the runner then tries again.
--
-- What the queue holds now stays in it. No write reads or empties it any more, a read of the index still finds
-- those entries there, and the next vacuum of document_search moves them. gin_clean_pending_list would move them
-- here, but for seconds on a cold index, and under this lock.
--
-- The release before works with the index as it is then, so a rollback is an image rollback.
set local lock_timeout = '500ms';

alter index public.document_search_vector set (fastupdate = off);
