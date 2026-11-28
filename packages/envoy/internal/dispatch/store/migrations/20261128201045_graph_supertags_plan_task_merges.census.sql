-- This migration inserts the attribute node plan_task/merges and its tuples. It sets the
-- five block type supertag nodes to the attributes 20261127114415 left, with the version
-- moved from 7 to 11. Only migrations write type nodes, and no migration between that one
-- and this one changes them. No plan_task/merges node exists. The inserts read no table.
-- The number of existing content rows this migration would refuse or rewrite is 0.
select 0
