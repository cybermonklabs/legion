-- Run by hand: no runner applies a rollback script. Nothing depends on the statistics object, and
-- without it the planner estimates block_refs' equalities column by column again.
drop statistics if exists block_refs_link_dependencies;
