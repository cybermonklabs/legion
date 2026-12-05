-- pgmigrate:non-transactional
-- The issues a component affects are the rows of issue_component_members that name it. refs.edgesAt
-- reads the affects arm of graph_edges keyed at a component's end from issue_component_members
-- itself (refs/graph.go typedEdgeArms), and refs/backlink_counts.go counts those issues the same
-- way, comparing project_key and component_id one by one with the address's two halves: under row
-- security PostgreSQL uses no index for a condition that calls a function that is not leakproof,
-- so issue_component_members_node, whose expression `project_key || '/' || component_id` calls
-- textcat, serves no read of the request role (plan D6, group F; departure 18), and the primary key
-- leads with issue_key. This index keys the two columns themselves, so each such read is an index
-- probe of one component's issues rather than a read of every member.
-- It is built `concurrently`, outside the runner's transaction, because while a release rolls the
-- build before this one keeps serving and writes issue_component_members each time it sets an
-- issue's components: a plain build holds SHARE on the table for the length of one read of it,
-- which blocks those writes, and that read grows with the table. A concurrent build takes no lock
-- that blocks a write.
-- A failed concurrent build leaves an INVALID index of this name on issue_component_members, which
-- the runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists issue_component_members_project_component
  on issue_component_members (project_key, component_id);
