-- pgmigrate:non-transactional
-- 20261206171411_going_requests_project_index.up.sql - the going requests about a project, by its key (INFRA-7591, migration (1c) of plan section 10).
--
-- R1's copied project of a going request is its project where a project of that key exists, and
-- its going_events and going_request_posts copy their request's (plan section 1, group GR). The
-- cascade of an insert or a delete of a project (a later migration's trigger, plan section 5's
-- table of sources) sets again the copies of the requests about it and of their children, keyed by
-- project, which no index of the table holds.
--
-- The cascade needs equality alone. Use a hash index: project is unbounded text with no foreign
-- key, and the base accepts an unknown project by the author's rule. A B-tree would reject long,
-- poorly compressible values at its index-entry size limit, both at this build and on later writes.
--
-- A concurrent build does not hold off the table's writers while it scans it, so the migration runs
-- outside a transaction, alone in its file, as the census admits a concurrent build of any table's
-- size (pgmigrate's ConcurrentIndex). No constraint depends on it, and the release before reads
-- and writes the table as it did. A failed concurrent build leaves an INVALID index of this name,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists going_requests_project
    on going_requests using hash (project);
