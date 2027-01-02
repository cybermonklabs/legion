-- pgmigrate:non-transactional
-- 20270102051855_graph_tuples_moved_links_in.up.sql
--
-- The links that reach an issue from its steps, plans, milestones and attestations, as
-- workflow_tuples_inbound has them in the old table: by issue, link and then kind of record.
-- graph_tuples_current_in, which answers the same question for other kinds, holds no such link, and
-- graph_tuples_as_of_in has the links of one name in the order of their time, whatever record they
-- come from. So a search for the plan of an issue goes through all its steps first.
--
-- The index is small beside its table: links of these kinds are less than one in a hundred rows. A
-- deployment can build it concurrently before the deploy that applies this migration. Where none
-- did, the background job builds it once a process serves, and no read needs it until these records
-- are read from here. A changed definition gets an index of a new name, since `if not exists` keeps
-- this one as it is.
create index concurrently if not exists graph_tuples_moved_links_in on graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
    where to_kind <> 'value' and from_kind in ('step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation');
