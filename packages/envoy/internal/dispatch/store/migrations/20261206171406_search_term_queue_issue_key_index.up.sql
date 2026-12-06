-- pgmigrate:non-transactional
-- 20261206171406_search_term_queue_issue_key_index.up.sql - the search term queue's rows of an issue, by its key (INFRA-7591, migration (1c) of plan section 10).
--
-- R1's copied project of a search_term_queue row is the project of the arm its rule applies: the
-- issue's where issue_key is set (plan section 1, group Q). The cascade of an insert or a delete of
-- an issue (a later migration's trigger, plan section 5's table of sources) sets again the copies
-- of the rows that name the issue, keyed by issue_key, which no index of the table holds.
-- The cascade needs equality alone. issue_key is unbounded text with no foreign key, so a hash
-- index preserves long values the base accepts; a B-tree would impose its index-entry size limit.
--
-- A concurrent build does not hold off the table's writers while it scans it, so the migration runs
-- outside a transaction, alone in its file, as the census admits a concurrent build of any table's
-- size (pgmigrate's ConcurrentIndex). No constraint depends on it, and the release before reads
-- and writes the table as it did. A failed concurrent build leaves an INVALID index of this name,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists search_term_queue_issue_key
    on search_term_queue using hash (issue_key);
