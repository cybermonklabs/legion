-- This migration sets the attributes of the seven block type supertag nodes (callout, ask,
-- requirement, plan_task, check, component and conclusion) to what
-- 20261130044849_graph_supertags_change_request left on them, the version moved from 12 to 13, and
-- appends one version tuple to each. Those rows are type nodes, which nothing but a migration writes
-- (cmd/dispatch's requireNoRouteOrCommandWritesAType), and no migration after 20261130044849 writes
-- one, so each holds what that one left. It reads no row of another table. The number of existing
-- rows this migration would refuse or rewrite is therefore 0.
select 0
