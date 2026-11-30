-- The migration adds one nullable column with no default to version_renders, and the partial index
-- version_renders_cut over the rows that record a chain in it, and writes no row: every stored row
-- reads null in the column, so the index holds none of them. version_renders is created by a
-- migration of this same release (20261120220000), so the census names no table only a pending
-- migration creates and counts nothing there, and where that table stands it refuses no row and
-- rewrites no value any reader had before, since the column is new and no earlier release names it.
-- The number of existing rows this migration would refuse or rewrite is therefore 0.
select 0
