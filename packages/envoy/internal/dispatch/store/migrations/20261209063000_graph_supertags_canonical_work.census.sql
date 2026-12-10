-- This migration inserts the supertag nodes canonical_work and canonical_work_operation and the
-- state and visibility tuples out of each. Those rows are type nodes and their facts, and nothing
-- but a migration writes a type node: no route and no command writes one (cmd/dispatch's
-- requireNoRouteOrCommandWritesAType), and no other migration writes a node of either id, so none
-- exists for the inserts to meet. The tuples insert under no unique key and are facts of those two
-- nodes alone. It reads no row of another table. The number of existing rows this migration would
-- refuse or rewrite is therefore 0.
select 0;
