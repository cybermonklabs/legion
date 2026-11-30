-- This migration inserts the supertag node spec_node and its two base tuples. No node spec_node
-- exists for the insert to meet: only a migration writes a type node (cmd/dispatch's
-- requireNoRouteOrCommandWritesAType), and none before this one writes it. The inserts read no
-- table. The number of existing rows this migration would refuse or rewrite is therefore 0.
select 0
