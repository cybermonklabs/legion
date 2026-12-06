-- pgmigrate:non-transactional
-- 20261206171412_workflow_nodes_issue_index.up.sql - the workflow nodes whose attributes name an issue, by that key (INFRA-7591, migration (1c) of plan section 10).
--
-- R1's copied project of a workflow node is the project of the issue its attributes name (plan
-- section 1, group WF). The cascade of an insert or a delete of an issue (a later migration's
-- trigger, plan section 5's table of sources) finds the nodes that name it by attributes ->>
-- 'issue', an equality alone. attributes is unbounded jsonb and a B-tree entry holds at most 2,704
-- bytes, so the index is a hash index, whose entries are 4-byte hashes, as 0121_block_graph makes
-- document_blocks.node_id's (plan P11). Only the owner's trigger statement reads it: its expression
-- calls jsonb_object_field_text, which is not leakproof, so no request read keeps it (api's
-- indexDisposition names it system-only).
--
-- A concurrent build does not hold off the table's writers while it scans it, so the migration runs
-- outside a transaction, alone in its file, as the census admits a concurrent build of any table's
-- size (pgmigrate's ConcurrentIndex). No constraint depends on it, and the release before reads
-- and writes the table as it did. A failed concurrent build leaves an INVALID index of this name,
-- which the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists workflow_nodes_issue
    on workflow_nodes using hash ((attributes ->> 'issue'));
