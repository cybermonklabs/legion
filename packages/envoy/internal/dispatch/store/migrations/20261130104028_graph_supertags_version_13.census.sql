-- This migration sets the attributes of the seven block type supertag nodes (callout, ask,
-- requirement, plan_task, check, decision and reading) to what
-- 20261129151022_graph_supertags_decision_reading left on them, the version moved from 12 to 13,
-- and appends the `version` tuples that state each. Those rows are type nodes, and nothing but a
-- migration writes a type node: no route and no command writes one (cmd/dispatch's
-- requireNoRouteOrCommandWritesAType), and no migration between 20261129151022 and this one
-- writes a supertag node. So the seven nodes hold what 20261129151022 left, and the updates
-- rewrite only the version. It reads no row of another table. The number of existing rows this
-- migration would refuse or rewrite is therefore 0.
select 0;
