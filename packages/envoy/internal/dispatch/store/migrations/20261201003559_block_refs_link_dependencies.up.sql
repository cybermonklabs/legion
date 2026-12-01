-- 20261201003559_block_refs_link_dependencies.up.sql
--
-- graph_edges' tuple arm (20261120122700) probes block_refs once for each block link it keeps,
-- with five equalities each bound from the tuple: node_kind, node_address, kind, to_kind and to_id.
-- The planner prices the probe before it knows the tuple's values. For an equality bound from a
-- parameter it takes the column's non-null share over its distinct values (var_eq_non_const), and
-- for several such equalities the product of those shares, as though the columns were
-- independent. Where block_refs links thousands of targets once or twice each, that is one row
-- for block_refs_to_source (to_kind, to_id, ...) as for block_refs_node_link (20261130175202),
-- which keys all five, and a preview holding a copy of production's largest issue read the probe
-- through block_refs_to_source, the shallower of the two: each of 3,158 probes read the issue's
-- 1,578 block links and kept one, 802 ms of the count's 851 ms.
--
-- Functional dependencies are the one extended statistic the planner applies to an equality bound
-- from a parameter, which it reads as a pseudo-constant; an MCV list serves only an equality on a
-- constant, and an ndistinct statistic only a grouping. This object records that a link's target
-- names its kind, so the estimate of block_refs_to_source's two equalities is the rows of one
-- target, not that times the share of the target's kind, and the ANALYZE below builds it now
-- rather than at autovacuum's next analyze of block_refs. Where every target is of one kind, or
-- the targets average fewer than 1.5 rows each, the estimate stays one row and the plan does not
-- change (refs.TestTheTupleArmsProbeReadsTheNodeLinkIndexWhereTheTargetsAreMany's seed). It
-- changes no answer, and no constraint and no later migration depends on it.
--
-- CREATE STATISTICS and ANALYZE each take SHARE UPDATE EXCLUSIVE on block_refs, which no ordinary
-- read or write waits on; ANALYZE reads a sample of the table's rows (300 times the statistics
-- target, 30,000 at the default), whatever the table's size.
create statistics if not exists block_refs_link_dependencies (dependencies)
    on node_kind, node_address, kind, to_kind, to_id from block_refs;
analyze block_refs;
