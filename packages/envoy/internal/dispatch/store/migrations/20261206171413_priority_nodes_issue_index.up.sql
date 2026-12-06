-- pgmigrate:non-transactional
-- 20261206171413_priority_nodes_issue_index.up.sql - priority_nodes' twin of workflow_nodes_issue (INFRA-7591, migration (1c) of plan section 10).
--
-- workflowstore's TestTheTablesAreThePriorityShape holds priority_nodes to each index workflow_nodes
-- holds, its whole definition with the table's prefix taken out, so priority_nodes gets the same
-- hash index on attributes ->> 'issue' as workflow_nodes_issue (plan P11). No statement reads it:
-- priority_nodes' copy, rule_project, is always empty, since its rule reads no project.
--
-- A concurrent build does not hold off the table's writers while it scans it, so the migration runs
-- outside a transaction, alone in its file, as the census admits a concurrent build of any table's
-- size (pgmigrate's ConcurrentIndex). No constraint depends on it, and the release before reads
-- and writes the table as it did. A failed concurrent build leaves an INVALID index of this name,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists priority_nodes_issue
    on priority_nodes using hash ((attributes ->> 'issue'));
