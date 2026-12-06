-- pgmigrate:non-transactional
-- 20261206171408_search_term_queue_item_id_index.up.sql - the search term queue's rows of a message, by its id (INFRA-7591, migration (1c) of plan section 10).
--
-- R1's copied project of a search_term_queue row of kind message is its message's project (plan
-- section 1, group Q). The cascade of an insert or a delete of a message (a later migration's
-- trigger, plan section 5's table of sources) sets again the copies of the rows that name it,
-- keyed by item_id, which no index of the table holds.
--
-- A concurrent build does not hold off the table's writers while it scans it, so the migration runs
-- outside a transaction, alone in its file, as the census admits a concurrent build of any table's
-- size (pgmigrate's ConcurrentIndex). No constraint depends on it, and the release before reads
-- and writes the table as it did. A failed concurrent build leaves an INVALID index of this name,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists search_term_queue_item_id
    on search_term_queue (item_id);
