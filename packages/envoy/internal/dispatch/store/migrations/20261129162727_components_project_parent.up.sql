-- pgmigrate:non-transactional
-- A component's parts are the components whose parent it is. refs.edgesAt reads the part_of arm
-- of graph_edges keyed at a component's end from components itself (refs/graph.go typedEdgeArms),
-- and refs/backlink_counts.go counts a component's parts the same way, comparing project_key and
-- parent one by one with the address's two halves: under row security PostgreSQL uses no index for
-- a condition that calls a function that is not leakproof, so components_parent_node, whose
-- expression `project_key || '/' || parent` calls textcat, serves no read of the request role
-- (plan D6, group F; departure 18). This index keys the two columns themselves, partial on the
-- arm's own `parent is not null` as components_parent_node is, so each such read is an index
-- probe of one component's parts rather than a read of every component.
-- It is built `concurrently`, outside the runner's transaction, because while a release rolls the
-- build before this one keeps serving and its architecture import writes components: a plain build
-- holds SHARE on the table for the length of one read of it, which blocks those writes, and that
-- read grows with the table. A concurrent build takes no lock that blocks a write.
-- A failed concurrent build leaves an INVALID index of this name on components, which the runner
-- drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists components_project_parent on components (project_key, parent)
  where parent is not null;
