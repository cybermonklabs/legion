-- Rollback of 20270101001319_search_records_acting_session_digest: it drops acting_session_digest
-- from search_records, so the table stands as it did before. The sessions the records held are lost.
-- Run it only with no process of that release serving, since that release's insert names the column
-- and its read of the records compares it. The drop takes ACCESS EXCLUSIVE on search_records until
-- the transaction ends, and rewrites no row.
alter table search_records drop column acting_session_digest;
