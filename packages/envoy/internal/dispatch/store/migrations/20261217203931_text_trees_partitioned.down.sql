-- Rollback of 20261217203931_text_trees_partitioned, run by hand in one transaction (psql -1), or
-- shipped as a forward migration with a revert of dispatch://INFRA-9244: a build without the
-- partition ensure cannot store at a version no partition covers, so a revert must not ship alone.
-- It detaches the legacy partition, drops the partitioned parent with its other partitions (the
-- trees they hold are a cache: a reader shown no tree reads the markdown and stores the tree again),
-- gives the legacy table and its key their old names, and drops the bound 20261217203929 added.
-- The plain DETACH and the DROP take ACCESS EXCLUSIVE on text_trees until the transaction ends.
alter table public.text_trees detach partition public.text_trees_legacy;
drop table public.text_trees;
alter table public.text_trees_legacy rename to text_trees;
alter index public.text_trees_legacy_pkey rename to text_trees_pkey;
alter table public.text_trees drop constraint text_trees_legacy_versions;
