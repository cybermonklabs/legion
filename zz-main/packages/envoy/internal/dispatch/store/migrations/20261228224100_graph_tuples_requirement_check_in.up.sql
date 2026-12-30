-- pgmigrate:non-transactional
-- 20261228224100_graph_tuples_requirement_check_in.up.sql
--
-- The in-direction index of the tuple log for requirement and check nodes, not a document's blocks
-- of those types. refs' readEdgeRows, behind refs.Edges and refs.ReferencedBy, reads every arm of
-- graph_edges for one node of any kind, by to_kind written as a literal and to_id. The key and the
-- included columns are graph_tuples_current_in's (20261220000107): a tuple arm's
-- `distinct on ... order by ..., seq desc` and the columns it answers.
--
-- `to_kind in ('check', 'requirement')` holds the tuples into a requirement or a check, which
-- graph_tuples_current_in leaves out.
--
-- The second alternative is the test of kinds of graph_edges' arm for requirements and checks,
-- which a later migration adds, word for word. That arm reads its tuples by this index and sorts
-- none of them. Keep the predicate in the form that graphstore's
-- TestTheRequirementCheckIndexAloneServesItsReads proves.
--
-- The index is built concurrently before the deploy that applies this migration and before any
-- bulk rewrite of graph_tuples, by one builder at a time. That deploy starts only when the index is
-- valid, ready, live and exactly as defined here. A changed definition gets an index of a new name,
-- since `if not exists` keeps this one as it is.
create index concurrently if not exists graph_tuples_requirement_check_in on graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
    include (at, legacy_source_seq, asserted)
    where to_kind in ('check', 'requirement')
       or (to_kind <> 'value'
           and ((from_kind = 'requirement' and kind in ('of_issue', 'part_of'))
                or (from_kind = 'check' and kind in ('of_issue', 'part_of', 'serves'))));
