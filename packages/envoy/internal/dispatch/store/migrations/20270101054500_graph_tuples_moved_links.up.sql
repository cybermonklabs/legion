-- pgmigrate:non-transactional
-- 20270101054500_graph_tuples_moved_links.up.sql
--
-- The links from a step, a plan, a milestone or an attestation, as workflow_tuples_out has them in the
-- old table. Such a node has a few links and up to some hundred values under it, and the other indexes
-- that begin with the node hold both. A read that follows the links of each step of an issue would go
-- through all those values.
--
-- The index is small beside its table: links of these kinds are less than one in a hundred rows. A
-- deployment can build it concurrently before the deploy that applies this migration. Where none
-- did, the background job builds it once a process serves, and no read needs it until these records
-- are read from here. A changed definition gets an index of a new name, since `if not exists` keeps
-- this one as it is.
create index concurrently if not exists graph_tuples_moved_links on graph_tuples (from_kind, from_id, kind, to_kind, to_id, seq desc)
    where to_kind <> 'value' and from_kind in ('step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation');
