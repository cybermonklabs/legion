-- 20261204023035 adds a nullable column with no default to component_depends, whose check every
-- stored edge passes with its null kind, and restates graph_edges, a catalogue write: it refuses
-- and rewrites no row. It cannot name the column, which does not exist when the census is taken.
select 0;
