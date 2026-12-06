-- pgmigrate:non-transactional
-- 20261206171409_pull_request_attribution_moves_from_key_index.up.sql - the attribution moves away from an issue, by its key (INFRA-7591, migration (1c) of plan section 10).
--
-- R1's copies of a pull_request_attribution_moves row are the projects of the two issues its rule
-- reads, from_key and to_key (plan section 1, group RI). The cascade of an insert or a delete of an
-- issue (a later migration's trigger, plan section 5's table of sources) sets again
-- from_rule_project of the moves whose from_key names it, which no index of the table holds.
-- The cascade needs equality alone. from_key is unbounded text with no foreign key, so a hash
-- index preserves long values the base accepts; a B-tree would impose its index-entry size limit.
--
-- A concurrent build does not hold off the table's writers while it scans it, so the migration runs
-- outside a transaction, alone in its file, as the census admits a concurrent build of any table's
-- size (pgmigrate's ConcurrentIndex). No constraint depends on it, and the release before reads
-- and writes the table as it did. A failed concurrent build leaves an INVALID index of this name,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists pull_request_attribution_moves_from_key
    on pull_request_attribution_moves using hash (from_key);
